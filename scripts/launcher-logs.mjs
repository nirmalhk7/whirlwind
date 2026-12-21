import { once } from "node:events";
import { constants } from "node:fs";
import { lstat, open, readdir } from "node:fs/promises";
import { join, relative } from "node:path";
import { StringDecoder } from "node:string_decoder";
import { setTimeout as delay } from "node:timers/promises";
import { localConfiguration } from "./local-supervisor.mjs";
import { verificationLogPaths } from "./launcher-verification-logs.mjs";
import { logFormatter } from "./launcher-log-format.mjs";

const prefixLimit = 4 * 1024;

async function write(chunk) {
  if (!process.stdout.write(chunk)) await once(process.stdout, "drain");
}

async function readLog(path, state, render, flush) {
  let file;
  try {
    file = await open(path, constants.O_RDONLY | constants.O_NOFOLLOW | constants.O_NONBLOCK);
  } catch (error) {
    if (["ENOENT", "ELOOP"].includes(error.code)) return false;
    throw error;
  }
  try {
    const stat = await file.stat();
    if (!stat.isFile()) return false;
    const identity = `${stat.dev}:${stat.ino}`;
    let offset = state.identity === identity && stat.size >= state.offset ? state.offset : 0;
    const prefix = Buffer.alloc(Math.min(stat.size, prefixLimit));
    if (offset > 0) {
      // Copy-truncate rotation can refill the same inode before the next poll.
      const current = prefix.subarray(0, state.prefix.length);
      const { bytesRead } = await file.read(current, 0, current.length, 0);
      if (bytesRead !== current.length || !current.equals(state.prefix)) offset = 0;
    }
    if (offset === 0) await flush(path, state);
    const buffer = Buffer.alloc(Math.min(64 * 1024, stat.size - offset));
    while (offset < stat.size) {
      const { bytesRead } = await file.read(
        buffer,
        0,
        Math.min(buffer.length, stat.size - offset),
        offset,
      );
      if (!bytesRead) break;
      if (offset < prefix.length) {
        buffer.copy(prefix, offset, 0, Math.min(bytesRead, prefix.length - offset));
      }
      await render(path, state, buffer.subarray(0, bytesRead));
      offset += bytesRead;
    }
    state.identity = identity;
    state.offset = offset;
    state.prefix = prefix.subarray(0, offset);
    return true;
  } finally {
    await file.close();
  }
}

export async function logDirectoryEntries(path) {
  try {
    if (!(await lstat(path)).isDirectory()) return [];
    return (await readdir(path, { withFileTypes: true })).sort((a, b) =>
      a.name.localeCompare(b.name),
    );
  } catch (error) {
    if (error.code === "ENOENT") return [];
    throw error;
  }
}

async function logPaths(config, reportReadError) {
  const paths = [config.log, join(config.data, "dashboard.log")];
  for (const directory of ["launcher", "run-logs"]) {
    const root = join(config.data, directory);
    for (const entry of await logDirectoryEntries(root)) {
      if (entry.isFile() && entry.name.endsWith(".log")) paths.push(join(root, entry.name));
    }
  }
  return [
    ...paths,
    ...(await verificationLogPaths(config.data, logDirectoryEntries, reportReadError)),
  ];
}

export async function logs({ follow = false, raw = false } = {}) {
  const config = await localConfiguration();
  const positions = new Map();
  const format = logFormatter(process.stdout);
  const errors = new Map();
  const reportReadError = (path, error) => {
    if (error === undefined) {
      errors.delete(path);
    } else if (errors.get(path) !== error.message) {
      console.error(`Cannot read ${relative(config.data, path)}: ${error.message}`);
      errors.set(path, error.message);
    }
  };
  const controller = new AbortController();
  const stop = () => controller.abort();
  let lastPath = "",
    found = false;
  const renderRaw = async (path, _state, chunk) => {
    if (lastPath !== path) {
      await write(`\n==> ${relative(config.data, path)} <==\n`);
      lastPath = path;
    }
    await write(chunk);
  };
  const render = raw
    ? renderRaw
    : async (path, state, chunk) => {
        // Split only new text. A single verification line can span many reads.
        const lines = state.decoder.write(chunk).split("\n");
        const tail = lines.pop();
        if (!lines.length) {
          state.pending += tail;
          return;
        }
        lines[0] = state.pending + lines[0];
        state.pending = tail;
        const source = relative(config.data, path);
        await write(lines.map((line) => format(source, line)).join(""));
      };
  const flush = async (path, state) => {
    if (raw) return;
    const line = state.pending + state.decoder.end();
    state.pending = "";
    if (line) await write(format(relative(config.data, path), line));
  };
  if (follow) {
    process.on("SIGINT", stop);
    process.on("SIGTERM", stop);
  }
  try {
    do {
      for (const path of await logPaths(config, reportReadError)) {
        if (!positions.has(path)) {
          positions.set(path, { offset: 0, pending: "", decoder: new StringDecoder("utf8") });
        }
        try {
          const state = positions.get(path);
          found = (await readLog(path, state, render, flush)) || found;
          if (!follow) await flush(path, state);
          reportReadError(path);
        } catch (error) {
          reportReadError(path, error);
        }
      }
      if (!follow || controller.signal.aborted) break;
      try {
        await delay(200, undefined, { signal: controller.signal });
      } catch (error) {
        if (error.name !== "AbortError") throw error;
      }
    } while (!controller.signal.aborted);
    for (const [path, state] of positions) await flush(path, state);
    if (!follow && !found) console.error(`No Whirlwind logs found in ${config.data}.`);
    return 0;
  } finally {
    process.off("SIGINT", stop);
    process.off("SIGTERM", stop);
  }
}
