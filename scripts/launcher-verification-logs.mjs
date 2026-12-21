import { execFile } from "node:child_process";
import { lstat } from "node:fs/promises";
import { basename, isAbsolute, join, resolve } from "node:path";
import { promisify } from "node:util";
import { releaseCommand } from "./launcher-paths.mjs";

const exec = promisify(execFile);
const nativeJobCache = new WeakMap();

export async function verificationLogPaths(config, entries, reportReadError, signal) {
  const { data } = config;
  let database = join(data, "index.db");
  let recorded = [];
  try {
    let stat = await databaseStat(database);
    if (!stat) {
      database = join(data, "whirlwind.db");
      stat = await databaseStat(database);
    }
    if (stat?.isFile()) {
      const proposals = await recordedJobs(config, database, stat, signal);
      recorded = proposals
        .filter(
          ({ root, id }) =>
            typeof root === "string" &&
            isAbsolute(root) &&
            resolve(root) === root &&
            basename(root) === id,
        )
        .map(({ root }) => root);
    }
    reportReadError(database);
  } catch (error) {
    if (signal?.aborted && error.name === "AbortError") return [];
    reportReadError(database, error);
  }
  const jobs = new Set(recorded);
  for (const kind of ["verification", "project_setup"]) {
    const directory = join(data, kind);
    for (const entry of await entries(directory)) {
      if (entry.isDirectory()) jobs.add(join(directory, entry.name));
    }
  }
  const paths = [];
  for (const root of [...jobs].sort()) {
    for (const entry of await entries(root)) {
      if (entry.isFile() && entry.name === "events.jsonl") paths.push(join(root, entry.name));
      if (!entry.isDirectory() || entry.name !== "streams") continue;
      const streams = join(root, entry.name);
      for (const stream of await entries(streams)) {
        if (stream.isFile() && /^\d+\.(stdout|stderr)$/.test(stream.name)) {
          paths.push(join(streams, stream.name));
        }
      }
    }
  }
  return paths;
}

async function databaseStat(path) {
  try {
    return await lstat(path, { bigint: true });
  } catch (error) {
    if (error.code === "ENOENT") return null;
    throw error;
  }
}

function fileIdentity(stat) {
  return stat ? [stat.dev, stat.ino, stat.size, stat.mtimeNs, stat.ctimeNs].join(":") : "";
}

async function nativeRecordedJobs(config, path, stat, signal) {
  // An active supervisor may commit new manifests to the WAL without touching the main file.
  const wal = await databaseStat(path + "-wal");
  const identity = [fileIdentity(stat), fileIdentity(wal)].join(";");
  const cached = nativeJobCache.get(config);
  if (cached?.path === path && cached.identity === identity) return cached.jobs;

  const bundled = await releaseCommand(config.root, "whirlwind");
  const args = ["state", "verification-log-jobs", path];
  const { stdout } = await exec(
    bundled || "go",
    bundled ? args : ["run", "-mod=readonly", "./cmd/whirlwind", ...args],
    { cwd: config.root, timeout: 300_000, maxBuffer: Infinity, signal },
  );
  const jobs = JSON.parse(stdout);
  nativeJobCache.set(config, { path, identity, jobs });
  return jobs;
}

async function recordedJobs(config, path, stat, signal) {
  let DatabaseSync;
  try {
    ({ DatabaseSync } = await import("node:sqlite"));
  } catch (error) {
    if (error.code !== "ERR_UNKNOWN_BUILTIN_MODULE") throw error;
    return nativeRecordedJobs(config, path, stat, signal);
  }
  const db = new DatabaseSync(path, { readOnly: true });
  try {
    return db
      .prepare(
        `SELECT json_extract(manifest, '$.root') AS root, json_extract(manifest, '$.job_id') AS id
           FROM (
             SELECT json_extract(data, '$.runner_manifest') AS manifest
               FROM resources WHERE kind = 'verification' AND json_valid(data)
             UNION ALL
             SELECT json_extract(data, '$.input.manifest')
               FROM resources WHERE kind = 'operations' AND json_valid(data)
                 AND json_extract(data, '$.kind') = 'project_setup'
           ) WHERE json_valid(manifest)`,
      )
      .all();
  } finally {
    db.close();
  }
}
