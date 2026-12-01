# November 29 feature audit follow-up

This December 1, 2026 snapshot updates the [feature audit index][119] for
the November 29 revision `d98d0be29c14282fe14fdf83a1873a6d345595cc`. It records
GitHub issue status and changes reachable from [main at `6532938`][6532938],
tree `0a6831f4e520181052ab8d7d50a9e53fd4870a02`. Requirement-level evidence lives
in the [current evidence ledger](design/whirlwind-plan-current-evidence.json)
and [#14](https://github.com/nirmalhk7/whirlwind/issues/14).

## Closed on GitHub

| Issue | Landed change |
| --- | --- |
| [#95][95] | Legacy state detection and parity-v1 recovery guidance. [`c1a9b97`][c1a9b97] |
| [#104][104] | Versioned portable delivery evidence with offline integrity and revision checks. [`ba2be29`][ba2be29] |
| [#105][105] | Private command and role-queue socket contracts, shipped entry-point fixtures and legacy flag diagnostics. [`40e746c`][40e746c] [`efb469a`][efb469a] |
| [#108][108] | Split UTF-8 decoding with launcher framing and size regression coverage. [`ab871c5`][ab871c5] |
| [#109][109] | Doctor checks disposable state and selected settings and reports native readiness separately. [`0f30c94`][0f30c94] |
| [#110][110] | Canonical state paths across launcher, supervisor and dashboard. [`4d40ca3`][4d40ca3] |
| [#111][111] | Project-scoped exact-match suppression for generated ideas and explicit reconsideration. [`2fc20d8`][2fc20d8] |
| [#112][112] | Bounded project evidence drives Ideation memory selection. [`6440148`][6440148] |
| [#115][115] | Versioned parity-v1 SQLite compatibility, refusal and isolated rollback fixtures. [`828c7c9`][828c7c9] |
| [#116][116] | Log follower detects same-inode replacement when the prefix changes. [`7a3f004`][7a3f004] |
| [#118][118] | `golang.org/x/mod` pinned to `v0.40.0`. [`fd488e6`][fd488e6] |

## Open follow-ups

| Issue | Landed evidence and remaining acceptance |
| --- | --- |
| [#96][96] | UTF-8 and input bounds landed. Validated lesson ranking and bounded refresh across long-running sessions still need evidence. [`b8ac003`][b8ac003] |
| [#97][97] | SQLite snapshot, inspection-only restore and retention preview landed. Complete recovery sets and safe resumption of restored paused work remain open. [`81a9cc9`][81a9cc9] [`d5ca745`][d5ca745] |
| [#98][98] | Saved provenance is checked on recall. Automatic quarantine, validation, promotion, invalidation and operator rollback remain open. [`463b568`][463b568] |
| [#99][99] | Fallback retains the saved context pack. A fixture covers policy and budget preservation. Full restart and provider-handoff qualification across decisions, criteria and stop state remains open. [`dbcba62`][dbcba62] [`931d74d`][931d74d] |
| [#100][100] | Interrupted integration and local Git/SQLite delivery have targeted coverage. The wider process launch, checkpoint, sleep/wake, clock and disconnect fault matrix remains open. [`b6d6133`][b6d6133] [`0cab4b7`][0cab4b7] |
| [#101][101] | Opt-in reuse checks declared dependency files and rejects unstable inputs. Toolchain and environment identity and matched retrieval evidence remain open. [`2e6e38f`][2e6e38f] [`3235b79`][3235b79] |
| [#102][102] | Matched evaluation requirements are documented. Matched runs and measured outcomes remain prerequisites for changing defaults. [`1300139`][1300139] |
| [#103][103] | Stage and operation attribution and delayed reconciliation landed. Whole-task reconciliation across roles, retries and background work still needs end-to-end evidence. [`2e2a7e6`][2e2a7e6] [`854ac15`][854ac15] |
| [#106][106] | Inspection exposes saved blockers, permitted next actions and uncertain budget. Version-checked corrections and affected-only revalidation remain open. [`dde0283`][dde0283] |
| [#107][107] | Archive packaging adds the launcher, runtime files, onboarding binary and a no-Go acceptance check. macOS archive qualification and authenticated provider qualification remain open. [`6532938`][6532938] |
| [#113][113] | Offline Docker manifest and runner fixtures exist. Release CI still needs a pinned local image and rootless Docker execution for standalone and managed checks. Managed delivery qualification remains in [#69][69]. [Release workflow](../.github/workflows/release.yml) |
| [#114][114] | Existing policy and execution records supply inputs. The versioned, redacted effective capability manifest and its authority checks across resume remain open. [Roadmap](../PLAN.md) |
| [#117][117] | Targeted fixtures distinguish readiness and execution deadlines. Independent and combined race results under contention remain open. [`bd57a12`][bd57a12] |

## Verification scope

The [source conventions run][source-ci] and [CI and release run][release-ci] succeeded on the November 29 audit commit. The [original audit][119] records its macOS native nono checks, seeded Basera workflow, local race failures and Qlty findings. Those observations are historical for this snapshot.

On Linux amd64 with Go 1.26.11 and Node 24, formatting, architecture, vet and
command builds passed. The evidence ledger validator passed, as did seven
release guard fixtures and nine focused launcher fixtures. The extracted
Linux archive passed read-only onboarding, dashboard reconnect and supervisor
lifecycle checks with Go absent from its PATH.

Focused Go fixtures passed for SQLite compatibility and backup, portable
evidence, private transports, Ideation, declared dependency reuse, recovery
inspection, usage attribution and offline Docker manifest validation.
The provider handoff and Git ref lock recovery fixtures failed in the first
pass and passed together on a focused rerun. The first pass reported a denied
`/proc` environment read and an occupied delivery worktree, respectively.
Those reruns leave the broader recovery and race acceptance open.

The command dependency graph contained only the `x/mod` module-file packages
and their helpers. Qlty, native macOS execution, rootless Docker execution,
authenticated providers and the full race suite remain outside this run.

Live provider qualification remains in [#6][6] and [#25][25]. Native isolation breadth, scanner qualification, concurrent correction and delivery, and frozen-revision acceptance remain in [#7][7], [#8][8], [#9][9], [#10][10] and [#15][15]. The audit index can be resolved independently of these issues.

[source-ci]: https://github.com/nirmalhk7/whirlwind/actions/runs/46298124069
[release-ci]: https://github.com/nirmalhk7/whirlwind/actions/runs/46298124034
[6]: https://github.com/nirmalhk7/whirlwind/issues/6
[7]: https://github.com/nirmalhk7/whirlwind/issues/7
[8]: https://github.com/nirmalhk7/whirlwind/issues/8
[9]: https://github.com/nirmalhk7/whirlwind/issues/9
[10]: https://github.com/nirmalhk7/whirlwind/issues/10
[15]: https://github.com/nirmalhk7/whirlwind/issues/15
[25]: https://github.com/nirmalhk7/whirlwind/issues/25
[69]: https://github.com/nirmalhk7/whirlwind/issues/69
[95]: https://github.com/nirmalhk7/whirlwind/issues/95
[96]: https://github.com/nirmalhk7/whirlwind/issues/96
[97]: https://github.com/nirmalhk7/whirlwind/issues/97
[98]: https://github.com/nirmalhk7/whirlwind/issues/98
[99]: https://github.com/nirmalhk7/whirlwind/issues/99
[100]: https://github.com/nirmalhk7/whirlwind/issues/100
[101]: https://github.com/nirmalhk7/whirlwind/issues/101
[102]: https://github.com/nirmalhk7/whirlwind/issues/102
[103]: https://github.com/nirmalhk7/whirlwind/issues/103
[104]: https://github.com/nirmalhk7/whirlwind/issues/104
[105]: https://github.com/nirmalhk7/whirlwind/issues/105
[106]: https://github.com/nirmalhk7/whirlwind/issues/106
[107]: https://github.com/nirmalhk7/whirlwind/issues/107
[108]: https://github.com/nirmalhk7/whirlwind/issues/108
[109]: https://github.com/nirmalhk7/whirlwind/issues/109
[110]: https://github.com/nirmalhk7/whirlwind/issues/110
[111]: https://github.com/nirmalhk7/whirlwind/issues/111
[112]: https://github.com/nirmalhk7/whirlwind/issues/112
[113]: https://github.com/nirmalhk7/whirlwind/issues/113
[114]: https://github.com/nirmalhk7/whirlwind/issues/114
[115]: https://github.com/nirmalhk7/whirlwind/issues/115
[116]: https://github.com/nirmalhk7/whirlwind/issues/116
[117]: https://github.com/nirmalhk7/whirlwind/issues/117
[118]: https://github.com/nirmalhk7/whirlwind/issues/118
[119]: https://github.com/nirmalhk7/whirlwind/issues/119
[c1a9b97]: https://github.com/nirmalhk7/whirlwind/commit/c1a9b97e13f1594afde3201ec33794c61b227d32
[ba2be29]: https://github.com/nirmalhk7/whirlwind/commit/ba2be296b57a68eac03acad885ecba0714686b80
[40e746c]: https://github.com/nirmalhk7/whirlwind/commit/40e746cb87e1f9a14956f25c3a5f1980136b218d
[efb469a]: https://github.com/nirmalhk7/whirlwind/commit/efb469a7664804a1ea0b7263b2546623d5c5e69c
[ab871c5]: https://github.com/nirmalhk7/whirlwind/commit/ab871c5b219895a280afb21f66425c3ca32fbead
[0f30c94]: https://github.com/nirmalhk7/whirlwind/commit/0f30c941befde7cb0525ab4746acae1cde79b610
[4d40ca3]: https://github.com/nirmalhk7/whirlwind/commit/4d40ca392b84fd3e55b15a52dedb50cbe18daf72
[2fc20d8]: https://github.com/nirmalhk7/whirlwind/commit/2fc20d85a071bf8ec31f978869eadb9695b6deba
[6440148]: https://github.com/nirmalhk7/whirlwind/commit/6440148856d8490ffeef0e826e6f181f4f531ce6
[828c7c9]: https://github.com/nirmalhk7/whirlwind/commit/828c7c96610ba15a9f64b0daa76f7c96da9a29bc
[7a3f004]: https://github.com/nirmalhk7/whirlwind/commit/7a3f0044ab3125673152e5f20d50a86534a4ae8c
[fd488e6]: https://github.com/nirmalhk7/whirlwind/commit/fd488e65b88285c2368db64a571a9c506c9e413a
[b8ac003]: https://github.com/nirmalhk7/whirlwind/commit/b8ac00305865d8b4d29dedefc5990ab365ae5a1c
[81a9cc9]: https://github.com/nirmalhk7/whirlwind/commit/81a9cc916457b89e7362be6de40169c92ffe784a
[d5ca745]: https://github.com/nirmalhk7/whirlwind/commit/d5ca745fa775278f3e31fcf83a2197f6b19d32b1
[463b568]: https://github.com/nirmalhk7/whirlwind/commit/463b5685f8955ee25432b0ac76845f7960aa8cb0
[dbcba62]: https://github.com/nirmalhk7/whirlwind/commit/dbcba62f8952b7265035073b7a8bd74785ff9948
[931d74d]: https://github.com/nirmalhk7/whirlwind/commit/931d74dc9fdb833e5c6439d112a6493575271ada
[b6d6133]: https://github.com/nirmalhk7/whirlwind/commit/b6d61330e90c4cc68e233128116a6ab40a843e91
[0cab4b7]: https://github.com/nirmalhk7/whirlwind/commit/0cab4b76afd93dce7ae77da20141d9a1b97c4b1f
[2e6e38f]: https://github.com/nirmalhk7/whirlwind/commit/2e6e38f430f0d041b8efd84a11188da5c5dff2ec
[3235b79]: https://github.com/nirmalhk7/whirlwind/commit/3235b79dea32c09d1b61aea4d89e9c992388cf5a
[1300139]: https://github.com/nirmalhk7/whirlwind/commit/1300139b6212498c0b6df85bee77946be8512339
[2e2a7e6]: https://github.com/nirmalhk7/whirlwind/commit/2e2a7e64592a5a93ac40036ae851d85089387777
[854ac15]: https://github.com/nirmalhk7/whirlwind/commit/854ac158b09e8eb1dd7112db561bef7f7acc1ca4
[dde0283]: https://github.com/nirmalhk7/whirlwind/commit/dde028322a433159147e8dc8cf20bce0783d3059
[6532938]: https://github.com/nirmalhk7/whirlwind/commit/653293854a55f0cdca86f18d7b1274a3cb1f5cc2
[bd57a12]: https://github.com/nirmalhk7/whirlwind/commit/bd57a1255170c2c8c51590eb7f5b2f3fc6c509aa
