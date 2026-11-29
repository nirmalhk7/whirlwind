# PR flight recorder

Run the recorder against the full final commit SHA. For a pull request, use
its head SHA when it matches the commit Whirlwind delivered locally.

```sh
./bin/whirlwind trace PLAN VERSION COMMIT path/to/file.go new 42
./bin/whirlwind trace PLAN VERSION COMMIT path/to/file.go old 19 --hunk
```

Use `new` for added lines in the final commit and `old` for deleted lines
in the approved base. With `--hunk`, the line selects a zero-context hunk
and the command reports associations that touch the selected side of that
hunk. Paths are relative to the repository root. Renames are represented as
a removal and an addition. The command runs on the private local supervisor
and returns JSON.

A trace gives the approved document hash, exact review and verification IDs,
and the saved reviewer judgment for each explicitly linked requirement. A
passing check points to the zero-based result index in that verification
record. When retained output metadata is available, the trace also includes
the artifact ID and SHA-256. Scoped finalization may create a different
commit with the same reviewed tree. The response identifies both commits,
and check evidence remains attributed to the reviewed commit.

`mapped` describes the requirement association. Inspect each check's
status for evidence of a pass. An unnamed or unknown check is `missing`,
duplicate result names are `ambiguous`, and cached results are `reused`.
`stale` marks a check whose runner result disagrees with its recorded
candidate or manifest. A hunk can be `partial` when only some selected
lines have a mapping, or `ambiguous` when multiple requirements match.
Missing deliveries, stale records, and unlinked lines return `missing`
with a reason. Reviews written before the recorder may have no explicit
line associations. The command returns exit status 0 for these inspection
results and a nonzero status for invalid requests or command failures.

The response includes coordinates, judgment status, and record references.
Plan and review prose, patches, command arguments, and output bodies stay
out of the response.

## Reproduce the resume demo

```sh
WHIRLWIND_TEST_FLIGHT_RECORDER=1 go test ./internal/workflow -run '^TestFlightRecorderInterruptedDelivery$' -count=1 -v
```

The demo uses a disposable repository and supervisor state directory. Its
fixture supplies the approved plan and reviewer judgment. It stops the
supervisor with a verification journal saved, executes a check against the
committed fixture, and resumes with the ordinary local promotion code. It
then runs the shipped `trace` command across a supervisor restart and
checks the exact delivered SHA, omitted body content, an unmapped changed
line, and stale verification. No provider account is required.
