import { createHash } from "node:crypto";
import { readFile } from "node:fs/promises";
import { pathToFileURL } from "node:url";
import { isDeepStrictEqual } from "node:util";
import { groupBy } from "./coding-efficiency.mjs";
import { buildCodingEfficiencyUsage } from "./coding-efficiency-usage.mjs";

const roles = ["ideate", "plan", "code", "review", "finalizer"];
const metrics = [
  "total_tokens",
  "input_tokens",
  "output_tokens",
  "cached_tokens",
  "cache_write_tokens",
];
const bindingKeys = [
  "attempt_id",
  "plan_id",
  "project_id",
  "operation_id",
  "role",
  "provider",
  "session_id",
];
const labels = (values) =>
  Array.isArray(values) &&
  values.length > 0 &&
  values.every(label) &&
  new Set(values).size === values.length;
const digest = (value) => typeof value === "string" && /^[a-f0-9]{64}$/.test(value);
const label = (x) => typeof x === "string" && x.trim().length > 0;
const count = (x) => Number.isSafeInteger(x) && x >= 0;

function canonical(value) {
  if (Array.isArray(value)) return value.map(canonical);
  if (value !== null && typeof value === "object") {
    return Object.fromEntries(
      Object.keys(value)
        .sort()
        .map((key) => [key, canonical(value[key])]),
    );
  }
  return value;
}

export function evidenceDigest(record) {
  return createHash("sha256")
    .update(JSON.stringify(canonical(record)))
    .digest("hex");
}

function unique(rows, key) {
  if (!Array.isArray(rows) || !rows.every((row) => row && typeof row === "object")) return null;
  const index = new Map();
  for (const row of rows) {
    const id = key(row);
    if (!label(id) || (index.has(id) && !isDeepStrictEqual(index.get(id), row))) return null;
    index.set(id, row);
  }
  return index;
}

function isTrusted(index, kind, record) {
  const witness = index?.get(record?.evidence_id);
  return Boolean(witness && witness.kind === kind && witness.sha256 === evidenceDigest(record));
}

function sameBinding(a, b) {
  return (
    bindingKeys.every((key) => label(a[key]) && a[key] === b?.[key]) &&
    version(a) === version(b) &&
    count(version(a))
  );
}

function version(record) {
  return record?.plan_version ?? (record?.role === "ideate" ? 0 : null);
}

function verifyLineage(manifest) {
  const plans = unique(manifest.plans, (p) => p.id);
  const ideas = unique(manifest.ideas, (i) => i.idea_id);
  const runs = unique(manifest.discoveries, (r) => r.run_id);
  if (!plans || !ideas || !runs) return null;
  const budgets = unique([...runs.values()], (r) => r.budget_plan_id);
  if (!budgets) return null;
  const operations = new Set();
  for (const run of runs.values()) {
    const operation = JSON.stringify([run.project_id, run.operation_id]);
    if (
      !label(run.project_id) ||
      !label(run.operation_id) ||
      operations.has(operation) ||
      plans.has(run.budget_plan_id)
    )
      return null;
    operations.add(operation);
  }
  for (const idea of ideas.values()) {
    if (runs.get(idea.run_id)?.project_id !== idea.project_id || !label(idea.project_id))
      return null;
    if (idea.plan_id && plans.get(idea.plan_id)?.idea_id !== idea.idea_id) return null;
  }
  for (const plan of plans.values()) {
    const document = plan.plan_document;
    const approval = plan.plan?.approval;
    if (
      !label(plan.project_id) ||
      !count(plan.plan_version) ||
      plan.plan_version === 0 ||
      document?.plan_version !== plan.plan_version ||
      approval?.plan_version !== plan.plan_version ||
      !digest(document?.approved_hash) ||
      document.hash !== document.approved_hash ||
      approval.document_hash !== document.approved_hash ||
      !digest(document.policy_hash) ||
      !digest(approval.configuration_hash) ||
      !label(document.approved_at) ||
      !labels(plan.operation_ids)
    )
      return null;
    if (!plan.idea_id && !plan.ideation_run_id) continue;
    const idea = ideas.get(plan.idea_id);
    if (
      idea?.project_id !== plan.project_id ||
      idea.run_id !== plan.ideation_run_id ||
      idea.plan_id !== plan.id ||
      plan.selection?.candidate_id !== plan.idea_id ||
      !Number.isSafeInteger(plan.selection.candidate_version) ||
      plan.selection.candidate_version <= 0 ||
      !label(plan.selection.selected_at)
    )
      return null;
  }
  return { plans, budgets };
}

function belongs(attempt, lineage) {
  const subject = (attempt.role === "ideate" ? lineage.budgets : lineage.plans).get(
    attempt.plan_id,
  );
  return (
    subject &&
    subject.project_id === attempt.project_id &&
    (attempt.role === "ideate"
      ? subject.operation_id === attempt.operation_id
      : subject.operation_ids.includes(attempt.operation_id)) &&
    version(attempt) === (attempt.role === "ideate" ? 0 : subject.plan_version)
  );
}

