# whirlwind_

**ENGINEERING IN MOTION**

## Ideas in. Verified software out.

Autonomous software engineering, in continuous motion.

Whirlwind is an open-source, agent-agnostic engineering harness that turns goals into verified software through autonomous execution loops. Bring your agents. Whirlwind handles the engineering process.

Codex, Claude, Cursor, and other ACP agents do the work. Whirlwind coordinates planning, implementation, testing, review, and delivery; preserves durable state; verifies results; and decides what happens next. Human questions, permissions, approvals, and local delivery evidence stay visible in the terminal dashboard.

**Agent-agnostic · ACP-native · Durable execution · Evidence-driven**

Whirlwind's identity rests on velocity, control, and correctness: maximize verified engineering output per unit of time, cost, and compute.

## Run locally

Use a matching release archive to run the launcher with Git and Node.js 20.9+. Building from source also requires the Go version specified in `go.mod` or newer. Native agents and nono-backed checks require macOS and nono 0.81.0. To run an agent, install and authenticate its configured ACP adapter. On Linux, use the dashboard to inspect state or opt in to offline verification for standalone jobs and managed project setup and candidate checks.

If you're upgrading from a pre-parity build, run `./bin/whirlwind status` before starting. Existing records and pending work stay in the old state directory. Select the previous state directory explicitly before restarting. Do not delete it to resolve an ownership error.

From a source checkout, run `go mod download` first. Then run these commands from the checkout or extracted archive.

```sh
./bin/whirlwind start
./bin/whirlwind dashboard
```

`start` starts the durable local supervisor, building it when run from source. `dashboard` opens the Go/tview terminal interface and reconnects to saved supervisor state. The supervisor owns approvals, execution, deadlines, recovery counters, and local command/event IPC; closing the TUI leaves it running. You can open another dashboard later without replaying decisions.

```sh
./bin/whirlwind status
./bin/whirlwind restart
./bin/whirlwind stop
./bin/whirlwind doctor
```

The launcher resolves its install directory or checkout from the executable, so its absolute path or a symlink also works from another working directory. Set `WHIRLWIND_ROOT` to select an install directory or checkout and `WHIRLWIND_DATA_DIR` to select a state directory. The default database is `~/.whirlwind/index.db`. `WHIRLWIND_SETTINGS_FILE` selects the authoritative YAML configuration. Keep the install directory or checkout in place while the supervisor runs.

If a legacy browser/HTTP instance still owns the data directory, `start` stops with an ownership message. Run `./bin/whirlwind stop` to stop only its registered processes, then start the supervisor. Whirlwind never kills an unrelated process or silently replaces the running instance. `make run` runs the local supervisor in the foreground; `make dev` opens the TUI.

Preview build and test candidates for a local checkout with `./bin/whirlwind onboard /path/to/checkout`. Use `./bin/whirlwind --help` for JSON output and explicitly approved offline smoke options.

Add absolute local Git repository paths to `projects` in `~/.whirlwind/settings.yaml` to register them for normal workflows:

```yaml
projects:
  - /absolute/path/to/repository
```

Projects shows `Git OK` for a valid repository path and `Git ERR` for an invalid path. A failed setup shows `Setup ERR`. Open its Inbox notice to see the reason and retry instructions. Refresh preserves existing project choices and runtime state. Adding, changing, or removing a remote updates metadata for the same checkout. Existing duplicate registrations for a configured checkout appear as one project, with setup and run history from both registrations available in Runs. Agents lists every configured role's ordered model choices, reasoning effort, and provider connection status: green `up`, red `down`, or a truthful `paused`/`unverified` state when no current check is available. Connection checks follow `workers.provider_status_check_seconds` and pause while runners are stopped.

If sandbox recovery blocks new dispatch, the dashboard shows `BLOCK` and the reason instead of `OK`. Press `!` for the full diagnostic. The block clears only after a successful recovery check.

Scheduled ideation defaults to every ten minutes. Each occurrence queues one pass for each project with successful setup and an available Git checkout. Runs shows the queued work when the draft limit or worker capacity delays it. Set `cron` to an empty string to stop creating new scheduled runs. Runs already queued can still finish.

