# Zero-config repository onboarding

Run the shipped launcher with the root of a local Git checkout. A supervisor,
project registration, and a Whirlwind policy are unnecessary.

```sh
./bin/whirlwind onboard /path/to/checkout
./bin/whirlwind onboard --json /path/to/checkout > fingerprint.json
```

The command inspects regular tracked files at committed `HEAD`. The report
identifies the commit, tree, and fingerprint. Each proposed build or test lists
its argument vector, working directory, confidence, and the paths behind the
suggestion. Run the command again after committing changes. The same commit in
another checkout produces the same fingerprint. Local changes and untracked
files do not affect it. Inspection starts no repository commands and writes
no Whirlwind state or project configuration.

- Go modules use `go.mod` and tracked source and tests. In a workspace, look
  for commands scoped to each module directory.
- Python uses `pyproject.toml`, `setup.py`, or `pytest.ini` and tracked source
  or tests. Build and test suggestions assume applicable tooling such as
  `build` and `pytest` is installed.
- TypeScript and JavaScript packages use the named `build` and `test` scripts
  when declared in `package.json`. The report shows which lockfile, package
  manager declaration, or ancestor workspace supports each candidate. Workspace
  matching supports literal paths, ordinary globs, and a trailing `/**`.
  Conflicting managers appear as separate low-confidence candidates.

High confidence means source or test files and explicit declarations support
the command. Medium confidence uses an inherited or conventional signal. Low
confidence calls out an unresolved choice, such as a runner inferred from test
filenames. Confidence describes the evidence for proposing a command. It
does not certify that the command can run or pass.

The JSON report uses `repository.version` for the schema version. Each entry
in `repository.candidates` includes an `id`, `kind`, `directory` relative to the
checkout root, tokenized `argv`, `confidence`, `evidence`, and `smoke_eligible`.
A result may contain multiple components and zero or more candidates.
Inspection skips hidden directories, common dependency and build directories,
and non-regular Git entries. Git tree listings above 8 MiB are rejected. Manifest
contents larger than 128 KiB are skipped with a warning. Inspection reads at
most 16 MiB of manifest contents.

## Approve one offline smoke check

Use a trusted fixture or review the exact commit and candidate before approving.
A Go test executes repository code. Whirlwind supports only the built-in Go
test smoke check, and requires an already-local, operator-trusted Linux image
pinned by repository digest and the existing rootless Docker verifier. It
exports the approved Git tree read-only, uses a private temporary directory,
and runs with no container network or inherited host credentials. Runtime is
bounded to 90 seconds per test command. Dependencies must be vendored or
available in the image.

```sh
./bin/whirlwind onboard --json /path/to/checkout
./bin/whirlwind onboard --json \
  --smoke '<candidate id>' --approve '<fingerprint>' \
  --image '<local image@sha256:digest>' /path/to/checkout
```

A stale fingerprint or ineligible candidate is refused. A passing smoke
result requires an explicit passing Go test and verified container cleanup.
The command exits nonzero for a refusal, failed test, inconclusive check, or
runtime error. When execution is attempted, it reports a private evidence
directory containing the verifier report and bounded output streams. A smoke
result has no effect on registration or project policy approval.

## Reproduce with disposable fixtures

Run the launcher integration tests. They inspect a mixed checkout, check
candidate ambiguity and false positives, and exercise the approval refusals.

```sh
node --test scripts/whirlwind-onboard.test.mjs
```

Set `WHIRLWIND_TEST_OFFLINE_DOCKER_IMAGE` to an already-local Linux Go image
by repository digest to also execute the confined Go check. The test checks
that the frozen repository is read-only, the caller's environment sentinel is
absent, and cleanup is verified.

```sh
WHIRLWIND_TEST_OFFLINE_DOCKER_IMAGE='golang@sha256:<local digest>' \
  node --test scripts/whirlwind-onboard.test.mjs
```
