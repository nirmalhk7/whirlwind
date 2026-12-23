import { readFile } from "node:fs/promises";
import { text } from "node:stream/consumers";
import { isDeepStrictEqual } from "node:util";

const metrics = ["total_tokens", "input_tokens", "output_tokens"];
const digest = /^[0-9a-f]{64}$/;
const revision = /^(?:[0-9a-f]{40}|[0-9a-f]{64})$/;
const count = (value) => Number.isSafeInteger(value) && value >= 0;
const label = (value) => typeof value === "string" && value.trim().length > 0;
const object = (value) => value !== null && typeof value === "object" && !Array.isArray(value);
const uniqueLabels = (values) =>
  Array.isArray(values) &&
  values.length > 0 &&
  values.every(label) &&
  new Set(values).size === values.length;

export async function codingEfficiency(args) {
  if (args.length !== 1) throw new Error("Use eval coding-efficiency FILE (or - for stdin)");
  const input = args[0] === "-" ? await text(process.stdin) : await readFile(args[0], "utf8");
  console.log(JSON.stringify(buildCodingEfficiency(JSON.parse(input)), null, 2));
  return 0;
}

function list(value, name) {
  if (!Array.isArray(value) || !value.every(object))
    throw new Error(name + " must be an array of records");
  return value;
}

function index(records, key, project) {
  const byKey = new Map();
  for (const record of records) {
    const id = key(record);
    if (!label(id)) throw new Error("Missing evidence record identity");
    const value = project(record);
    if (!byKey.has(id)) byKey.set(id, value);
    else if (!isDeepStrictEqual(byKey.get(id), value)) byKey.set(id, null);
  }
  return byKey;
}

function attemptFields(a) {
  return {
    role: a.role,
    plan_id: a.plan_id,
    plan_version: a.plan_version,
    finished: a.finished,
    success: a.success,
    started_at: a.started_at,
    finished_at: a.finished_at,
  };
}

function ledgerFields(e) {
  return {
    role: e.role,
    kind: e.kind,
    plan_id: e.plan_id,
    plan_version: e.plan_version,
    scope: e.attempt_usage?.scope,
    completeness: e.attempt_usage?.completeness,
    ...Object.fromEntries(metrics.map((key) => [key, e.attempt_usage?.[key]])),
  };
}

function samePlan(attempt, record) {
  return (
    label(attempt.plan_id) &&
    attempt.plan_id === record?.plan_id &&
    count(attempt.plan_version) &&
    attempt.plan_version > 0 &&
    attempt.plan_version === record?.plan_version
  );
}

function attemptUsage(a, e) {
  if (
    a.finished !== true ||
    e?.role !== "code" ||
    e.kind === "verification" ||
    !samePlan(a, e) ||
    e.scope !== "attempt" ||
    e.completeness === "estimated"
  )
    return null;
  const known = Object.fromEntries(
    metrics.filter((key) => count(e[key])).map((key) => [key, e[key]]),
  );
  return Object.keys(known).length ? known : null;
}

function identity(snapshot) {
  const id = snapshot?.identity;
  if (
    !label(id?.repository) ||
    typeof id.base !== "string" ||
    !revision.test(id.base) ||
    typeof id.tree_sha256 !== "string" ||
    !digest.test(id.tree_sha256)
  )
    return null;
  return { repository: id.repository, base: id.base, tree_sha256: id.tree_sha256 };
}

function classifyChecks(checks, required) {
  const outcomes = new Map();
  for (const check of Array.isArray(checks) ? checks : []) {
    if (!required.includes(check?.id) || check.independent !== true || !label(check.evidence_id))
      continue;
    if (!outcomes.has(check.id)) outcomes.set(check.id, new Set());
    outcomes.get(check.id).add(check.result);
  }
  return required.map((id) => {
    const values = outcomes.get(id);
    if (values?.size !== 1) return null;
    const [result] = values;
    return ["pass", "fail"].includes(result) ? result : null;
  });
}

