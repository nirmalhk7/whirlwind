import assert from "node:assert/strict";
import { execFile, spawn, spawnSync } from "node:child_process";
import { createHash } from "node:crypto";
import {
  access,
  chmod,
  cp,
  mkdir,
  mkdtemp,
  readFile,
  readdir,
  realpath,
  rm,
  symlink,
  writeFile,
} from "node:fs/promises";
import net from "node:net";
import { tmpdir } from "node:os";
import { dirname, join } from "node:path";
import { promisify } from "node:util";
import { fileURLToPath } from "node:url";
import test from "node:test";
import * as cli from "./whirlwind-cli.mjs";

test("inspect PLAN shows the exact stored push preview for completed delivery", () => {
  assert.equal(typeof cli.inspectionWithPushPreview, "function");
  const commit = "a".repeat(40);
  const tree = "b".repeat(40);
  const inspection = cli.inspectionWithPushPreview(
    { plan_id: "plan-1", stage: "complete" },
    {
      push_preview: {
        repository: "acme/widget",
        branch: "codex/delivery/plan-1",
        commit,
        tree,
        supported: false,
        reason: "exact-SHA GitHub push adapter is unavailable; no remote write was attempted",
      },
    },
  );
  assert.deepEqual(inspection.push_preview, {
    repository: "acme/widget",
    branch: "codex/delivery/plan-1",
    commit,
    tree,
    supported: false,
    reason: "exact-SHA GitHub push adapter is unavailable; no remote write was attempted",
  });
});

const exec = promisify(execFile);
const repo = dirname(dirname(fileURLToPath(import.meta.url)));
const entry = join(repo, "bin/whirlwind");

async function fixture(t, timeout = 90000) {
  const data = await mkdtemp(join("/tmp", "ww-data-"));
  const env = {
    ...process.env,
    WHIRLWIND_ROOT: repo,
    WHIRLWIND_DATA_DIR: data,
    WHIRLWIND_SETTINGS_FILE: join(data, "settings.yaml"),
  };
  const runAt = async (executable, commandEnv, ...args) => {
    try {
      const result = await exec(process.execPath, [executable, ...args], {
        cwd: tmpdir(),
        env: commandEnv,
        timeout,
        maxBuffer: 4 * 1024 * 1024,
      });
      return { code: 0, output: result.stdout + result.stderr };
    } catch (error) {
      return { code: error.code, output: (error.stdout ?? "") + (error.stderr ?? "") };
    }
  };
  const run = (...args) => runAt(entry, env, ...args);
  t.after(async () => {
    await run("stop");
    await rm(data, { recursive: true, force: true });
  });
  return { data, env, run, runAt };
}

async function waitGone(pid, readStat = linuxProcessStat) {
  for (let i = 0; i < 100; i++) {
    try {
      process.kill(pid, 0);
    } catch (error) {
      if (error.code === "ESRCH") return;
      throw error;
    }
    // A container's PID 1 can leave exited orphans in the process table.
    if (process.platform === "linux") {
      try {
        const [state] = await readStat(pid);
        if (state === "Z" || state === "X") return;
      } catch (error) {
        if (error.code === "ENOENT" || error.code === "ESRCH") return;
        throw error;
      }
    }
    await new Promise((resolve) => setTimeout(resolve, 50));
  }
  assert.fail(`process ${pid} survived shutdown`);
}

async function linuxProcessStat(pid) {
  const stat = await readFile(`/proc/${pid}/stat`, "utf8");
  return stat
    .slice(stat.lastIndexOf(")") + 1)
    .trim()
    .split(/\s+/);
}

function processAlive(pid) {
  try {
    process.kill(pid, 0);
    return true;
  } catch (error) {
    if (error.code === "ESRCH") return false;
    throw error;
  }
}

test(
  "waitGone handles a worker exiting during the Linux stat read",
  {
    skip: process.platform !== "linux",
  },
  async () => {
    const exited = Object.assign(new Error("process exited"), { code: "ESRCH" });
    await waitGone(process.pid, async () => {
      throw exited;
    });
    const denied = Object.assign(new Error("permission denied"), { code: "EACCES" });
    await assert.rejects(
      waitGone(process.pid, async () => {
        throw denied;
      }),
      (error) => error === denied,
    );
  },
);

test("help and invalid commands describe the local terminal supervisor", async (t) => {
  const { run } = await fixture(t);
  const help = await run("--help");
  assert.equal(help.code, 0, help.output);
  for (const command of ["dashboard", "start", "status", "stop", "restart", "doctor", "setup"])
    assert.match(help.output, new RegExp(command));
  assert.match(help.output, /private local socket/i);
  assert.equal((await run("wat")).code, 1);
  assert.equal((await run("start", "--typo")).code, 1);
});

