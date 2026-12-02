import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import test from "node:test";
import { fileURLToPath } from "node:url";
import { buildCodingEfficiencyUsage } from "./coding-efficiency-usage.mjs";

const attempt = (id, plan, role = "code") => ({
  attempt_id: id,
  plan_id: plan,
  plan_version: 1,
  role,
  finished: true,
  success: id !== "retry",
});

function ledger(session, usage = {}, context = {}) {
  const { attempt_id, plan_id, plan_version, role } = session;
  return {
    attempt_id,
    plan_id,
    plan_version,
    role,
    model: "model",
    provider: "provider",
    transport: "acp",
    execution_profile: "sandbox",
    attempt_usage: {
      scope: "attempt",
      source: "provider",
      completeness: "reported_complete",
      cached_input_semantics: "included_in_input",
      total_tokens: 9,
      input_tokens: 6,
      output_tokens: 3,
      cached_tokens: 0,
      cache_write_tokens: 0,
      ...usage,
    },
    ...context,
  };
}

function observation(session, accepted = true) {
  return {
    attempt_id: session.attempt_id,
    plan_id: session.plan_id,
    plan_version: session.plan_version,
    policy_sha256: "a".repeat(64),
    required_gates: ["test"],
    held_out_cases: ["hidden"],
    final_sequence: 1,
    snapshots: [
      {
        sequence: 1,
        identity: { repository: "fixture", base: "b".repeat(40), tree_sha256: "c".repeat(64) },
        gates: [{ id: "test", result: "pass", independent: true, evidence_id: "gate" }],
        held_out: [
          {
            id: "hidden",
            result: accepted ? "pass" : "fail",
            independent: true,
            evidence_id: "hidden",
          },
        ],
        acceptance: { accepted, independent: true, evidence_id: "decision" },
      },
    ],
  };
}

function fixture() {
  const retry = attempt("retry", "a");
  const fixed = attempt("fixed", "a");
  const rejected = attempt("rejected", "b");
  const review = attempt("review", "a", "review");
  const finalizer = attempt("finalizer", "a", "finalizer");
  const verify = attempt("verify", "a", "verify");
  const settled = ledger(
    fixed,
    { cached_tokens: 2 },
    {
      resumed: true,
      resumed_from_attempt_id: "retry",
      reported_usage: { scope: "session", total_tokens: 18, cached_tokens: 2 },
    },
  );
  return {
    version: 1,
    attempts: [retry, fixed, rejected, review, finalizer],
    observations: [observation(fixed), observation(rejected, false)],
    usage_reports: [
      {
        plan_id: "a",
        cached_tokens: 0,
        cache_write_tokens: 0,
        entries: [
          ledger(retry),
          settled,
          structuredClone(settled),
          ledger(review, { cost: 1 }),
          ledger(finalizer, { cost: 2 }),
          ledger(verify, { cost: 3 }, { kind: "verification" }),
        ],
      },
      { plan_id: "b", entries: [ledger(rejected)] },
    ],
    usage_accounting: {
      inventory_complete: true,
      tasks: [
        { plan_id: "a", decision_attempt_id: "fixed" },
        { plan_id: "b", decision_attempt_id: "rejected" },
      ],
    },
  };
}

test("usage keeps failed retries, deduplicates resumed ledger deltas and scopes other charges", () => {
  const { groups, coding_per_accepted_task: summary } = buildCodingEfficiencyUsage(fixture());
  assert.equal(summary.accepted, 1);
  assert.equal(summary.rejected, 1);
  assert.equal(summary.unknown, 0);
  assert.deepEqual(summary.metrics.total_tokens, { total: 27, per_accepted_task: 27 });
  assert.deepEqual(summary.metrics.cached_tokens, { total: 2, per_accepted_task: 2 });
  assert.deepEqual(summary.metrics.cache_write_tokens, { total: 0, per_accepted_task: 0 });
  assert.deepEqual(groups.code.coverage.cache_write_tokens, { measured: 3, total: 3 });
  assert.equal(
    groups.code.rows.find((row) => row.attempt_id === "fixed").context.resumed_from_attempt_id,
    "retry",
  );
  assert.equal(groups.review.rows[0].reported_cost, 1);
  assert.equal(groups.finalizer.rows[0].reported_cost, 2);
  assert.equal(groups.verification.rows[0].reported_cost, 3);
});

test("missing counters, cumulative usage and conflicting copies do not supply measurements", () => {
  const sample = fixture();
  const entries = sample.usage_reports[0].entries;
  delete entries[0].attempt_usage.cache_write_tokens;
  entries[1].reported_usage.cached_tokens = 100;
  entries[2].reported_usage.cached_tokens = 101;
  const result = buildCodingEfficiencyUsage(sample);
  assert.deepEqual(result.groups.code.coverage.cache_write_tokens, { measured: 2, total: 3 });
  assert.deepEqual(result.coding_per_accepted_task.metrics.cache_write_tokens, {
    total: null,
    per_accepted_task: null,
  });
  assert.equal(result.coding_per_accepted_task.metrics.cached_tokens.total, 2);
  for (const entry of entries.slice(1, 3)) entry.attempt_usage.scope = "session";
  assert.equal(buildCodingEfficiencyUsage(sample).groups.code.rows[0].tokens.cached_tokens, null);
  entries[1].attempt_usage.scope = "attempt";
  assert.equal(buildCodingEfficiencyUsage(sample).groups.code.rows[0].tokens.total_tokens, null);
});