function validSettings(attempt, entry, runtime, required) {
  const { requested, observed } = runtime;
  return (
    required?.tier === "standard" &&
    label(required.model) &&
    required.effort === "medium" &&
    attempt.transport === "acp" &&
    entry.transport === "acp" &&
    runtime.transport === "acp" &&
    isDeepStrictEqual(requested, required) &&
    isDeepStrictEqual(observed, required) &&
    attempt.model === required.model &&
    attempt.resolved_model === required.model &&
    entry.model === required.model &&
    attempt.thinking?.value === required.effort &&
    attempt.effective_thinking?.value === required.effort &&
    label(attempt.thinking.config_id) &&
    attempt.thinking.config_id === attempt.effective_thinking.config_id
  );
}

const turnKey = (turn) => JSON.stringify([turn.thread_id, turn.turn_id]);

function verifyTurns(attempt, runtime, meter, trusted, tokenBasis, owners) {
  if (!Array.isArray(runtime.turns) || !runtime.turns.length || !meter) return null;
  const mapping = unique(runtime.turns, turnKey);
  const rows = unique(meter, turnKey);
  if (!mapping || !rows || mapping.size !== rows.size) return null;
  for (const [key, turn] of mapping) {
    const row = rows.get(key);
    if (
      !label(turn.thread_id) ||
      !label(turn.turn_id) ||
      !isDeepStrictEqual(turn.observed, runtime.observed) ||
      owners.get(key) !== attempt.attempt_id ||
      !sameBinding(attempt, row) ||
      row.scope !== "turn" ||
      row.token_basis !== tokenBasis ||
      !isTrusted(trusted, "turn_meter", row)
    )
      return null;
  }
  return [...rows.values()];
}

function turnOwners(runtimes) {
  const owners = new Map();
  for (const runtime of runtimes.values()) {
    for (const turn of Array.isArray(runtime.turns) ? runtime.turns : []) {
      if (!turn || typeof turn !== "object") continue;
      const key = turnKey(turn);
      if (!owners.has(key)) owners.set(key, runtime.attempt_id);
      else if (owners.get(key) !== runtime.attempt_id) owners.set(key, null);
    }
  }
  return owners;
}

function reconcileTokens(ledger, turns) {
  const tokens = {};
  for (const key of metrics) {
    const observed = turns.map((turn) => turn.tokens?.[key]);
    const nested = ledger[key];
    if (
      observed.some((value) => value != null && !count(value)) ||
      (nested != null && !count(nested))
    )
      return null;
    const sum = observed.every(count) ? observed.reduce((total, value) => total + value, 0) : null;
    if (sum !== null && (!count(sum) || (nested != null && sum !== nested))) return null;
    // Whirlwind's Codex ledger omits cache writes. Preserve explicit trusted
    // turn measurements, including zero, only for this missing dimension.
    tokens[key] = nested != null || key === "cache_write_tokens" ? sum : null;
  }
  return tokens;
}

function attemptUsage(attempt, entry, runtime, context) {
  const { manifest, trusted, meter, owners } = context;
  if (!attempt || !entry || !runtime) return { status: "missing_evidence", tokens: null };
  const usage = entry.attempt_usage;
  if (
    attempt.finished !== true ||
    entry.kind === "verification" ||
    !sameBinding(attempt, entry) ||
    !sameBinding(attempt, runtime) ||
    usage?.scope !== "attempt" ||
    !["reported_complete", "partial"].includes(usage.completeness) ||
    !label(usage.source) ||
    usage.cached_input_semantics !== manifest.cached_input_semantics
  ) {
    return { status: "unattributable_ledger", tokens: null };
  }
  if (
    !isTrusted(trusted, "acp_runtime", runtime) ||
    !labels(manifest.role_providers?.[attempt.role]) ||
    !manifest.role_providers[attempt.role].includes(attempt.provider) ||
    !validSettings(attempt, entry, runtime, manifest.role_settings?.[attempt.role])
  ) {
    return { status: "unconfirmed_acp_settings", tokens: null };
  }
  const turns = verifyTurns(
    attempt,
    runtime,
    meter.get(attempt.attempt_id),
    trusted,
    manifest.token_basis,
    owners,
  );
  if (!turns) return { status: "unattributable_turn", tokens: null };
  const tokens = reconcileTokens(usage, turns);
  return tokens ? { status: "verified", tokens } : { status: "counter_conflict", tokens: null };
}

function totals(rows, ready, accepted) {
  return Object.fromEntries(
    metrics.map((metric) => {
      const measured = rows.map((row) => row.tokens?.[metric]).filter(count);
      const known = measured.reduce((sum, n) => sum + n, 0);
      const complete = measured.length === rows.length && rows.length > 0 && count(known);
      return [
        metric,
        {
          measured: measured.length,
          attempts: rows.length,
          known_subtotal: measured.length && count(known) ? known : null,
          complete_total: ready && complete ? known : null,
          per_accepted_task: ready && complete && accepted > 0 ? known / accepted : null,
        },
      ];
    }),
  );
}

