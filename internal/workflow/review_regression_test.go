package workflow

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	ctxengine "whirlwind/internal/context"
	"whirlwind/internal/model"
	"whirlwind/internal/provider"
	"whirlwind/internal/store"
	"whirlwind/internal/verification"
)

func TestNamedRegressionRejectsUnrelatedFailureAndSkip(t *testing.T) {
	ref := model.FindingRegression{Package: "example.org/workout", Test: "TestRetryLogsOnce"}
	line := func(action, name string) string {
		return `{"Action":"` + action + `","Package":"example.org/workout","Test":"` + name + `"}` + "\n"
	}
	red := line("run", ref.Test) + line("fail", ref.Test) + line("fail", "")
	green := line("run", ref.Test) + line("pass", ref.Test) + line("pass", "")
	for _, tc := range []struct {
		body, action string
		want         bool
	}{
		{red, "fail", true}, {green, "pass", true},
		{line("run", "TestOther") + line("fail", "TestOther"), "fail", false},
		{line("run", ref.Test) + line("skip", ref.Test), "pass", false},
		{line("fail", ref.Test), "fail", false},
		{red + line("run", "TestOther") + line("fail", "TestOther"), "fail", false},
		{red + green, "fail", false},
		{"unstructured error\n" + red, "fail", false},
	} {
		if got := namedRegressionResult([]byte(tc.body), ref, tc.action); got != tc.want {
			t.Errorf("named result(%q, %s) = %v, want %v", tc.body, tc.action, got, tc.want)
		}
	}
}