test("plan commands request the public eight-digit CRC32", async (t) => {
  const { run } = await fixture(t);
  const help = await run("--help");
  assert.match(help.output, /PLAN is the eight-digit CRC32/);
  assert.doesNotMatch(help.output, /full plan ID/);
  const rejected = await run("inspect", "plan_3b34b267-cd66-58c4-81fc-9d8db85c31fb");
  assert.match(rejected.output, /eight-digit CRC32/);
});

test("inspection presents the CRC32 as the plan ID", () => {
  const result = cli.inspectionWithPushPreview({
    plan_id: "plan_private",
    idea_crc32: "0cb844d7",
    stage: "paused",
  });
  assert.equal(result.plan_id, "0cb844d7");
});

test("setup dispatches to the release installer only for the exact command", async (t) => {
  const { runAt } = await fixture(t);
  const release = await mkdtemp(join(tmpdir(), "ww-setup-release-"));
  t.after(() => rm(release, { recursive: true, force: true }));
  await writeFile(join(release, "WHIRLWIND_RELEASE"), "test release\n");
  const installer = join(release, "whirlwind");
  await writeFile(
    installer,
    '#!/bin/sh\n[ "$#" = 1 ] && [ "$1" = setup ] || exit 2\nprintf \'setup invoked\\n\'\nexit "${SETUP_EXIT:-0}"\n',
  );
  await chmod(installer, 0o755);
  const env = { ...process.env, WHIRLWIND_ROOT: release };
  const exact = await runAt(entry, env, "setup");
  assert.equal(exact.code, 0, exact.output);
  assert.match(exact.output, /setup invoked/);
  const failed = await runAt(entry, { ...env, SETUP_EXIT: "7" }, "setup");
  assert.equal(failed.code, 7, failed.output);
  const extra = await runAt(entry, env, "setup", "extra");
  assert.equal(extra.code, 1);
  assert.doesNotMatch(extra.output, /setup invoked/);
});

test("doctor checks disposable state and selected YAML without starting the supervisor", async (t) => {
  const directory = await mkdtemp(join(tmpdir(), "ww-doctor-"));
  t.after(() => rm(directory, { recursive: true, force: true }));
  const data = join(directory, "state");
  const settings = join(directory, "chosen.yaml");
  const env = {
    ...process.env,
    WHIRLWIND_ROOT: repo,
    WHIRLWIND_DATA_DIR: data,
    WHIRLWIND_SETTINGS_FILE: settings,
  };
  const doctor = (dataPath = data, settingsPath = settings) =>
    exec(entry, ["doctor"], {
      cwd: directory,
      env: { ...env, WHIRLWIND_DATA_DIR: dataPath, WHIRLWIND_SETTINGS_FILE: settingsPath },
      timeout: 330_000,
    });

  const yaml = `# This file deliberately omits version and workers.
mode: agentic
projects: ["/example/project"]
providers: [{acp_profile: codex}]
agents:
  default: [{provider: codex, model: fixture}]
  review: [{provider: codex, model: review-fixture}]
`;
  await mkdir(data);
  await writeFile(settings, yaml);
  const { stdout } = await doctor();
  assert.match(stdout, /OK Go toolchain/);
  assert.match(stdout, /OK State paths and parity identity check/);
  assert.ok(stdout.includes(`OK Selected settings ${settings}: YAML validated`));
  assert.match(stdout, /(?:OK|WARN|SKIP) Local idea screening model all-MiniLM-L6-v2/);
  if (stdout.includes("SKIP Local idea screening model")) {
    assert.match(stdout, /cosine checks skipped/);
    assert.match(stdout, /exact duplicate and repository checks remain active/);
    assert.match(stdout, /whirlwind setup/);
  }
  if (stdout.includes("WARN Local idea screening model")) {
    assert.match(stdout, /ideation blocked/);
    assert.match(stdout, /Install .*all-MiniLM-L6-v2/);
  }
  assert.match(stdout, /UNCHECKED Supervisor readiness.*private socket/);
  assert.match(stdout, /UNCHECKED Native execution readiness/);
  assert.deepEqual(await readdir(data), []);
  assert.equal(await readFile(settings, "utf8"), yaml);

  await assert.rejects(doctor(settings), (error) => {
    assert.equal(error.code, 1);
    assert.ok(error.stderr.includes(`state paths for ${settings}`));
    assert.match(error.stderr, /must be a directory/);
    return true;
  });

  const invalid = "version: 1\nworkers: [\n";
  await writeFile(settings, invalid);
  await assert.rejects(doctor(), (error) => {
    assert.equal(error.code, 1);
    assert.ok(error.stderr.includes(`selected settings ${settings}`));
    assert.match(error.stderr, /yaml:/);
    assert.match(error.stdout, /OK State paths and parity identity check/);
    return true;
  });
  assert.equal(await readFile(settings, "utf8"), invalid);
  assert.deepEqual(await readdir(data), []);

  const missing = join(directory, "not-seeded.yaml");
  const absentState = join(directory, "nested", "state");
  const absent = await doctor(absentState, missing);
  assert.match(absent.stdout, /file absent, parent directory is writable for first-start seeding/);
  await assert.rejects(access(missing), { code: "ENOENT" });
  await assert.rejects(access(absentState), { code: "ENOENT" });

  await writeFile(join(data, "whirlwind.db"), "legacy fixture");
  await assert.rejects(doctor(data, missing), (error) => {
    assert.equal(error.code, 1);
    assert.match(error.stderr, /state directory predates parity-v1/);
    return true;
  });
  assert.deepEqual(await readdir(data), ["whirlwind.db"]);
});

