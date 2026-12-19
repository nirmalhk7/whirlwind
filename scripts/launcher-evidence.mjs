import { createHash } from "node:crypto";
import { constants } from "node:fs";
import { open } from "node:fs/promises";
import { join } from "node:path";

const sha256 = /^[0-9a-f]{64}$/;
const objectID = /^(?:[0-9a-f]{40}|[0-9a-f]{64})$/;
const resultStatuses = ["passed", "not_passed", "stale", "reused", "ambiguous", "missing"];
const maxBundleBytes = 1024 * 1024;

async function openRegular(path) {
  const file = await open(path, constants.O_RDONLY | constants.O_NOFOLLOW | constants.O_NONBLOCK);
  try {
    const stat = await file.stat();
    if (!stat.isFile()) throw new Error("expected a regular file");
    return { file, size: stat.size };
  } catch (error) {
    await file.close();
    throw error;
  }
}

async function readBundle(path) {
  const { file, size } = await openRegular(path);
  try {
    if (size > maxBundleBytes) throw new Error("bundle exceeds the size limit");
    const buffer = Buffer.alloc(size + 1);
    let length = 0;
    while (length < buffer.length) {
      const { bytesRead } = await file.read(buffer, length, buffer.length - length);
      if (bytesRead === 0) break;
      length += bytesRead;
    }
    if (length !== size) throw new Error("bundle size changed during verification");
    return buffer.subarray(0, length);
  } finally {
    await file.close();
  }
}

function validDigest(value) {
  return typeof value === "string" && sha256.test(value);
}

function validObject(value) {
  return typeof value === "string" && objectID.test(value);
}

// A portable summary carries only digests, Git object IDs, positions and fixed
// state labels. Reject unknown fields at both boundaries before printing or
// opening any artifact, even when the input's digest matches.
const missingReasons = [
  "delivery_unavailable",
  "delivery_commit_mismatch",
  "delivery_provenance_unavailable",
  "git_snapshot_unavailable",
  "approved_plan_unavailable",
  "approved_plan_mismatch",
  "review_unavailable",
  "review_provenance_mismatch",
  "accepted_review_unavailable",
  "verification_unavailable",
  "verification_provenance_mismatch",
  "verification_incomplete",
  "evidence_limit",
];
const revisionFields = [
  "plan_version",
  "document_sha256",
  "configuration_sha256",
  "policy_sha256",
  "base_commit",
  "candidate_commit",
  "candidate_tree",
  "delivered_commit",
  "delivered_tree",
  "runner_manifest_sha256",
];

function recordWithOnly(value, fields) {
  return (
    value !== null &&
    typeof value === "object" &&
    !Array.isArray(value) &&
    Object.keys(value).every((key) => fields.includes(key))
  );
}

function validArtifact(artifact, status) {
  if (!recordWithOnly(artifact, ["state", "sha256", "bytes"])) return false;
  if (status !== "passed" && status !== "not_passed" && artifact.state !== "unverified")
    return false;
  if (["missing", "unverified"].includes(artifact.state)) {
    return artifact.sha256 === undefined && artifact.bytes === undefined;
  }
  return (
    ["recorded", "truncated"].includes(artifact.state) &&
    validDigest(artifact.sha256) &&
    Number.isSafeInteger(artifact.bytes) &&
    artifact.bytes >= 0
  );
}

function validRevision(revision) {
  return (
    recordWithOnly(revision, revisionFields) &&
    Number.isSafeInteger(revision.plan_version) &&
    revision.plan_version > 0 &&
    [revision.document_sha256, revision.configuration_sha256, revision.policy_sha256].every(
      validDigest,
    ) &&
    (revision.runner_manifest_sha256 === undefined ||
      validDigest(revision.runner_manifest_sha256)) &&
    [
      revision.base_commit,
      revision.candidate_commit,
      revision.candidate_tree,
      revision.delivered_commit,
      revision.delivered_tree,
    ].every(validObject) &&
    revision.candidate_tree === revision.delivered_tree &&
    (revision.candidate_commit === revision.delivered_commit ||
      revision.runner_manifest_sha256 !== undefined)
  );
}

function validBundle(bundle) {
  if (bundle?.version !== 1) return false;
  if (Object.hasOwn(bundle, "idea_crc32")) {
    if (typeof bundle.idea_crc32 !== "string" || !/^[0-9a-f]{8}$/.test(bundle.idea_crc32))
      return false;
    bundle = { ...bundle };
    delete bundle.idea_crc32;
  }
  if (bundle.status === "missing") {
    return (
      recordWithOnly(bundle, ["version", "status", "reason"]) &&
      missingReasons.includes(bundle.reason)
    );
  }
  if (
    bundle.status !== "available" ||
    !recordWithOnly(bundle, ["version", "status", "revision", "criteria", "checks"]) ||
    !validRevision(bundle.revision)
  )
    return false;

  const checks = bundle.checks === undefined ? [] : bundle.checks;
  return (
    Array.isArray(checks) &&
    checks.every(
      (check) =>
        recordWithOnly(check, ["status", "artifact"]) &&
        resultStatuses.includes(check.status) &&
        validArtifact(check.artifact, check.status),
    ) &&
    Array.isArray(bundle.criteria) &&
    bundle.criteria.length > 0 &&
    bundle.criteria.every(
      (criterion) =>
        recordWithOnly(criterion, ["judgment", "checks"]) &&
        ["pass", "fail", "unverified"].includes(criterion.judgment) &&
        Array.isArray(criterion.checks) &&
        criterion.checks.length > 0 &&
        criterion.checks.every((link) => validLink(link, checks)),
    )
  );
}