func TestReviewerResolutionKeepsBlockerUntilNamedRepairAndRecallsAcrossTasks(t *testing.T) {
	ctx := t.Context()
	e, task, repo := testEngine(t)
	project, err := e.Project(ctx, task.ProjectID)
	requireWorkflowSuccess(t, err)
	project.ManagedPolicy, project.Policy.ProjectMemory = true, true
	check := model.Check{Name: "workout-go", Command: []string{"go", "test", "-json", "-count=1", "."}}
	project.Policy.Checks = []model.Check{check}
	write := func(name, contents string) {
		requireWorkflowSuccess(t, os.WriteFile(filepath.Join(repo, name), []byte(contents), 0600))
	}
	commit := func(note string) string {
		submissionGit(t, repo, "add", ".")
		submissionGit(t, repo, "commit", "-m", note)
		return submissionGit(t, repo, "rev-parse", "HEAD")
	}
	write("go.mod", "module example.org/workout\n\ngo 1.26\n")
	write("counter.go", "package workout\nfunc Logs() int { return 2 }\n")
	write("units.go", "package workout\nfunc Units() int { return 0 }\n")
	broken := commit("Broken retry")
	f := model.Finding{ID: "workout-retry", File: "counter.go", Line: 2,
		Message: "Retry logs the same set twice.", Blocking: true, Regression: &model.FindingRegression{
			CheckID: check.Name, Package: "example.org/workout", Test: "TestRetryLogsOnce", TestFile: "counter_test.go",
		}}
	task.IdeaID, task.Worktree, task.Base, task.ReviewedCommit = "idea", repo, broken, broken
	task.ChecksPassed, task.ReviewID = true, task.ID+":1:1"
	task.Plan = &model.PlanSpecification{Requirements: []model.Requirement{{ID: "retry", Outcome: "One log entry per set even after retry."}}}
	task.LastAttemptID = "current-repair"
	task.ImplementationAttempts = []string{"old-repair", task.LastAttemptID}
	makeReview := func(id, head string, finding model.Finding) model.Review {
		return model.Review{
			Findings: []model.Finding{finding}, Adherence: &model.Adherence{Accepted: true, Score: 100, Total: 1, Passed: 1, Results: []model.RequirementResult{{ID: "retry", Status: "pass"}}},
			Provenance: &model.Provenance{ReviewID: id, Task: task.ID, PlanVersion: task.PlanVersion, Head: head, Base: task.Base, PolicyHash: project.PolicyHash},
		}
	}
	prior := makeReview(task.ReviewID, broken, f)
	initial := taskStep{Engine: e, ctx: ctx, project: project, task: task}
	initial.task.ReviewID = ""
	prior.Findings[0].RegressionOrigin = "invalid model supplied revision"
	requireWorkflowSuccess(t, initial.checkReviewRegressions(&prior, broken))
	if prior.Findings[0].RegressionOrigin != broken {
		t.Fatal("the model chose the verified baseline")
	}
	prior.Summary = "long review narrative not necessary on retry"
	prior.Requirements = []model.RequirementResult{{ID: "required-retry", Status: "unverified"}, {ID: "already-passed", Status: "pass"}}
	requireWorkflowSuccess(t, e.Store.Put(ctx, "reviews", task.ReviewID, prior, 0))
	step := taskStep{Engine: e, ctx: ctx, project: project, task: task}
	focused, err := step.repairFindings("")
	requireWorkflowSuccess(t, err)
	if !strings.Contains(focused, f.Regression.Test) || !strings.Contains(focused, "required-retry") ||
		strings.Contains(focused, prior.Summary) || strings.Contains(focused, "already-passed") {
		t.Fatalf("repair handoff omitted the witness or included unrelated history: %s", focused)
	}
	step.task.Stage = "repair"
	const handoffMarker = "Keep unaffected workout logs."
	step.task.Handoff.CompletedWork = []string{handoffMarker}
	basePrompt, err := step.reviewRepairPrompt("", "")
	requireWorkflowSuccess(t, err)
	run := agentRun{Engine: e, ctx: ctx, task: step.task, input: provider.Input{Role: "code", CWD: repo, Prompt: basePrompt}}
	run.prepareHandoff()
	for _, want := range []string{f.Regression.Test, "required-retry", "regression_origin", "Repair checkpoint: current HEAD"} {
		if !strings.Contains(run.input.Prompt, want) {
			t.Fatalf("combined repair prompt lost %q", want)
		}
	}
	if strings.Count(run.input.Prompt, handoffMarker) != 1 || strings.Contains(run.input.Prompt, "already-passed") {
		t.Fatalf("combined repair prompt repeated or reopened work: %s", run.input.Prompt)
	}
	run.task.HostCheckFailures, run.task.Error = 1, "focused host finding"
	run.input.Prompt = "focused host finding"
	run.prepareHandoff()
	if run.input.Prompt != "focused host finding" {
		t.Fatal("focused host repair received unrelated handoff or checkpoint guidance")
	}

	claim := f
	claim.Resolved, claim.Blocking, claim.Regression = true, false, nil
	write("counter_test.go", "package workout\nimport \"testing\"\nfunc TestRetryLogsOnce(t *testing.T) { if Logs() != 1 { t.Fatal(\"expected a single workout entry\") } }\n")
	runCheck := func(want int) (tddCheck, []byte) {
		t.Helper()
		cmd := exec.CommandContext(ctx, check.Command[0], check.Command[1:]...)
		cmd.Dir = repo
		data, err := cmd.CombinedOutput()
		if want == 0 && err != nil {
			t.Fatalf("green fixture: %v: %s", err, data)
		}
		if want != 0 {
			if e, ok := err.(*exec.ExitError); !ok || e.ExitCode() != want {
				t.Fatalf("red fixture: %v: %s", err, data)
			}
		}
		snap, prod, tests, files, err := codingSnapshotManifest(ctx, repo)
		requireWorkflowSuccess(t, err)
		raw := verification.Result{Name: check.Name, Command: check.Command, Passed: want == 0, ExitCode: &want}
		if want != 0 {
			raw.Error = "exit status 1"
		}
		entry := tddCheck{Task: task.ID, PlanVersion: task.PlanVersion, CheckID: check.Name,
			Passed: want == 0, Phase: "green", Snapshot: snap, Production: prod, Tests: tests, Files: files, RawResult: &raw}
		if want != 0 {
			entry.Phase = "red"
		}
		return entry, data
	}
	red, redOutput := runCheck(1)
	write("counter.go", "package workout\nfunc Logs() int { return 1 }\n")
	green, greenOutput := runCheck(0)
	fixed := commit("Fix retry and protect it")
	persistCheck := func(attempt string, pair tddCheck, output []byte) {
		t.Helper()
		if _, err := e.Store.Get(ctx, "sessions", attempt); err == store.ErrNotFound {
			requireWorkflowSuccess(t, e.Store.Put(ctx, "sessions", attempt, model.Attempt{AttemptID: attempt, ProjectID: task.ProjectID, Task: task.ID, Role: "code"}, 0))
		}
		var raw = *pair.RawResult
		artifact, err := e.Store.Capture(ctx, attempt, "tdd_check:"+check.Name, "text/plain", output, store.MessagePayloadLimit, false)
		requireWorkflowSuccess(t, err)
		pair.AttemptID, pair.OutputArtifact, raw.OutputArtifact = attempt, artifact.ID, artifact.ID
		pair.RawResult = &raw
		requireWorkflowSuccess(t, e.Store.Put(ctx, "tdd_checks", store.ID(), pair, 0))
	}
	assertBlocked := func() model.Review {
		t.Helper()
		review := makeReview(task.ID+":1:2", fixed, claim)
		requireWorkflowSuccess(t, step.checkReviewRegressions(&review, fixed))
		if Accepted(review, true) || review.Findings[0].Resolved || !review.Findings[0].Blocking || review.Findings[0].Regression == nil {
			t.Fatalf("unproven model closure dropped the blocker: %+v", review.Findings)
		}
		return review
	}
	stagnant := assertBlocked() // A Coder that omitted the check cannot satisfy a model resolution.
	for range 5 {
		requireWorkflowSuccess(t, step.applyReview(stagnant))
		if step.task.Stage != "repair" {
			t.Fatalf("unproven repair progressed to %s", step.task.Stage)
		}
	}
	if step.task.Recoveries != 1 || step.task.Handoff.NextAction != "recover with new context or another provider" {
		t.Fatalf("identical proof failures did not reach the recovery checkpoint: %+v", step.task.Progress)
	}
	persistCheck("old-repair", red, redOutput)
	persistCheck("old-repair", green, greenOutput)
	assertBlocked() // The same check from another attempt cannot be borrowed.
	persistCheck(task.LastAttemptID, red, redOutput)
	assertBlocked()
	persistCheck(task.LastAttemptID, green, greenOutput)
	accepted := makeReview(task.ID+":1:2", fixed, claim)
	requireWorkflowSuccess(t, step.checkReviewRegressions(&accepted, fixed))
	if !Accepted(accepted, true) || !accepted.Findings[0].Resolved {
		t.Fatalf("named test did not resolve the finding: %+v", accepted.Findings)
	}
	step.task.ChecksPassed = false
	requireWorkflowSuccess(t, step.applyReview(accepted))
	if step.task.Stage != "repair" {
		t.Fatalf("verified correction bypassed existing mandatory checks: %s", step.task.Stage)
	}
	step.task.ChecksPassed = true
	requireWorkflowSuccess(t, step.applyReview(accepted))
	if step.task.Stage != "submitting" || len(step.task.Handoff.CompletedCriteria) != 1 {
		t.Fatalf("proved repair with passing checks did not become accepted: %s %+v", step.task.Stage, step.task.Handoff.CompletedCriteria)
	}

	second := model.Finding{ID: "workout-units", File: "units.go", Message: "Record one unit.", Blocking: true,
		Regression: &model.FindingRegression{CheckID: check.Name, Package: f.Regression.Package, Test: "TestUnits", TestFile: "units_test.go"}}
	firstRound := makeReview(task.ID+":1:3", fixed, claim)
	firstRound.Findings = append(firstRound.Findings, second)
	step.verifiedRegressions = nil
	requireWorkflowSuccess(t, step.checkReviewRegressions(&firstRound, fixed))
	if Accepted(firstRound, true) || !firstRound.Findings[0].Resolved || firstRound.Findings[0].RegressionTestSource == "" {
		t.Fatalf("first round did not retain a verified A while B remained open: %+v", firstRound.Findings)
	}
	requireWorkflowSuccess(t, e.Store.Put(ctx, "reviews", firstRound.Provenance.ReviewID, firstRound, 0))
	requireWorkflowSuccess(t, step.rememberReviewRegressions(firstRound))
	for _, change := range step.pending {
		if change.Kind == reviewRegressionKind {
			t.Fatal("a partially accepted round taught future tasks")
		}
	}
	step = taskStep{Engine: e, ctx: ctx, project: project, task: task}
	step.task.ReviewedCommit, step.task.ReviewID = fixed, firstRound.Provenance.ReviewID
	step.task.LastAttemptID, step.task.VerificationID = "second-repair", "current-verification"
	step.task.ImplementationAttempts = append(step.task.ImplementationAttempts, step.task.LastAttemptID)

	write("units_test.go", "package workout\nimport \"testing\"\nfunc TestUnits(t *testing.T) { if Units() != 1 { t.Fatal(\"expected one unit\") } }\n")
	redB, outputB := runCheck(1)
	write("units.go", "package workout\nfunc Units() int { return 1 }\n")
	greenB, outputBoth := runCheck(0)
	persistCheck(step.task.LastAttemptID, redB, outputB)
	persistCheck(step.task.LastAttemptID, greenB, outputBoth)
	second.Resolved = true
	// B is fixed, but an intervening change breaks A. Old green output
	// cannot authorize an acceptance of the different candidate.
	write("counter.go", "package workout\nfunc Logs() int { return 2 }\n")
	regressed := commit("Fix units but regress retries")
	runCheck(1)
	write("counter.go", "package workout\nfunc Logs() int { return 1 }\n")
	final := commit("Fix both behaviors")
	saveVerification := func(head string, output []byte) {
		artifact, err := e.Store.Capture(ctx, step.task.LastAttemptID, "check:"+check.Name, "text/plain", output, store.MessagePayloadLimit, false)
		requireWorkflowSuccess(t, err)
		result := *greenB.RawResult
		result.OutputArtifact = artifact.ID
		proof := model.Provenance{Task: task.ID, PlanVersion: task.PlanVersion, Base: task.Base, PolicyHash: project.PolicyHash, Head: head, VerificationID: step.task.VerificationID}
		version := 0
		if row, err := e.Store.Get(ctx, "verification", step.task.VerificationID); err == nil {
			version = row.Version
		}
		requireWorkflowSuccess(t, e.Store.Put(ctx, "verification", step.task.VerificationID, map[string]any{
			"stage": "complete", "provenance": proof, "report": verification.Report{Passed: true, Results: []verification.Result{result}},
		}, version))
	}
	saveVerification(final, outputBoth)
	rejected := makeReview(task.ID+":1:4", regressed, second)
	requireWorkflowSuccess(t, step.checkReviewRegressions(&rejected, regressed))
	if Accepted(rejected, true) {
		t.Fatal("earlier green proof was accepted for a different commit")
	}
	withoutA := []byte{}
	for _, line := range strings.SplitAfter(string(outputBoth), "\n") {
		if !strings.Contains(line, f.Regression.Test) {
			withoutA = append(withoutA, line...)
		}
	}
	saveVerification(final, withoutA)
	omitted := makeReview(task.ID+":1:4", final, second)
	step.verifiedRegressions = nil
	requireWorkflowSuccess(t, step.checkReviewRegressions(&omitted, final))
	if Accepted(omitted, true) {
		t.Fatal("generic green without the carried named test was accepted")
	}
	saveVerification(final, outputBoth)
	accepted = makeReview(task.ID+":1:4", final, second)
	step.verifiedRegressions = nil
	requireWorkflowSuccess(t, step.checkReviewRegressions(&accepted, final))
	if !Accepted(accepted, true) || len(step.verifiedRegressions) != 2 {
		t.Fatalf("final candidate did not re-prove and retain both behaviors: %+v", accepted.Findings)
	}
	requireWorkflowSuccess(t, e.Store.Put(ctx, "reviews", accepted.Provenance.ReviewID, accepted, 0))
	requireWorkflowSuccess(t, step.rememberReviewRegressions(accepted))
	requireWorkflowSuccess(t, e.Store.Write(ctx, step.pending, nil))

	next := task
	next.ID, next.Stage = "another-task", "coding"
	next.Plan = &model.PlanSpecification{Units: []model.Unit{{ID: "retry", AllowedPaths: []string{"counter.go", "units.go"}}}}
	agent := agentRun{Engine: e, ctx: ctx, project: project, task: next,
		input: provider.Input{Role: "code", UnitID: "retry", CWD: repo}, index: ctxengine.Index{Commit: final}}
	if prompt := agent.reviewRegressionPrompt(maxMemoryPromptBytes); !strings.Contains(prompt, f.Regression.Test) ||
		!strings.Contains(prompt, "Retry logs the same set twice") || !strings.Contains(prompt, "TestUnits") {
		t.Fatalf("unrecalled proof: %q", prompt)
	}
	if recall := agent.reviewRegressionPrompt(64); recall != "" {
		t.Fatalf("recall exceeded its remaining budget: %q", recall)
	}
	agent.project.ID = "different-project"
	if got := agent.reviewRegressionPrompt(maxMemoryPromptBytes); got != "" {
		t.Fatalf("cross-project recall: %q", got)
	}
	agent.project = project
	requireWorkflowSuccess(t, e.Store.ClearProjectRoleMemory(ctx, project.ID, "review", 0))
	if got := agent.reviewRegressionPrompt(maxMemoryPromptBytes); got == "" {
		t.Fatal("clearing a different role erased the Coder lesson")
	}
	write("counter_test.go", "package workout\n")
	agent.index.Commit = commit("Change the retained regression")
	if got := agent.reviewRegressionPrompt(maxMemoryPromptBytes); strings.Contains(got, f.Regression.Test) {
		t.Fatalf("stale witness recalled: %q", got)
	}
	agent.index.Commit = final
	requireWorkflowSuccess(t, e.Store.ClearProjectRoleMemory(ctx, project.ID, "code", 0))
	if got := agent.reviewRegressionPrompt(maxMemoryPromptBytes); got != "" {
		t.Fatalf("cleared witness recalled: %q", got)
	}
}