test("start recreates the default index and runtime after deleting app state", async (t) => {
  // Resolve Go's caches before changing HOME so Go's read-only module
  // directories never become part of the disposable home we delete.
  const { stdout: goEnv } = await exec("go", ["env", "-json", "GOCACHE", "GOMODCACHE"], {
    cwd: repo,
  });
  const goCaches = JSON.parse(goEnv);
  const home = await mkdtemp(join("/tmp", "ww-home-"));
  const git = join(home, "checkout");
  const settings = join(home, "operator.yaml");
  const data = join(home, ".whirlwind");
  const run = (...args) =>
    exec(entry, args, {
      cwd: repo,
      env: {
        ...process.env,
        ...goCaches,
        HOME: home,
        WHIRLWIND_DATA_DIR: "",
        WHIRLWIND_SETTINGS_FILE: settings,
      },
      timeout: 330_000,
    });
  t.after(async () => {
    try {
      await run("stop");
    } finally {
      await rm(home, { recursive: true, force: true });
    }
  });
  await exec("git", ["init", "--template=", git]);
  const config = `version: 1
workers: {stopped: true}
providers: []
agents: {}
projects:
  - path: ${git}
    id: bootstrap-fixture
    checks: [test -f result.txt]
    pre_coding: [npm install, npm run test]
    post_coding: [npm run test]
    allowed_paths: "**"
    blocked_paths: ""
    qlty_root: ${join(data, "projects/bootstrap-fixture/qlty")}
`;
  await writeFile(settings, config);
  for (let start = 0; start < 2; start++) {
    await assert.rejects(access(data), { code: "ENOENT" });
    await run("start");
    const { stdout } = await run("status");
    assert.match(stdout, /supervisor: running/);
    assert.ok(stdout.includes(`State: ${data}`), stdout);
    const { DatabaseSync } = await import("node:sqlite");
    const db = new DatabaseSync(join(data, "index.db"), { readOnly: true });
    try {
      const row = db
        .prepare("SELECT data FROM resources WHERE kind = 'projects' AND id = ?")
        .get("bootstrap-fixture");
      const project = JSON.parse(row.data);
      assert.equal(project.managed_policy, true);
      assert.equal(project.policy.quality.root, join(data, "projects/bootstrap-fixture/qlty"));
      assert.deepEqual(
        project.policy.coding_hooks.before.map((check) => check.command),
        [
          ["npm", "install"],
          ["npm", "run", "test"],
        ],
      );
      assert.deepEqual(
        project.policy.coding_hooks.after.map((check) => check.command),
        [["npm", "run", "test"]],
      );
    } finally {
      db.close();
    }
    for (const path of ["parity-v1.state", "runtime/whirlwind-verify", "control/supervisor.json"]) {
      await access(join(data, path));
    }
    assert.equal(await readFile(settings, "utf8"), config);
    await run("stop");
    await rm(data, { recursive: true });
  }
});

test("start, status, restart and stop manage the durable local supervisor", async (t) => {
  const { run, data } = await fixture(t);
  assert.equal((await run("status")).code, 1);
  let result = await run("start");
  assert.equal(result.code, 0, result.output);
  const verifier = join(data, "runtime", "whirlwind-verify");
  await access(verifier);
  const rejected = spawnSync(verifier, [], { input: "{}", encoding: "utf8", timeout: 10000 });
  assert.equal(rejected.status, 1, rejected.stderr);
  assert.match(rejected.stderr, /verification/i);
  const first = JSON.parse(await readFile(join(data, "control/supervisor.json"), "utf8"));
  assert.equal((await run("status")).code, 0);
  const concurrent = await Promise.all([run("start"), run("start")]);
  for (const item of concurrent) assert.equal(item.code, 0, item.output);
  result = await run("restart");
  assert.equal(result.code, 0, result.output);
  const second = JSON.parse(await readFile(join(data, "control/supervisor.json"), "utf8"));
  assert.notEqual(second.pid, first.pid);
  await waitGone(first.pid);
  assert.equal((await run("stop")).code, 0);
  await waitGone(second.pid);
  assert.equal((await run("status")).code, 1);
  await assert.rejects(access(join(data, "control/supervisor.json")), { code: "ENOENT" });
});