function candidate(snapshot, series, conflicts) {
  const id = identity(snapshot);
  const blocked = conflicts.get(JSON.stringify(id));
  const accepted =
    id &&
    label(snapshot.acceptance?.evidence_id) &&
    typeof snapshot.acceptance.accepted === "boolean"
      ? snapshot.acceptance
      : null;
  const gates = id
    ? classifyChecks(snapshot.gates, series.required_gates).map((value, i) =>
        blocked?.has(i) ? null : value,
      )
    : [];
  // A known required failure is enough to rule out a pass, even with other missing gates.
  const verified = !id
    ? null
    : gates.includes("fail")
      ? false
      : gates.every((gate) => gate === "pass")
        ? true
        : null;
  return {
    sequence: snapshot.sequence,
    identity: id,
    captured_at: timestamp(snapshot.captured_at) === null ? null : snapshot.captured_at,
    verified,
    accepted: accepted?.accepted ?? null,
    acceptance_evidence_id: accepted?.evidence_id ?? null,
    gate_evidence_ids: [
      ...new Set(
        (Array.isArray(snapshot.gates) ? snapshot.gates : [])
          .filter(
            (check) =>
              series.required_gates.includes(check?.id) &&
              check.independent === true &&
              label(check.evidence_id),
          )
          .map((check) => check.evidence_id),
      ),
    ].sort(),
  };
}

function timestamp(value) {
  if (
    typeof value !== "string" ||
    !/^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d{1,9})?Z$/.test(value)
  )
    return null;
  const time = Date.parse(value);
  return Number.isFinite(time) && new Date(time).toISOString().slice(0, 19) === value.slice(0, 19)
    ? time
    : null;
}

function elapsed(start, end) {
  const a = timestamp(start);
  const b = timestamp(end);
  return a !== null && b !== null && b >= a ? b - a : null;
}

function quality(first, final, series, finalVerified) {
  if (finalVerified === false) return "regressed_required_gate";
  if (finalVerified !== true) return "unavailable";
  if (isDeepStrictEqual(identity(first), identity(final))) return "same_snapshot";
  if (!uniqueLabels(series.held_out_cases)) return "both_verified";
  const a = classifyChecks(first.held_out, series.held_out_cases);
  const b = classifyChecks(final.held_out, series.held_out_cases);
  if (a.includes(null) || b.includes(null)) return "both_verified";
  const helped = a.some((x, i) => x === "fail" && b[i] === "pass");
  const regressed = a.some((x, i) => x === "pass" && b[i] === "fail");
  if (helped && regressed) return "mixed_held_out";
  if (helped) return "improved_held_out";
  if (regressed) return "regressed_held_out";
  return "both_verified_same_held_out";
}

function compatibleCounters(a, b) {
  return (
    a?.role === "code" &&
    b?.role === "code" &&
    a.scope === "attempt" &&
    b.scope === "attempt" &&
    a.unit === "tokens" &&
    b.unit === "tokens" &&
    label(a.basis) &&
    a.basis === b.basis &&
    label(a.counter_id) &&
    a.counter_id === b.counter_id
  );
}

function endpointUsage(first, final) {
  const a = first.usage;
  const b = final.usage;
  if (!compatibleCounters(a, b)) return null;
  const delta = {};
  for (const key of metrics) {
    if (count(a[key]) && count(b[key]) && b[key] >= a[key]) delta[key] = b[key] - a[key];
  }
  return Object.keys(delta).length ? { basis: a.basis, delta } : null;
}

export function groupBy(items, keyFor) {
  const groups = new Map();
  for (const item of items) {
    const key = keyFor(item);
    const group = groups.get(key);
    if (group) group.push(item);
    else groups.set(key, [item]);
  }
  return groups;
}

function gateConflicts(snapshots, required) {
  const conflicts = new Map();
  const exact = groupBy(snapshots, (snapshot) => JSON.stringify(identity(snapshot)));
  for (const [id, copies] of exact) {
    if (id === "null" || copies.length < 2) continue;
    const merged = copies.flatMap((snapshot) =>
      Array.isArray(snapshot.gates) ? snapshot.gates : [],
    );
    const pass = new Set();
    const fail = new Set();
    for (const check of merged) {
      if (check?.independent !== true || !label(check.evidence_id)) continue;
      if (check.result === "pass") pass.add(check.id);
      if (check.result === "fail") fail.add(check.id);
    }
    const conflictingGates = new Set();
    for (const [index, gate] of required.entries()) {
      if (pass.has(gate) && fail.has(gate)) conflictingGates.add(index);
    }
    conflicts.set(id, conflictingGates);
  }
  return conflicts;
}

