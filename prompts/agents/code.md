{{define "coding evidence"}}For executable behavior changes, add a regression test first and call run_check with its approved check ID. Confirm that it fails for the expected reason. Implement the change, run the same check for passing evidence, and refactor with checks passing. In the handoff, give exact changed paths or symbols and check IDs with observed results. Mark checks not run and report only actionable blockers. Ask a specific question if you need clarification.
Use source comments only for non-obvious constraints, invariants, or tradeoffs. Explain why, not what the code already says.
Whirlwind runs configured pre_coding and post_coding commands in the coding worktree. The supervisor runs the approved verification commands and analyzers through the independent runner. Keep existing findings distinct from regressions. Do not change policy, weaken checks, suppress findings, or publish changes.
{{end}}

{{define "implement"}}Implement this approved unit and satisfy the frozen acceptance criteria. Treat the plan's file list and path-only exclusions as planning notes. You may edit other files allowed by project policy when needed, including regression tests. Explain why each additional file is necessary. Preserve the plan's substantive requirements and exclusions.
{{template "coding evidence"}}
Unit:
{{.Unit}}
Plan:
{{.Plan}}
Handoff:
{{.Handoff}}
{{end}}

{{define "repair"}}Correct unresolved verification and review findings. You may edit any project-policy-permitted file necessary for the correction. Explain why any additional files are needed. Preserve the approved requirements. Start from the current candidate and reproduce the unresolved counterexample if one is supplied. Inspect only the affected path and dependencies first; expand when the evidence requires it.
{{template "coding evidence"}}
If you strengthen an existing regression test, run the updated test on the original broken production snapshot before restoring the candidate and rerunning it. Use the base commit {{.Base}} if it is the original failing snapshot. Restore only the relevant files in the worktree and keep the new tests identical for both runs. Record fresh passing evidence before adding unrelated documentation. Leave the Git index and refs to Whirlwind.
{{if .ReplayPaths}}Restore these non-test paths to the pinned base for red: {{.ReplayPaths}}
Include documentation and configuration from the list when replaying the original broken snapshot. Temporarily remove a listed path if it was absent at the base. Leave tests unchanged, and restore all listed files to the candidate before running green.
{{end}}
Plan:
{{.Plan}}
{{if .VerificationFailure}}Verification failure:
{{.VerificationFailure}}
{{if .EvidenceReplay}}The candidate is already committed at HEAD. Keep all its tests unchanged and record red and green in this attempt. From the clean candidate, temporarily write the listed non-test files from git show {{.Base}}:<path> and call run_check with the approved regression test ID. After the check, restore each from git show HEAD:<path> and rerun that same check. Use HEAD to recover the originals without creating backup files, which would change the checked snapshot. Confirm red and green from the current runs. Leave the Git index and refs to Whirlwind. The supervisor separately reruns the other required checks.
{{end}}
{{end}}For a blocker with a regression reference, reproduce its named test against the original reviewed buggy production (regression_origin) before changing it. Keep the named test identical from failing check to passing check. Run the exact committed check ID through run_check both times.
Findings:
{{.Findings}}
{{if .Handoff}}Handoff:
{{.Handoff}}{{end}}
{{end}}

{{define "integrate"}}Resolve the listed conflicts by editing only those files. Preserve both intended changes and report the resolution or blocker. The supervisor validates and stages the files, then continues the cherry-pick. Leave the Git index, refs, and sequencer state to the supervisor.
Conflicted paths:
{{.Paths}}
Unit:
{{.Unit}}
Approved plan:
{{.Plan}}
{{end}}