export function buildDietAccounting(input, trust) {
  const diet = input.diet_accounting;
  const manifest = diet?.manifest;
  const trusted = unique(trust?.evidence, (item) => item.evidence_id);
  const sealed =
    manifest &&
    isTrusted(trusted, "cohort", {
      evidence_id: manifest.evidence_id,
      manifest,
      attempts: input.attempts,
      usage_reports: input.usage_reports ?? [],
      observations: input.observations ?? [],
    });
  const lineage = sealed ? verifyLineage(manifest) : null;
  if (!lineage) return { version: 1, status: "untrusted_or_invalid_cohort" };

  const cohort = [...lineage.plans.values()].map((plan) => ({
    plan_id: plan.id,
    decision_attempt_id: plan.decision_attempt_id,
  }));
  const sidecar = buildCodingEfficiencyUsage({ ...input, usage_accounting: { tasks: cohort } });
  const sessionRows = input.attempts.filter((attempt) => roles.includes(attempt.role));
  const reports = input.usage_reports ?? [];
  const entries = reports.flatMap((report) =>
    (report.entries ?? []).filter(
      (entry) => entry.kind !== "verification" && roles.includes(entry.role),
    ),
  );
  const sessions = unique(sessionRows, (row) => row.attempt_id);
  const ledger = unique(entries, (row) => row.attempt_id);
  const runtimes = unique(diet.runtime, (row) => row.attempt_id);
  if (
    !sessions ||
    !ledger ||
    !runtimes ||
    !Array.isArray(diet.turn_meter) ||
    !diet.turn_meter.every((row) => row && label(row.attempt_id))
  ) {
    return { version: 1, status: "ambiguous_attempt_inventory" };
  }

  const expected = Array.isArray(manifest.attempt_ids) ? manifest.attempt_ids : [];
  const inventory = new Set(expected);
  const observed = new Set([
    ...sessions.keys(),
    ...ledger.keys(),
    ...runtimes.keys(),
    ...diet.turn_meter.map((row) => row.attempt_id),
  ]);
  const inventoryComplete =
    manifest.inventory_complete === true &&
    expected.length === inventory.size &&
    inventory.size > 0 &&
    inventory.size === observed.size &&
    expected.every(label) &&
    [...observed].every((id) => inventory.has(id)) &&
    [...sessions.values()].every((attempt) => belongs(attempt, lineage)) &&
    reports.every((report) =>
      (report.entries ?? []).every((entry) => report.plan_id === entry.plan_id),
    );

  const context = {
    manifest,
    trusted,
    meter: groupBy(diet.turn_meter, (row) => row.attempt_id),
    owners: turnOwners(runtimes),
  };
  const rows = [...new Set([...inventory, ...observed])].sort().map((id) => {
    const session = sessions.get(id);
    return {
      attempt_id: id,
      role: session?.role ?? ledger.get(id)?.role ?? null,
      plan_id: session?.plan_id ?? null,
      success: session?.success ?? null,
      ...attemptUsage(session, ledger.get(id), runtimes.get(id), context),
    };
  });
  const decisions = sidecar.tasks.map((task) => {
    const plan = lineage.plans.get(task.plan_id);
    const decision = sessions.get(task.decision_attempt_id);
    return {
      ...task,
      accepted:
        decision?.role === "code" && belongs(decision, lineage) && decision.plan_id === plan.id
          ? task.accepted
          : null,
    };
  });
  const accepted = decisions.filter((task) => task.accepted === true).length;
  const outcomesKnown = decisions.every((task) => task.accepted !== null);
  const meteringReady =
    inventoryComplete &&
    label(manifest.token_basis) &&
    ["included_in_input", "separate_from_input"].includes(manifest.cached_input_semantics) &&
    roles.every((role) => rows.some((row) => row.role === role)) &&
    rows.every((row) => row.status === "verified");
  const ready = manifest.mode === "live" && meteringReady;
  const acceptedDenominator = outcomesKnown ? accepted : 0;
  const usage = totals(rows, ready, acceptedDenominator);
  return {
    version: 1,
    status: usage.total_tokens.per_accepted_task !== null ? "live_measurement" : "unavailable",
    mode: manifest.mode,
    inventory_complete: inventoryComplete,
    metering_ready: meteringReady,
    outcomes_known: outcomesKnown,
    accepted_tasks: accepted,
    decisions,
    rows,
    discovery_runs: lineage.budgets.size,
    role_settings: manifest.role_settings,
    token_basis: manifest.token_basis,
    usage,
    by_role: Object.fromEntries(
      roles.map((role) => [
        role,
        totals(
          rows.filter((row) => row.role === role),
          ready,
          acceptedDenominator,
        ),
      ]),
    ),
    verification: sidecar.groups.verification,
  };
}

if (process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href) {
  const [file, trustFile, extra] = process.argv.slice(2);
  if (!file || !trustFile || extra)
    throw new Error("Use coding-efficiency-diet.mjs EVIDENCE TRUST_MANIFEST");
  const [input, trust] = await Promise.all(
    [file, trustFile].map(async (path) => JSON.parse(await readFile(path, "utf8"))),
  );
  console.log(JSON.stringify(buildDietAccounting(input, trust), null, 2));
}
