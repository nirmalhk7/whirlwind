# Whirlwind Plan evidence ledger

The [source ledger](whirlwind-plan-acceptance.json) preserves the read-only
Page capture at sequence 3035 and older checkpoint records. Its old
`status`, mapped commands and local log names are historical. Use the
[current evidence map](whirlwind-plan-current-evidence.json) for assessment.
All 141 rows retain their archived requirement block ID and hash. The Qlty
row also records the canonical Page hash because the archived wording
incorporates the later Gitleaks-only managed-default decision. Section titles
are outside the requirement map.

Evidence records name their tested revision. Revision-bound fixture records
identify their exact command or test, the CI job when applicable, and the
limit of the observation. PR records distinguish open,
merged, and superseded work. Merged and superseded records also identify
the integration or replacement commit. The linked PR describes the tests
and their coverage limits. Every applicable row names its remaining work
and issue numbers. Deferred rows make no implementation claim.

Linux supports inspection, portable tests, and opt-in isolated offline
verification. Native agent supervision and native Qlty verification still
require the supported macOS and nono runtime.

Check ledger structure and, optionally, the named Go outcomes:

```sh
python3 scripts/validate-plan-evidence.py
python3 scripts/validate-plan-evidence.py --go-race-json /path/to/baseline-race.jsonl
```

Collect that optional JSON with `go test -race -json` on the recorded baseline,
selecting the exact test names in `main_fixture_pass` entries. Node and PR
results are reported separately. Passing the validator is not a test run or
release certification.

Release acceptance requires one frozen integrated revision after applicable
repairs. Record new regression, native scanner, configured ACP, and real
terminal evidence for that exact head. This ledger intentionally records
`not_accepted`; do not use it to close release verification.

## Audit at `7e9904a18af2af13270ba5ea0b131824499022d0`

The links below anchor current source and fixture definitions. They do not
record test execution unless the evidence map supplies a tested revision and
receipt. The scoped local audit ran the ledger validator and the Linux
inspection refusal fixture.

| Issue | Evidence and remaining qualification |
| --- | --- |
| [#15](https://github.com/nirmalhk7/whirlwind/issues/15) | Historical CI receipts belong to their recorded revisions. The local refusal fixture and ledger validation cover only this audit. Freeze a candidate and capture the complete regression, terminal, native scanner and authenticated ACP results on it. [Release workflow](../../.github/workflows/release.yml) |
| [#10](https://github.com/nirmalhk7/whirlwind/issues/10) | `TestApprovedPlansForSameRepositoryExecuteConcurrentlyInIndependentWorktrees` and `TestConcurrentApprovedPlansIsolateCorrectionAndReconcileAfterRestart` cover independent worktrees and the portable correction/restart/local-delivery path. Verification is seeded in the delivery fixture. Two native plans still need to pass real verification and review in one session. [Overlap fixture](../../internal/workflow/concurrent_approved_plans_test.go) · [Delivery fixture](../../internal/workflow/concurrent_delivery_recovery_test.go) |
| [#29](https://github.com/nirmalhk7/whirlwind/issues/29) | `TestCandidateUsesStoredQltyRuntimeIdentity` and `TestCaptureQualityIdentityNamesMissingCandidateEvidence` exercise fixture identity and diagnostics. [PR #51](https://github.com/nirmalhk7/whirlwind/pull/51) merged, and current main includes further diagnostics. The named `TestPreparedDefaultConfigurationRunsActualGitleaks` needs an observed pass with the same qualified identity in the native candidate report. [Diagnostic fixtures](../../internal/verification/quality_identity_diagnostic_test.go) · [Native fixture](../../internal/verification/quality_defaults_native_test.go) |
| [#100](https://github.com/nirmalhk7/whirlwind/issues/100) | `TestRestartAfterLaunchCheckpointBeforeAdapter`, `TestExpiredWorkerLeaseFencesLateResultsForEveryRole` and `TestIntegrationCheckpointWriteInterruptedAfterGitCommit` cover specific interruption cases. Keep the combined launch, checkpoint and local-commit recovery matrix open, including sleep/wake, clock movement, storage failure and disconnect where reproducible. [Launch and lease fixtures](../../internal/workflow/runtime_lease_test.go) · [Commit fixture](../../internal/workflow/integration_interruption_test.go) |
| [#101](https://github.com/nirmalhk7/whirlwind/issues/101) | `TestEvidenceReuseRejectsChangedInputsOrExpiredEvidence`, `TestVerificationBindsReuseToDeclaredDependency` and `TestIssueVerificationRequiresStableDeclaredDependencies` define key invalidation and declared-dependency behavior. Production input capture across supported toolchains and environments and a matched context/review coverage comparison remain unverified. [Reuse fixtures](../../internal/workflow/evidence_reuse_test.go) · [Dependency fixture](../../internal/workflow/evidence_dependency_run_test.go) |
| [#105](https://github.com/nirmalhk7/whirlwind/issues/105) | The current API reference documents the private command socket and private HTTP role-queue socket and marks public REST and webhooks historical. `TestLegacyListenerFlagsThroughEntryPoint` exercises preflight warnings and argument validation. `TestRoleQueueHTTPThroughLauncher` has a historical pass at `ff0499b`. Retain a fresh shipped-launcher receipt covering both documented transports and compatibility behavior. [API contract](../../API.md) · [Flag fixture](../../cmd/whirlwind/legacy_flags_test.go) · [Queue fixture](../../cmd/whirlwind/role_queue_launcher_test.go) · [Historical receipt](https://github.com/nirmalhk7/whirlwind/actions/runs/46337889348/job/141582354105) |
| [#106](https://github.com/nirmalhk7/whirlwind/issues/106) | Launcher fixtures cover a saved quota blocker, uncertain spend, and the next action in online and offline inspection. They also exercise the existing pause, save, and reapproval commands, including stale versions and hashes, retention of earlier evidence, and independent eligibility of a second approved task in the same project. The correction boundary is the task version. Fresh worker review and verification after correction and live provider recovery remain unverified by these fixtures. [Recovery inspection fixture](../../cmd/whirlwind/task_recovery_launcher_test.go) · [Correction fixture](../../cmd/whirlwind/task_correction_launcher_test.go) |
| [#113](https://github.com/nirmalhk7/whirlwind/issues/113) | `TestOfflineDockerShippedVerifier` and `TestManagedOfflineVerificationThroughLauncher` require `WHIRLWIND_TEST_OFFLINE_DOCKER_IMAGE`. The Linux release workflow checks native refusal and races dashboard/control packages. It does not enable the rootless Docker fixtures. Standalone and managed setup/candidate CI qualification and report retention remain open. [Standalone fixture](../../internal/verification/job_offline_docker_test.go) · [Managed fixture](../../cmd/whirlwind/managed_offline_test.go) · [Release workflow](../../.github/workflows/release.yml) |