function selection(series, attempt) {
  if (
    !samePlan(attempt, series) ||
    !digest.test(typeof series?.policy_sha256 === "string" ? series.policy_sha256 : "") ||
    !uniqueLabels(series?.required_gates) ||
    !Array.isArray(series?.snapshots)
  )
    return null;
  const bySequence = new Map();
  for (const snapshot of series.snapshots) {
    if (!count(snapshot?.sequence) || snapshot.sequence < 1) return null;
    const prior = bySequence.get(snapshot.sequence);
    if (prior && !isDeepStrictEqual(prior, snapshot)) return null;
    bySequence.set(snapshot.sequence, snapshot);
  }
  const snapshots = [...bySequence.values()].sort((a, b) => a.sequence - b.sequence);
  const conflicts = gateConflicts(snapshots, series.required_gates);
  const assessed = snapshots.map((snapshot) => candidate(snapshot, series, conflicts));
  const index = assessed.findIndex((item) => item.verified === true);
  const finalIndex =
    attempt.finished === true && assessed.at(-1)?.sequence === series.final_sequence
      ? assessed.length - 1
      : -1;
  const final = finalIndex >= 0 ? assessed[finalIndex] : null;
  const last = index >= 0 ? index : finalIndex;
  const completePrefix =
    series.history_complete === true &&
    last >= 0 &&
    assessed
      .slice(0, last + 1)
      .every((item, i) => item.sequence === i + 1 && item.identity && item.verified !== null);
  return { snapshots, assessed, index, finalIndex, final, completePrefix };
}

function compare(series, attempt) {
  const selected = selection(series, attempt);
  if (!selected)
    return {
      history: series === undefined ? "unavailable" : "ambiguous",
      first_observed_passing: null,
      final: null,
    };
  const { snapshots, assessed, index, finalIndex, final, completePrefix } = selected;
  const first = index >= 0 ? assessed[index] : null;
  const result = {
    history: first
      ? completePrefix
        ? "first_verified"
        : "first_observed_only"
      : completePrefix && final?.verified === false
        ? "no_passing_snapshot"
        : "unavailable",
    policy_sha256: series.policy_sha256,
    first_observed_passing: first,
    final,
  };
  if (!first || !final?.identity || !completePrefix) return result;
  if (
    first.identity.repository !== final.identity.repository ||
    first.identity.base !== final.identity.base
  ) {
    return {
      ...result,
      history: "ambiguous",
      quality: "unavailable",
      comparison: "incompatible_revision",
    };
  }
  const a = snapshots[index];
  const b = snapshots[finalIndex];
  const snapshotLag =
    attempt.started_at && elapsed(attempt.started_at, first.captured_at) === null
      ? null
      : elapsed(first.captured_at, final.captured_at);
  return {
    ...result,
    comparison: "paired",
    quality: quality(a, b, series, final.verified),
    snapshot_lag_ms: snapshotLag,
    termination_lag_ms:
      snapshotLag === null || elapsed(final.captured_at, attempt.finished_at) === null
        ? null
        : elapsed(first.captured_at, attempt.finished_at),
    coding_usage_delta: endpointUsage(a, b),
  };
}

function status(a) {
  if (!a || typeof a.finished !== "boolean") return "unknown";
  if (!a.finished) return "unfinished";
  if (a.success === false) return "failed";
  return a.success === true ? "succeeded" : "finished_unknown";
}

function rates(values) {
  const known = values.filter((v) => typeof v === "boolean");
  const yes = known.filter(Boolean).length;
  return {
    yes,
    no: known.length - yes,
    unknown: values.length - known.length,
    rate_among_known: known.length ? yes / known.length : null,
    total: values.length,
  };
}

function measurement(values, total) {
  const ordered = values.toSorted((a, b) => a - b);
  const n = ordered.length;
  const median =
    n === 0 ? null : (ordered[Math.floor((n - 1) / 2)] + ordered[Math.floor(n / 2)]) / 2;
  return { measured: n, total, median };
}

function frequencies(rows, key) {
  return Object.fromEntries([...groupBy(rows, key)].map(([name, sample]) => [name, sample.length]));
}

