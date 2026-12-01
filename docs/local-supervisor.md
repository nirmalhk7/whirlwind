# Local supervisor and terminal dashboard

Whirlwind's human interface is a Go terminal application using `rivo/tview`. The supervisor owns SQLite state and runs independently from the terminal session. The dashboard connects through a private Unix-domain socket; it reads the existing database read-only when the supervisor is offline.

See [seeded terminal acceptance](seeded-terminal-acceptance.md) to verify human decisions through the real terminal.

## Start

If you're upgrading from a pre-parity build, [check for existing state](#existing-state-and-legacy-service-cutover) before starting.

Run `./bin/whirlwind doctor` to check Go, the selected state paths and parity identity, and the selected settings YAML (or its parent directory for first-start seeding). The preflight compiles the Go checker and leaves state and settings untouched. Supervisor startup, the verifier build, private socket connectivity, and native sandbox/provider readiness remain unverified.

```sh
./bin/whirlwind start
./bin/whirlwind dashboard
```

Use `status`, `restart`, and `stop` to manage the supervisor. `stop` sends a named local command; when the supervisor is unreachable, it only signals a process whose saved supervisor token matches. It never acts on a PID alone. `make run` starts the supervisor in the foreground. `make dev` opens the terminal dashboard. Browser/Next startup is retired.

The dashboard never mutates SQLite directly. Closing, redrawing, or reopening the terminal does not reset the supervisor, attempt deadline, retry counters, approvals, or pending questions.

From an approved or active idea, **Cancel planning** revokes that approval even if the Planner is still waiting for a slot. A later worker reply cannot write the cancelled plan into the plans directory. Use **Retry planning** to approve a fresh attempt. If Markdown already reached the plans directory, the supervisor resumes publication with the same file and attempt after interruption. Reopen the idea to inspect the completed plan.

