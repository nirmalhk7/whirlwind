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

## Inspect patch scope during Review and Finalizer

```sh
./bin/whirlwind evidence scope PLAN VERSION COMMIT
```

Supply the full candidate SHA recorded by verification or Review, or the full
delivered SHA. The private local supervisor reads saved records and pinned Git
objects. It works without network access while the local supervisor is running.
It launches no checks or providers. Review and Finalizer can use the report to
find gaps before a human decides how to proceed.

The JSON lists changed paths in sorted order. A path is `direct` when a
reviewer supplied at least one span fully contained in a changed hunk on the
recorded old or new side. A path is `indirect` when a reviewer cited the
exact path or linked an unconfirmed span. A path is `unlinked` when the
report found neither association. A direct link describes the recorded span.
Use `trace` for individual lines and hunks. Renames appear as an old and a
new path. Conventional source, test, and documentation paths have separate
labels. Ambiguous types and non-regular entries remain `unknown`.

For each direct criterion link, inspect the saved reviewer judgment and the
named check's status. A `passed` check points to its zero-based result index
in the indicated verification record. Runner-backed evidence must agree with
the pinned candidate, plan, tree, configuration, and manifest. Missing,
reused, ambiguous, stale, incomplete, and non-passing evidence stays explicit.
A missing review can leave every path unlinked even when candidate
verification is available. The report includes record identities and changed
paths with local redaction. It omits check names, command arguments, output,
patch bodies, and review prose. Exit 0 means the path inventory is available.
An unavailable snapshot or an exceeded inspection limit returns a reason and
a nonzero status.

The expected benefit is faster manual investigation of changes that lack
scope or verification evidence. Goel et al. found that patch size obscures
what changed and that pruning using visible tests can remove needed code.
Wang et al. found that incomplete benchmark tests could accept patches with
incorrect behavior. RETRACE provides a separate example of evaluating how a
patch aligns with its intended outcome. This report exposes recorded
associations and gaps for a human to assess. Its output provides no coverage,
necessity, or correctness estimate. Its effect on Whirlwind delivery quality
has yet to be measured. [Goel et al.](https://arxiv.org/abs/2611.34875)
[Wang et al.](https://arxiv.org/abs/2503.15223)
[Li et al.](https://arxiv.org/abs/2608.08950)

## Reproduce the resume demo

```sh
WHIRLWIND_TEST_FLIGHT_RECORDER=1 go test ./internal/workflow -run '^TestFlightRecorderInterruptedDelivery$' -count=1 -v
```

The demo uses a disposable repository and supervisor state directory. Its
fixture supplies the approved plan and reviewer judgment. It stops the
supervisor with a verification journal saved, executes a check against the
committed fixture, and resumes with the ordinary local promotion code. It
then runs the shipped `scope` command and runs `trace` across a supervisor
restart. It checks the exact delivered SHA, omitted body content, an
unmapped changed line, and stale verification. No provider account is required.

## Export and verify portable evidence

```sh
./bin/whirlwind evidence export PLAN VERSION COMMIT > bundle.json
shasum -a 256 bundle.json
./bin/whirlwind evidence verify bundle.json ARTIFACT_DIR BUNDLE_SHA256 DELIVERED_COMMIT CANDIDATE_COMMIT
```

Export uses the private local supervisor and the exact delivered commit. The
version 1 JSON records the approved plan version and document, configuration,
and policy SHA-256 identities. It records the base commit, the candidate and
delivered commits and trees, and the runner manifest digest when available.
For scoped deliveries, the commits may differ while their trees match.

Criteria are in approved plan order. The zero-based result indices refer
to the bundle's check array. Links follow result order and include one marker
per unresolved state, regardless of the number or order of private labels. The links preserve the reviewer's recorded
check associations. Use `trace` to validate a particular changed line or hunk.
Missing links, ambiguous checks, reused results, stale runner evidence,
unverified judgments, and truncated or unavailable artifacts remain explicit.
The bundle omits raw IDs, names, paths, prose, arguments, output, and provider
and personal data. Both commands reject unexpected fields and free-text
identifiers. The launcher emits stable field order for the same bundle. An unresolved delivery exports a reason and exits nonzero.

Supply the expected bundle digest and full delivered and reviewed candidate
commits from a trusted source independently of the files being inspected.
For a legacy delivery, pass the same commit for both. Keep the digest with the
approval or delivery record when retaining the bundle. The verifier runs
offline, compares the exact bundle bytes and expected revision, and checks
each declared artifact's length and digest. Place only separately approved
artifact bytes in `ARTIFACT_DIR` under their lowercase SHA-256 filenames.
A truncated store record describes the original redacted bytes, so a stored
prefix alone cannot match. Export writes only the JSON to standard output.

A `matched` result confirms the supplied inputs against the trusted digest and
commits. Read its `limitations` for gaps in the recorded evidence. The verifier
does not replay checks, independently attest the origin of a bundle, or grant
execution authority. Changed policy or configuration for the same commit
requires a trusted digest for the intended approval.

For [the acceptance matrix issue #14](https://github.com/nirmalhk7/whirlwind/issues/14),
use `TestPortableEvidenceDeliveryFixture` for approval binding, scoped delivery,
review/check links, redaction and stale runner evidence. Use
`TestPortableEvidenceTraversesCommandAdapter` for local routing. Run
`node --test scripts/launcher-evidence.test.mjs scripts/local-supervisor.test.mjs`
for offline matching, missing and changed evidence, and a shipped launcher
contract test with an injected supervisor transport.