```yaml
workers:
  ideation:
    cron: "*/10 * * * *"
```

Project setup still runs on registration. Coding requires plan approval.

Different ideas can run in the same role at the same time, even in one repository.
Each plan has its own ACP session and sandbox; only retries for that same work may
resume its session. The default limits are four active agents total and two per
project. Set `workers.global_slots` and `workers.project_slots` to tune them, or
set `max_concurrent` on a quota pool to limit that provider further. Distinct
scheduled Ideation runs can overlap, but draft publication still checks the latest
project history and enforces the same draft cap.


The Go/tview TUI displays saved plans, questions, permission requests, attempts, review and verification evidence, and local completion data. Inbox occupies the right pane; focus it and press `a` to choose a direction for approval or `h` for direction history. Direction approval and plan approval are separate. Decisions carry expected record versions and idempotency keys over a user-private Unix socket; the supervisor rechecks them before saving. Whirlwind has no browser frontend or UI server.

See [local integration transports](API.md) and [product boundaries](PRODUCT.md). The shipped supervisor uses private Unix sockets for commands and role-queue admission. The former TCP REST API and GitHub webhook listener are retired.

## Engineering loops

- Onboard a local Git repository without replacing its files or existing state. Each ideation run handles one project and looks for evidence-backed ideas across Expand, Optimize, Harden, and Simplify. It saves up to one qualifying idea per direction. Runs may find fewer than four or none. The dashboard reports how many ideas were saved, and each saved idea can be approved on its own. Whirlwind rejects exact project proposal fingerprints and [screens for similar ideas locally](#local-idea-similarity). A checkout without a remote uses local Git evidence. The legacy hosted workflow checks GitHub issue read access through `gh` before accepting an ideation request.
- Select and approve a direction, then review and separately approve its detailed plan. Plans live in `~/.whirlwind/plans/`. The Planner run for an idea is complete only when its validated Markdown has been saved for review. Approval freezes the requirements and version; later specification changes require another approval. Wait for active approved execution to finish, or explicitly pause it, before saving a changed plan. Saving unchanged content leaves active work running.
- Configure independent ordered ACP agent/model/thinking queues for Ideation, Planner, Coding, Reviewer, and Finalizer in YAML. Bundled Claude, Codex, and Cursor profiles still require compatible installed, authenticated runtimes. Unsupported selections produce errors rather than silent substitutions.
- Every agent runs inside nono in its own Git worktree. Trusted annotations in `prompts/agents/*.md` select already authorized connections; inserted issue or repository text cannot grant access. General public web access does not authorize additional integrations.
- Coding and review repeat until the unrounded requirement score is strictly greater than 80% and every mandatory gate passes. Exactly 80% fails. A successful test process does not count as confirmed regression evidence when a required test is missing or skipped; the recorded check explains why. Gates include the frozen plan checks and configured tests and build. On the managed Qlty path, new findings also block acceptance at every severity and existing debt stays visible. Failed repository tests cannot be grandfathered into acceptance.
- Questions and permissions pause the affected plan. Ordinary answers preserve recovery history; an answer that changes scope returns through planning and human approval. Each active agent attempt has a fixed five-minute deadline; human waiting time is outside that attempt.
- Finalization preserves the exact reviewed snapshot on the plan's local delivery branch. The dashboard shows its commit, diff, review score, unmet requirements, and verification evidence. Run `./bin/whirlwind inspect PLAN` to see the completed delivery’s read-only `push_preview` or the reason it is unavailable. Publication remains manual. Whirlwind cannot push, open PRs or merge through this preview.

SQLite retains execution records, fenced ownership, pending decisions, mutation receipts, ordered events, and proposal history. Recoverable failures use persisted restart budgets and the same role's fallback queue. Unknown legacy runtime ownership remains paused until it can be verified safely.

### Machine-checked patch contracts

For a plan created from a Whirlwind idea, add an optional section to the editable plan before approving it:

```markdown
## Patch contract

- enforce
- protect src/sensitive/**
- check REQ-READY result-ready
```

`enforce` is required. Each `protect` entry names a repository path or glob that the patch may never change. Each `check` entry binds a requirement ID in the plan to a check ID in the project's baseline policy. The supervisor requires one fresh passing execution of that exact configured command. It pins the base at approval using the configured Git base. Shared files must appear in `Where` and in each unit that changes them.

The supervisor checks each committed unit against its own frozen scope before completing its checkpoint. Verification and repair recheck integrated unit checkpoints, and verification checks the full candidate against the approved paths and project policy. A move counts as a deletion and an addition. Deletions and executable-bit changes on permitted regular files are supported. Changes to symlinks and Git submodule links are declined by this contract. Other requirements still use the normal review and verification workflow. Plans without the section use their existing gates.

The host stores a compact receipt with verification for the exact candidate commit and tree. Repairs that change the candidate need fresh evidence. Missing, stale, or failed evidence blocks delivery. Use `./bin/whirlwind evidence scope PLAN VERSION COMMIT` to inspect whether the saved receipt matches. An out-of-scope diagnostic identifies the path to correct or bring back for plan approval. A matching receipt proves the host checked scope and recorded the named checks for that snapshot. Behavioral coverage depends on those checks and the approved requirements.

`python3 .github/scripts/patch-contract-model.py` explores a small state model in source CI. It checks publication safety and completion after failures stop and the approved work can progress. It includes intentional failures for a unit changing a sibling's path, stale evidence, a missing check, and a substituted tree. The model covers two versions, two dependent units, two checks, and one ownership loss. Go fixtures exercise the verification journal and Git/SQLite publication separately.

## Configuration and naming

- CLI executable: `bin/whirlwind`; backend-only executable: `go run ./cmd/whirlwind`.
- State directory: `~/.whirlwind`, overridden by `WHIRLWIND_DATA_DIR` or by `--data` on the Go supervisor.
- Database: `index.db` within the state directory. Existing parity state can be reopened in place by selecting its directory with `WHIRLWIND_DATA_DIR`.
- A project entry with `path`, `id`, `allowed_paths`, and an external `qlty_root` defines policy in the operator's YAML. `blocked_paths` denies a path pattern. `checks` takes commands as whitespace-separated arguments. Whirlwind supplies its mandatory Qlty check when none is listed. Projects also support explicitly approved policies and existing committed policies.
- GitHub labels: `whirlwind:ready` and `whirlwind:work`.

Whirlwind preserves records when reopening a supported SQLite schema. It adopts compatible unversioned parity-v1 databases and refuses unrecognized layouts or versions. Use `./bin/whirlwind state backup NEW_DIRECTORY` and restore into a separate directory with `./bin/whirlwind state restore BACKUP_DIRECTORY NEW_DIRECTORY`. **Restores are for inspection only.** When frozen plan text matches its approved version and SHA-256 digest, the backup includes a separately readable Markdown copy and a checksummed file index. Restore verifies the copy against the SQLite snapshot. Older database-only backups remain readable. The supervisor blocks startup because worktrees and external runtime dependencies are still missing. `./bin/whirlwind state storage` reports usage and previews retention.

Target repositories may use any language and supply their own approved commands to the local verifier. Native managed Qlty setup selects only Gitleaks from the catalog and qualifies the installed scanner before recording readiness. The approved Qlty command runs in isolated staging with the approved base exposed as `HEAD`, and scanner state lives outside the checkout. Missing or changed scanner identity blocks qualification. Successful process startup alone is insufficient evidence.

After a verification report is saved and runtime cleanup is confirmed, the verifier releases disposable Git staging. It retains the report, journal, configured artifacts, autofix patches, and qualified scanner runtime.

## Repository implementation assessment

Every newly generated idea requires an implementation assessment grounded in current, complete source supplied from the pinned repository snapshot. The host validates code citations against the source revision, line range, and exact quoted bytes or hash; reachable commit citations can supplement code evidence. An `already_implemented` assessment rejects and audits the proposal even when no similar idea exists in project history. Missing, uncertain, or invalid assessments withhold the idea and trigger bounded generation repair; unresolved assessments do not reserve a duplicate fingerprint. Existing saved ideas remain readable and are not retroactively removed or reassessed.

Supported implementation citations currently cover non-test `.go`, `.py`, `.ts`, `.tsx`, `.js`, `.rs`, `.java`, `.c`, and `.cpp` files. Documentation, tests, unsupported file types, or truncated source alone cannot satisfy the code-evidence requirement. A valid citation identifies the source the agent used. The agent can still miss functionality outside that context.

## Local idea similarity

Whirlwind works without an embedding model. It still checks repository evidence, rejects exact duplicate fingerprints, and enforces draft limits. Without MiniLM it skips cosine comparison, so paraphrases may recur.

### Install MiniLM

To enable local cosine comparison, run these commands as the user who runs the supervisor. Setup requires Python 3.13 and internet access for the first installation.

```sh
./bin/whirlwind setup
./bin/whirlwind doctor
```

Setup downloads `all-MiniLM-L6-v2` from a [pinned GitHub snapshot](https://github.com/skgreenstar/all-MiniLM-L6-v2/tree/9f5ee1496aaea418996f8cd4fb1a03d5dbdde62d/all-MiniLM-L6-v2), verifies both SHA-256 checksums, installs the Python dependencies in a private virtual environment, and tests inference. It installs under `~/.whirlwind/models/all-MiniLM-L6-v2`. Running setup again checks the existing installation. Neither normal ideation nor `doctor` downloads the model.

With MiniLM installed, Whirlwind compares each new candidate against prior ideas in the same project across all directions and statuses, including archived ideas and earlier accepted candidates in the batch. A cosine similarity of **0.75 or higher** blocks the candidate, even on explicit reconsideration. Existing saved ideas stay readable.

An installed model that fails integrity checks or inference blocks new drafts until the problem is resolved. Run `./bin/whirlwind doctor` for details. The legacy `workers.ideation.semantic_novelty` and `semantic_novelty_embeddings` settings cannot turn off an installed model or route idea text to a remote service.

## Coding skills, browser checks, and memory

### Repairing a failing test baseline

If the last project pre-coding command is `npm test` or `npm run test` and the same test command and environment are required after Coding, Whirlwind can show the initial test failure to the agent and let it work within the approved scope. This also lets a repair attempt continue from a failing regression test. The supervisor reruns the post-coding checks and blocks advancement if they still fail. Installation errors, unmatched pre-coding failures, and sandbox errors still block launch.

Whirlwind retries a recognized Jest or Vitest test timeout once. A command that exceeds its process deadline still fails. Open task details in the dashboard to see the failing test and its output.

Test-first evidence requires a regression check registered in the project policy. Pre-coding and post-coding commands alone do not register a `run_check` ID. If a dedicated repair attempt still lacks valid failing and passing results, Whirlwind pauses the plan and lists the available check IDs. Review the policy and the test failure before resuming.

### Coding skills

Configure shared Coding skills under `workers.coding_skills`. Select project-only skills in the matching `projects` mapping. Values are absolute directories containing a regular `SKILL.md`. Both sets are combined for that project's Coding role. A repeated name with different directories is rejected. Project paths are resolved to their canonical checkout. Whirlwind derives `project_coding_skills` internally. Omit it from YAML.

```yaml
workers:
  coding_skills:
    test-first: /absolute/path/to/skills/test-first
  playwright:
    browsers_path: /absolute/path/to/pinned-browsers
    module_path: /absolute/path/to/node_modules/playwright
    previews:
      /absolute/path/to/repository: [node, preview.cjs]
projects:
  - path: /absolute/path/to/repository
    id: example
    coding_skills:
      browser-testing: /absolute/path/to/skills/browser-testing
```

This example adds skill and preview configuration. Retain the project's existing approved policy. Skill directories must sit outside the Coding worktree and cannot contain it. Only configured directories receive read access. Their parent and neighboring skills are not granted. Reviewer and Finalizer do not receive Coding skill grants. Skills are advisory instructions and cannot authorize broader filesystem, network, integration, or publication access.

The optional `browser_preview` broker tool is available only to configured writable Coding attempts. The host chooses the approved project's start command. The agent supplies a local path, bounded viewport, and supported click/fill/press actions. Each request freezes a fresh disposable snapshot of current Coding files, including dirty changes, and records its source hash. Source changes during execution, changed preview configuration, or changed npm-bundle selection invalidate an in-flight request. The browser sees only its assigned local origin, uses a read-only browser cache, and writes framework outputs inside the snapshot. The dashboard stays in the terminal.

Configure formal browser checks in an approved policy with `playwright: true`, or in a flat project mapping using `playwright_checks`.

```yaml
playwright_checks:
  - name: mobile
    command: [npm, run, test:browser]
    timeout_seconds: 45
    required: true
```

A flat policy also requires its existing `path`, `id`, `allowed_paths`, and external `qlty_root`. Configure `workers.npm_dependencies` as a map from absolute project path to a prepared npm bundle directory. Checks use those installed dependencies without downloading from the network. Playwright checks are mandatory and run fresh in isolation. The verifier rejects `required: false`, reuse, autofix and SARIF modes for these checks. The runner owns `PORT`, `HOST`, `PLAYWRIGHT_BROWSERS_PATH`, and `WHIRLWIND_PLAYWRIGHT_SOCKET`. Check environment settings cannot override them. Browser previews provide inspection evidence only. Plan/policy approval and trusted verification still govern delivery. A successful preview cannot bypass a failed mandatory check.

### Preparing dependencies and recovering dispatch

Use `./bin/whirlwind deps prepare PROJECT --commit SHA` with a full commit ID and the same Node version as the supervisor. Set `workers.npm_dependencies` in the selected YAML to map the absolute checkout path to a cache directory outside the checkout. Existing bundles with matching package files and a real `node_modules` directory still work.

Preparation reads the committed package files, runs `npm ci --ignore-scripts` in a temporary directory, and publishes the result only after validation. This operator command may download packages. If the repository requires legacy peer resolution, set `npm_config_legacy_peer_deps=true` for that invocation. Cache entries are specific to both package files, Node version, OS and architecture. A missing bundle holds the affected setup or coding work. Press `!` in the dashboard to see the preparation command. Independent Qlty scans do not require npm.

The supervisor warns at `workers.disk_resume_gib` (default 10) and holds dispatch below `workers.disk_stop_gib` (default 5) or on a disk-full error. Free space above the recovery threshold on each affected volume. Dispatch resumes after disk and sandbox checks pass. Operator pauses remain in effect. Whirlwind does not delete project data to regain space.

Optional project memory is advisory and scoped to project and role. Recall injects at most five complete lessons within 2,048 UTF-8 bytes, including its heading and provenance. Lessons that do not fit are omitted whole. No relevant eligible lesson means no injection. Selection and omission reasons are recorded. Current task instructions, approvals, and policy take precedence. New lesson evidence fingerprints are revalidated against source attempts, plan state, and verification records. Changed or missing evidence excludes a lesson. Historical lessons without those fingerprints have weaker legacy provenance and are not evidence of independent validation. Use the launcher's `memory list`, `inspect`, `propose`, `validate`, `disable`, and `rollback` commands to inspect and control lifecycle state.

## Visual identity

| Color | Hex | Purpose |
| --- | --- | --- |
| Midnight | `#0B1220` | Workspace background |
| Ion teal | `#5EEAD4` | Primary actions and success |
| Velocity blue | `#38BDF8` | Capability and informational accents |
| Energy violet | `#A78BFA` | Evidence accents |
| Cloud white | `#F8FAFC` | Primary text |
| Signal amber | `#FBBF24` | Focus and attention |

## Verify

```sh
node --test scripts/*.test.mjs bridges/claude/*.test.mjs bridges/openshell/*.test.mjs bridges/sandbox/*.test.mjs bridges/nono/*.test.mjs
go test -race ./...
go vet ./...
go build ./cmd/whirlwind ./cmd/whirlwind-dashboard
qlty smells --all
qlty check --all
```

`make check` also checks formatting and architecture. Use `make tools` to install development dependencies. Exercise operator workflows through `./bin/whirlwind` with disposable settings and state.

On macOS with the pinned runtime, the native suites can exercise real nono filesystem, network and ACP terminal boundaries. Linux launcher tests cover refusal of the native path. Offline verifier acceptance tests target the separate Linux backend with a pinned local image. Linux offline CI qualification remains pending until those tests actually pass on a Linux rootless Docker host. Adding a workflow does not certify support. Controlled OpenShell fixtures cover legacy recovery.

Settings-driven live provider checks require explicit authorization and spending limits. Skipped checks and metadata-only connection success do not certify authenticated inference.

Release guards, packaging, and extracted-install checks live in `.github/scripts/`. CI configuration lives in `.github/workflows/release.yml`. A CI definition alone does not establish a successful platform acceptance run.

## Repository

- `cmd/whirlwind/`: durable local supervisor and command entry point.
- `cmd/whirlwind-dashboard/` and `internal/dashboard/`: Go/tview terminal interface.
- `internal/control/`: named command/event protocol over a private Unix socket.
- `internal/`: orchestration, ACP providers, persistence, Git, policy, and verification.
- `bridges/nono/`: native sandbox launch and coding scope.
- `bridges/openshell/`: legacy recovery bridge and shared controlled egress/MCP transport.
- `prompts/agents/`: trusted base prompts and connection annotations.

## Settings and recovery

Whirlwind reads project and worker settings from `~/.whirlwind/settings.yaml` by default. With a custom data directory, it reads `settings.yaml` there. Copy existing checkout settings into the data directory before upgrading. The YAML file is authoritative; `--settings` or `WHIRLWIND_SETTINGS_FILE` selects another path. A projects-only file works for checkout registration and dashboard inspection. To run all five agents with one installed ACP adapter, add the provider and an explicit shared queue:

```yaml
mode: agentic
projects:
  - /absolute/path/to/repository
providers:
  - acp_profile: codex
agents:
  default:
    - provider: codex
      model: <model ID reported by your installed ACP adapter>
```

Use `codex`, `claude`, or `cursor` as the bundled profile and provider ID, or keep a full provider definition for a custom ACP command. Install and authenticate the selected adapter separately; do not paste credentials into YAML. Version 1 and the shipped worker settings apply when omitted. `agents.default` is opt-in for the five engineering roles only. Add a role key such as `review` to replace its entire ordered queue; if neither that role nor `default` is set, that role stays unconfigured. Invalid settings block new dispatch while running attempts retain their recorded configuration.

In the dashboard, click a row to open it, scroll to move through lists, or right-click a pane for its actions. Use **[Menu]** for the focused pane and **[Close]** to dismiss dialogs. To move focus and select rows in panes and action menus by hovering in a mouse-capable terminal, add this to the launcher-selected settings file. Hovering never activates an action, and changes apply while the dashboard is open.

```yaml
dashboard:
  hover_select: true
```

Valid edits to the selected YAML take effect while Whirlwind runs. Setting `workers.stopped: true` pauses runner work like the dashboard control; setting it back to `false` restores globally paused work without resuming a plan paused individually. Invalid edits leave the last accepted settings intact and block new work. The dashboard shows `BLOCK`; press `!` for the selected file and error. Fix the file to clear the block without restarting. A change to workflow `mode` is the exception and takes effect on restart.

A role choice selects its ACP provider, model, and supported thinking configuration. Effective settings and configuration version are recorded for each attempt. Missing installation, authentication, or compatible capabilities produce actionable errors. Metadata-only account/quota checks do not authorize native model inference.

Worker stop/resume settings, pending questions, approvals, deadlines, and restart counters persist outside the terminal session. Closing the dashboard leaves the supervisor running. Normal restart preserves an active attempt's original deadline. Replacements must reconcile old processes, sandboxes, and interrupted tool actions before obtaining write ownership; stale results are rejected.

A recoverable failure allows the initial launch plus three restarts of the same configured choice, with default backoff of 1, 2, and 4 seconds. Exhaustion advances through that role's queue. Exhausting the queue saves state and pauses for human retry or configuration repair. Review corrections have no fixed iteration cap.

See [integration interfaces](API.md) for current local transports and retained historical contracts.

## License

Whirlwind is licensed under the [GNU Affero General Public License v3.0](LICENSE).
