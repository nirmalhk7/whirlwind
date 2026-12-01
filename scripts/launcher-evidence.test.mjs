import assert from "node:assert/strict";
import { createHash } from "node:crypto";
import { mkdtemp, rm, symlink, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { test } from "node:test";
import { verifyPortableEvidence } from "./launcher-evidence.mjs";

const digest = (value) => createHash("sha256").update(value).digest("hex");

test("portable evidence matches a trusted bundle and reports missing, changed or stale inputs", async (t) => {
  const dir = await mkdtemp(join(tmpdir(), "whirlwind-evidence-"));
  t.after(() => rm(dir, { recursive: true, force: true }));
  const path = join(dir, "bundle.json");
  const delivered = "a".repeat(40);
  const candidate = "e".repeat(40);
  const tree = "b".repeat(40);
  const body = "synthetic check output\n";
  const hash = digest(body);
  const artifact = join(dir, hash);
  const bundle = {
    version: 1,
    status: "available",
    revision: {
      plan_version: 1,
      document_sha256: digest("synthetic plan"),
      configuration_sha256: digest("synthetic configuration"),
      policy_sha256: digest("synthetic policy"),
      base_commit: "c".repeat(40),
      candidate_commit: candidate,
      candidate_tree: tree,
      delivered_commit: delivered,
      delivered_tree: tree,
      runner_manifest_sha256: digest("synthetic runner manifest"),
    },
    criteria: [{ judgment: "pass", checks: [{ status: "passed", result_index: 0 }] }],
    checks: [
      { status: "passed", artifact: { state: "recorded", sha256: hash, bytes: body.length } },
    ],
  };
  const bytes = JSON.stringify(bundle);
  const expected = digest(bytes);
  const verify = (commit = delivered, reviewed = candidate) =>
    verifyPortableEvidence(path, dir, expected, commit, reviewed);
  assert.deepEqual((await verify()).issues, [{ code: "bundle_missing" }]);

  await writeFile(path, bytes);
  assert.deepEqual((await verify()).issues, [{ code: "artifact_missing", result_index: 0 }]);

  await writeFile(artifact, body);
  assert.deepEqual(await verify(), {
    status: "matched",
    issues: [],
    limitations: [],
  });
  assert.deepEqual((await verify("d".repeat(40))).issues, [{ code: "stale_delivery" }]);

  assert.deepEqual((await verify(delivered, delivered)).issues, [{ code: "stale_candidate" }]);

  await writeFile(artifact, body.toUpperCase());
  assert.deepEqual((await verify()).issues, [{ code: "artifact_changed", result_index: 0 }]);
  await rm(artifact);
  await symlink(path, artifact);
  assert.deepEqual((await verify()).issues, [{ code: "artifact_unreadable", result_index: 0 }]);

  for (const change of [
    (value) => (value.revision.policy_sha256 = digest("changed policy")),
    (value) => (value.revision.document_sha256 = digest("changed approval")),
    (value) => (value.revision.configuration_sha256 = digest("changed configuration")),
    (value) => (value.revision.candidate_tree = "d".repeat(40)),
    (value) => (value.checks[0].status = "stale"),
  ]) {
    const modified = structuredClone(bundle);
    change(modified);
    await writeFile(path, JSON.stringify(modified));
    assert.deepEqual((await verify()).issues, [{ code: "bundle_changed" }]);
  }
  const privateValue = "synthetic-private-identifier@example.invalid";
  for (const inject of [
    (value) => (value.provider_id = privateValue),
    (value) => (value.revision.plan_id = privateValue),
    (value) => (value.criteria[0].requirement_id = privateValue),
    (value) => (value.criteria[0].checks[0].name = privateValue),
    (value) => (value.checks[0].name = privateValue),
    (value) => (value.checks[0].artifact.id = privateValue),
    (value) => (value.revision.policy_sha256 = privateValue),
  ]) {
    const modified = structuredClone(bundle);
    inject(modified);
    const supplied = JSON.stringify(modified);
    await writeFile(path, supplied);
    const result = await verifyPortableEvidence(path, dir, digest(supplied), delivered, candidate);
    assert.deepEqual(result.issues, [{ code: "invalid_bundle" }]);
    assert.ok(!JSON.stringify(result).includes(privateValue));
  }
  bundle.version++;
  const unsupported = JSON.stringify(bundle);
  await writeFile(path, unsupported);
  assert.deepEqual(
    (await verifyPortableEvidence(path, dir, digest(unsupported), delivered, candidate)).issues,
    [{ code: "unsupported_bundle_version" }],
  );
});
