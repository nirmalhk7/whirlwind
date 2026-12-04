# Coding efficiency evaluation

Run the opt-in report with Node 24 from a source checkout or an extracted Whirlwind archive. The command reads the named JSON file or standard input and writes JSON to stdout. It does not read supervisor state, start a provider, run gates, or select a patch.

~~~sh
./bin/whirlwind eval coding-efficiency evidence.json
node --test scripts/coding-efficiency.test.mjs
~~~

Cim, Topcu, and Kandemir record distinct patches during coding runs, verify them out of band, and measure the steps between the earliest passing patch and termination. We order exact snapshots by capture sequence and report elapsed time where the timestamps support it. Our first-passing result depends on the recorded gate policy and completeness of the capture history. [Termination Lag, §§3.5–3.6 and 4.2](https://arxiv.org/abs/2611.14960)

Wang et al. show why passing tests and coverage can coexist with weak discrimination. The paired protocol below uses independent required checks plus separate held-out functional cases, with outcomes attached to the exact revisions tested. Set aside the held-out cases before observing the trajectories. [SpecEngineeringBench, §§2.1–2.2](https://arxiv.org/abs/2611.32973)

## Version 1 input

Assemble the input file from saved Whirlwind records and independently produced observations. Use the [supported local evidence inspection](persistence.md#local-evidence-inspection) to inspect session records and linked evidence through the dashboard or private command socket. The former HTTP routes below identify compatible JSON shapes. The shipped launcher does not serve those endpoints. Include only the fields needed for the report, use stable opaque IDs for evidence references, and preserve the original evidence separately.

| Input | Meaning |
| --- | --- |
| version | Required, equal to 1 |
| attempts | Required array of existing session records using attempt_id, plan_id, plan_version, role, finished, success, started_at and finished_at. Include failed and unfinished attempts to preserve denominators. Attempt IDs are unique within the bundle. |
| usage_reports | Optional array in the historical per-task usage report shape (former `GET /api/v1/execution_plans/{id}/usage`). The adapter reads Coding rows in entries and uses the ledger's normalized attempt_usage, scoped to the same attempt and plan version. |
| evaluation_report | Optional task evaluation report in the historical response shape (former `GET /api/v1/evaluation`). A Coding plan's observed_decision and positive verified flag appear in task_context. These task-level fields have no exact candidate attribution. |
| observations | Optional array described below. The absence of an observation leaves the Coding attempt in the report with unavailable snapshot history. |

The ledger in #103 already normalizes supported resumed session counters and persists them by attempt ID. This report consumes those attempt deltas for settled Coding attempts, preserves provided individual token values, and deduplicates replayed entries. A conflicting duplicate, absent value, or unsupported scope leaves the affected measurement unknown. A distinct retry is an attempt in its own right. Raw reported session totals, task-wide usage, estimated usage, and review or verification charges do not enter Coding totals. The ledger reflects the whole attempt. Snapshot-to-snapshot deltas use separate checkpoint measurements. [Whirlwind #103](https://github.com/nirmalhk7/whirlwind/issues/103)

An observation record has attempt_id, plan_id, plan_version, policy_sha256, required_gates, snapshots, and optional history_complete, final_sequence and held_out_cases.

- **Policy.** Freeze a nonempty list of required gate IDs. Put the SHA-256 of the versioned gate specification in policy_sha256. Gate IDs identify a particular check under that policy. Use the same environment, inputs and check versions on every candidate. Held-out case IDs are a separate list and should each identify a frozen test and expectation.
- **Snapshots.** An occurrence has a positive integer sequence, an optional UTC RFC 3339 captured_at, and an identity containing repository, the full Git base object ID in base, and tree_sha256. Hash the canonical complete candidate tree or an agreed canonical manifest that identifies its full content, including relevant modes and untracked additions. Keep the canonicalization and evidence with the export. The evaluator checks identity shape and matching. The observation producer is responsible for generating and verifying the digest and linking recording boundaries to the attempt. Record repeated occurrences of the same tree separately when their boundaries differ.
- **Gates and held-out cases.** Each snapshot's gates and optional held_out contain records with id, result (pass or fail), independent set to true, and evidence_id. Attach a result only after an independent evaluator has checked that exact occurrence using trusted checks. Reference that execution record with evidence_id. Missing, skipped, conflicted and self-reported results do not prove passage. A known required failure rules out passage even if other results are missing. Conflicting pass and fail evidence for a gate on the same exact tree makes that gate unknown for that tree.
- **Coverage and finish.** Set history_complete only when the export captured every candidate from the start of the attempt through the recorded observation window. Finding a first passing snapshot requires consecutive positions from 1 with determinate required-gate results through that snapshot. Use final_sequence only to name the explicitly retained final candidate of a finished attempt. It must be the last recorded position. An unfinished attempt can have a first verified snapshot and still lack a final candidate. In sparse history the report can show a first *observed* pass and a verified final candidate, with the primary pair unavailable.
- **Acceptance.** Add acceptance with accepted (boolean) and evidence_id only for an explicit acceptance decision bound to that exact snapshot. Provider exit, publication, and plan-level acceptance alone cannot supply this field.
- **Snapshot usage.** Optionally attach usage with role equal to code, scope equal to attempt, unit equal to tokens, a stable basis defining compatible provider/token accounting, and counter_id identifying the same attempt-local counter epoch. Supply cumulative total_tokens, input_tokens or output_tokens as individually observed nonnegative safe integers since the same attempt start. Include only amounts through the snapshot capture boundary. Resumed sessions require an independently verified attempt baseline first. Repeated cumulative values are subtracted once between endpoints. Missing, decreasing or incompatible counters stay unknown. Summaries keep unlike bases apart and do not add input to output to infer totals.

The pilot’s bounded post-review journal provides evidence for particular reviewed candidates. By itself it leaves earlier Coding snapshots unobserved and has no Coding usage measured at capture time. For a journal-only input, leave `history_complete` false and snapshot usage absent. Whole-attempt ledger usage can still be supplied separately. [Independent observation pilot #122](https://github.com/nirmalhk7/whirlwind/pull/122)

The report shows distinct statuses for first verified, first observed only, no passing snapshot, ambiguous and unavailable history. Each rate includes yes, no, unknown, and total Coding attempts, plus the rate among known outcomes. Each elapsed or token statistic includes its measured count and pair denominator. Snapshot lag runs from the first verified candidate's capture to final capture. Termination lag runs from first capture to attempt finish. These describe recorded wall time, including any waits. Millisecond resolution is used. Gate evidence can arrive later during replay, so neither time indicates when an online policy could have acted.

Quality compares the first verified and final candidates. A required failure is a regression. Distinct passing snapshots can improve, regress or trade off on the same complete held-out case list. When held-out evidence is partial, the report can still say both candidates verified. Equal identity indicates an unchanged snapshot. A failure to observe enough evidence leaves quality unavailable. Gate evidence IDs in the report point back to the exact observations.

## Paired replay and future live comparison

For a small offline replay, preregister six ordinary functional cases across several tasks, such as rounding a displayed subtotal, sorting with an empty input, and retaining a user preference across restart. Use a distinct held-out case set with assertions frozen independently. Validate discriminating cases on a known wrong synthetic revision and a known correct reference. Confirm results on repeat before freezing the suite. Keep held-out assertions away from the Coding agent and any selection policy. The checked-in synthetic replay covers report behavior and uses fixture results only.

For each task, retain the exact snapshots from one baseline attempt, including when the attempt fails or is interrupted. Pin the task revision, harness revision, model and resolved revision, configuration, thinking, resource budget, environment and test policy. Replay the same trusted required and held-out checks on each exact snapshot. Compare the first independently passing candidate and the retained final candidate within each attempt. Record both endpoint outcomes, elapsed time, evidence coverage and known Coding usage. Keep task-level human acceptance separate when it cannot be traced to an exact candidate. Record verifier time and usage separately where available so the Coding measurement cannot hide the evaluation overhead. Publish counts and paired changes alongside any medians. Report missing endpoints, test conflicts and unresolved outcomes explicitly. [Whirlwind #102](https://github.com/nirmalhk7/whirlwind/issues/102)

An eventual authorized live comparison should pair baseline and candidate arms on the same held-out tasks, model revision, budgets, test policy and environment. Randomize arm order, isolate each run's worktree and model context, and predeclare eligibility and the quality floor using verified and accepted rates. Count failures, unfinished attempts, retries and operator interventions in both arms. Compare time and Coding usage per attempt and per accepted task where measured. Record independent verifier and background overhead separately and disclose coverage for every cost metric. Retrospective selection can establish what was observed along an existing trajectory. Causal savings require the live paired comparison with the costs of observing and acting on gate evidence included.

## Offline attempt usage sidecar

From the source checkout, run `node scripts/coding-efficiency-usage.mjs evidence.json`
(or use `-` for stdin). It reads the same v1 evidence and leaves the existing
launcher report unchanged. It emits grouped rows and measured/total coverage
for Coding, Review, Finalizer, and verification. Reported costs remain on their
scoped rows. The Go usage schema has no currency field, so the sidecar does
not add cost values across rows. A verification row can come from a settled
ledger entry with kind `verification`, even without a provider session.

Use the original nested `entries[].attempt_usage` from the normalized ledger.
It keeps provider, model, transport, execution profile and retry context on
the entry, and source, completeness, accounting scope and cached-input
semantics on the usage value. Per-attempt Go counters are nullable pointers.
An explicit source-backed zero in that nested object is a measurement. Missing
or null counters, estimated usage, out-of-scope totals and scalar defaults in
task reports provide no measurement. Codex's current session-event adapter
populates cached input when reported but does not project cache-write usage
into its normalized ledger. To measure cache writes it needs a source-reported
counter, normalized and serialized as a nullable attempt delta, including
explicit zero when observed. Resumed sessions also need a compatible prior
counter baseline. No preflight cache counters are inferred from total zero.
The sidecar uses existing settled deltas once and never subtracts raw
cumulative counters or derives uncached input.

To enable Coding tokens per accepted task, add this operator-owned extension:

~~~json
{
  "usage_accounting": {
    "inventory_complete": true,
    "tasks": [
      { "plan_id": "opaque-task-1", "decision_attempt_id": "opaque-attempt-3" },
      { "plan_id": "opaque-task-2" }
    ]
  }
}
~~~

List the entire enrolled cohort once, including terminal failures, and attest
inventory completeness only after exporting every Coding attempt and retry.
The producer must reconcile against the run roster. The sidecar can detect
unrostered or unpaired records but cannot discover omitted source records.
Use the one authoritative task decision attempt, even when earlier retries
also have observations. Leave its ID absent when a decision is unavailable.
Set `acceptance.independent: true` on the designated exact final occurrence
only when the recorded decision is independent of the Coding attempt. Both
required and held-out lists must have complete, independent, nonconflicting
results on that occurrence. An acceptance also requires all those checks to
pass. A known rejection still requires the explicit independent decision.
Task-wide labels and passing checks alone cannot establish either decision.

The numerator includes all attributable Coding attempts in the cohort,
including failed retries and work on rejected tasks. Each metric independently
requires complete usage coverage, a safely representable sum, and compatible
provider, model, transport, source and cache semantics. Agreed cache semantics
describe the input counter; the cache metrics are reported separately. The
denominator counts unique explicitly accepted tasks and only permits a ratio
once every enrolled task has a known decision. Missing data or an empty
denominator yields null. Run separate bundles for separate experimental arms.

For the next metered comparison, freeze exact source excerpts per task and arm
before dispatch, including paths, byte ranges, ordering, prompt and excerpt
digests. Record pack identity and omitted content boundaries. Within each
repeat block, assign half the tasks control first and half candidate first
using a recorded random seed. If a block has odd size, alternate the extra
order across blocks. Keep hidden checks with the independent verifier.