test("state-directory aliases reach the same shipped supervisor", async (t) => {
  const { run, runAt, env, data } = await fixture(t);
  const scratch = await mkdtemp(join(tmpdir(), "ww-data-alias-"));
  t.after(() => rm(scratch, { recursive: true, force: true }));
  const alias = join(scratch, "state alias");
  await symlink(data, alias);
  await writeFile(
    env.WHIRLWIND_SETTINGS_FILE,
    "version: 1\nworkers: {stopped: true}\nproviders: []\nagents: {}\n",
  );
  const throughAlias = (...args) => runAt(entry, { ...env, WHIRLWIND_DATA_DIR: alias }, ...args);
  const statePath = join(data, "control/supervisor.json");

  const started = await run("start");
  assert.equal(started.code, 0, started.output);
  const ownership = await readFile(statePath, "utf8");
  for (const status of [await run("status"), await throughAlias("status")]) {
    assert.equal(status.code, 0, status.output);
    assert.match(status.output, /supervisor: running/);
  }
  const repeated = await throughAlias("start");
  assert.equal(repeated.code, 0, repeated.output);
  assert.match(repeated.output, /supervisor is already running/);
  assert.equal(await readFile(statePath, "utf8"), ownership);

  const stopped = await throughAlias("stop");
  assert.equal(stopped.code, 0, stopped.output);
  await assert.rejects(access(statePath), { code: "ENOENT" });
  assert.equal((await run("status")).code, 1);
});

test(
  "Linux launcher recovers a crashed supervisor and reaps only its registered worker",
  { skip: process.platform !== "linux" },
  async (t) => {
    const { run, data } = await fixture(t);
    const start = await run("start");
    assert.equal(start.code, 0, start.output);

    const worker = spawn(process.execPath, ["-e", "setInterval(() => {}, 1000)"], {
      detached: true,
      stdio: "ignore",
    });
    const unrelated = spawn(process.execPath, ["-e", "setInterval(() => {}, 1000)"], {
      detached: true,
      stdio: "ignore",
    });
    t.after(() => {
      worker.kill();
      unrelated.kill();
    });
    const started = (await linuxProcessStat(worker.pid))[19];
    assert.match(started, /^\d+$/);

    const directory = join(data, "processes");
    await mkdir(directory, { mode: 0o700, recursive: true });
    const token = "e".repeat(32);
    const registration = join(directory, `${token}.json`);
    await writeFile(registration, JSON.stringify({ pid: worker.pid, token, started }), {
      mode: 0o600,
    });

    const state = join(data, "control/supervisor.json");
    const before = JSON.parse(await readFile(state, "utf8"));
    process.kill(before.pid, "SIGKILL");
    await waitGone(before.pid);

    const restarted = await run("start");
    assert.equal(restarted.code, 0, restarted.output);
    const after = JSON.parse(await readFile(state, "utf8"));
    assert.notEqual(after.pid, before.pid);
    await waitGone(worker.pid);
    await assert.rejects(access(registration), { code: "ENOENT" });
    assert.equal(processAlive(unrelated.pid), true);
    assert.equal((await run("status")).code, 0);
  },
);

