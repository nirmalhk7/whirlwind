# Durable execution evidence

Whirlwind keeps workflow aggregates in SQLite `resources`, with version-checked
writes and ordered SSE events. A single current schema creates the physical
`projects`, `ideas`, and `plans` tables, plus supporting workflow/evidence tables.

## State compatibility and rollback

The directory identity marker `parity-v1.state` and SQLite's `PRAGMA user_version`
identify different layers. The supervisor requires the existing parity-v1
directory identity for a populated directory. Within it, this build supports:

| SQLite version | Behavior |
| --- | --- |
| 0, empty database | Create schema 1. |
| 0, recognized parity-v1 layout | Adopt as schema 1 in one transaction, preserving durable records. Read-only inspection leaves it at version 0. |
| 1, recognized parity-v1 layout | Reopen it, preserving durable records. |
| Other versions or unrecognized layouts | Refuse access in read-only preflight, preserving the database and committed WAL frames. |

The recognized layout has the parity-v1 physical `projects`, `ideas`, `plans`,
and `resources` column sets in their original order. There is no migration from
pre-parity or obsolete development layouts. Keep the original state and use its
compatible build in a separate data directory.

Keep record changes additive within a supported schema. Readers must accept old
payloads with absent optional fields, such as usage cost, and leave those values
unknown. Retain evidence IDs and bytes, usage and reservations, task waits,
scope, and approval identity. Existing evidence checks still govern whether work
may resume or requires explicit revalidation. An incompatible physical change
requires a new schema version and an explicit upgrade policy with frozen fixtures.

For rollback, stop the supervisor and use a pre-upgrade snapshot with the matching
older build in a separate data directory. The snapshot must include the database,
its directory identity, and the referenced files and paths the workflow needs.
A live SQLite database can have committed changes in its WAL. The upgrade fixture
uses a closed SQLite database with evidence held inside it. Use a consistent
snapshot for operator state and keep the candidate and prior state separate.
The fixture in `internal/store/testdata/compatibility/unversioned-parity-v1`
covers that database-only rollback boundary.

## Project, idea, and plan tables

- `projects` has exactly `project_id`, `project_name`, `project_path`, `status`,
  `timestamp`. Status is `draft`, `approved`, `error`, or `complete`.
- `ideas` has exactly `idea_id`, `project_id`, `run_id`, `idea_title`, `idea_type`,
  `what`, `why`, `where`, `how`, `status`, `timestamp`. Status is `draft`,
  `approved`, `in_process`, `error`, or `complete`. The database restricts
  `idea_type` to `expand`, `optimize`, `harden`, or `simplify`.
- `plans` has exactly `plan_id`, `idea_id`, `plan_path`, `status`, `timestamp`.
  Status is `draft`, `approved`, `error`, or `complete`. Each idea has at most
  one core plan; its required path is absolute and nonempty.

App-generated IDs contain canonical UUIDs prefixed with `project_`, `idea_`, or
`plan_`. Project and source-derived plan UUIDs remain deterministic for idempotent
registration and intake. Independent ideas and plans receive random UUIDs.
Creation timestamps use UTC RFC 3339 and remain unchanged by resource updates.

Operational metadata stays in versioned `resources` and linked evidence tables:
archive reasons, source claims, plan versions, approval hashes, execution stages,
waits and verification evidence do not add core columns. The resource kind
`execution_plans` still identifies orchestration records. Those records can exist
before Markdown publication; the core `plans` row appears only when a source idea
and verified document identity are available. Planner-attempt SQL status
`completed` remains separate from domain status `complete`.

A published draft still needs human approval. Approved active plans retain
`approved`; ordinary human pauses preserve `draft` or `approved`; terminal
failure is `error`; successful local finalization becomes `complete`. Projects
start `draft` until committed valid execution policy is confirmed, then become
`approved`; health errors become `error`. `complete` is reserved for explicit
human action. Unregistering removes active configuration while retaining a
project row needed by historical idea foreign keys.

