import assert from "node:assert/strict";
import { execFile } from "node:child_process";
import { lstat, mkdir, mkdtemp, readFile, readdir, rm, symlink, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import test from "node:test";
import { fileURLToPath } from "node:url";
import { promisify } from "node:util";

const exec = promisify(execFile);
const entry = fileURLToPath(new URL("../bin/whirlwind", import.meta.url));
const root = fileURLToPath(new URL("../", import.meta.url));

test("state storage measures the selected directory and conservatively previews retention", async (t) => {
  const directory = await mkdtemp(join(tmpdir(), "ww-storage-"));
  t.after(() => rm(directory, { recursive: true, force: true }));
  const data = join(directory, "state");
  const outside = join(directory, "outside");
  const settings = join(directory, "settings.yaml");
  const run = (...args) =>
    exec(entry, ["state", "storage", ...args], {
      cwd: directory,
      env: {
        ...process.env,
        WHIRLWIND_ROOT: root,
        WHIRLWIND_DATA_DIR: data,
        WHIRLWIND_SETTINGS_FILE: settings,
      },
      timeout: 90_000,
    });

  await mkdir(join(data, "plans", "nested"), { recursive: true });
  await mkdir(outside);
  const files = [
    ["whirlwind.db", "inert database"],
    ["whirlwind.db-wal", "inert pending WAL"],
    ["plans/nested/paused.md", "inert approved plan"],
    ["operator-notes", "inert private contents"],
  ];
  for (const [path, contents] of files) await writeFile(join(data, path), contents);
  await writeFile(join(outside, "checkpoint"), "inert external checkpoint");
  await symlink(outside, join(data, "external"));
  await symlink(join(directory, "missing"), join(data, "plans", "dangling"));
  await exec("mkfifo", [join(data, "runtime")]);
  const before = await readdir(data, { recursive: true });
  const stats = await Promise.all(files.map(([path]) => lstat(join(data, path))));

  const { stdout } = await run();
  assert.doesNotMatch(stdout, /inert|checkpoint|paused\.md/);
  const report = JSON.parse(stdout);
  assert.deepEqual(report.usage, {
    regular_files: files.length,
    logical_bytes: stats.reduce((total, stat) => total + stat.size, 0),
    allocated_bytes: stats.reduce((total, stat) => total + stat.blocks * 512, 0),
    excluded_entries: 3,
  });
  assert.deepEqual(
    report.retain.map(({ path }) => path),
    ["external", "operator-notes", "plans", "runtime", "whirlwind.db", "whirlwind.db-wal"],
  );
  const retain = Object.fromEntries(report.retain.map((item) => [item.path, item]));
  assert.match(
    retain["whirlwind.db-wal"].reason,
    /active work, approvals, budget records, and evidence/,
  );
  assert.match(retain.plans.reason, /recover paused work/);
  assert.match(retain["operator-notes"].reason, /operator ownership/);
  assert.equal(retain.plans.regular_files, 1);
  assert.equal(retain.external.excluded_entries, 1);
  assert.equal(retain.runtime.excluded_entries, 1);
  assert.match(report.cleanup_status, /All entries are retained/);
  await assert.rejects(
    run("--delete"),
    (error) => error.code === 1 && /Use state/.test(error.stderr),
  );
  assert.deepEqual((await readdir(data, { recursive: true })).sort(), before.sort());
  for (const [path, contents] of files)
    assert.equal(await readFile(join(data, path), "utf8"), contents);
  assert.equal(await readFile(join(outside, "checkpoint"), "utf8"), "inert external checkpoint");
  await assert.rejects(lstat(settings), { code: "ENOENT" });

  await rm(data, { recursive: true });
  await assert.rejects(
    run(),
    (error) => error.code === 1 && /open state directory/.test(error.stderr),
  );
  await assert.rejects(lstat(data), { code: "ENOENT" });
});