test("managed policy approval binds the file and project without touching either checkout", async (t) => {
  const { run, data, env } = await fixture(t);
  const first = join(data, "first-checkout");
  const second = join(data, "second-checkout");
  const createCheckout = async (directory) => {
    await mkdir(directory);
    await exec("git", ["-C", directory, "init", "--quiet"]);
    await writeFile(join(directory, "result.txt"), "fixture\n");
    await exec("git", ["-C", directory, "add", "result.txt"]);
    await exec("git", [
      "-C",
      directory,
      "-c",
      "user.name=Test",
      "-c",
      "user.email=test@example.invalid",
      "-c",
      "core.hooksPath=/dev/null",
      "commit",
      "--no-gpg-sign",
      "-qm",
      "Fixture",
    ]);
  };
  const gitState = async (directory) => ({
    head: (await exec("git", ["-C", directory, "rev-parse", "HEAD"])).stdout,
    status: (await exec("git", ["-C", directory, "status", "--porcelain", "--untracked-files=all"]))
      .stdout,
    index: await readFile(join(directory, ".git", "index")),
    config: await readFile(join(directory, ".git", "config")),
  });
  await createCheckout(first);
  await createCheckout(second);
  const before = await Promise.all([gitState(first), gitState(second)]);
  await writeFile(
    env.WHIRLWIND_SETTINGS_FILE,
    JSON.stringify({
      version: 1,
      workers: { stopped: true },
      providers: [],
      agents: {},
      projects: [first, second],
    }),
  );
  const file = join(data, "reviewed.yaml");
  const policyWithoutQualityRoot =
    "allowed_paths: [result.txt]\nrisk_rules: [{level: low, paths: [result.txt]}]\nchecks: [{name: result, command: [test, -f, result.txt]}]\n";
  await writeFile(file, policyWithoutQualityRoot);
  const start = await run("start");
  assert.equal(start.code, 0, start.output);

  const incomplete = await run("policy", "preview", first, file);
  assert.equal(incomplete.code, 1, incomplete.output);
  assert.match(incomplete.output, /set quality\.root to an absolute, dedicated directory/);
  const withQualityRoot = (path) => policyWithoutQualityRoot + `quality:\n  root: ${path}\n`;
  await writeFile(file, withQualityRoot(join(first, "quality")));
  const overlapping = await run("policy", "preview", first, file);
  assert.equal(overlapping.code, 1, overlapping.output);
  assert.match(overlapping.output, /quality\.root and the project checkout must not overlap/);
  const checkoutAlias = join(data, "checkout-alias");
  await symlink(first, checkoutAlias);
  await writeFile(file, withQualityRoot(join(checkoutAlias, "new", "quality")));
  const aliasOverlap = await run("policy", "preview", first, file);
  assert.equal(aliasOverlap.code, 1, aliasOverlap.output);
  assert.match(aliasOverlap.output, /quality\.root and the project checkout must not overlap/);

  const policy = withQualityRoot(join(data, "project-quality"));
  await writeFile(file, policy);
  const preview = await run("policy", "preview", first, file);
  assert.equal(preview.code, 0, preview.output);
  assert.ok(preview.output.includes(policy));
  const [, version, hash] = /Version (\d+)\nSHA256 ([0-9a-f]{64})/.exec(preview.output);
  const approve = (project) => run("policy", "approve", project, file, version, hash);
  assert.equal((await approve(second)).code, 1);
  await writeFile(file, policy + "# Changed after preview\n");
  assert.equal((await approve(first)).code, 1);
  await writeFile(file, policy);
  const approved = await approve(first);
  assert.equal(approved.code, 0, approved.output);
  assert.match(approved.output, new RegExp(hash));
  assert.equal((await approve(first)).code, 1);

  const restart = await run("restart");
  assert.equal(restart.code, 0, restart.output);
  const reopened = await run("policy", "preview", first, file);
  assert.equal(reopened.code, 0, reopened.output);
  assert.ok(reopened.output.includes(`Version ${Number(version) + 1}\nSHA256 ${hash}`));
  assert.deepEqual(await Promise.all([gitState(first), gitState(second)]), before);
});

test("supervisor starts and stops from a checkout without web or npm files", async (t) => {
  const checkout = await mkdtemp(join("/tmp", "ww-no-web-checkout-"));
  const data = await mkdtemp(join("/tmp", "ww-no-web-data-"));
  t.after(async () => {
    await rm(checkout, { recursive: true, force: true });
    await rm(data, { recursive: true, force: true });
  });
  for (const name of ["bin", "scripts", "cmd", "internal", "prompts", "bridges"]) {
    await cp(join(repo, name), join(checkout, name), { recursive: true });
  }
  for (const name of ["go.mod", "go.sum"]) await cp(join(repo, name), join(checkout, name));
  await assert.rejects(access(join(checkout, "web")), { code: "ENOENT" });
  await assert.rejects(access(join(checkout, "package.json")), { code: "ENOENT" });
  const go = (await exec("which", ["go"])).stdout.trim();
  const tools = join(checkout, "test-tools");
  await mkdir(tools);
  await symlink(go, join(tools, "go"));
  await symlink("/bin/ps", join(tools, "ps"));
  const env = {
    ...process.env,
    PATH: tools,
    CGO_ENABLED: "0",
    WHIRLWIND_ROOT: checkout,
    WHIRLWIND_DATA_DIR: data,
    WHIRLWIND_SETTINGS_FILE: join(data, "settings.yaml"),
  };
  const run = async (...args) => {
    try {
      const result = await exec(process.execPath, [join(checkout, "bin/whirlwind"), ...args], {
        cwd: tmpdir(),
        env,
        timeout: 90000,
        maxBuffer: 4 * 1024 * 1024,
      });
      return { code: 0, output: result.stdout + result.stderr };
    } catch (error) {
      return { code: error.code, output: (error.stdout ?? "") + (error.stderr ?? "") };
    }
  };
  const started = await run("start");
  assert.equal(started.code, 0, started.output);
  assert.equal((await run("status")).code, 0);
  const state = JSON.parse(await readFile(join(data, "control/supervisor.json"), "utf8"));
  const stopped = await run("stop");
  assert.equal(stopped.code, 0, stopped.output);
  await waitGone(state.pid);
  assert.equal((await run("status")).code, 1);
});

test("cold concurrent starts create one supervisor", async (t) => {
  const { run, data } = await fixture(t);
  const starts = await Promise.all([run("start"), run("start"), run("start")]);
  for (const result of starts) assert.equal(result.code, 0, result.output);
  assert.equal((await run("status")).code, 0);
});

