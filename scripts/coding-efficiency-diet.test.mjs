import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import { mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import test from "node:test";
import { fileURLToPath } from "node:url";
import { buildDietAccounting, evidenceDigest } from "./coding-efficiency-diet.mjs";

const roles = ["ideate", "plan", "code", "review", "finalizer"];
const settings = { model: "fixture-model", effort: "medium", tier: "standard" };

function fixture() {
  const input = {
    version: 1,
    attempts: [],
    observations: [],
    usage_reports: [],
    diet_accounting: {
      manifest: {
        evidence_id: "cohort-fixture",
        mode: "offline_fixture",
        token_basis: "fixture-v1",
        cached_input_semantics: "included_in_input",
        inventory_complete: true,
        role_settings: Object.fromEntries(roles.map((role) => [role, settings])),
        role_providers: Object.fromEntries(roles.map((role) => [role, ["fixture-provider"]])),
        plans: ["first", "second"].map((id) => ({
          id,
          project_id: "project",
          plan_version: 1,
          plan_document: {
            plan_version: 1,
            hash: "d".repeat(64),
            approved_hash: "d".repeat(64),
            policy_hash: "e".repeat(64),
            approved_at: "2026-12-02T00:00:00Z",
          },
          plan: {
            approval: {
              plan_version: 1,
              document_hash: "d".repeat(64),
              configuration_hash: "f".repeat(64),
            },
          },
          operation_ids: ["approved-" + id],
          idea_id: "idea-" + id,
          ideation_run_id: "shared",
          selection: {
            candidate_id: "idea-" + id,
            candidate_version: 1,
            selected_at: "2026-12-02T00:00:00Z",
          },
          decision_attempt_id: "code-" + id,
        })),
        ideas: [
          { idea_id: "idea-first", plan_id: "first", run_id: "shared", project_id: "project" },
          { idea_id: "idea-second", plan_id: "second", run_id: "shared", project_id: "project" },
          { idea_id: "unapproved", run_id: "spent-without-plan", project_id: "project" },
        ],
        discoveries: ["shared", "spent-without-plan"].map((id) => ({
          run_id: id,
          project_id: "project",
          operation_id: "operation-" + id,
          budget_plan_id: "ideate:project:" + id,
        })),
        attempt_ids: [],
      },
      runtime: [],
      turn_meter: [],
    },
  };
  const { manifest, runtime, turn_meter: meter } = input.diet_accounting;
  function add(id, role, plan, operation, total, success = true) {
    const bound = {
      attempt_id: id,
      role,
      plan_id: plan,
      plan_version: role === "ideate" ? 0 : 1,
      project_id: "project",
      operation_id: operation,
      session_id: "session-" + id,
      provider: "fixture-provider",
    };
    const tokens = { total_tokens: total, input_tokens: total, output_tokens: 0, cached_tokens: 0 };
    const thinking = { config_id: "fixture-effort", value: "medium" };
    manifest.attempt_ids.push(id);
    input.attempts.push({
      ...bound,
      transport: "acp",
      finished: true,
      success,
      model: settings.model,
      resolved_model: settings.model,
      thinking,
      effective_thinking: thinking,
    });
    let report = input.usage_reports.find((row) => row.plan_id === plan);
    if (!report) {
      report = { plan_id: plan, cache_write_tokens: 0, entries: [] };
      input.usage_reports.push(report);
    }
    report.entries.push({
      ...bound,
      transport: "acp",
      model: settings.model,
      attempt_usage: {
        ...tokens,
        scope: "attempt",
        source: "fixture",
        completeness: "reported_complete",
        cached_input_semantics: "included_in_input",
      },
    });
    const turn = { thread_id: "thread-" + id, turn_id: "turn-" + id };
    runtime.push({
      ...bound,
      evidence_id: "runtime-" + id,
      transport: "acp",
      requested: { ...settings },
      observed: { ...settings },
      turns: [{ ...turn, observed: { ...settings } }],
    });
    meter.push({
      ...bound,
      ...turn,
      evidence_id: "meter-" + id,
      scope: "turn",
      token_basis: manifest.token_basis,
      tokens: { ...tokens, cache_write_tokens: 0 },
    });
  }

  add("shared-discovery", "ideate", "ideate:project:shared", "operation-shared", 20);
  add(
    "no-result-discovery",
    "ideate",
    "ideate:project:spent-without-plan",
    "operation-spent-without-plan",
    8,
  );
  add("plan-first", "plan", "first", "approved-first", 5);
  add("code-failed-retry", "code", "first", "approved-first", 7, false);
  add("code-first", "code", "first", "approved-first", 9);
  add("code-second", "code", "second", "approved-second", 11);
  add("review-first", "review", "first", "approved-first", 6);
  add("finalizer-first", "finalizer", "first", "approved-first", 4);
  for (const plan of manifest.plans) {
    input.observations.push({
      attempt_id: plan.decision_attempt_id,
      plan_id: plan.id,
      plan_version: 1,
      policy_sha256: "a".repeat(64),
      required_gates: ["public"],
      held_out_cases: ["hidden"],
      final_sequence: 1,
      snapshots: [
        {
          sequence: 1,
          identity: { repository: "fixture", base: "b".repeat(40), tree_sha256: "c".repeat(64) },
          gates: [{ id: "public", independent: true, result: "pass", evidence_id: "g" }],
          held_out: [{ id: "hidden", independent: true, result: "pass", evidence_id: "h" }],
          acceptance: { accepted: true, independent: true, evidence_id: "accepted-" + plan.id },
        },
      ],
    });
  }
  return input;
}

function trustFixture(input) {
  const { manifest, runtime, turn_meter: meter } = input.diet_accounting;
  const cohort = {
    evidence_id: manifest.evidence_id,
    manifest,
    attempts: input.attempts,
    usage_reports: input.usage_reports ?? [],
    observations: input.observations ?? [],
  };
  const seal = (kind, record) => ({
    kind,
    evidence_id: record.evidence_id,
    sha256: evidenceDigest(record),
  });
  return {
    evidence: [
      seal("cohort", cohort),
      ...runtime.map((row) => seal("acp_runtime", row)),
      ...meter.map((row) => seal("turn_meter", row)),
    ],
  };
}

const evaluate = (input) => buildDietAccounting(input, trustFixture(input));
const row = (report, id) => report.rows.find((item) => item.attempt_id === id);

const roleContributions = (report) =>
  roles.map((role) => report.by_role[role].total_tokens.per_accepted_task);

test("standalone evaluator accounts for turn usage without Map.groupBy", (t) => {
  const dir = mkdtempSync(join(tmpdir(), "coding-efficiency-diet-"));
  t.after(() => rmSync(dir, { recursive: true, force: true }));
  const evidencePath = join(dir, "evidence.json");
  const trustPath = join(dir, "trust.json");
  const input = fixture();
  writeFileSync(evidencePath, JSON.stringify(input));
  writeFileSync(trustPath, JSON.stringify(trustFixture(input)));
  const script = fileURLToPath(new URL("./coding-efficiency-diet.mjs", import.meta.url));
  const preload = "data:text/javascript," + encodeURIComponent("delete Map.groupBy;");
  const run = spawnSync(process.execPath, ["--import", preload, script, evidencePath, trustPath], {
    encoding: "utf8",
  });
  assert.equal(run.status, 0, run.stderr);
  const report = JSON.parse(run.stdout);
  assert.deepEqual(report, evaluate(input));
  assert.equal(report.usage.total_tokens.known_subtotal, 70);
});

test("shared and unproductive discovery each charge once and failed Coding spend stays in the total", () => {
  const input = fixture();
  const report = evaluate(input);
  assert.equal(report.metering_ready, true);
  assert.equal(report.status, "unavailable");
  assert.equal(report.discovery_runs, 2);
  assert.equal(report.accepted_tasks, 2);
  assert.equal(report.by_role.ideate.total_tokens.known_subtotal, 28);
  assert.equal(report.usage.total_tokens.known_subtotal, 70);
  assert.equal(row(report, "code-failed-retry").success, false);
  assert.equal(row(report, "code-failed-retry").tokens.total_tokens, 7);
  assert.equal(report.usage.total_tokens.per_accepted_task, null);
  assert.deepEqual(
    roleContributions(report),
    roles.map(() => null),
  );
  // Only exercise the live report mechanics in a synthetic fixture; no proof outside this test.
  input.diet_accounting.manifest.mode = "live";
  const live = evaluate(input);
  const contributions = roleContributions(live);
  assert.deepEqual(contributions, [14, 2.5, 13.5, 3, 2]);
  assert.equal(live.usage.total_tokens.per_accepted_task, 35);
  assert.equal(
    contributions.reduce((sum, value) => sum + value, 0),
    live.usage.total_tokens.per_accepted_task,
  );
});

test("role contributions stay unknown when a workflow outcome is unknown or no task is accepted", () => {
  const input = fixture();
  input.diet_accounting.manifest.mode = "live";
  const firstDecision = input.observations[0].snapshots[0].acceptance;
  firstDecision.independent = false;
  const partial = evaluate(input);
  assert.equal(partial.metering_ready, true);
  assert.equal(partial.outcomes_known, false);
  assert.equal(partial.accepted_tasks, 1);
  assert.equal(partial.usage.total_tokens.per_accepted_task, null);
  assert.deepEqual(
    roleContributions(partial),
    roles.map(() => null),
  );

  firstDecision.independent = true;
  for (const observation of input.observations) {
    observation.snapshots[0].acceptance.accepted = false;
  }
  const rejected = evaluate(input);
  assert.equal(rejected.metering_ready, true);
  assert.equal(rejected.outcomes_known, true);
  assert.equal(rejected.accepted_tasks, 0);
  assert.equal(rejected.usage.total_tokens.per_accepted_task, null);
  assert.deepEqual(
    roleContributions(rejected),
    roles.map(() => null),
  );
});

test("missing or wrong attempt, session, thread, or turn identity cannot contribute to a live ratio", () => {
  for (const change of [
    (row) => delete row.session_id,
    (row) => {
      row.session_id = "wrong";
    },
    (row) => {
      row.thread_id = "wrong";
    },
    (row) => {
      row.turn_id = "wrong";
    },
    (row) => {
      row.plan_id = "wrong";
    },
    (row) => {
      row.attempt_id = "wrong";
    },
  ]) {
    const input = fixture();
    input.diet_accounting.manifest.mode = "live";
    change(input.diet_accounting.turn_meter[3]);
    const report = evaluate(input);
    assert.equal(row(report, "code-failed-retry").status, "unattributable_turn");
    assert.equal(report.usage.total_tokens.per_accepted_task, null);
  }
});

test("trusted turn meter preserves explicit cache-write zero and refuses to manufacture missing values", () => {
  const input = fixture();
  input.diet_accounting.manifest.mode = "live";
  assert.equal(evaluate(input).usage.cache_write_tokens.complete_total, 0);
  delete input.diet_accounting.turn_meter[0].tokens.cache_write_tokens;
  const report = evaluate(input);
  assert.equal(row(report, "shared-discovery").tokens.cache_write_tokens, null);
  assert.equal(report.usage.cache_write_tokens.complete_total, null);
  assert.equal(report.usage.cache_write_tokens.per_accepted_task, null);
  assert.equal(report.by_role.ideate.cache_write_tokens.per_accepted_task, null);
  assert.equal(report.by_role.code.cache_write_tokens.per_accepted_task, 0);
  assert.equal(report.usage.total_tokens.per_accepted_task, 35);
});

test("duplicate transport replays are idempotent; cross-attempt turn ownership and counter conflict fail closed", () => {
  const input = fixture();
  const { runtime, turn_meter: meter, manifest } = input.diet_accounting;
  manifest.mode = "live";
  meter.push(structuredClone(meter[0]));
  assert.equal(evaluate(input).usage.total_tokens.per_accepted_task, 35);

  runtime[1].turns = structuredClone(runtime[0].turns);
  Object.assign(meter[1], {
    thread_id: runtime[1].turns[0].thread_id,
    turn_id: runtime[1].turns[0].turn_id,
  });
  const ambiguous = evaluate(input);
  assert.equal(row(ambiguous, "shared-discovery").status, "unattributable_turn");
  assert.equal(row(ambiguous, "no-result-discovery").status, "unattributable_turn");
  assert.equal(ambiguous.usage.total_tokens.per_accepted_task, null);

  const conflict = fixture();
  conflict.diet_accounting.turn_meter[0].tokens.total_tokens += 1;
  assert.equal(row(evaluate(conflict), "shared-discovery").status, "counter_conflict");
});

test("Standard, model, effort, and an independently verified witness are affirmative requirements", () => {
  for (const change of [
    (r) => delete r.observed.tier,
    (r) => {
      r.observed.tier = "fast";
    },
    (r) => {
      r.observed.model = "wrong-model";
    },
    (r) => {
      r.observed.effort = "wrong-effort";
    },
    (r) => {
      r.transport = "native";
    },
  ]) {
    const input = fixture();
    input.diet_accounting.manifest.mode = "live";
    change(input.diet_accounting.runtime[0]);
    const report = evaluate(input);
    assert.equal(row(report, "shared-discovery").status, "unconfirmed_acp_settings");
    assert.equal(report.status, "unavailable");
  }
  const input = fixture();
  const trust = trustFixture(input);
  input.diet_accounting.runtime[0].turns[0].turn_id = "untrusted-edit";
  assert.equal(
    row(buildDietAccounting(input, trust), "shared-discovery").status,
    "unconfirmed_acp_settings",
  );
  delete input.observations[0].snapshots[0].acceptance.independent;
  assert.equal(buildDietAccounting(input, trust).status, "untrusted_or_invalid_cohort");
  assert.equal(evaluate(input).outcomes_known, false);
});

test("missing or mismatched approved idea provenance is unavailable; missing enrolled rows block the numerator", () => {
  const input = fixture();
  input.diet_accounting.manifest.plans[1].ideation_run_id = "spent-without-plan";
  assert.equal(evaluate(input).status, "untrusted_or_invalid_cohort");
  const wrongApproval = fixture();
  wrongApproval.diet_accounting.manifest.plans[0].approved = true;
  wrongApproval.diet_accounting.manifest.plans[0].plan.approval.document_hash = "0".repeat(64);
  assert.equal(evaluate(wrongApproval).status, "untrusted_or_invalid_cohort");
  const missing = fixture();
  missing.diet_accounting.manifest.mode = "live";
  missing.diet_accounting.manifest.attempt_ids.push("metered-but-not-exported");
  const report = evaluate(missing);
  assert.equal(report.inventory_complete, false);
  assert.equal(row(report, "metered-but-not-exported").status, "missing_evidence");
  assert.equal(report.usage.total_tokens.per_accepted_task, null);
});

test("a multi-turn attempt sums only unique trusted turn deltas and requires per-turn settings", () => {
  const input = fixture();
  const { runtime, turn_meter: meter, manifest } = input.diet_accounting;
  manifest.mode = "live";
  const secondTurn = { ...runtime[0].turns[0], turn_id: "second" };
  runtime[0].turns.push(secondTurn);
  const record = structuredClone(meter[0]);
  record.turn_id = secondTurn.turn_id;
  record.evidence_id = "second-turn";
  record.tokens.input_tokens = 9;
  record.tokens.total_tokens = 9;
  meter[0].tokens.input_tokens = 11;
  meter[0].tokens.total_tokens = 11;
  meter.push(record);
  assert.equal(evaluate(input).usage.total_tokens.per_accepted_task, 35);
  secondTurn.observed = { ...settings, effort: "low" };
  assert.equal(row(evaluate(input), "shared-discovery").status, "unattributable_turn");
});
