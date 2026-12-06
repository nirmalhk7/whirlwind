import { lstat } from "node:fs/promises";
import { basename, isAbsolute, join, resolve } from "node:path";

export async function verificationLogPaths(data, entries, reportReadError) {
  let database = join(data, "index.db");
  let recorded = [];
  try {
    try {
      await lstat(database);
    } catch (error) {
      if (error.code !== "ENOENT") throw error;
      database = join(data, "whirlwind.db");
    }
    recorded = await recordedJobs(database);
    reportReadError(database);
  } catch (error) {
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

async function recordedJobs(path) {
  try {
    if (!(await lstat(path)).isFile()) return [];
  } catch (error) {
    if (error.code === "ENOENT") return [];
    throw error;
  }
  const { DatabaseSync } = await import("node:sqlite");
  const db = new DatabaseSync(path, { readOnly: true });
  try {
    const proposals = db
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
    return proposals
      .filter(
        ({ root, id }) =>
          typeof root === "string" &&
          isAbsolute(root) &&
          resolve(root) === root &&
          basename(root) === id,
      )
      .map(({ root }) => root);
  } finally {
    db.close();
  }
}
