# Five-role Diet usage accounting

Run the opt-in report with Node 24 from the source checkout, with the Coding
usage sidecar applied. This command reads two local files and does not start
Whirlwind, send a provider request, or alter settings or approvals.

~~~sh
node scripts/coding-efficiency-diet.mjs evidence.json operator-trust.json
~~~

Run it once per enrolled arm. Compare the primary
`usage.total_tokens.per_accepted_task` only when both arms have
`status: "live_measurement"` and the same declared basis, role settings,
approved task cohort and pinned comparison protocol. The command reports
provider usage for Ideate, Plan, Coding, Review and Finalizer. Verification
stays separate. It uses the existing Coding sidecar for independent acceptance
on exact candidates. An `offline_fixture` run can demonstrate reconciliation
but cannot emit a live rate. The existing two evaluator entry points and formats
remain available.

## Evidence and trust

Extend the version-1 evidence bundle with `diet_accounting`:

| Field | Content |
| --- | --- |
| `manifest` | An `evidence_id`, `mode` (`live` or `offline_fixture`), common `token_basis`, `cached_input_semantics`, `inventory_complete`, and the exact enrolled `attempt_ids`. Supply `role_settings[role]` as `{model, effort: "medium", tier: "standard"}` and `role_providers[role]` as the allowed explicit ACP provider IDs. |
| `manifest.plans` | Approved plan records with `id`, `project_id`, positive `plan_version`, the frozen `plan_document` approval fields and `plan.approval` evidence at that exact revision, the full `operation_ids` list for that revision, and `decision_attempt_id` for the existing independently observed final acceptance or rejection. For a discovered idea include `idea_id`, `ideation_run_id`, and the durable `selection` authorization. |
| `manifest.ideas` | Retained idea records with `idea_id`, `project_id`, `run_id`, and `plan_id` for enrolled approved plans. Include unapproved ideas without a `plan_id`. |
| `manifest.discoveries` | One record per enrolled discovery run, containing `run_id`, `project_id`, `operation_id`, and the exact ledger `budget_plan_id`. Include runs that produced no approved plan. Link by durable records. A shared run with several plans still has one budget owner. |
| `runtime` | One trusted ACP runtime attestation per attempt. Include `evidence_id`, `transport: "acp"`, requested and observed `{model, effort, tier}`, the binding fields below, and a complete `turns` array of `{thread_id, turn_id, observed}`. Each turn must carry the same affirmatively observed settings. |
| `turn_meter` | One trusted record per distinct turn, with `evidence_id`, the binding fields, exact `thread_id` and `turn_id`, `scope: "turn"`, `token_basis` and independently settled `tokens`. |

The plan document hash, approved hash, and approval document hash must match. The approval and document must identify the enrolled version. The task-level `approved` flag represents finalization and does not prove this plan approval.

The binding fields are `attempt_id`, `plan_id`, `plan_version`, `project_id`,
`operation_id`, `role`, `provider`, and ACP `session_id`. Discovery uses
version zero, which the Go ledger may omit. Export the original requested and
resolved model, thinking, and transport fields in the v1 attempts, and the
original normalized `attempt_usage` values. Never reconstruct missing values
from Go task-report scalar defaults. Account for every failed retry in the
enrolled attempt inventory. A failed attempt without trustworthy settled usage
leaves the live numerator unavailable.

The operator owns `operator-trust.json`, out of reach of the evaluated agents.
Each of its `evidence` entries is `{evidence_id, kind, sha256}`. Supported kinds
are `cohort`, `acp_runtime`, and `turn_meter`. The digest for a `cohort` entry
covers `{evidence_id, manifest, attempts, usage_reports, observations}`, with
omitted report or observation arrays represented by empty arrays. The other
digests cover each full exported record. Use the module's `evidenceDigest`
function, which recursively sorts object keys and hashes UTF-8 JSON. Only trust
an extract after checking it against independently retained authoritative
source evidence. A digest protects the binding after approval. It cannot make
an agent-supplied statement or test fixture authoritative. Keep the raw
attestations and proof of cohort selection private with the operator.

The runtime source must affirmatively bind the backend thread and turn to the
actual ACP session and verify the model, effort and Standard tier. The evaluator
does not infer a backend ID from an ACP ID, accept missing IDs, or send a
service-tier selection request. A recorded desired tier, status banner, or
assumed provider default is insufficient. If a future adapter uses another
documented identity format, its trusted collector must demonstrate and export
the equivalent explicit association.

Normalize cumulative readings in the trusted collector only when the exact
opening baseline and terminal boundary identify the same meter and epoch.
Submit **turn deltas**. Repeated identical rows are idempotent. Ambiguous
identities, another attempt claiming the same turn, incompatible basis, or
a counter disagreement make the affected attempt unavailable. The normalized
attempt ledger is the cross-check for input, cached input, output and total.
An explicit trusted cache-write turn delta can supplement that missing ledger
field. An omitted or null cache-write value remains unknown even if a task
summary carries zero. Keep cache metrics separate from input. The evaluator
does not infer uncached input or money.

The live report can use only complete per-metric totals across the enrolled
attempts. No denominator is emitted when an enrolled task's independent
decision is unknown or there are no accepted tasks. Each
`by_role[role][metric].per_accepted_task` divides that role's complete usage
by the same number of independently accepted workflow tasks as the five-role
total. Acceptance is measured only at the workflow level. The value stays
null when the role's counter is incomplete or the shared denominator is
unavailable. Review and Finalizer provider charges enter the same five-role
numerator as the other roles.
Discovery spend enters once per settled attempt regardless of how many
approved plans it yielded, including zero. The current Whirlwind ACP path does
not itself expose all required attestations. Its unaugmented offline ledger
therefore remains unavailable for this live comparison.
