# Basera workflow smoke test

Whirlwind CI runs this smoke test on Linux and macOS. Run the same entry point
from the Whirlwind checkout with the Go version in `go.mod`, Node, Python 3,
Git, and Vim on PATH.

```sh
python3 scripts/basera-smoke.py
# Or use the committed HEAD of a local Basera checkout.
python3 scripts/basera-smoke.py /path/to/basera
```

The driver fetches Basera at `a9f613f72d2e62c0f586fd89d51388520b239633`
by default and prints both repository revisions. It uses a fresh checkout
with no remotes and private temporary state. A README edit fails
`git diff --check` with trailing whitespace. The driver removes the whitespace,
checks the repaired edit, and restores the original file.

- The shipped `start`, `dashboard`, `restart`, and `stop` commands exercise
  registration, PTY rendering, and the supervisor lifecycle against the
  disposable Basera checkout.
- The seeded PTY drives the shipped dashboard over its private Unix socket.
  It approves one idea and archives another without queuing a plan, rejects a
  stale decision, saves a plan in Vim and separately approves its new hash,
  and rejects a different plan without creating an approved version.
  Deterministic workers cover committed-tree ideation and Markdown plan
  publication.
- A deterministic Reviewer returns a blocking finding against seeded check
  evidence. The workflow saves the repair transition, keeps the original
  approval and finding across a SQLite reopen, and fences the former worker.
  Separate lease tests cover each role. On Linux, the launcher also recovers
  a deliberately killed supervisor, reaps its registered worker, and leaves
  an unrelated process alive.
- The workflow's task runner refuses failed or incomplete verification
  evidence before starting the Finalizer or creating a delivery branch.
  With accepted verification and review evidence, the same runner calls a
  deterministic Finalizer and persists a local delivery pointing at the exact
  reviewed commit. The test checks for an empty PR field and no publication
  records.

The PTY and worker checks run as separate fixtures with test adapters and
seeded evidence where described. They use no provider credentials. Native
Nono enforcement and managed Qlty are covered separately by native tests.
The Basera checkout ends clean at its original revision with no remote or
GitHub PR.