test("failed supervisor build leaves no state or temporary binary and preserves build diagnostics", async (t) => {
  const { env, data, runAt } = await fixture(t);
  const toolchain = join(data, "test-bin");
  const fakeGo = join(toolchain, "go");
  await mkdir(toolchain, { recursive: true });
  await writeFile(fakeGo, "#!/bin/sh\nprintf 'synthetic build failure\\n' >&2\nexit 17\n", {
    mode: 0o700,
  });
  await chmod(fakeGo, 0o700);
  const updated = { ...env, PATH: `${toolchain}:${env.PATH}` };
  const result = await runAt(entry, updated, "start");
  assert.equal(result.code, 1);
  assert.match(result.output, /Logs: .*whirlwind-supervisor\.log/);
  await assert.rejects(access(join(data, "control/supervisor.json")), { code: "ENOENT" });
  const log = await readFile(join(data, "whirlwind-supervisor.log"), "utf8");
  assert.match(log, /synthetic build failure/);
  await assert.rejects(access(join(data, "runtime/whirlwind-supervisor")), { code: "ENOENT" });
  const runtimeEntries = await import("node:fs/promises").then((fs) =>
    fs.readdir(join(data, "runtime")),
  );
  assert.deepEqual(runtimeEntries, []);
});

test("a supervisor executable that cannot start reports a launch error", async (t) => {
  const { env, data, runAt } = await fixture(t);
  const toolchain = join(data, "test-bin");
  await mkdir(toolchain);
  await writeFile(
    join(toolchain, "go"),
    `#!/bin/sh
[ "$1" = build ] && [ "$2" = -o ] || exit 2
printf '#!%s\\n' "\${WHIRLWIND_DATA_DIR}/missing-interpreter" > "$3" || exit 2
chmod 700 "$3"
`,
    { mode: 0o700 },
  );
  const result = await runAt(entry, { ...env, PATH: `${toolchain}:${env.PATH}` }, "start");
  assert.equal(result.code, 1, result.output);
  assert.match(result.output, /spawn .*whirlwind-supervisor ENOENT/);
  await access(join(data, "runtime/whirlwind-supervisor"));
  await assert.rejects(access(join(data, "control/supervisor.json")), { code: "ENOENT" });
});

test(
  "start stops its native child when recording ownership fails",
  {
    skip: process.getuid() === 0,
  },
  async (t) => {
    const { env, data, runAt } = await fixture(t, 8000);
    const release = join(data, "release");
    const control = join(data, "control");
    const fixturePID = join(data, "fixture.pid");
    await mkdir(release);
    await writeFile(join(release, "WHIRLWIND_RELEASE"), "test release\n");
    await writeFile(
      join(release, "whirlwind"),
      '#!/bin/sh\nprintf "%s\\n" "$$" > "$WHIRLWIND_DATA_DIR/fixture.pid"\nexec /bin/sleep 30\n',
      { mode: 0o700 },
    );
    await mkdir(control, { mode: 0o500 });
    let pid;
    try {
      const result = await runAt(
        entry,
        {
          ...env,
          WHIRLWIND_ROOT: release,
          WHIRLWIND_VERIFY_BIN: "/bin/true",
        },
        "start",
      );
      pid = await readFile(fixturePID, "utf8")
        .then(Number)
        .catch((error) => {
          if (error.code === "ENOENT") return undefined;
          throw error;
        });
      assert.equal(result.code, 1, result.output);
      assert.match(result.output, /EACCES.*supervisor\.json/);
      await assert.rejects(access(join(control, "supervisor.json")), { code: "ENOENT" });
      if (pid !== undefined) await waitGone(pid);
    } finally {
      if (pid !== undefined && processAlive(pid)) {
        process.kill(pid, "SIGTERM");
        await waitGone(pid);
      }
      await chmod(control, 0o700);
    }
  },
);

test("a stale PID cannot signal an unrelated process", async (t) => {
  const { run, data } = await fixture(t);
  const unrelated = spawn(process.execPath, ["-e", "setInterval(() => {}, 1000)"], {
    stdio: "ignore",
  });
  t.after(() => unrelated.kill());
  await mkdir(join(data, "launcher"), { recursive: true });
  await writeFile(
    join(data, "launcher/state.json"),
    JSON.stringify({ version: 1, token: "a".repeat(32), pid: unrelated.pid }),
  );
  assert.equal((await run("stop")).code, 0);
  assert.equal(processAlive(unrelated.pid), true);
  const result = await run("start");
  assert.equal(result.code, 0, result.output);
  assert.equal(processAlive(unrelated.pid), true);
});

test("a stale supervisor PID cannot signal an unrelated process", async (t) => {
  const { run, data } = await fixture(t);
  const unrelated = spawn(process.execPath, ["-e", "setInterval(() => {}, 1000)"], {
    stdio: "ignore",
  });
  t.after(() => unrelated.kill());
  const statePath = join(data, "control/supervisor.json");
  await mkdir(dirname(statePath), { recursive: true });
  await writeFile(
    statePath,
    JSON.stringify({
      version: 1,
      token: "c".repeat(32),
      pid: unrelated.pid,
      root: repo,
      startedAt: new Date().toISOString(),
    }),
  );
  assert.equal((await run("stop")).code, 0);
  assert.equal(processAlive(unrelated.pid), true);
  await assert.rejects(access(statePath), { code: "ENOENT" });
});