Component history uses the existing `proposals.components` JSON array.
`proposal_components` and its lookup index are removed, including on reopen of a
database that still contains that derived copy. Component filters and counts
preserve whitespace normalization, per-proposal deduplication and project scope.
The proposal ledger and FTS index support durable history and evidence retrieval.
Generated draft publication checks the normalized fingerprint against project
history in the same transaction that accepts or rejects the candidate. A linked
human reconsideration consumes its authorization in that transaction.

## Attempts and inspection

Every new session record has an `attempt_id` equal to its resource ID. Inputs are
captured before the provider starts: rendered prompt (including supplied context
and handoff), execution policy, policy hash, provider configuration, configured
model/thinking, read-only mode, and context commit/index version. Native session
IDs remain separate from attempt IDs. Unit, operation, predecessor, and review
perspective links distinguish parallel work, retries, and specialist reviews.

Open **Run**, then **Inspect run**. The inspector lazily loads ordered events and
artifact content. It includes visible messages, tools and replies, bounded
terminal output, provider stderr, process exit, stop reasons, quota observations,
configuration, and ACP replay markers. Linked checks, review assessments, combined
reviews, checkpoints, questions, permissions, and decisions show which evidence
belongs to an attempt. The linked-record panel shows the latest 100 records;
the event timeline supports cursor pagination.

Detailed content is stored separately from resource/SSE snapshots. Session
summaries and connection-test previews are compact; complete bounded output is
available through artifact references. Artifact metadata includes original byte
count, retained byte count, SHA-256, content type, owner kind, and truncation.

## Limits and data handling

- Detailed payload budget: **25 MiB per attempt**.
- Per prompt/message/tool payload or check output: **1 MiB**.
- Per reviewed patch: **5 MiB**, within its owning attempt's budget.
- Provider stderr: drained continuously; first **1 MiB** retained across chunks.
- Connection-test preview: **4 KiB**, with output artifact reference and truncation flag.

Truncation is explicit. Compact identifiers/outcomes remain available after the
payload budget is exhausted, and essential workflow state continues to persist.
These are payload limits, not a total database-size limit: metadata, existing
repository indexes, and retained attempts also consume space. No automatic
pruning or historical deletion runs.

Credential-bearing protocol fields, environment maps, marked secret content,
credential CLI flags, and private thinking blocks are excluded from captured
structured evidence. Secret native questions are rejected; authentication stays
with the installed provider login/project environment. Unknown provider usage or
cost remains unknown. Codex session-cumulative token usage is labeled as such
and is not counted as attempt usage; Claude reports attempt usage separately.

## Recovery and atomicity

Database-only HTTP mutations commit resource changes, audit records, ordered
events, and replay receipts together. Asynchronous work starts only after its
operation and `202` receipt commit. Onboarding and embedding evaluation journal
synchronous external intent before execution. No agent or external command runs
inside a database transaction.

Attempt completion and metrics, unit progress and checkpoints, review/findings
and task transition, PR publication/task/notification, and final PR observations
commit as related bundles. Required evidence failures stop advancement, including
when a provider catches a tool callback error or also reports quota exhaustion.

At startup, after the exclusive server lock and child-process reaping, abandoned
attempts become `interrupted` with unknown success. Running operations fail with
`failure_kind: "interrupted"`; orphaned native questions/permissions are cancelled.
Answered questions, planner answers, worktrees, and checkpoints remain. Retained
native answers enter future attempt prompts as clarification, never authorization.
Old leases
expire while retaining fencing counters. Task dispatch resumes under fresh leases;
connectivity/model-discovery operations require a new explicit request.

Retained compatibility records for historical issue/PR publication journal exact
request content, repository, plan version,
branch/base/head, policy, request fingerprint, owner, and result/error before
GitHub writes. Uncertain outcomes reconcile against existing issue markers/PR
branches, with strict content/head/base matching. Mismatches pause work rather
than accepting another remote object. Git remains the source of recoverable
repository history; bounded patches preserve inspection evidence after worktree
removal.