function summarize(rows) {
  const pairs = rows.filter((r) => r.comparison === "paired");
  const byBasis = groupBy(
    pairs.filter((r) => r.coding_usage_delta),
    (r) => r.coding_usage_delta.basis,
  );
  return {
    attempts: rows.length,
    attempt_status: frequencies(rows, (r) => r.status),
    history: frequencies(rows, (r) => r.history),
    first_verified: rates(
      rows.map((r) =>
        r.history === "first_verified" ? true : r.history === "no_passing_snapshot" ? false : null,
      ),
    ),
    first_verified_accepted: rates(
      rows.map((r) => (r.history === "first_verified" ? r.first_observed_passing.accepted : null)),
    ),
    final_verified: rates(rows.map((r) => r.final?.verified)),
    final_accepted: rates(rows.map((r) => r.final?.accepted)),
    paired_attempts: pairs.length,
    quality: frequencies(pairs, (r) => r.quality),
    snapshot_lag_ms: measurement(pairs.map((r) => r.snapshot_lag_ms).filter(count), pairs.length),
    termination_lag_ms: measurement(
      pairs.map((r) => r.termination_lag_ms).filter(count),
      pairs.length,
    ),
    attempt_usage_coverage: Object.fromEntries(
      metrics.map((key) => [
        key,
        {
          measured: rows.filter((r) => count(r.coding_attempt_usage?.[key])).length,
          total: rows.length,
        },
      ]),
    ),
    coding_usage_delta_coverage: {
      measured: pairs.filter((r) => r.coding_usage_delta).length,
      total: pairs.length,
    },
    coding_usage_delta_by_basis: [...byBasis]
      .toSorted(([a], [b]) => (a < b ? -1 : a > b ? 1 : 0))
      .map(([basis, group]) => ({
        basis,
        metrics: Object.fromEntries(
          metrics.map((key) => [
            key,
            measurement(
              group.map((r) => r.coding_usage_delta.delta[key]).filter(count),
              pairs.length,
            ),
          ]),
        ),
      })),
  };
}

export function buildCodingEfficiency(input) {
  if (!object(input) || input.version !== 1)
    throw new Error("Coding efficiency input requires version 1");
  const attemptRecords = list(input.attempts, "attempts");
  const attempts = index(attemptRecords, (a) => a.attempt_id, attemptFields);
  const codingIDs = new Set(
    attemptRecords.filter((a) => a.role === "code").map((a) => a.attempt_id),
  );
  const observations = index(
    list(input.observations ?? [], "observations"),
    (a) => a.attempt_id,
    (a) => a,
  );
  const entries = list(input.usage_reports ?? [], "usage_reports").flatMap((r) =>
    list(r.entries ?? [], "usage report entries").filter((e) => e.plan_id === r.plan_id),
  );
  const usage = index(entries, (e) => e.attempt_id, ledgerFields);
  const rows = [...codingIDs].sort().map((id) => {
    const a = attempts.get(id);
    return a
      ? {
          attempt_id: id,
          plan_id: a.plan_id ?? null,
          plan_version: a.plan_version ?? null,
          status: status(a),
          coding_attempt_usage: attemptUsage(a, usage.get(id)),
          ...compare(observations.get(id), a),
        }
      : {
          attempt_id: id,
          status: "unknown",
          history: "ambiguous",
          coding_attempt_usage: null,
          first_observed_passing: null,
          final: null,
        };
  });
  const taskIDs = new Set(rows.map((r) => r.plan_id).filter(label));
  const results = index(
    list(input.evaluation_report?.results ?? [], "evaluation report results"),
    (r) => r.id,
    (r) => ({ verified: r.verified === true ? true : null, decision: r.observed_decision }),
  );
  const context = [...taskIDs].sort().map((id) => {
    const task = results.get(id);
    const decision = task?.decision;
    return {
      plan_id: id,
      task_verified: task?.verified ?? null,
      task_accepted:
        decision === "accepted"
          ? true
          : ["rejected", "regression", "reverted"].includes(decision)
            ? false
            : null,
    };
  });
  return {
    version: 1,
    role: "code",
    summary: summarize(rows),
    attempts: rows,
    task_context: context,
  };
}
