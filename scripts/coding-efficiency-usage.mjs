import { readFile } from "node:fs/promises";
import { text } from "node:stream/consumers";
import { pathToFileURL } from "node:url";
import { isDeepStrictEqual } from "node:util";
import { buildCodingEfficiency } from "./coding-efficiency.mjs";

const counters = [
  "total_tokens",
  "input_tokens",
  "output_tokens",
  "cached_tokens",
  "cache_write_tokens",
];
const scopes = ["code", "review", "finalizer", "verification"];
const label = (value) => typeof value === "string" && value.trim().length > 0;
const count = (value) => Number.isSafeInteger(value) && value >= 0;
const knownScope = (record) => (record.kind === "verification" ? "verification" : record.role);
const preflight = (entry) =>
  entry.kind === "preflight" &&
  entry.source === "harness_preflight" &&
  entry.completeness === "no_inference_started";

function index(records, project = (record) => record) {
  const rows = new Map();
  for (const record of records) {
    const value = project(record);
    const id = record.attempt_id;
    if (!rows.has(id)) rows.set(id, value);
    else if (!isDeepStrictEqual(rows.get(id), value)) rows.set(id, null);
  }
  return rows;
}

function normalized(entry) {
  const usage = entry.attempt_usage;
  return {
    plan_id: entry.plan_id,
    plan_version: entry.plan_version,
    role: entry.role,
    kind: entry.kind,
    provider: entry.provider,
    model: entry.model,
    transport: entry.transport,
    execution_profile: entry.execution_profile,
    resumed: entry.resumed,
    resumed_from_attempt_id: entry.resumed_from_attempt_id,
    scope: usage?.scope,
    source: usage?.source,
    completeness: usage?.completeness,
    cached_input_semantics: usage?.cached_input_semantics,
    reported_cost: usage?.cost,
    ...Object.fromEntries(counters.map((key) => [key, usage?.[key]])),
  };
}

function attemptRow(attempt_id, scope, attempt, entry) {
  const attributable =
    entry &&
    knownScope(entry) === scope &&
    ((scope === "verification" && attempt === undefined) ||
      (attempt?.finished === true &&
        attempt.role === entry.role &&
        attempt.plan_id === entry.plan_id &&
        attempt.plan_version === entry.plan_version)) &&
    label(entry.plan_id) &&
    count(entry.plan_version) &&
    entry.plan_version > 0;
  const metered =
    attributable &&
    entry.scope === "attempt" &&
    label(entry.source) &&
    (["partial", "reported_complete"].includes(entry.completeness) || preflight(entry));
  return {
    attempt_id,
    plan_id: attempt?.plan_id ?? entry?.plan_id ?? null,
    plan_version: attempt?.plan_version ?? entry?.plan_version ?? null,
    context: attributable
      ? {
          kind: entry.kind ?? null,
          provider: entry.provider ?? null,
          model: entry.model ?? null,
          transport: entry.transport ?? null,
          execution_profile: entry.execution_profile ?? null,
          resumed: entry.resumed ?? null,
          resumed_from_attempt_id: entry.resumed_from_attempt_id ?? null,
          scope: entry.scope ?? null,
          source: entry.source ?? null,
          completeness: entry.completeness ?? null,
          cached_input_semantics: entry.cached_input_semantics ?? null,
        }
      : null,
    tokens: Object.fromEntries(
      counters.map((key) => [key, metered && count(entry[key]) ? entry[key] : null]),
    ),
    reported_cost:
      metered && Number.isFinite(entry.reported_cost) && entry.reported_cost >= 0
        ? entry.reported_cost
        : null,
  };
}

function outcomes(series, snapshot, identity, field, ids) {
  if (!Array.isArray(ids) || !ids.length || !ids.every(label) || new Set(ids).size !== ids.length)
    return null;
  const exact = series.snapshots.filter(
    ({ identity: other }) =>
      other?.repository === identity.repository &&
      other.base === identity.base &&
      other.tree_sha256 === identity.tree_sha256,
  );
  const values = ids.map((id) => {
    const results = (occurrence) =>
      (Array.isArray(occurrence[field]) ? occurrence[field] : [])
        .filter(
          (check) => check?.id === id && check.independent === true && label(check.evidence_id),
        )
        .map((check) => check.result);
    const current = new Set(results(snapshot));
    const [result] = current;
    return current.size === 1 &&
      ["pass", "fail"].includes(result) &&
      exact.every((occurrence) => results(occurrence).every((value) => value === result))
      ? result
      : null;
  });
  return values.includes(null) ? null : values;
}