Use the [PR flight recorder](pr-flight-recorder.md) to trace a changed line or hunk on the exact delivered commit to its approved requirement, review, and check evidence. Use the recorder’s [patch scope report](pr-flight-recorder.md#inspect-patch-scope-during-review-and-finalizer) to see where a candidate needs manual follow-up.

## Project memory

Add `project_memory: true` to an external project policy, then use
`whirlwind policy preview` and `whirlwind policy approve` to enable memory
for that project. Memory is disabled by default. Use the registered project
ID and one role from `ideate`, `plan`, `code`, or `review`.

```sh
./bin/whirlwind memory remember PROJECT code ATTEMPT 'Keep the generated fixture in a temporary directory.'
./bin/whirlwind memory propose PROJECT code ATTEMPT 'Remove generated fixtures after each test.'
./bin/whirlwind memory list PROJECT code
./bin/whirlwind memory inspect PROJECT code ATTEMPT
./bin/whirlwind memory validate PROJECT code ATTEMPT VERSION
./bin/whirlwind memory disable PROJECT code ATTEMPT VERSION
./bin/whirlwind memory rollback PROJECT code ATTEMPT VERSION
./bin/whirlwind memory clear PROJECT code
```

An operator can save one short note per completed attempt in the same
project and role. Whirlwind records the source attempt, plan revision,
operation, policy and checkout commit where available. SQLite keeps up to
12 notes per role. Agent input can receive up to three relevant notes
within a total 2 KiB advisory budget, using local word matching and recency.
A task without matching notes receives no memory advisory. The configured
role provider receives any notes included in its input. Choose notes suitable
for that provider and keep credentials out of them.
The saved context pack records source attempt IDs and reasons for including
or omitting notes. This evidence contains no note text.

Use `memory propose` to record an explicit correction for a completed attempt
under the current approved policy. The attempt must record its source commit.
`memory list` shows up to 12 candidates per role with their source attempt
versions. `memory inspect` shows one candidate and the memory version to use
with `memory disable` or `memory rollback`. Inspect the candidate again after
a version conflict. Disabling preserves the candidate and its provenance.
Rollback undoes a disable by returning the candidate to quarantine while the
same source and approved policy apply. Both states keep candidate text out of
agent input.

Use the inspected memory version with `memory validate` to check a quarantined
correction against its saved attempt, task and task-linked verification record.
Inspect again to see the recorded status, reason and evidence versions. Stale
or missing evidence is recorded as such. Matching evidence is inconclusive
about the correction itself, even when the underlying task checks passed.
Validation stores provenance and reason codes, leaves the correction in
quarantine, and runs no commands or providers.

Recall requires the exact approved opt-in policy. A new approval starts
fresh recall. Use `memory clear` to remove a role's saved notes and candidates
even when memory is disabled. Previously generated prompt evidence follows the
existing run-evidence retention.

## Existing state and legacy service cutover

The launcher, supervisor, and dashboard default to `~/.local/share/whirlwind/parity-v1`. The SQLite database is `whirlwind.db` in that directory. Set `WHIRLWIND_DATA_DIR` to select a different state directory.

Before first start after an upgrade, run `./bin/whirlwind status` with `WHIRLWIND_DATA_DIR` unset. If the supervisor is stopped, the current database path is absent, and a regular file exists at the former default `~/.local/share/whirlwind/whirlwind.db`, status prints both paths and the available next steps. Status leaves both directories untouched.

The pre-parity database and its pending work stay in the old directory. This build starts with a separate database and refuses a database directory without the expected parity identity. To access the old work, keep the original state and use its compatible older build with that state isolated from parity-v1. For supported parity-v1 schemas and snapshot rollback, see [state compatibility and rollback](persistence.md#state-compatibility-and-rollback).

Dashboard reads do not initialize, recover, or create a database.

If an older browser/HTTP instance owns the same state directory, `start` fails with an actionable message. Stop that owned instance explicitly with `./bin/whirlwind stop`, then run `start`. Process ownership uses the saved launcher token; unrelated listeners and processes are left alone.

The TUI can inspect saved SQLite state without nono. Native agents and nono-backed checks require macOS and nono 0.81.0. Agents also require the configured host ACP adapter. Linux supports [opt-in offline verification](support.md#verification-on-linux) alongside inspection. See [nono setup](nono-setup.md) for the native path.

## Private command socket

The launcher reports the command socket path in `./bin/whirlwind doctor`.
The path is `/tmp/whirlwind-<uid>/<key>.sock`, where `<key>` is the first
eight bytes of the SHA-256 of the absolute data directory path, encoded as
hex. The supervisor creates an owned mode `0700` directory and a mode
`0600` socket.

After `./bin/whirlwind start`, set `COMMAND_SOCKET` to the `Supervisor socket`
path printed by `./bin/whirlwind doctor` for the same state directory. Send one
JSON object per connection and shut down the write side to signal the end of
the request. Read one newline-terminated JSON response with the same
`request_id` and either `result` (when present) or an `error` string. This
example uses Python 3 to read up to 20 events after ID 0.

```sh
python3 - "$COMMAND_SOCKET" <<'PY'
import socket
import sys

request = b'{"request_id":"events-1","operation":"inspect.events","event_cursor":0,"limit":20}\n'
with socket.socket(socket.AF_UNIX, socket.SOCK_STREAM) as connection:
    connection.settimeout(15)
    connection.connect(sys.argv[1])
    connection.sendall(request)
    connection.shutdown(socket.SHUT_WR)
    with connection.makefile("r", encoding="utf-8") as response:
        print(response.readline(), end="")
PY
```

Use a nonempty `request_id` of at most 128 bytes and a named `operation`.
`inspect.records` accepts `resource_id` for the record kind, an optional
`project_id` filter and a page limit of up to 100 (default 100). Pass the
result's `next_cursor` in `event_cursor` to request the next page when
`has_more` is true. `inspect.events` returns an array in ascending event ID
order, or `null` if there are no matching events. It reads IDs strictly after
`event_cursor` with a page limit of up to 500 (default 100). Use the last
returned ID as the next cursor. Requests and responses are bounded to 1 MiB
and command payloads to 512 KiB.

Run `./bin/whirlwind inspect PLAN` to read a saved plan's recovery summary from
the running supervisor. In the dashboard, open Task details from the task
picker or an Inbox task to see the same summary, including in database-only
inspection. Reopen Task details to refresh the saved budget figures.
Remaining token and cost allowances use saved ceilings and subtract known usage
and existing reserves. Uncertain consumption leaves the corresponding remainder
unknown. These figures are for inspection and carry no dispatch authority.

Mutations require an `idempotency_key`. Versioned operations also require
the current `expected_version`. Plan review and document mutations require
the `content_hash` of the plan content. See the
[operation list](../internal/control/protocol.go) and
[request validation](../internal/control/request_validation.go).

### Correct an approved plan before delivery

1. Check the affected task with `./bin/whirlwind inspect PLAN`. Send
   `plan.pause` to the private command socket with its `project_id`,
   `plan_id`, and current record version in `expected_version`.
2. Refresh the task version and use `plan.document.read` to get the current
   document and its hash. Send `plan.document.save` with that version and
   hash, and put the revised Markdown in `payload.content`.
3. Review the new document. Send `plan.approve` with its new hash and the
   current task record version. Use a distinct idempotency key for each
   mutation and reuse that key when retrying the same request.

Saving creates an unapproved plan version for the selected task. That task
needs fresh review and verification for the new version. Previous approved
versions and their evidence remain available in history. Other tasks in the
project keep their approvals. The approval and evidence bindings cover the
whole task, so the corrected task goes through its existing gates again.

## Legacy HTTP and webhook flags

The shipped supervisor starts no TCP REST, browser, or GitHub webhook
listener. For the Go supervisor executable, `--listen` is a compatibility
argument that still requires a host-and-port value with a loopback host.
Its value does not open a listener. `--webhook-listen` is accepted and ignored.
Setting `WHIRLWIND_WEBHOOK_SECRET` does not enable webhook ingress.
The Go executable describes these flags as compatibility options in its help
and prints a warning to standard error for each one supplied.
The `./bin/whirlwind` launcher does not accept these flags. The
[historical REST and webhook reference](../API.md#historical-rest-and-webhook-reference)
records the former routes.

## Private role queue commands

The existing supervisor Unix socket supports `queue.push` and `queue.pop` for
`planner_tasks`, `coding_tasks`, `reviewer_tasks`, and `finalizer_tasks`.
The idea approval and execution plan rows are the durable queue entries.
Pass `project_id`, the current `expected_version` of the entry, an
`idempotency_key`, and `payload: {"queue":"coding_tasks"}`. Use `plan_id`
for a plan. For `queue.push` on an approved idea awaiting Planner intake, use
its idea ID in `resource_id`.

Push acknowledges an existing eligible revision and wakes the supervisor.
Repeated pushes for the same revision coalesce. Pop requests admission of
the specified plan revision at the head of that project's role queue. It
returns `scheduled` when admitted or `waiting` when runners are stopped,
capacity is occupied, or earlier work takes priority. The supervisor owns
the worker lease, completion and retries. A stale revision, another
project's entry, or a plan waiting for approval is rejected.

Finalizer admission requires the current plan approval, accepted review and
verification for the exact candidate. Requests cannot set gates or supply
work payloads. Queue contents are recovered from SQLite at startup.

### Dedicated queue socket

The supervisor also starts an HTTP admission socket alongside the existing
command socket. Its filename replaces the command socket's `.sock` suffix
with `-queues.sock`. The socket is mode `0600` in the same owned mode `0700`
directory. It has no TCP listener.

Send a single JSON object of at most 4 KiB as `application/json` to
`POST /api/v1/queues/{queue}/push` or `POST /api/v1/queues/{queue}/pop`.
Use `Host: localhost`, omit `Origin` and `Sec-Fetch-Site`, and leave the query
string empty. The four queue names are the same as on the command socket.

An empty object (`{}`) on push wakes dispatch. On pop it requests the oldest
eligible plan revision for the role. Use `plan_id` and its current record
`version` to request an exact plan revision. Include `project_id` to require
a match with the plan's project. The server infers it from the plan when
omitted. To push an approved idea awaiting Planner intake, use `idea_id`,
`project_id`, and the idea's current record `version`.

HTTP 200 returns a JSON object with `status` set to `queued`, `scheduled`, or
`waiting`. For a resolved plan revision it also includes `project_id`,
`plan_id`, and `version`.

| HTTP status | Meaning |
| --- | --- |
| 400 | Malformed, oversized, or unsupported JSON object |
| 403 | Host or browser-origin headers failed the local request checks |
| 404 | Unsupported route or method, or a query string was supplied |
| 409 | Unknown queue or missing, stale, or mismatched queue reference |
| 415 | Content type other than `application/json` |
| 503 | Supervisor rejected admission for another reason or could not process it |

Use the same `COMMAND_SOCKET` as in the command example to wake Planner
dispatch over the dedicated socket.

```sh
curl --fail --silent --show-error --noproxy '*' \
  --unix-socket "${COMMAND_SOCKET%.sock}-queues.sock" \
  --header 'Content-Type: application/json' --data '{}' \
  http://localhost/api/v1/queues/planner_tasks/push
```

The plan transaction is the durable queue record. Dispatch rotates roles and
projects and orders revisions by their persisted queue entry time. The
supervisor holds the expiring, fenced execution lease and revalidates the
current plan, approvals, and required evidence before work starts. Admission
responses carry no authority to settle work. The paired Coding and Reviewer
preparation retain their existing separate role reservations and shared
approved base.

## Verify the local transports

From the checkout, run the launcher test with temporary state, stopped workers,
and no configured providers or projects. It connects to both sockets and
checks that the dedicated queue socket rejects the historical REST and webhook
paths. The flag test covers help, compatibility warnings, and loopback validation
through the Go executable's entry point.

```sh
WHIRLWIND_TEST_SEEDED_PTY=1 go test ./cmd/whirlwind \
  -run '^(TestRoleQueueHTTPThroughLauncher|TestLegacyListenerFlagsThroughEntryPoint)$' -count=1
```

## Ideation intervals

For an elapsed schedule, set `workers.ideation.interval_minutes` to 1–10080
and omit `cron`. Set `interval_timezone` for the display day, which defaults
to America/Denver. UTC-anchored slots stay distinct across repeated clocks.
The existing scheduler catches up only the latest due slot after a restart.