test("self-reported, missing and conflicting hidden evidence keep task acceptance unknown", () => {
  for (const mutate of [
    (snapshot) => delete snapshot.acceptance.independent,
    (snapshot) => delete snapshot.held_out,
    (snapshot) => snapshot.held_out.push({ ...snapshot.held_out[0], result: "fail" }),
    (snapshot) => {
      snapshot.gates[0].independent = false;
    },
  ]) {
    const sample = fixture();
    mutate(sample.observations[0].snapshots[0]);
    sample.evaluation_report = { results: [{ id: "a", observed_decision: "accepted" }] };
    const { coding_per_accepted_task: summary } = buildCodingEfficiencyUsage(sample);
    assert.equal(summary.accepted, 0);
    assert.equal(summary.unknown, 1);
    assert.equal(summary.metrics.total_tokens.per_accepted_task, null);
  }
});

test("unrostered or missing attempts and incompatible accounting prevent full ratios", () => {
  const sample = fixture();
  sample.attempts.push(attempt("surprise", "hidden-plan"));
  assert.equal(
    buildCodingEfficiencyUsage(sample).coding_per_accepted_task.inventory_complete,
    false,
  );
  sample.attempts.pop();
  sample.attempts.splice(0, 1);
  assert.equal(
    buildCodingEfficiencyUsage(sample).coding_per_accepted_task.metrics.total_tokens.total,
    null,
  );
  sample.attempts.unshift(attempt("retry", "a"));
  sample.usage_reports[1].entries[0].attempt_usage.cached_input_semantics = "separate_from_input";
  const { groups, coding_per_accepted_task: summary } = buildCodingEfficiencyUsage(sample);
  assert.equal(groups.code.coverage.total_tokens.measured, 3);
  assert.equal(summary.compatible_basis, false);
  assert.equal(summary.metrics.total_tokens.per_accepted_task, null);
});

test("sidecar accepts stdin independently of the original v1 report and requires a roster for ratios", () => {
  const script = fileURLToPath(new URL("./coding-efficiency-usage.mjs", import.meta.url));
  const sample = fixture();
  delete sample.usage_accounting;
  const run = spawnSync(process.execPath, [script, "-"], {
    input: JSON.stringify(sample),
    encoding: "utf8",
  });
  assert.equal(run.status, 0, run.stderr);
  const report = JSON.parse(run.stdout);
  assert.equal(report.groups.code.coverage.cached_tokens.measured, 3);
  assert.equal(report.coding_per_accepted_task.metrics.cached_tokens.per_accepted_task, null);
});

test("multiple observed acceptances for one task still count the authoritative decision once", () => {
  const sample = fixture();
  const confirmation = attempt("confirmed", "a");
  sample.attempts.push(confirmation);
  sample.observations.push(observation(confirmation));
  sample.usage_reports[0].entries.push(ledger(confirmation));
  const result = buildCodingEfficiencyUsage(sample);
  assert.equal(result.coding_per_accepted_task.accepted, 1);
  assert.equal(result.coding_per_accepted_task.metrics.total_tokens.per_accepted_task, 36);

  sample.usage_accounting.tasks[0].decision_attempt_id = "confirmed";
  sample.observations.at(-1).snapshots[0].acceptance.independent = false;
  assert.equal(buildCodingEfficiencyUsage(sample).coding_per_accepted_task.unknown, 1);

  sample.usage_accounting.tasks.push({ plan_id: "a", decision_attempt_id: "confirmed" });
  assert.throws(() => buildCodingEfficiencyUsage(sample), /unique plan IDs/);
});

test("unsettled or estimated rows and preflight defaults cannot imply cache zero", () => {
  const sample = fixture();
  sample.attempts[0].finished = false;
  assert.equal(
    buildCodingEfficiencyUsage(sample).groups.code.rows.at(-1).tokens.cached_tokens,
    null,
  );
  sample.attempts[0].finished = true;
  const retry = sample.usage_reports[0].entries[0];
  retry.attempt_usage.completeness = "estimated";
  assert.equal(
    buildCodingEfficiencyUsage(sample).groups.code.rows.at(-1).tokens.cached_tokens,
    null,
  );
  retry.kind = "preflight";
  retry.attempt_usage = {
    scope: "attempt",
    source: "harness_preflight",
    completeness: "no_inference_started",
    total_tokens: 0,
  };
  const { groups, coding_per_accepted_task: summary } = buildCodingEfficiencyUsage(sample);
  assert.equal(groups.code.rows.at(-1).tokens.total_tokens, 0);
  assert.equal(groups.code.rows.at(-1).tokens.cached_tokens, null);
  assert.equal(summary.metrics.total_tokens.per_accepted_task, 18);
  assert.equal(summary.metrics.cached_tokens.per_accepted_task, null);
});
