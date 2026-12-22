import { constants } from "node:fs";
import { lstat, open, readdir } from "node:fs/promises";
import { join, relative } from "node:path";
import { StringDecoder } from "node:string_decoder";
import { setTimeout as delay } from "node:timers/promises";
import { localConfiguration } from "./local-supervisor.mjs";
import { verificationLogPaths } from "./launcher-verification-logs.mjs";
import { logFormatter } from "./launcher-log-format.mjs";

const rotationSampleBytes = 4 * 1024;

async function matchesLogSample(file, offset, current, previous) {
  const { bytesRead } = await file.read(current, 0, current.length, offset);
  return bytesRead === current.length && current.equals(previous);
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
    const prefix = Buffer.alloc(Math.min(stat.size, rotationSampleBytes));
    if (offset > 0) {
      // Copy-truncate rotation can refill the same inode before the next poll.
      // Check the previous read boundary as well as the beginning of the file.
      const current = prefix.subarray(0, state.prefix.length);
      const tailStart = offset - state.tail.length;
      if (
        !(await matchesLogSample(file, 0, current, state.prefix)) ||
        (tailStart > 0 &&
          !(await matchesLogSample(file, tailStart, Buffer.alloc(state.tail.length), state.tail)))
      ) {
        offset = 0;
      }
    }
    if (offset === 0) await flush(path, state);
    let tail = offset === 0 ? state.tail?.subarray(0, 0) : state.tail;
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
      const chunk = buffer.subarray(0, bytesRead);
      if (tail) {
        const keep = rotationSampleBytes - chunk.length;
        tail =
          keep > 0
            ? Buffer.concat([tail.subarray(-keep), chunk])
            : Buffer.from(chunk.subarray(-rotationSampleBytes));
      }
      await render(path, state, chunk);
      offset += bytesRead;
    }
    state.identity = identity;
    state.offset = offset;
    state.prefix = prefix.subarray(0, offset);
    state.tail = tail;
    return true;
  } finally {
    await file.close();
  }
}

async function logDirectoryEntries(path, reportReadError) {
  try {
    const entries = (await lstat(path)).isDirectory()
      ? await readdir(path, { withFileTypes: true })
      : [];
    reportReadError(path);
    return entries.sort((a, b) => a.name.localeCompare(b.name));
  } catch (error) {
    reportReadError(path, error.code === "ENOENT" ? undefined : error);
    return [];
  }
}

async function logPaths(config, reportReadError, signal) {
  const entries = (path) => logDirectoryEntries(path, reportReadError);
  const paths = [config.log, join(config.data, "dashboard.log")];
  for (const directory of ["launcher", "run-logs"]) {
    const root = join(config.data, directory);
    for (const entry of await entries(root)) {
      if (entry.isFile() && entry.name.endsWith(".log")) paths.push(join(root, entry.name));
    }
  }
  return [...paths, ...(await verificationLogPaths(config, entries, reportReadError, signal))];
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
  const interruptedOutput = new Error("Log output interrupted");
  let cancelWrite;
  const stop = () => {
    controller.abort();
    cancelWrite?.();
  };
  let outputError;
  const failOutput = (error) => {
    outputError ??= error;
    controller.abort();
  };
  const write = (chunk) =>
    new Promise((resolve, reject) => {
      cancelWrite = () => {
        failOutput(interruptedOutput);
        reject(interruptedOutput);
      };
      const ready = process.stdout.write(chunk, (error) => {
        cancelWrite = undefined;
        if (error) {
          failOutput(error);
          reject(error);
        } else {
          resolve();
        }
      });
      if (!ready && controller.signal.aborted) cancelWrite?.();
    });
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
  process.stdout.on("error", failOutput);
  try {
    do {
      for (const path of await logPaths(config, reportReadError, controller.signal)) {
        if (!positions.has(path)) {
          positions.set(path, {
            offset: 0,
            pending: "",
            decoder: new StringDecoder("utf8"),
            tail: follow ? Buffer.alloc(0) : undefined,
          });
        }
        try {
          const state = positions.get(path);
          found = (await readLog(path, state, render, flush)) || found;
          if (!follow) await flush(path, state);
          reportReadError(path);
        } catch (error) {
          if (outputError) throw outputError;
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
    if (outputError) throw outputError;
    for (const [path, state] of positions) await flush(path, state);
    if (!follow && !found) console.error(`No Whirlwind logs found in ${config.data}.`);
    return 0;
  } catch (error) {
    if (error === outputError && outputError?.code === "EPIPE") return 0;
    if (error !== interruptedOutput) throw error;
  } finally {
    process.stdout.off("error", failOutput);
    process.off("SIGINT", stop);
    process.off("SIGTERM", stop);
  }
  // Node's inherited stdout can keep a blocked write alive after cleanup.
  // The operator has interrupted the stream, so discard that pending write.
  process.exit(0);
}