test("stop recovers an owned supervisor process after its control socket owner is killed", async (t) => {
  const { run, data } = await fixture(t);
  const start = await run("start");
  assert.equal(start.code, 0, start.output);
  const statePath = join(data, "control/supervisor.json");
  const state = JSON.parse(await readFile(statePath, "utf8"));
  const orphan = spawn(process.execPath, ["-e", "setInterval(() => {}, 1000)"], {
    env: { ...process.env, WHIRLWIND_SUPERVISOR_TOKEN: state.token },
    detached: true,
    stdio: "ignore",
  });
  t.after(() => {
    if (processAlive(orphan.pid)) orphan.kill();
  });
  process.kill(state.pid, "SIGKILL");
  await waitGone(state.pid);
  const stopped = await run("stop");
  assert.equal(stopped.code, 0, stopped.output);
  await waitGone(orphan.pid);
  await assert.rejects(access(statePath), { code: "ENOENT" });
});

test("executable symlink finds checkout from an unrelated working directory", async (t) => {
  const { data, env, runAt } = await fixture(t);
  const link = join(data, "whirlwind-link");
  await symlink(entry, link);
  const symlinkEnv = { ...env };
  delete symlinkEnv.WHIRLWIND_ROOT;
  const started = await runAt(link, symlinkEnv, "start");
  assert.equal(started.code, 0, started.output);
  assert.equal((await runAt(link, symlinkEnv, "status")).code, 0);
});

test("an unrelated active Unix socket cannot impersonate the supervisor", async (t) => {
  const { data, run } = await fixture(t);
  const owner = process.getuid();
  const key = createHash("sha256")
    .update(await realpath(data))
    .digest("hex")
    .slice(0, 16);
  const socketPath = join("/tmp", `whirlwind-${owner}`, `${key}.sock`);
  await mkdir(dirname(socketPath), { recursive: true, mode: 0o700 });
  const server = net.createServer((socket) =>
    socket.on("data", () =>
      socket.end(JSON.stringify({ request_id: "foreign-response", result: [] }) + "\n"),
    ),
  );
  await new Promise((resolve, reject) => {
    server.once("error", reject);
    server.listen(socketPath, resolve);
  });
  t.after(() => new Promise((resolve) => server.close(resolve)));
  const result = await run("start");
  assert.equal(result.code, 1, result.output);
  assert.match(result.output, /active.*not.*Whirlwind supervisor/i);
  await assert.rejects(access(join(data, "control/supervisor.json")), { code: "ENOENT" });
});

test("legacy browser ownership requires explicit stop before supervisor startup", async (t) => {
  const { run, data, env } = await fixture(t);
  const token = "b".repeat(32);
  const legacy = spawn(process.execPath, ["-e", "setInterval(() => {}, 1000)"], {
    stdio: "ignore",
    env: { ...env, WHIRLWIND_LAUNCHER_TOKEN: token },
  });
  t.after(() => {
    if (processAlive(legacy.pid)) legacy.kill();
  });
  await mkdir(join(data, "launcher"), { recursive: true });
  await writeFile(
    join(data, "launcher/state.json"),
    JSON.stringify({
      version: 1,
      token,
      pid: legacy.pid,
      root: repo,
      backendURL: "http://127.0.0.1:9877",
      webURL: "http://127.0.0.1:9876",
      startedAt: new Date().toISOString(),
    }),
  );
  let result = await run("start");
  assert.equal(result.code, 1, result.output);
  assert.match(result.output, /legacy HTTP\/browser instance.*run.*stop/i);
  assert.equal(processAlive(legacy.pid), true);
  result = await run("stop");
  assert.equal(result.code, 0, result.output);
  await waitGone(legacy.pid);
  result = await run("start");
  assert.equal(result.code, 0, result.output);
});

test("stop rejects a malformed legacy process registration", async (t) => {
  const { data, run } = await fixture(t);
  const statePath = join(data, "launcher/state.json");
  await mkdir(dirname(statePath), { recursive: true });
  const registration = JSON.stringify({ version: 1, token: "e".repeat(32), pid: -1 });
  await writeFile(statePath, registration);
  const stopped = await run("stop");
  assert.equal(stopped.code, 1, stopped.output);
  assert.match(stopped.output, /invalid process registration/);
  assert.equal(await readFile(statePath, "utf8"), registration);
});

