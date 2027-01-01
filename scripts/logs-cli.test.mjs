import assert from "node:assert/strict";
import { execFile, spawn } from "node:child_process";
import { once } from "node:events";
import { writeFileSync } from "node:fs";
import {
  appendFile,
  chmod,
  mkdir,
  mkdtemp,
  readFile,
  rename,
  rm,
  stat,
  symlink,
  writeFile,
} from "node:fs/promises";
import { tmpdir } from "node:os";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";
import { promisify } from "node:util";
import test from "node:test";

const exec = promisify(execFile);
const root = dirname(dirname(fileURLToPath(import.meta.url)));
const entry = join(root, "bin/whirlwind");

async function fixture(t) {
  const data = await mkdtemp(join(tmpdir(), "whirlwind-logs-"));
  t.after(() => rm(data, { recursive: true, force: true }));
  const env = { ...process.env, WHIRLWIND_ROOT: root, WHIRLWIND_DATA_DIR: data };
  const run = (...args) => exec(entry, args, { env, cwd: tmpdir(), timeout: 5000 });
  return { data, env, run };
}

test("logs prints full supervisor and launcher history without a running supervisor", async (t) => {
  const { data, run } = await fixture(t);
  await mkdir(join(data, "launcher"));
  const history = Array.from({ length: 250 }, (_, i) => `supervisor entry ${i}\n`).join("");
  await writeFile(join(data, "whirlwind-supervisor.log"), history);
  await writeFile(join(data, "launcher/whirlwind.log"), "legacy launcher output\n");
  const { stdout } = await run("logs", "--raw");
  assert.ok(stdout.includes(history), "complete history was truncated or changed");
  assert.match(stdout, /legacy launcher output/);
  assert.match(stdout, /whirlwind-supervisor\.log/);
  assert.match(stdout, /launcher\/whirlwind\.log/);
});

test("logs renders supervisor, session and verification logs as structured records", async (t) => {
  const { data, run } = await fixture(t);
  const stamp = "2026-01-01T10:00:00Z";
  const inputs = {
    "whirlwind-supervisor.log": "2026/01/01 10:00:00 startup complete\n",
    "dashboard.log":
      '{"time":"2026-01-01T10:00:00Z","level":"ERROR","msg":"cannot open","operation":"plan.review"}\n',
    "run-logs/attempt.log":
      `${stamp} run=attempt seq=2 stype=session/update message="Hello 👋"\n` +
      `${stamp} run=attempt stype=run/details data=${JSON.stringify({
        idea_crc32: "0cb844d7",
        run: {
          status: "cancelled",
          role: "code",
          provider: "cursor",
          model: "auto",
          resolved_model: "actual-model",
          plan_id: "plan-1",
          error: "provider exited",
        },
        task: {
          stage: "paused",
          plan_version: 3,
          plan_document: { content: "FULL_PLAN_MARKER".repeat(2000) },
        },
        questions: [{ questions: [{ prompt: "QUESTION_BODY_MARKER" }] }],
      })}`,
    "verification/check/events.jsonl": '{"type":"command_finished","index":3}\n',
    "verification/check/streams/001.stderr": "command diagnostics\n",
  };
  for (const [path, content] of Object.entries(inputs)) {
    await mkdir(dirname(join(data, path)), { recursive: true });
    await writeFile(join(data, path), content);
  }
  const { stdout } = await run("logs");
  const lines = stdout.trimEnd().split("\n");
  assert.equal(lines.length, 6);
  assert.ok(
    lines.includes(
      'source="whirlwind-supervisor.log" time="2026/01/01 10:00:00" message="startup complete"',
    ),
  );
  assert.ok(
    lines.some(
      (line) =>
        line.startsWith(
          `source="dashboard.log" time="${stamp}" level=ERROR message="cannot open"`,
        ) && line.includes("plan.review"),
    ),
  );
  assert.ok(
    lines.includes(
      `source="run-logs/attempt.log" time="${stamp}" run=attempt seq=2 stype=session/update message="Hello \u{1f44b}"`,
    ),
  );
  const details = lines[3];
  assert.match(
    details,
    /stype=run\/details status=cancelled role=code provider=cursor model=actual-model idea_crc32=0cb844d7 plan_version=3 plan_stage=paused pending_question_sets=1 error="provider exited"$/,
  );
  assert.doesNotMatch(stdout, /FULL_PLAN_MARKER|QUESTION_BODY_MARKER/);
  assert.ok(
    lines.some((line) =>
      line.startsWith('source="verification/check/events.jsonl" event=command_finished data='),
    ),
  );
  assert.ok(
    lines.includes(
      'source="verification/check/streams/001.stderr" stream=stderr message="command diagnostics"',
    ),
  );
  assert.doesNotMatch(stdout, /\x1b/);
});

