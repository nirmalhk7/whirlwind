# Releasing Whirlwind

The [Whirlwind CI and release workflow](../.github/workflows/release.yml) runs
launcher and bridge tests, vet, and builds on branch pushes and pull requests.
Each runner checks its extracted archive against a disposable Git project with
Go absent from the operator's PATH.
Linux race-tests the dashboard and control packages and checks that the
launcher refuses native execution. macOS runs the full Go race suite and the
sandbox suites with pinned nono and Qlty and the locked legacy bridge
dependencies.
The checks have read-only repository access. A manual run from another branch
also runs checks. Publication requires a manual run from `main` in
`nirmalhk7/whirlwind`.

## Publish from main

1. Open **Actions → Whirlwind CI and release → Run workflow** and select
   **main**. GitHub makes manual dispatch available after the workflow is on
   the default branch.
2. Enter the next stable tag as `vMAJOR.MINOR.PATCH`, for example `v0.2.0`.
   Use the major number for incompatible changes, minor for compatible
   features, and patch for compatible fixes. Each number is unpadded. The new
   version must be higher than all existing stable tags and releases.
3. Run the workflow. Both build jobs must pass on the dispatched commit.
   The publisher checks that the commit still heads `main`, creates a tag
   for that exact SHA, uploads the archives and checksums to a draft, and
   verifies the draft and ref before making it public.

The equivalent command is
`gh workflow run release.yml --repo nirmalhk7/whirlwind --ref main -f version=v0.2.0`.
Choose the version before running the command. A workflow token is the only
credential used by CI to publish. Tag rules and Actions permissions still
apply.

If a run stops before creating anything, dispatch again from current `main`.
If it stops after reserving a tag or creating a draft, inspect the run and
the partial release before retrying. The publisher refuses to reuse existing
tags or drafts. It never moves tags or replaces assets. GitHub's immutable
releases setting provides repository-wide protection after publication.

## Release assets

| Archive | Build runner | Runtime |
| --- | --- | --- |
| `whirlwind-linux-amd64.tar.gz` | Linux x86-64 | Dashboard inspection and supported opt-in offline verification |
| `whirlwind-darwin-arm64.tar.gz` | Apple silicon macOS | Native execution requires the locally configured runtime described in the support matrix |

Download your platform's archive and `SHA256SUMS` from the same GitHub release.
Check the archive's SHA-256 against its line in `SHA256SUMS` using
`sha256sum <archive>` on Linux or `shasum -a 256 <archive>` on macOS. The
checksums detect corruption. The archives have no release signature.

Extract into a directory you own. Use the bundled Node launcher, which needs
Node.js 20.9+ and Git. Its supervisor, dashboard, verifier, and onboarding
binaries ship in the archive alongside the runtime bridge files. Go and a
Whirlwind source checkout are only needed for the source build.

```sh
tar -xzf whirlwind-linux-amd64.tar.gz
cd whirlwind-linux-amd64
./bin/whirlwind doctor
./bin/whirlwind onboard --json /path/to/project
./bin/whirlwind start
./bin/whirlwind dashboard
```

Set `WHIRLWIND_SETTINGS_FILE` to select another YAML file. On first start, the
supervisor can seed `settings.yaml` in the install directory. The
[launcher and settings guide](../README.md#run-locally) describes project
registration, state, and lifecycle commands. Keep the extracted directory in
place while the supervisor runs.

The Linux archive supports inspection and opt-in offline verification with
its own Docker and image prerequisites. Native agents and nono-backed checks
require macOS with pinned nono, and live agents need a configured,
authenticated ACP adapter. Managed Qlty checks require their configured
runtime as well. Optional legacy bridges that use npm packages ship with lock
files for supported local setup. See the [support matrix](support.md) for
which workflows and runtime dependencies apply to your platform.