Checks persist incrementally with command, effective timeout, timing, exit result,
output reference, and truncation. Verification and reviews bind to base/head,
policy, plan version, and producing attempts. Human publication approval binds to
accepted review/verification evidence. Missing or stale evidence requires fresh
verification/review and, where applicable, approval. Current agent delivery is
local and does not push or open a PR; see [workflow modes](workflow-modes.md#finalize-locally).

## Local evidence inspection

Use the dashboard, the [private command socket](local-supervisor.md#private-command-socket),
or the [flight recorder](pr-flight-recorder.md) for delivered-commit evidence.
The command socket exposes session records through `inspect.records` and
plan-linked artifacts through `inspect.artifact`.

### Historical HTTP reads

The following routes describe the former TCP REST service and are unavailable
through the shipped launcher.

- `GET /api/v1/sessions/{id}/events?after=0&limit=100`: `{items,next_after}`;
  `after` is a non-negative safe integer sequence, `limit` is 1–500.
- `GET /api/v1/sessions/{id}/evidence`: `{items}` containing `{kind,record}`
  for up to 100 latest linked evidence records.
- `GET /api/v1/artifacts/{id}`: metadata only.
- `GET /api/v1/artifacts/{id}/content`: retained bytes as plain text, with
  `X-Evidence-Truncated: true|false`.
- Existing resource reads also expose `review_parts`, `audit`, `publications`,
  `mutations`, and `quota_observations`.

Historical records may lack newer fields. Absent values stay unknown.

## Local SQLite backup

Run the following from the Whirlwind checkout, using destinations whose parent
directories already exist. Relative command arguments resolve from the caller's
working directory. Backup reads the data directory selected by
`WHIRLWIND_DATA_DIR` or the launcher default.

```sh
./bin/whirlwind state backup /path/to/new-snapshot
./bin/whirlwind state restore /path/to/new-snapshot /path/to/new-inspection-state
WHIRLWIND_DATA_DIR=/path/to/new-inspection-state ./bin/whirlwind dashboard
```

SQLite takes a consistent snapshot of committed state, including changes still
in an active WAL. The snapshot contains the database, its parity identity, a
SHA-256 manifest, and a startup guard. Both backup and restored copies store the
identity under a separate filename so older supervisors also refuse startup. Restore verifies the manifest and
SQLite integrity before publishing a new directory. The commands require
a new destination outside the source and preserve existing directories.

The database includes durable approvals, task and budget records, and evidence
stored inside SQLite. The export excludes external plans, Git worktrees,
checkpoints held in files, runtime files, settings YAML, environment files, and
provider credential stores. Keep the snapshot private because retained task
text and evidence can still contain sensitive user-supplied content. The
checksum detects accidental damage and assumes a trusted backup source.

Use restored state for offline inspection. The supervisor blocks startup from a
snapshot or a restored directory because the external recovery files were
omitted. A successful restore emits `incomplete_recovery_set` and writes a
private `recovery-report.json` with the omitted references for nonterminal plans
and their current versions. It covers project checkouts, plan documents,
worktrees (including unit checkpoints), verification job files, runtime
lifecycle files, and provider session state. It identifies the corresponding
SQLite records without including recorded paths or provider-native session IDs.
The report is derived from restored SQLite metadata. A referenced item is
omitted whether the original still exists, is missing, or is corrupt. The
report does not validate or recover artifacts and an empty list still leaves
the startup guard in effect.

After an interruption, the destination is published only if the
snapshot completed. A forced termination can leave a private
`.whirlwind-snapshot-*` directory beside the requested destination.

## Local storage and retention preview

Run `./bin/whirlwind state storage` to report the local directory selected by
`WHIRLWIND_DATA_DIR` or the launcher default. The JSON report totals regular
files and breaks them down by top-level entry. Logical bytes sum file lengths,
and allocated bytes sum filesystem-reported blocks. Hard links are counted per
path. Directory metadata, symlinks, and special files do not contribute bytes.
Symlinks and special files are counted as excluded entries.

The preview retains every entry with a reason. SQLite state and journals can
hold active work, approvals, budget records, and evidence. Plans and worktrees
can be needed to recover paused tasks. Other data stays in place while recovery
dependencies and ownership remain unverified. External paths referenced by
tasks, including separately stored verification jobs, are outside this report.
The command reads filesystem metadata without opening SQLite or starting the
supervisor. The totals reflect files as they were observed during the scan. If
an entry disappears before it can be measured, the command reports the path
and exits without publishing a partial report.