function validLink(link, checks) {
  if (!recordWithOnly(link, ["status", "result_index"])) return false;
  if (link.result_index === undefined) return ["missing", "ambiguous"].includes(link.status);
  return (
    Number.isSafeInteger(link.result_index) &&
    link.result_index >= 0 &&
    ["passed", "not_passed", "stale", "reused"].includes(link.status) &&
    checks[link.result_index]?.status === link.status
  );
}

export function serializePortableEvidence(bundle, version, commit) {
  if (
    !validBundle(bundle) ||
    (bundle.status === "available" &&
      (bundle.revision.plan_version !== version || bundle.revision.delivered_commit !== commit))
  ) {
    throw new Error("Invalid portable evidence reply");
  }
  const orderFields = (_key, value) =>
    value !== null && typeof value === "object" && !Array.isArray(value)
      ? Object.fromEntries(
          Object.keys(value)
            .sort()
            .map((key) => [key, value[key]]),
        )
      : value;
  return JSON.stringify(bundle, orderFields, 2);
}

async function artifactStatus(directory, artifact) {
  let source;
  try {
    source = await openRegular(join(directory, artifact.sha256));
    if (source.size !== artifact.bytes) return "artifact_changed";
    const digest = createHash("sha256");
    let bytes = 0;
    for await (const chunk of source.file.createReadStream({ autoClose: false })) {
      bytes += chunk.length;
      if (bytes > artifact.bytes) return "artifact_changed";
      digest.update(chunk);
    }
    if (bytes !== artifact.bytes || digest.digest("hex") !== artifact.sha256)
      return "artifact_changed";
    return null;
  } catch (error) {
    return error.code === "ENOENT" ? "artifact_missing" : "artifact_unreadable";
  } finally {
    await source?.file.close();
  }
}

export async function verifyPortableEvidence(
  path,
  directory,
  expectedDigest,
  expectedDelivery,
  expectedCandidate,
) {
  const issues = [];
  const limitations = [];
  let bundle;
  if (
    !validDigest(expectedDigest) ||
    !validObject(expectedDelivery) ||
    !validObject(expectedCandidate)
  ) {
    throw new Error(
      "evidence verify requires a trusted bundle SHA-256 and full delivered and candidate commits",
    );
  }
  try {
    const bytes = await readBundle(path);
    if (createHash("sha256").update(bytes).digest("hex") !== expectedDigest) {
      return { status: "failed", issues: [{ code: "bundle_changed" }], limitations };
    }
    bundle = JSON.parse(new TextDecoder("utf-8", { fatal: true }).decode(bytes));
  } catch (error) {
    const code = error.code === "ENOENT" ? "bundle_missing" : "bundle_unreadable";
    return { status: "failed", issues: [{ code }], limitations };
  }
  if (bundle?.version !== 1) {
    issues.push({ code: "unsupported_bundle_version" });
  } else if (!validBundle(bundle)) {
    issues.push({ code: "invalid_bundle" });
  } else if (bundle.status === "missing") {
    issues.push({ code: "delivery_evidence_unavailable" });
  } else {
    const revision = bundle.revision;
    if (revision.delivered_commit !== expectedDelivery) issues.push({ code: "stale_delivery" });
    if (revision.candidate_commit !== expectedCandidate) issues.push({ code: "stale_candidate" });
    if (issues.length > 0) return { status: "failed", issues, limitations };
    if (!revision.runner_manifest_sha256) limitations.push({ code: "runner_manifest_unavailable" });
    for (const [index, { status, artifact }] of (bundle.checks ?? []).entries()) {
      if (status !== "passed") limitations.push({ code: status, result_index: index });
      if (artifact.state !== "recorded") {
        limitations.push({ code: "artifact_" + artifact.state, result_index: index });
      }
      if (artifact.sha256) {
        const code = await artifactStatus(directory, artifact);
        if (code) issues.push({ code, result_index: index });
      }
    }
    for (const [index, criterion] of bundle.criteria.entries()) {
      if (
        criterion.judgment !== "pass" ||
        criterion.checks.some((link) => link.status !== "passed")
      ) {
        limitations.push({ code: "criterion_evidence_incomplete", criterion_index: index });
      }
    }
  }
  return { status: issues.length === 0 ? "matched" : "failed", issues, limitations };
}
