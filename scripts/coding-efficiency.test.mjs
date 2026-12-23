import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import { mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { test } from "node:test";
import { fileURLToPath } from "node:url";

import { buildCodingEfficiency } from "./coding-efficiency.mjs";

const cli = fileURLToPath(new URL("../bin/whirlwind", import.meta.url));
const repo = "synthetic/widgets";
const at = (s) => "2026-01-01T00:00:" + String(s).padStart(2, "0") + "Z";
const identity = (tree) => ({
  repository: repo,
  base: "a".repeat(40),
  tree_sha256: tree.repeat(64),
});
const attempt = (id, fields) => ({
  attempt_id: id,
  plan_id: "widgets",
  plan_version: 1,
  role: "code",
  finished: true,
  success: true,
  started_at: at(0),
  finished_at: at(20),
  ...fields,
});
const check = (id, result, independent = true) => ({
  id,
  result,
  independent,
  evidence_id: id + "-" + result,
});
const usage = (total, fields) => ({
  role: "code",
  scope: "attempt",
  unit: "tokens",
  basis: "fixture-provider:model:v1",
  counter_id: "fixture-stream",
  total_tokens: total,
  ...fields,
});
const snapshot = (sequence, tree, result, fields) => ({
  sequence,
  identity: identity(tree),
  captured_at: at(sequence * 5),
  gates: [check("functional", result), check("regression", "pass")],
  ...fields,
});
const series = (id, snapshots, fields) => ({
  attempt_id: id,
  plan_id: "widgets",
  plan_version: 1,
  policy_sha256: "b".repeat(64),
  required_gates: ["functional", "regression"],
  history_complete: true,
  final_sequence: snapshots.at(-1)?.sequence,
  snapshots,
  ...fields,
});
const ledger = (id, total, fields) => ({
  attempt_id: id,
  plan_id: "widgets",
  plan_version: 1,
  role: "code",
  attempt_usage: { scope: "attempt", total_tokens: total },
  ...fields,
});
const result = (report, id) => report.attempts.find((row) => row.attempt_id === id);

function fixture() {
  const fail = snapshot(1, "a", "fail");
  const first = snapshot(2, "b", "pass", {
    usage: usage(100, { input_tokens: 60 }),
    held_out: [check("rounding", "fail")],
  });
  const better = snapshot(3, "c", "pass", {
    usage: usage(150, { input_tokens: 90, output_tokens: 30 }),
    held_out: [check("rounding", "pass")],
    acceptance: { accepted: true, evidence_id: "operator-accepts-c" },
  });
  const worse = snapshot(3, "d", "fail", {
    acceptance: { accepted: false, evidence_id: "operator-rejects-d" },
  });
  const finishedLedger = ledger("improved", 160, {
    reported_usage: { scope: "session", total_tokens: 1200 },
  });
  return {
    version: 1,
    attempts: [
      attempt("improved"),
      attempt("improved", { summary: "metadata replay" }),
      attempt("regressed", { success: false }),
      attempt("unchanged"),
      attempt("failed", { success: false }),
      attempt("unfinished", { finished: false }),
      attempt("sparse"),
      attempt("legacy"),
      attempt("conflict"),
      attempt("review", { role: "review" }),
    ],
    observations: [
      series("improved", [better, first, fail, first], {
        final_sequence: 3,
        held_out_cases: ["rounding"],
      }),
      series("regressed", [fail, first, worse]),
      series("unchanged", [snapshot(1, "e", "pass", { usage: usage(0) })]),
      series("failed", [fail]),
      series("unfinished", [fail, first]),
      series("sparse", [first, better], { history_complete: false }),
      series("conflict", [fail, { ...fail, identity: identity("e") }, first]),
    ],
    usage_reports: [
      {
        plan_id: "widgets",
        entries: [
          finishedLedger,
          finishedLedger,
          ledger("unfinished", 999),
          ledger("unchanged", 0),
          ledger("legacy", null, {
            attempt_usage: null,
            reported_usage: { scope: "session", total_tokens: 999 },
          }),
          ledger("review", 500, { role: "review" }),
        ],
      },
    ],
    evaluation_report: {
      results: [{ id: "widgets", verified: true, observed_decision: "accepted" }],
    },
  };
}

test("launcher reports a paired replay and keeps incomplete records in denominators", () => {
  const dir = mkdtempSync(join(tmpdir(), "coding-efficiency-"));
  try {
    const file = join(dir, "evidence.json");
    writeFileSync(file, JSON.stringify(fixture()));
    const run = spawnSync(process.execPath, [cli, "eval", "coding-efficiency", "evidence.json"], {
      cwd: dir,
      encoding: "utf8",
    });
    assert.equal(run.status, 0, run.stderr);
    assert.equal(run.stderr, "");
    const report = JSON.parse(run.stdout);
    assert.equal(report.summary.attempts, 8);
    assert.equal(report.summary.paired_attempts, 3);
    assert.deepEqual(report, buildCodingEfficiency(fixture()));
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

test("snapshot, lag, outcome and spend retain independent evidence coverage", () => {
  const report = buildCodingEfficiency(fixture());
  const { summary } = report;
  assert.deepEqual(summary.attempt_status, { failed: 2, unfinished: 1, succeeded: 5 });
  assert.deepEqual(summary.history, {
    ambiguous: 1,
    no_passing_snapshot: 1,
    first_verified: 4,
    unavailable: 1,
    first_observed_only: 1,
  });
  assert.deepEqual(summary.first_verified, {
    yes: 4,
    no: 1,
    unknown: 3,
    total: 8,
    rate_among_known: 0.8,
  });
  assert.deepEqual(summary.final_verified, {
    yes: 3,
    no: 2,
    unknown: 3,
    total: 8,
    rate_among_known: 0.6,
  });
  assert.deepEqual(summary.final_accepted, {
    yes: 2,
    no: 1,
    unknown: 5,
    total: 8,
    rate_among_known: 2 / 3,
  });
  assert.deepEqual(summary.quality, {
    improved_held_out: 1,
    regressed_required_gate: 1,
    same_snapshot: 1,
  });
  assert.deepEqual(summary.snapshot_lag_ms, { measured: 3, total: 3, median: 5000 });
  assert.deepEqual(summary.termination_lag_ms, { measured: 3, total: 3, median: 10000 });
  assert.deepEqual(summary.coding_usage_delta_by_basis[0].metrics, {
    total_tokens: { measured: 2, total: 3, median: 25 },
    input_tokens: { measured: 1, total: 3, median: 30 },
    output_tokens: { measured: 0, total: 3, median: null },
  });
  const improved = result(report, "improved");
  assert.deepEqual(improved.first_observed_passing.identity, identity("b"));
  assert.deepEqual(improved.final.identity, identity("c"));
  assert.deepEqual(improved.final.gate_evidence_ids, ["functional-pass", "regression-pass"]);
  assert.deepEqual(improved.coding_attempt_usage, { total_tokens: 160 });
  assert.deepEqual(improved.coding_usage_delta.delta, { total_tokens: 50, input_tokens: 30 });
  assert.equal(result(report, "unchanged").coding_usage_delta.delta.total_tokens, 0);
  assert.equal(result(report, "unfinished").final, null);
  assert.equal(result(report, "unfinished").coding_attempt_usage, null);
  assert.equal(result(report, "legacy").coding_attempt_usage, null);
  assert.equal(result(report, "legacy").final, null);
  assert.equal(result(report, "sparse").comparison, undefined);
  assert.equal(result(report, "review"), undefined);
  assert.deepEqual(report.task_context, [
    { plan_id: "widgets", task_verified: true, task_accepted: true },
  ]);
});

test("partial, self-reported, flaky and mismatched observations cannot prove first passage", () => {
  const first = snapshot(1, "a", "pass");
  const final = snapshot(2, "b", "pass");
  for (const prefix of [
    [snapshot(1, "a", "pass", { gates: [check("functional", "pass", false)] })],
    [
      snapshot(1, "a", "pass", {
        gates: [check("functional", "pass"), check("functional", "fail")],
      }),
    ],
    [],
  ]) {
    const report = buildCodingEfficiency({
      version: 1,
      attempts: [attempt("x")],
      observations: [series("x", [...prefix, final])],
    });
    assert.equal(result(report, "x").history, "first_observed_only");
    assert.equal(result(report, "x").final.verified, true);
  }
  const conflicting = series("x", [first, snapshot(2, "a", "fail")]);
  const stale = series("x", [first, final], { plan_version: 2 });
  const wrongBase = series("x", [
    first,
    { ...final, identity: { ...final.identity, base: "b".repeat(40) } },
  ]);
  const missingFinal = series("x", [first, final], { final_sequence: 1 });
  const one = (observation) =>
    result(
      buildCodingEfficiency({
        version: 1,
        attempts: [attempt("x")],
        observations: [observation],
      }),
      "x",
    );
  assert.equal(one(conflicting).final.verified, null);
  assert.equal(one(stale).history, "ambiguous");
  assert.equal(one(wrongBase).comparison, "incompatible_revision");
  assert.equal(one(missingFinal).final, null);
});

test("retries, inconsistent ledger entries, counter reset and scope changes preserve unknown", () => {
  const first = snapshot(1, "a", "pass", { usage: usage(100, { input_tokens: 60 }) });
  const run = (lastUsage, lastFields) =>
    buildCodingEfficiency({
      version: 1,
      attempts: [attempt("x"), attempt("failed-retry", { success: false })],
      observations: [
        series("x", [first, snapshot(2, "b", "pass", { usage: lastUsage, ...lastFields })]),
      ],
      usage_reports: [
        {
          plan_id: "widgets",
          entries: [
            ledger("x", 200),
            ledger("x", 211),
            ledger("failed-retry", 50, {
              reported_usage: { scope: "session", total_tokens: 1000 },
            }),
          ],
        },
      ],
    });
  for (const other of [
    usage(200, { scope: "session" }),
    usage(200, { role: "review" }),
    usage(200, { unit: "cents" }),
    usage(200, { basis: "other" }),
    usage(200, { counter_id: "reset" }),
    usage(75),
    usage(null),
    usage(Number.MAX_SAFE_INTEGER + 1),
  ]) {
    const report = run(other);
    assert.equal(report.summary.attempts, 2);
    assert.equal(result(report, "x").coding_attempt_usage, null);
    assert.equal(result(report, "failed-retry").coding_attempt_usage.total_tokens, 50);
    assert.equal(result(report, "x").coding_usage_delta, null);
    assert.equal(report.summary.coding_usage_delta_coverage.measured, 0);
  }
  assert.equal(result(run(usage(200), { captured_at: at(2) }), "x").snapshot_lag_ms, null);
  assert.equal(result(run(usage(200), { captured_at: at(21) }), "x").termination_lag_ms, null);
});

test("launcher accepts stdin and rejects unknown versions and missing arguments", () => {
  const run = (args, input) =>
    spawnSync(process.execPath, [cli, "eval", "coding-efficiency", ...args], {
      input,
      encoding: "utf8",
    });
  const output = run(["-"], '{"version":1,"attempts":[]}');
  assert.equal(output.status, 0, output.stderr);
  assert.equal(JSON.parse(output.stdout).summary.final_verified.rate_among_known, null);
  const bad = run(["-"], '{"version":2,"attempts":[]}');
  assert.equal(bad.status, 1);
  assert.match(bad.stderr, /requires version 1/);
  assert.equal(bad.stdout, "");
  assert.match(run([], "").stderr, /Use eval coding-efficiency FILE/);
});

test("launcher evaluates repeated snapshots without newer Node collection methods", () => {
  const input = fixture();
  input.attempts.push(attempt("repeated-tree"));
  input.observations.push(
    series("repeated-tree", [snapshot(1, "a", "pass"), snapshot(2, "a", "fail")]),
  );
  const preload = `
    delete Map.groupBy;
    Object.defineProperty(Object.getPrototypeOf([].keys()), "filter", { value: undefined });
    require(process.argv[1]);
  `;
  const run = spawnSync(process.execPath, ["-e", preload, cli, "eval", "coding-efficiency", "-"], {
    input: JSON.stringify(input),
    encoding: "utf8",
  });
  assert.equal(run.status, 0, run.stderr);
  assert.equal(run.stderr, "");
  const report = JSON.parse(run.stdout);
  assert.deepEqual(report, buildCodingEfficiency(input));
  assert.equal(result(report, "repeated-tree").final.verified, null);
  assert.equal(report.summary.coding_usage_delta_by_basis[0].metrics.total_tokens.median, 25);
});

test("held-out changes require complete independent evidence on both snapshots", () => {
  const cases = ["rounding", "empty-list"];
  const first = snapshot(1, "a", "pass", {
    held_out: [check("rounding", "fail"), check("empty-list", "pass")],
  });
  const quality = (rounding, empty) => {
    const final = snapshot(2, "b", "pass", {
      held_out: [check("rounding", rounding), empty],
    });
    return result(
      buildCodingEfficiency({
        version: 1,
        attempts: [attempt("x")],
        observations: [series("x", [first, final], { held_out_cases: cases })],
      }),
      "x",
    ).quality;
  };
  assert.equal(quality("pass", check("empty-list", "fail")), "mixed_held_out");
  assert.equal(quality("fail", check("empty-list", "fail")), "regressed_held_out");
  assert.equal(quality("fail", check("empty-list", "pass")), "both_verified_same_held_out");
  assert.equal(quality("pass", check("empty-list", "pass", false)), "both_verified");
});

test("post-review observations alone cannot establish the earlier passing candidate", () => {
  const id = "subtotal-rounding";
  const early = snapshot(2, "b", "pass", {
    held_out: [check("fractional-subtotal", "pass")],
    usage: usage(90),
  });
  const reviewed = snapshot(3, "c", "pass", {
    held_out: [check("fractional-subtotal", "fail")],
  });
  const final = snapshot(4, "d", "pass", {
    held_out: [check("fractional-subtotal", "fail")],
  });
  const input = (snapshots, history_complete) => ({
    version: 1,
    attempts: [attempt(id)],
    observations: [
      series(id, snapshots, { history_complete, held_out_cases: ["fractional-subtotal"] }),
    ],
    usage_reports: [{ plan_id: "widgets", entries: [ledger(id, 150)] }],
  });
  const replay = (bundle) => {
    const run = spawnSync(process.execPath, [cli, "eval", "coding-efficiency", "-"], {
      input: JSON.stringify(bundle),
      encoding: "utf8",
    });
    assert.equal(run.status, 0, run.stderr);
    const report = JSON.parse(run.stdout);
    assert.deepEqual(report, buildCodingEfficiency(bundle));
    return report;
  };

  const sparse = replay(input([reviewed, final], false));
  const observed = result(sparse, id);
  assert.equal(observed.history, "first_observed_only");
  assert.deepEqual(observed.first_observed_passing.identity, reviewed.identity);
  assert.deepEqual(observed.final.identity, final.identity);
  assert.equal(observed.final.verified, true);
  assert.equal(observed.comparison, undefined);
  assert.equal(observed.quality, undefined);
  assert.equal(observed.snapshot_lag_ms, undefined);
  assert.equal(observed.coding_usage_delta, undefined);
  assert.deepEqual(observed.coding_attempt_usage, { total_tokens: 150 });
  assert.equal(sparse.summary.paired_attempts, 0);

  const complete = replay(
    input([snapshot(1, "a", "fail"), early, reviewed, { ...final, usage: usage(130) }], true),
  );
  const paired = result(complete, id);
  assert.equal(paired.history, "first_verified");
  assert.deepEqual(paired.first_observed_passing.identity, early.identity);
  assert.deepEqual(paired.final.identity, final.identity);
  assert.equal(paired.final.verified, true);
  assert.equal(paired.comparison, "paired");
  assert.equal(paired.quality, "regressed_held_out");
  assert.equal(paired.snapshot_lag_ms, 10000);
  assert.deepEqual(paired.coding_usage_delta.delta, { total_tokens: 40 });
  assert.equal(complete.summary.paired_attempts, 1);
});