function taskDecision(task, reports, observations) {
  const attempt = reports.get(task.decision_attempt_id);
  const series = observations.get(task.decision_attempt_id);
  if (attempt?.plan_id !== task.plan_id || !attempt.final?.identity || !series) return null;
  const final = attempt.final;
  const snapshot = series.snapshots.find(({ sequence }) => sequence === final.sequence);
  if (snapshot?.acceptance?.independent !== true || final.accepted === null) return null;
  const required = outcomes(series, snapshot, final.identity, "gates", series.required_gates);
  const heldOut = outcomes(series, snapshot, final.identity, "held_out", series.held_out_cases);
  if (!required || !heldOut) return null;
  if (final.accepted && [...required, ...heldOut].some((result) => result !== "pass")) return null;
  return final.accepted;
}

function taskRoster(accounting) {
  if (accounting === undefined) return [];
  const tasks = accounting?.tasks;
  if (
    !Array.isArray(tasks) ||
    !tasks.every((task) => label(task?.plan_id)) ||
    new Set(tasks.map((task) => task.plan_id)).size !== tasks.length
  ) {
    throw new Error("usage_accounting.tasks must list unique plan IDs");
  }
  return tasks;
}

function compatible(rows) {
  // Certified preflight zeros do not establish a provider accounting basis.
  const billed = rows.filter(
    (row) =>
      !row.context ||
      !preflight(row.context) ||
      counters.some((key) => (row.tokens[key] ?? 0) !== 0),
  );
  const bases = billed.map(({ context }) => [
    context?.provider,
    context?.model,
    context?.transport,
    context?.source,
    context?.cached_input_semantics,
  ]);
  return (
    bases.length > 0 &&
    bases.every(
      (basis) =>
        basis.every(label) &&
        ["included_in_input", "separate_from_input"].includes(basis.at(-1)) &&
        isDeepStrictEqual(basis, bases[0]),
    )
  );
}

export function buildCodingEfficiencyUsage(input) {
  const report = buildCodingEfficiency(input);
  const entries =
    input.usage_reports?.flatMap((report) =>
      (report.entries ?? []).filter((entry) => entry.plan_id === report.plan_id),
    ) ?? [];
  const attempts = index(input.attempts, ({ plan_id, plan_version, role, finished }) => ({
    plan_id,
    plan_version,
    role,
    finished,
  }));
  const ledger = index(entries, normalized);
  const groups = Object.fromEntries(
    scopes.map((scope) => {
      const ids = new Set([
        ...input.attempts
          .filter((attempt) => knownScope(attempt) === scope)
          .map((attempt) => attempt.attempt_id),
        ...entries.filter((entry) => knownScope(entry) === scope).map((entry) => entry.attempt_id),
      ]);
      const rows = [...ids]
        .sort()
        .map((id) => attemptRow(id, scope, attempts.get(id), ledger.get(id)));
      const coverage = Object.fromEntries(
        counters.map((key) => [
          key,
          { measured: rows.filter((row) => row.tokens[key] !== null).length, total: rows.length },
        ]),
      );
      coverage.reported_cost = {
        measured: rows.filter((row) => row.reported_cost !== null).length,
        total: rows.length,
      };
      return [scope, { rows, coverage }];
    }),
  );
  const roster = taskRoster(input.usage_accounting);
  const observations = index(input.observations ?? []);
  const codingReports = index(report.attempts);
  const tasks = roster.map((task) => ({
    plan_id: task.plan_id,
    decision_attempt_id: task.decision_attempt_id ?? null,
    accepted: taskDecision(task, codingReports, observations),
  }));
  const accepted = tasks.filter((task) => task.accepted === true).length;
  const unknown = tasks.filter((task) => task.accepted === null).length;
  const planned = new Set(tasks.map((task) => task.plan_id));
  const coding = groups.code.rows;
  const completeInventory =
    input.usage_accounting?.inventory_complete === true &&
    coding.every(
      (row) => planned.has(row.plan_id) && attempts.get(row.attempt_id)?.role === "code",
    );
  const comparable = compatible(coding);
  const metrics = Object.fromEntries(
    counters.map((key) => {
      const values = coding.map((row) => row.tokens[key]);
      const sum = values.reduce((total, value) => total + (value ?? 0), 0);
      const total =
        completeInventory && comparable && !values.includes(null) && count(sum) ? sum : null;
      return [
        key,
        {
          total,
          per_accepted_task:
            total !== null && unknown === 0 && accepted > 0 ? total / accepted : null,
        },
      ];
    }),
  );
  return {
    version: 1,
    groups,
    tasks,
    coding_per_accepted_task: {
      inventory_complete: completeInventory,
      compatible_basis: comparable,
      accepted,
      rejected: tasks.length - accepted - unknown,
      unknown,
      metrics,
    },
  };
}

if (process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href) {
  const [file, extra] = process.argv.slice(2);
  if (!file || extra !== undefined)
    throw new Error("Use coding-efficiency-usage.mjs FILE (or - for stdin)");
  const raw = file === "-" ? await text(process.stdin) : await readFile(file, "utf8");
  console.log(JSON.stringify(buildCodingEfficiencyUsage(JSON.parse(raw)), null, 2));
}
