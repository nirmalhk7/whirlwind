import assert from "node:assert/strict";
import { execFile } from "node:child_process";
import { createHash } from "node:crypto";
import { mkdir, mkdtemp, realpath, rm, symlink, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import test from "node:test";
import { fileURLToPath } from "node:url";
import { promisify } from "node:util";
import { localConfiguration } from "./local-supervisor.mjs";

const exec = promisify(execFile);
const root = fileURLToPath(new URL("..", import.meta.url));
const entry = fileURLToPath(new URL("../bin/whirlwind", import.meta.url));

test("socket identity follows state directory aliases before and after creation", async (t) => {
  const scratch = await mkdtemp(join(tmpdir(), "ww-socket-path-"));
  t.after(() => rm(scratch, { recursive: true, force: true }));
  const canonical = await realpath(scratch);
  const alias = join(canonical, "state alias");
  await symlink(canonical, alias);
  const configuration = (data) =>
    localConfiguration({ WHIRLWIND_ROOT: canonical, WHIRLWIND_DATA_DIR: data });
  const data = join(canonical, "new state", "nested");
  const relativeAlias = join("state alias", "new state", "nested");
  const key = createHash("sha256").update(data).digest("hex").slice(0, 16);
  const socket = join("/tmp", `whirlwind-${process.getuid()}`, `${key}.sock`);

  assert.equal((await configuration(relativeAlias)).socket, socket);
  await mkdir(join(canonical, relativeAlias), { recursive: true });
  assert.equal((await configuration(relativeAlias)).socket, socket);
  assert.equal((await configuration(data)).socket, socket);
  assert.notEqual((await configuration("other state")).socket, socket);
});

function mockSupervisor(scenario) {
  net.createConnection = () => {
    const socket = new Duplex({
      read() {},
      write(chunk, encoding, callback) {
        assert.equal(chunk.at(-1), 10);
        const request = JSON.parse(chunk.toString("utf8"));
        if (scenario.evidence || scenario.evidenceError || scenario.scope) {
          assert.equal(request.operation, scenario.scope ? "inspect.scope" : "inspect.evidence");
          assert.equal(request.plan_id, "synthetic-request-identifier");
          assert.equal(request.expected_version, 1);
          assert.deepEqual(request.payload, { commit: scenario.commit });
          assert.equal(request.idempotency_key, undefined);
          setImmediate(() =>
            socket.push(
              JSON.stringify({
                request_id: request.request_id,
                result: scenario.scope ?? scenario.evidence,
                error: scenario.evidenceError,
              }) + "\n",
            ),
          );
          callback();
          return;
        }
        assert.equal(request.operation, "inspect.memory");
        const requestID = scenario === "wrong ID" ? "other" : request.request_id;
        const message = {
          request_id: requestID,
          result: { note: "café ✅" },
        };
        const frame = () => Buffer.from(JSON.stringify(message) + "\n");
        if (scenario === "at limit" || scenario === "over limit") {
          const size = 1_048_576 + Number(scenario === "over limit");
          const padding = size - frame().length;
          message.result.note += "é".repeat(Math.floor(padding / 2)) + "x".repeat(padding % 2);
          assert.equal(frame().length, size);
        }
        const reply = frame();
        const split = reply.indexOf(Buffer.from("é")) + 1;
        setImmediate(() => {
          socket.push(reply.subarray(0, split));
          if (scenario === "missing newline") {
            socket.push(reply.subarray(split, -1));
            socket.emit("timeout");
          } else if (scenario === "partial reply then EOF") {
            socket.push(null);
          } else if (scenario === "partial reply then close") {
            socket.destroy();
          } else if (scenario === "trailing bytes") {
            socket.push(Buffer.concat([reply.subarray(split), Buffer.from([0xc3])]));
          } else {
            socket.push(reply.subarray(split));
          }
        });
        callback();
      },
    });
    socket.setTimeout = (_ms, callback) => socket.once("timeout", callback);
    process.nextTick(() => socket.emit("connect"));
    return socket;
  };
  syncBuiltinESMExports();
}

function launchWithInjectedTransport(scenario, ...args) {
  // Replace only the connection inside the child process that runs the shipped launcher.
  const preload = `
    import assert from "node:assert/strict";
    import { syncBuiltinESMExports } from "node:module";
    import net from "node:net";
    import { Duplex } from "node:stream";
    (${mockSupervisor.toString()})(${JSON.stringify(scenario)});
  `;
  const url = "data:text/javascript," + encodeURIComponent(preload);
  return exec(process.execPath, ["--import", url, entry, ...args], {
    env: { ...process.env, WHIRLWIND_ROOT: root, WHIRLWIND_DATA_DIR: root },
    maxBuffer: 2 * 1024 * 1024,
    timeout: 5_000,
  });
}

function memoryList(scenario) {
  return launchWithInjectedTransport(scenario, "memory", "list", "fixture", "code");
}

test("memory list preserves UTF-8 split across supervisor reply chunks", async () => {
  const { stdout } = await memoryList("split UTF-8");
  assert.deepEqual(JSON.parse(stdout), { note: "café ✅" });
});

test("memory list accepts a supervisor reply of exactly 1 MiB", async () => {
  const { stdout } = await memoryList("at limit");
  const { note } = JSON.parse(stdout);
  assert.match(note, /^café ✅é+x?$/);
  assert.ok(Buffer.byteLength(note) > note.length);
});

test("memory list rejects a multibyte supervisor reply one byte over 1 MiB", async () => {
  await assert.rejects(memoryList("over limit"), { code: 1, stderr: /exceeded 1 MiB/ });
});

test("memory list waits for the supervisor reply newline", async () => {
  await assert.rejects(memoryList("missing newline"), { code: 1, stderr: /response timed out/ });
});

for (const scenario of ["partial reply then EOF", "partial reply then close"]) {
  test(`memory list fails when the supervisor sends a ${scenario}`, async () => {
    await assert.rejects(memoryList(scenario), {
      code: 1,
      stderr: /Supervisor socket closed before a complete response/,
    });
  });
}

test("memory list rejects trailing non-JSON bytes in the reply chunk", async () => {
  await assert.rejects(memoryList("trailing bytes"), { code: 1, stderr: /Whirlwind:.*JSON/ });
});

test("memory list rejects a supervisor reply with the wrong request ID", async () => {
  await assert.rejects(memoryList("wrong ID"), { code: 1, stderr: /request_id mismatch/ });
});

test("shipped evidence launcher round-trips a deterministic export with injected transport", async (t) => {
  const directory = await mkdtemp(join(tmpdir(), "ww-evidence-contract-"));
  t.after(() => rm(directory, { recursive: true, force: true }));
  const digest = (value) => createHash("sha256").update(value).digest("hex");
  const commit = "a".repeat(40);
  const candidate = "b".repeat(40);
  const tree = "c".repeat(40);
  const body = "synthetic verification output\n";
  const checkDigest = digest(body);
  const bundle = {
    version: 1,
    status: "available",
    revision: {
      plan_version: 1,
      document_sha256: digest("plan"),
      configuration_sha256: digest("configuration"),
      policy_sha256: digest("policy"),
      base_commit: "d".repeat(40),
      candidate_commit: candidate,
      candidate_tree: tree,
      delivered_commit: commit,
      delivered_tree: tree,
      runner_manifest_sha256: digest("runner"),
    },
    criteria: [{ judgment: "pass", checks: [{ status: "passed", result_index: 0 }] }],
    checks: [
      {
        status: "passed",
        artifact: { state: "recorded", sha256: checkDigest, bytes: body.length },
      },
    ],
  };
  const exportResult = (evidence) =>
    launchWithInjectedTransport(
      { evidence, commit },
      "evidence",
      "export",
      "synthetic-request-identifier",
      "1",
      commit,
    );
  const { stdout } = await exportResult(bundle);
  assert.deepEqual(JSON.parse(stdout), bundle);
  const reversed = JSON.parse(JSON.stringify(bundle), (_key, value) =>
    value && typeof value === "object" && !Array.isArray(value)
      ? Object.fromEntries(Object.entries(value).reverse())
      : value,
  );
  assert.equal((await exportResult(reversed)).stdout, stdout);

  const bundlePath = join(directory, "bundle.json");
  await writeFile(bundlePath, stdout);
  await writeFile(join(directory, checkDigest), body);
  const verify = (reviewed) =>
    exec(process.execPath, [
      entry,
      "evidence",
      "verify",
      bundlePath,
      directory,
      digest(stdout),
      commit,
      reviewed,
    ]);
  assert.deepEqual(JSON.parse((await verify(candidate)).stdout), {
    status: "matched",
    issues: [],
    limitations: [],
  });
  await assert.rejects(verify(commit), (error) => {
    assert.equal(error.code, 1);
    assert.deepEqual(JSON.parse(error.stdout).issues, [{ code: "stale_candidate" }]);
    return true;
  });

  const privateValue = "synthetic-sensitive-identifier@example.invalid";
  for (const reply of [
    { ...bundle, provider_id: privateValue },
    { ...bundle, revision: { ...bundle.revision, plan_id: privateValue } },
    { ...bundle, revision: { ...bundle.revision, delivered_commit: candidate } },
    { ...bundle, revision: { ...bundle.revision, plan_version: 2 } },
    { version: 1, status: "missing", reason: privateValue },
  ]) {
    await assert.rejects(exportResult(reply), (error) => {
      assert.equal(error.code, 1);
      assert.equal(error.stdout, "");
      assert.match(error.stderr, /invalid portable evidence reply/i);
      assert.ok(!error.stderr.includes(privateValue));
      return true;
    });
  }
  await assert.rejects(
    launchWithInjectedTransport(
      { evidenceError: privateValue, commit },
      "evidence",
      "export",
      "synthetic-request-identifier",
      "1",
      commit,
    ),
    (error) => {
      assert.equal(error.code, 1);
      assert.equal(error.stdout, "");
      assert.match(error.stderr, /could not request portable evidence/i);
      assert.ok(!error.stderr.includes(privateValue));
      return true;
    },
  );
  await assert.rejects(
    exec(process.execPath, [entry, "evidence", "export", "fixture", "1", commit], {
      env: { ...process.env, WHIRLWIND_ROOT: join(directory, privateValue) },
    }),
    (error) => {
      assert.equal(error.code, 1);
      assert.equal(error.stdout, "");
      assert.match(error.stderr, /could not request portable evidence/i);
      assert.ok(!error.stderr.includes(privateValue));
      return true;
    },
  );
  await assert.rejects(
    exportResult({ version: 1, status: "missing", reason: "delivery_unavailable" }),
    (error) => {
      assert.equal(error.code, 1);
      assert.deepEqual(JSON.parse(error.stdout), {
        version: 1,
        status: "missing",
        reason: "delivery_unavailable",
      });
      assert.equal(error.stderr, "");
      return true;
    },
  );
});

test("shipped scope command uses a read-only pinned inspection", async () => {
  const commit = "a".repeat(40);
  const scope = {
    status: "available",
    plan_version: 1,
    commit,
    paths: [{ path: "fixture.go", kind: "source", link: "unlinked" }],
  };
  const run = (report) =>
    launchWithInjectedTransport(
      { scope: report, commit },
      "evidence",
      "scope",
      "synthetic-request-identifier",
      "1",
      commit,
    );
  assert.deepEqual(JSON.parse((await run(scope)).stdout), scope);
  const missing = {
    ...scope,
    status: "unavailable",
    reason: "candidate_commit_mismatch",
    paths: [],
  };
  await assert.rejects(run(missing), (error) => {
    assert.equal(error.code, 1);
    assert.deepEqual(JSON.parse(error.stdout), missing);
    return true;
  });
});
