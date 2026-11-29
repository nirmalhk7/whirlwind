import assert from "node:assert/strict";
import { execFile } from "node:child_process";
import { access, mkdir, mkdtemp, readFile, rm, symlink, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";
import test from "node:test";
import { promisify } from "node:util";

const exec = promisify(execFile);
const launcher = fileURLToPath(new URL("../bin/whirlwind", import.meta.url));

async function repository(t, files) {
  const parent = await mkdtemp(join(tmpdir(), "whirlwind-onboard-test-"));
  t.after(() => rm(parent, { recursive: true, force: true }));
  const repo = join(parent, "fixture repo");
  await mkdir(repo);
  const state = join(parent, "unused-state");
  const git = (...args) => exec("git", ["-C", repo, "-c", "core.hooksPath=/dev/null", ...args]);
  const write = async (name, content) => {
    const file = join(repo, name);
    await mkdir(dirname(file), { recursive: true });
    await writeFile(file, content);
  };
  const commit = async () => {
    await git("add", ".");
    await git(
      "-c",
      "user.name=Fixture",
      "-c",
      "user.email=fixture@example.invalid",
      "commit",
      "-qm",
      "fixture",
    );
  };
  await git("init");
  for (const [name, content] of Object.entries(files)) await write(name, content);
  await commit();
  const run = (...args) =>
    exec(launcher, ["onboard", ...args, "fixture repo"], {
      cwd: parent,
      env: {
        ...process.env,
        WHIRLWIND_DATA_DIR: state,
        WHIRLWIND_ONBOARD_TEST_SENTINEL: "fixture-only",
      },
      timeout: 215000,
    });
  return { repo, state, git, write, commit, run };
}

const goFiles = {
  "service/go.mod": "module example.invalid/smoke\n\ngo 1.22\n",
  "service/smoke.go": "package smoke\n",
  "service/smoke_test.go": `package smoke
import (
    "os"
    "testing"
)
func TestSmoke(t *testing.T) {
    if os.Getenv("WHIRLWIND_ONBOARD_TEST_SENTINEL") != "" {
        t.Fatal("inherited the operator's environment")
    }
    if err := os.WriteFile("must-not-write", []byte("fixture"), 0600); err == nil {
        t.Fatal("the frozen checkout was writable")
    }
}
`,
};
const localImage = process.env.WHIRLWIND_TEST_OFFLINE_DOCKER_IMAGE;
const dummyDigest = "golang@sha256:" + "0".repeat(64);

test("onboard explains committed mixed-workspace evidence and unresolved choices", async (t) => {
  const f = await repository(t, {
    ...goFiles,
    "go.work": "go 1.22\nuse ./service\n",
    "worker/pyproject.toml":
      '[build-system]\nbuild-backend = "setuptools.build_meta"\n[tool.pytest.ini_options]\n',
    "worker/src/example.py": "def sample(): pass\n",
    "worker/tests/test_example.py": "def test_sample(): pass\n",
    "package.json": '{"packageManager":"pnpm@10.0.0","workspaces":["packages/*"]}',
    "packages/web/package.json": '{"scripts":{"build":"tsc","test":"touch SHOULD_NOT_RUN"}}',
    "packages/web/src/index.ts": "export const sample = 1;\n",
    "packages/conflict/package.json": '{"packageManager":"npm@11","scripts":{"build":"tsc"}}',
    "packages/conflict/yarn.lock": "",
    "packages/conflict/tsconfig.json": "{}",
    "other/package.json":
      '{"scripts":{"build":"node build.js","test":"echo \\"Error: no test specified\\" && exit 1"}}',
    "other/index.js": "export const js = 1\n",
    "node_modules/fake/go.mod": "module example.invalid/not-a-project\n",
    "node_modules/fake/fake.go": "package ignored\n",
    "testdata/inert/package.json": '{"scripts":{"build":"tsc"}}',
    "testdata/inert/index.ts": "const inert = true;\n",
    "only-data/pyproject.toml": "[tool.black]\nline-length = 100\n",
    "only-data/scratch.py": "# Python source without project metadata\n",
    "broken/go.mod": "nomodule\n",
    "broken/whatever.go": "package broken\n",
    "readme/README.md": "Run go test, npm run build and pytest\n",
  });
  await symlink("../package.json", join(f.repo, "package-symlink.json"));
  await mkdir(join(f.repo, "link"));
  await symlink("../package.json", join(f.repo, "link/package.json"));
  await f.commit();

  const { stdout } = await f.run("--json");
  const inspected = JSON.parse(stdout);
  const { repository: report } = inspected;
  assert.equal(inspected.mode, "inspect");
  assert.equal(report.version, 1);
  assert.match(report.fingerprint, /^[0-9a-f]{64}$/);
  assert.deepEqual(
    report.components.map((c) => [c.directory, c.language]),
    [
      [".", "go-workspace"],
      ["other", "javascript"],
      ["packages/conflict", "typescript"],
      ["packages/web", "typescript"],
      ["service", "go"],
      ["worker", "python"],
    ],
  );
  const candidates = (dir, operation) =>
    report.candidates.filter((c) => c.directory === dir && c.kind === operation);
  assert.deepEqual(
    candidates("packages/web", "test").map((c) => [c.argv, c.confidence]),
    [[["pnpm", "run", "test"], "medium"]],
  );
  assert.deepEqual(
    candidates("packages/conflict", "build").map((c) => [c.argv[0], c.confidence]),
    [
      ["npm", "low"],
      ["yarn", "low"],
    ],
  );
  assert.deepEqual(candidates("other", "build")[0].argv, ["npm", "run", "build"]);
  assert.equal(candidates("other", "test").length, 0);
  assert.deepEqual(candidates("worker", "build")[0].argv, ["python", "-m", "build"]);
  assert.deepEqual(candidates("worker", "test")[0].argv, ["python", "-m", "pytest"]);
  assert.equal(candidates("service", "test")[0].smoke_eligible, true);
  assert.equal(report.candidates.filter((c) => c.smoke_eligible).length, 1);
  assert.match(report.warnings.join("\n"), /link\/package.json: ignored non-regular Git entry/);
  assert.match(report.warnings.join("\n"), /broken\/go.mod: invalid Go module manifest/);
  assert.match(report.warnings.join("\n"), /conflicting package manager evidence/);
  assert.equal(stdout.includes("touch SHOULD_NOT_RUN"), false);
  const human = (await f.run()).stdout;
  assert.match(human, /low confidence/);
  assert.match(human, /declares scripts.build/);
  assert.match(human, /Inspection only/);
  await f.write("packages/web/package.json", "{}");
  await f.write("untracked/go.mod", "module example.invalid/ignore\n");
  await f.git("add", "packages/web/package.json");
  const before = (await f.git("status", "--porcelain")).stdout;
  assert.equal((await f.run("--json")).stdout, stdout);
  assert.equal((await f.git("status", "--porcelain")).stdout, before);
  await assert.rejects(access(f.state), { code: "ENOENT" });
  await assert.rejects(access(join(f.repo, "packages/web/SHOULD_NOT_RUN")), { code: "ENOENT" });

  const goTest = candidates("service", "test")[0];
  await assert.rejects(f.run("--smoke", goTest.id), /--smoke requires --approve/);
  async function refusal(id, fingerprint, reason) {
    await assert.rejects(
      f.run("--json", "--smoke", id, "--approve", fingerprint, "--image", dummyDigest),
      (error) => {
        const { smoke } = JSON.parse(error.stdout);
        assert.equal(smoke.status, "refused");
        assert.match(smoke.reason, reason);
        assert.equal(smoke.evidence_directory, undefined);
        return true;
      },
    );
  }
  await refusal(candidates("packages/web", "test")[0].id, report.fingerprint, /ineligible/);
  await f.commit();
  await refusal(goTest.id, report.fingerprint, /fingerprint changed/);
});

test(
  "onboard runs an approved Go smoke check through the offline verifier",
  {
    skip: !localImage && "set WHIRLWIND_TEST_OFFLINE_DOCKER_IMAGE to an already local image digest",
  },
  async (t) => {
    const f = await repository(t, goFiles);
    const { repository: inspected } = JSON.parse((await f.run("--json")).stdout);
    const candidate = inspected.candidates.find((c) => c.smoke_eligible);
    const args = [
      "--json",
      "--smoke",
      candidate.id,
      "--approve",
      inspected.fingerprint,
      "--image",
      localImage,
    ];
    const smokeRun = await f.run(...args).catch((error) => assert.fail(error.stdout || error));
    const { smoke, mode } = JSON.parse(smokeRun.stdout);
    assert.equal(mode, "smoke");
    assert.equal(smoke.status, "pass");
    assert.equal(smoke.exit_code, 0);
    assert.equal(smoke.passed_tests, 1);
    assert.equal(smoke.cleanup_verified, true);
    t.after(() => rm(smoke.evidence_directory, { recursive: true, force: true }));
    const report = JSON.parse(
      await readFile(join(smoke.evidence_directory, "report.json"), "utf8"),
    );
    assert.equal(report.candidate_commit, inspected.commit);
    assert.equal(report.manifest_hash, smoke.manifest_hash);
    assert.equal(report.results[0].runtime.kind, "docker-offline");
    assert.equal((await f.git("status", "--porcelain")).stdout, "");
    await assert.rejects(access(f.state), { code: "ENOENT" });
  },
);