test("logs colors fields when enabled and honors NO_COLOR", async (t) => {
  const { data, env } = await fixture(t);
  await writeFile(join(data, "dashboard.log"), '{"level":"ERROR","msg":"cannot open"}\n');
  const colorEnv = { ...env, FORCE_COLOR: "1" };
  delete colorEnv.NO_COLOR;
  const colored = await exec(entry, ["logs"], { env: colorEnv });
  assert.match(colored.stdout, /\x1b\[[0-9;]+mlevel=ERROR\x1b\[0m/);
  const plain = await exec(entry, ["logs"], { env: { ...colorEnv, NO_COLOR: "1" } });
  assert.match(plain.stdout, /level=ERROR message="cannot open"/);
  assert.doesNotMatch(plain.stdout, /\x1b/);
});

test("session tool updates show status without dumping ACP tool data", async (t) => {
  const { data, run } = await fixture(t);
  await mkdir(join(data, "run-logs"));
  const update = {
    sessionUpdate: "tool_call_update",
    toolCallId: "read-1",
    status: "completed",
    _meta: { result: "providers:\n  YAML_PAYLOAD_MARKER" },
    rawOutput: { body: "RAW_OUTPUT_MARKER" },
  };
  await writeFile(
    join(data, "run-logs/attempt.log"),
    `2026-01-01T10:00:00Z run=attempt seq=3 stype=session/update data=${JSON.stringify({ params: { update } })}\n`,
  );
  const { stdout } = await run("logs");
  assert.match(
    stdout,
    /stype=session\/update update=tool_call_update tool_call_id=read-1 status=completed/,
  );
  assert.doesNotMatch(stdout, /YAML_PAYLOAD_MARKER|RAW_OUTPUT_MARKER/);
});

test("logs reports an empty log history and rejects unknown options", async (t) => {
  const { run } = await fixture(t);
  const result = await run("logs");
  assert.equal(result.stdout, "");
  assert.match(result.stderr, /no .*logs/i);
  await assert.rejects(run("logs", "--typo"), (error) => error.code === 1);
});

test("logs includes retained run, dashboard and verification streams", async (t) => {
  const { data, run } = await fixture(t);
  const paths = [
    "dashboard.log",
    "run-logs/attempt.log",
    "verification/check/events.jsonl",
    "verification/check/streams/000.stdout",
    "project_setup/setup/streams/000.stderr",
  ];
  for (const path of paths) {
    await mkdir(dirname(join(data, path)), { recursive: true });
    await writeFile(join(data, path), `entry from ${path}\n`);
  }
  await writeFile(join(data, "run-logs/attempt.log.details"), "internal metadata\n");
  await symlink(join(data, "run-logs/attempt.log.details"), join(data, "run-logs/link.log"));
  const { stdout } = await run("logs", "--raw");
  for (const path of paths) {
    assert.ok(stdout.includes(`==> ${path} <==\nentry from ${path}\n`), `missing ${path}`);
  }
  assert.doesNotMatch(stdout, /internal metadata/);
});

test("logs discovers external verification streams from the selected state database", async (t) => {
  const { data, run } = await fixture(t);
  const { DatabaseSync } = await import("node:sqlite");
  const root = join(data, "custom-quality/jobs/job");
  await mkdir(join(root, "streams"), { recursive: true });
  await writeFile(join(root, "streams/000.stdout"), "external job output\n");
  const db = new DatabaseSync(join(data, "index.db"));
  try {
    db.exec("CREATE TABLE resources (kind TEXT, data TEXT)");
    db.prepare("INSERT INTO resources VALUES (?, ?)").run(
      "operations",
      JSON.stringify({ kind: "project_setup", input: { manifest: { root, job_id: "job" } } }),
    );
  } finally {
    db.close();
  }
  const { stdout } = await run("logs", "--raw");
  assert.match(
    stdout,
    /==> custom-quality\/jobs\/job\/streams\/000.stdout <==\nexternal job output/,
  );
});

test("logs discovers external jobs when Node SQLite is unavailable", async (t) => {
  const { data, env } = await fixture(t);
  const { DatabaseSync } = await import("node:sqlite");
  const verify = join(data, "external/verify");
  const setup = join(data, "external/setup");
  for (const [path, content] of [
    [join(verify, "streams/000.stdout"), "verification output\n"],
    [join(setup, "streams/000.stderr"), "setup output\n"],
  ]) {
    await mkdir(dirname(path), { recursive: true });
    await writeFile(path, content);
  }
  const schema = await readFile(join(root, "internal/store/schema.sql"), "utf8");
  const db = new DatabaseSync(join(data, "index.db"));
  try {
    db.exec(schema);
    const insert = db.prepare("INSERT INTO resources VALUES (?, ?, 1, ?, '')");
    insert.run(
      "verification",
      "verify",
      JSON.stringify({ runner_manifest: { root: verify, job_id: "verify" } }),
    );
    insert.run(
      "operations",
      "setup",
      JSON.stringify({
        kind: "project_setup",
        input: { manifest: { root: setup, job_id: "setup" } },
      }),
    );
  } finally {
    db.close();
  }
  const { stdout, stderr } = await exec(
    process.execPath,
    ["--no-experimental-sqlite", entry, "logs", "--raw"],
    { env, cwd: tmpdir(), timeout: 310_000 },
  );
  assert.equal(stderr, "");
  assert.match(stdout, /==> external\/verify\/streams\/000.stdout <==\nverification output/);
  assert.match(stdout, /==> external\/setup\/streams\/000.stderr <==\nsetup output/);
});

function follow(t, env, ...flags) {
  const child = spawn(entry, ["logs", "--follow", ...flags], {
    env,
    cwd: tmpdir(),
    stdio: ["ignore", "pipe", "pipe"],
  });
  let output = "",
    errors = "";
  child.stdout.setEncoding("utf8").on("data", (chunk) => {
    output += chunk;
  });
  child.stderr.setEncoding("utf8").on("data", (chunk) => {
    errors += chunk;
  });
  const done = new Promise((resolve) =>
    child.once("close", (code, signal) => resolve({ code, signal })),
  );
  t.after(async () => {
    if (child.exitCode === null && child.signalCode === null) child.kill("SIGTERM");
    await done;
  });
  const waitFor = async (text) => {
    const deadline = Date.now() + 5000;
    while (!output.includes(text) && Date.now() < deadline && child.exitCode === null) {
      await new Promise((resolve) => setTimeout(resolve, 20));
    }
    assert.ok(output.includes(text), `missing ${text}; stdout=${output}; stderr=${errors}`);
  };
  return { child, done, waitFor, output: () => output, errors: () => errors };
}

test("logs --follow prints history and follows every log without duplicating entries", async (t) => {
  const { data, env } = await fixture(t);
  await mkdir(join(data, "launcher"));
  const supervisor = join(data, "whirlwind-supervisor.log");
  const launcher = join(data, "launcher/whirlwind.log");
  await writeFile(supervisor, "historical entry\n");
  const stream = follow(t, env, "--raw");
  await stream.waitFor("historical entry");
  await appendFile(supervisor, "new supervisor entry\n");
  await stream.waitFor("new supervisor entry");
  await writeFile(launcher, "new launcher entry\n");
  await stream.waitFor("new launcher entry");
  await rename(supervisor, supervisor + ".1");
  await writeFile(supervisor, "after rotation\n");
  await stream.waitFor("after rotation");
  await writeFile(supervisor, "short\n");
  await stream.waitFor("short");
  stream.child.kill("SIGINT");
  assert.deepEqual(await stream.done, { code: 0, signal: null });
  for (const entry of [
    "historical entry",
    "new supervisor entry",
    "new launcher entry",
    "after rotation",
  ]) {
    assert.equal(stream.output().split(entry).length - 1, 1, `${entry} was duplicated`);
  }
});

test("logs --follow reads from the beginning when the same inode refills between polls", async (t) => {
  const { data, env } = await fixture(t);
  const supervisor = join(data, "whirlwind-supervisor.log");
  const historical = `old record: ${"a".repeat(55)}\n`;
  await writeFile(supervisor, historical);
  const before = await stat(supervisor);
  const stream = follow(t, env, "--raw");
  await stream.waitFor(historical);

  const replacement = `first replacement record\n${"b".repeat(128)}\nlast replacement record\n`;
  writeFileSync(supervisor, replacement);
  const after = await stat(supervisor);
  assert.equal(after.dev, before.dev);
  assert.equal(after.ino, before.ino);
  assert.ok(after.size > before.size);
  await stream.waitFor("last replacement record\n");
  await appendFile(supervisor, "appended after refill\n");
  await stream.waitFor("appended after refill\n");

  stream.child.kill("SIGINT");
  assert.deepEqual(await stream.done, { code: 0, signal: null });
  assert.equal(
    stream.output(),
    `\n==> whirlwind-supervisor.log <==\n${historical}${replacement}appended after refill\n`,
  );
});

test("logs --follow waits for the first log file to be created", async (t) => {
  const { data, env } = await fixture(t);
  const stream = follow(t, env, "--raw");
  await new Promise((resolve) => setTimeout(resolve, 100));
  await writeFile(join(data, "whirlwind-supervisor.log"), "first available log\n");
  await stream.waitFor("first available log");
});

test("logs --follow exits cleanly when its output pipe closes", async (t) => {
  const { data, env } = await fixture(t);
  const path = join(data, "dashboard.log");
  await writeFile(path, "first record\n");
  const stream = follow(t, env, "--raw");
  await stream.waitFor("first record\n");
  stream.child.stdout.destroy();
  await appendFile(path, "another record\n");

  const deadline = new Promise((resolve) => {
    AbortSignal.timeout(5000).addEventListener("abort", () => resolve("still running"));
  });
  assert.deepEqual(await Promise.race([stream.done, deadline]), { code: 0, signal: null });
  assert.equal(stream.errors(), "");
});

test("logs --follow stops on SIGTERM while its output reader is paused", async (t) => {
  const { data, env } = await fixture(t);
  const path = join(data, "dashboard.log");
  await writeFile(path, "first record\n");
  const preload = join(data, "output-fixture.cjs");
  await writeFile(
    preload,
    `const write = process.stdout.write;
    process.stdout.write = function (chunk, callback) {
      if (!Buffer.isBuffer(chunk) || chunk.length < 65536) return write.call(this, chunk, callback);
      const timer = setTimeout(() => process.stderr.write("fixture output blocked\\n"), 200);
      return write.call(this, chunk, (error) => {
        clearTimeout(timer);
        callback(error);
      });
    };`,
  );
  const stream = follow(t, { ...env, NODE_OPTIONS: `--require ${preload}` }, "--raw");
  try {
    await stream.waitFor("first record\n");
    stream.child.stdout.pause();
    const outputBlocked = once(stream.child.stderr, "data", {
      signal: AbortSignal.timeout(5000),
    });
    await appendFile(path, "buffered fixture record\n".repeat(400_000));
    assert.deepEqual(await outputBlocked, ["fixture output blocked\n"]);

    const exited = once(stream.child, "exit");
    stream.child.kill("SIGTERM");
    const deadline = new Promise((resolve) => {
      AbortSignal.timeout(5000).addEventListener("abort", () => resolve("still running"));
    });
    assert.deepEqual(await Promise.race([exited, deadline]), [0, null]);
    assert.equal(stream.errors(), "fixture output blocked\n");
  } finally {
    stream.child.stdout.destroy();
  }
});

test("logs --follow reads replacement records after an unchanged prefix", async (t) => {
  const { data, env } = await fixture(t);
  const path = join(data, "whirlwind-supervisor.log");
  const prefix = "startup message\n".repeat(300);
  const historical = `${prefix}previous session ended\n`;
  await writeFile(path, historical);
  const before = await stat(path);
  const stream = follow(t, env, "--raw");
  await stream.waitFor("previous session ended\n");

  const replacement = `${prefix}replacement session started\nlast replacement record\n`;
  writeFileSync(path, replacement);
  const after = await stat(path);
  assert.equal(after.ino, before.ino);
  assert.ok(after.size > before.size);
  await stream.waitFor("last replacement record\n");
  await appendFile(path, "appended after replacement\n");
  await stream.waitFor("appended after replacement\n");

  stream.child.kill("SIGINT");
  assert.deepEqual(await stream.done, { code: 0, signal: null });
  assert.equal(
    stream.output(),
    `\n==> whirlwind-supervisor.log <==\n${historical}${replacement}appended after replacement\n`,
  );
});

test("logs --follow discovers new run and verification logs and follows appends", async (t) => {
  const { data, env } = await fixture(t);
  await writeFile(join(data, "whirlwind-supervisor.log"), "ready\n");
  const stream = follow(t, env, "--raw");
  await stream.waitFor("ready\n");
  const paths = ["run-logs/new.log", "verification/new/streams/001.stderr"];
  for (const path of paths) {
    await mkdir(dirname(join(data, path)), { recursive: true });
    await writeFile(join(data, path), `new: ${path}\n`);
    await stream.waitFor(`new: ${path}\n`);
    await appendFile(join(data, path), `appended: ${path}\n`);
    await stream.waitFor(`appended: ${path}\n`);
  }
  assert.equal(stream.output().split("new: run-logs/new.log").length - 1, 1);
});

test("structured follow joins split records and UTF-8 before rendering", async (t) => {
  const { data, env } = await fixture(t);
  const path = join(data, "whirlwind-supervisor.log");
  await writeFile(path, "ready\n");
  const stream = follow(t, env);
  await stream.waitFor('message="ready"');
  const record = Buffer.from("partial \u{1f44b}\n");
  await appendFile(path, record.subarray(0, 9));
  await new Promise((resolve) => setTimeout(resolve, 350));
  assert.doesNotMatch(stream.output(), /partial/);
  await appendFile(path, record.subarray(9));
  await stream.waitFor('message="partial \u{1f44b}"');
  assert.equal(stream.output().match(/partial/g)?.length, 1);
});

test("logs joins long UTF-8 lines across reads and flushes the final fragment", async (t) => {
  const { data, run } = await fixture(t);
  const line = "x".repeat(65535) + "🧪" + "y".repeat(130000);
  const tail = "z".repeat(90000);
  await writeFile(join(data, "dashboard.log"), line + "\r\n\n" + tail);
  const { stdout } = await run("logs");
  const expected = [line, "", tail]
    .map((value) => 'source="dashboard.log" message=' + JSON.stringify(value) + "\n")
    .join("");
  assert.equal(stdout.replace(/\x1b\[\d+m/g, ""), expected);
});

test("structured logs hide the internal plan ID in saved compact details", async (t) => {
  const { data, run } = await fixture(t);
  await mkdir(join(data, "run-logs"));
  await writeFile(
    join(data, "run-logs/attempt.log"),
    '2026-01-01T10:00:00Z run=attempt stype=run/details status=paused idea_crc32=0cb844d7 plan_id=plan_private branch=codex/whirlwind-plan_private-v1 error="could not open plan_private"\n',
  );
  const { stdout } = await run("logs");
  assert.match(stdout, /idea_crc32=0cb844d7/);
  assert.doesNotMatch(stdout, /plan_private/);
});

test("logs continues past an unreadable verification directory", async (t) => {
  if (process.getuid() === 0) return t.skip("requires directory read permissions to be enforced");
  const { data, run } = await fixture(t);
  const blocked = join(data, "verification/blocked");
  const readable = join(data, "verification/readable");
  await mkdir(blocked, { recursive: true });
  await mkdir(readable);
  await writeFile(join(data, "dashboard.log"), "dashboard is available\n");
  await writeFile(join(readable, "events.jsonl"), "verification is available\n");
  await chmod(blocked, 0o000);
  try {
    const { stdout, stderr } = await run("logs", "--raw");
    assert.match(stdout, /dashboard is available/);
    assert.match(stdout, /verification is available/);
    assert.match(stderr, /Cannot read verification\/blocked:/);
  } finally {
    await chmod(blocked, 0o700);
  }
});