func TestRegressionWitnessRejectsChangedHelper(t *testing.T) {
	const target = "counter.go"
	pair := tddPair{
		red:   tddCheck{Files: map[string]string{target: "old", "helper_test.go": "same"}},
		green: tddCheck{Files: map[string]string{target: "fixed", "helper_test.go": "same"}},
	}
	if !isolatedRegressionChange(pair, target) {
		t.Fatal("exact target-only change did not qualify")
	}
	pair.green.Files["helper_test.go"] = "rewritten"
	if isolatedRegressionChange(pair, target) {
		t.Fatal("changed test helper could masquerade as proof")
	}
	delete(pair.green.Files, "helper_test.go")
	if isolatedRegressionChange(pair, target) {
		t.Fatal("removed test helper could masquerade as proof")
	}
	delete(pair.red.Files, "helper_test.go")
	pair.green.Files["other_test.go"] = "added"
	if isolatedRegressionChange(pair, target) {
		t.Fatal("added test helper could masquerade as proof")
	}
}

func TestRegressionMemoryRetainsOnlyNewestProjectLessons(t *testing.T) {
	e, task, _ := testEngine(t)
	ctx := t.Context()
	prior := task.ProjectID + ":old"
	requireWorkflowSuccess(t, e.Store.Put(ctx, reviewRegressionKind, prior, struct{}{}, 0))
	requireWorkflowSuccess(t, e.Store.Put(ctx, reviewRegressionKind, "other:keep", struct{}{}, 0))
	for i := range 64 {
		id := fmt.Sprintf("%s:new-%02d", task.ProjectID, i)
		requireWorkflowSuccess(t, e.Store.Put(ctx, reviewRegressionKind, id, struct{}{}, 0))
	}
	if _, err := e.Store.Get(ctx, reviewRegressionKind, prior); err != store.ErrNotFound {
		t.Fatalf("old lesson was not pruned: %v", err)
	}
	requireWorkflowSuccess(t, e.Store.ClearProjectRoleMemory(ctx, task.ProjectID, "code", 0))
	_, err := e.Store.Get(ctx, reviewRegressionKind, "other:keep")
	requireWorkflowSuccess(t, err)
}