test("stop waits for the owned process to finish after its control socket closes", async (t) => {
  const { run, data, env } = await fixture(t);
  const token = "d".repeat(32);
  const key = createHash("sha256")
    .update(await realpath(data))
    .digest("hex")
    .slice(0, 16);
  const socketPath = join("/tmp", `whirlwind-${process.getuid()}`, `${key}.sock`);
  const marker = join(data, "cleanup-finished");
  await mkdir(dirname(socketPath), { recursive: true, mode: 0o700 });
  const source = `
    const net=require('node:net'),fs=require('node:fs');
    const server=net.createServer(socket=>socket.on('data',data=>{
      const request=JSON.parse(data.toString());
      socket.end(JSON.stringify({request_id:request.request_id,result:request.operation==='supervisor.stop'?{status:'stopping'}:[]})+'\\n');
      if(request.operation==='supervisor.stop') server.close(()=>setTimeout(()=>{fs.writeFileSync(process.argv[2],'complete');process.exit(0)},1200));
    }));
    server.listen(process.argv[1],()=>process.stdout.write('ready\\n'));
  `;
  const child = spawn(process.execPath, ["-e", source, socketPath, marker], {
    env: { ...env, WHIRLWIND_SUPERVISOR_TOKEN: token },
    stdio: ["ignore", "pipe", "pipe"],
  });
  t.after(() => {
    if (processAlive(child.pid)) child.kill();
  });
  await new Promise((resolve, reject) => {
    child.stdout.once("data", resolve);
    child.once("error", reject);
    child.once("exit", (code) => reject(new Error(`control peer exited ${code}`)));
  });
  const statePath = join(data, "control/supervisor.json");
  await mkdir(dirname(statePath), { recursive: true });
  await writeFile(
    statePath,
    JSON.stringify({
      version: 1,
      token,
      pid: child.pid,
      root: repo,
      startedAt: new Date().toISOString(),
    }),
  );
  const stopped = await run("stop");
  assert.equal(stopped.code, 0, stopped.output);
  assert.equal(
    processAlive(child.pid),
    false,
    "stop returned while owned process still cleaning up",
  );
  assert.equal(await readFile(marker, "utf8"), "complete");
  await assert.rejects(access(statePath), { code: "ENOENT" });
});

test("deps prepare publishes only committed npm inputs after successful installation", async (t) => {
  const { data, env, run } = await fixture(t);
  const project = join(data, "repo"),
    cache = join(data, "cache");
  await mkdir(project);
  const git = async (...args) => (await exec("git", ["-C", project, ...args])).stdout.trim();
  await git("init", "-q");
  const pkg = JSON.stringify({
    name: "fixture",
    version: "1.0.0",
    scripts: { postinstall: "exit 9" },
  });
  await writeFile(join(project, "package.json"), pkg);
  await writeFile(
    join(project, "package-lock.json"),
    JSON.stringify({
      name: "fixture",
      version: "1.0.0",
      lockfileVersion: 3,
      packages: { "": { name: "fixture", version: "1.0.0" } },
    }),
  );
  const commit = async () => {
    await git("add", ".");
    await git(
      "-c",
      "user.name=Test",
      "-c",
      "user.email=test@example.org",
      "-c",
      "commit.gpgsign=false",
      "commit",
      "-qm",
      "packages",
    );
    return git("rev-parse", "HEAD");
  };
  const sha = await commit();
  await writeFile(join(project, "package.json"), "{}");
  await writeFile(
    env.WHIRLWIND_SETTINGS_FILE,
    `version: 1\nproviders: []\nagents: {}\nworkers:\n  npm_dependencies:\n    ${project}: ${cache}\nprojects:\n  - id: fixture\n    base_branch: main\n    path: ${project}\n`,
  );
  const prepare = (id) => run("deps", "prepare", "fixture", "--commit", id);
  const result = await prepare(sha);
  assert.equal(result.code, 0, result.output);
  const path = result.output.trim();
  assert.equal(await readFile(join(path, "package.json"), "utf8"), pkg);
  await access(join(path, "node_modules"));
  assert.equal((await prepare(sha)).output.trim(), path);
  await writeFile(
    join(project, "package.json"),
    JSON.stringify({ dependencies: { missing: "file:missing.tgz" } }),
  );
  env.npm_config_offline = "true";
  const failed = await prepare(await commit());
  assert.notEqual(failed.code, 0);
  assert.match(failed.output, /npm ci/);
  assert.deepEqual(await readdir(cache), [path.split("/").at(-1)]);
});

test("deps prepare respects a persistent low-disk hold", async (t) => {
  const { data, env, run } = await fixture(t);
  await writeFile(join(data, ".disk-pressure"), "");
  await writeFile(
    env.WHIRLWIND_SETTINGS_FILE,
    `version: 1\nproviders: []\nagents: {}\nworkers:\n  disk_resume_gib: 100000\n  npm_dependencies:\n    ${repo}: ${data}/cache\nprojects:\n  - id: example\n    base_branch: main\n    path: ${repo}\n`,
  );
  const result = await run("deps", "prepare", "example", "--commit", "a".repeat(40));
  assert.notEqual(result.code, 0);
  assert.match(result.output, /GiB free/);
});
