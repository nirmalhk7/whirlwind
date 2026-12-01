package workflow

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"whirlwind/internal/model"
	"whirlwind/internal/policy"
	"whirlwind/internal/store"
	"whirlwind/internal/testutil/openshell"
	"whirlwind/internal/verification"
)

func TestEvidenceReuseRejectsChangedInputsOrExpiredEvidence(t *testing.T) {
	now := time.Date(2026, 10, 22, 0, 0, 0, 0, time.UTC)
	key := evidenceKey{Tree: "tree", Base: "base", Policy: "policy", PlanVersion: 1, Command: "command", Environment: "env", Executable: "tool"}
	original := cachedCheck{Key: key, VerificationID: "verified", FinishedAt: now.Format(time.RFC3339Nano), Result: verification.Result{Passed: true}}
	if !original.valid(key, now.Add(time.Second), 60) {
		t.Fatal("matching fresh evidence rejected")
	}
	for _, change := range []func(*evidenceKey){func(k *evidenceKey) { k.Tree = "changed" }, func(k *evidenceKey) { k.Base = "changed" }, func(k *evidenceKey) { k.Policy = "changed" }, func(k *evidenceKey) { k.PlanVersion++ }, func(k *evidenceKey) { k.Command = "changed" }, func(k *evidenceKey) { k.Environment = "changed" }, func(k *evidenceKey) { k.Executable = "changed" }} {
		changed := key
		change(&changed)
		if original.valid(changed, now, 60) {
			t.Fatal("changed evidence input reused")
		}
	}
	if original.valid(key, now.Add(61*time.Second), 60) || original.valid(key, now, 0) {
		t.Fatal("expired or undeclared freshness reused")
	}
	original.Result.Passed = false
	if original.valid(key, now, 60) {
		t.Fatal("failure reused as pass")
	}
	original.Result.Passed = true
	original.VerificationID = ""
	if original.valid(key, now, 60) {
		t.Fatal("missing provenance reused")
	}
}

func TestVerificationBindsReuseToDeclaredDependency(t *testing.T) {
	fixture := openshell.Install(t)
	fixture.EnableCommandExecution()
	t.Setenv("WHIRLWIND_OPENSHELL_CLI", fixture.Binary)
	e, task, repo := testEngine(t)
	ctx := context.Background()
	task.Worktree = repo
	project, err := e.Project(ctx, task.ProjectID)
	requireWorkflowSuccess(t, err)
	const dependency = "vendor/versions.lock"
	policyPath := filepath.Join(repo, ".whirlwind.yaml")
	config, err := os.ReadFile(policyPath)
	requireWorkflowSuccess(t, err)
	config = bytes.Replace(config, []byte("    command: [sh, -c, 'test -f result.txt']"), []byte(
		"    command: [/usr/bin/grep, -qx, fixture-version-1, "+dependency+"]\n"+
			"    reusable: true\n    freshness_seconds: 300\n    reuse_dependency_files: ["+dependency+"]"), 1)
	requireWorkflowSuccess(t, os.WriteFile(policyPath, config, 0600))
	submissionGit(t, repo, "add", ".whirlwind.yaml")
	submissionGit(t, repo, "commit", "-m", "Declare verification dependency")
	task.Base = submissionGit(t, repo, "rev-parse", "HEAD")
	project.Policy, project.PolicyHash, err = policy.Load(repo)
	requireWorkflowSuccess(t, err)
	path := filepath.Join(repo, dependency)
	requireWorkflowSuccess(t, os.Mkdir(filepath.Dir(path), 0700))
	requireWorkflowSuccess(t, os.WriteFile(filepath.Join(repo, ".git", "info", "exclude"), []byte("/"+dependency+"\n"), 0600))
	const dependencyContents = "fixture-version-1\nsynthetic-private-fixture-value\n"
	requireWorkflowSuccess(t, os.WriteFile(path, []byte(dependencyContents), 0600))

	verify := func(passed bool, reusedFrom string) {
		t.Helper()
		verifyErr := e.verify(ctx, project, &task)
		wantOverallPass := passed && runtime.GOOS == "darwin"
		if (verifyErr == nil) != wantOverallPass {
			t.Fatalf("verify with overall pass=%v: %v", wantOverallPass, verifyErr)
		}
		record, err := e.Store.Get(ctx, "verification", task.VerificationID)
		requireWorkflowSuccess(t, err)
		saved, err := store.Decode[flightVerification](record)
		requireWorkflowSuccess(t, err)
		if len(saved.Report.Results) != 4 {
			t.Fatalf("expected declared check and all three mandatory checks, got %+v: %v", saved.Report.Results, verifyErr)
		}
		result := saved.Report.Results[0]
		if result.Name != "test" || result.Passed != passed || result.ReusedFrom != reusedFrom {
			t.Fatalf("unexpected declared-check result: %+v", result)
		}
	}
	if runtime.GOOS == "darwin" {
		verify(true, "")
	} else {
		// Linux can verify cache behavior through the engine, but the shipped
		// launcher refuses fresh execution. Supply inert prior evidence and
		// leave the platform guard in place for every actual verification.
		run, err := e.startVerification(ctx, project, &task)
		requireWorkflowSuccess(t, err)
		check := project.Policy.Checks[0]
		key, cacheable := run.checkKey(project.Policy, check)
		if !cacheable {
			t.Fatal("declared dependency is not cacheable")
		}
		exit := 0
		result := verification.Result{Name: check.Name, Command: check.Command, Passed: true, ExitCode: &exit, FinishedAt: time.Now().UTC().Format(time.RFC3339Nano)}
		requireWorkflowSuccess(t, run.cacheResult(ctx, key, result))
		report := verification.Report{Passed: true, Results: []verification.Result{result}}
		requireWorkflowSuccess(t, run.finish(report, report, nil))
	}
	verify(true, task.VerificationID)
	requireWorkflowSuccess(t, os.WriteFile(path, []byte("fixture-version-2\n"), 0600))
	verify(false, "")
	requireWorkflowSuccess(t, os.Remove(path))
	verify(false, "")

	cache, err := e.Store.List(ctx, "check_cache")
	requireWorkflowSuccess(t, err)
	if len(cache) != 1 || bytes.Contains(cache[0].Data, []byte("synthetic-private-fixture-value")) {
		t.Fatalf("expected one cache record with no raw dependency contents, got %d", len(cache))
	}
}

func TestDependencyEvidenceRejectsUnknownInputs(t *testing.T) {
	root := t.TempDir()
	requireWorkflowSuccess(t, os.Mkdir(filepath.Join(root, "vendor"), 0700))
	requireWorkflowSuccess(t, os.WriteFile(filepath.Join(root, "vendor", "lock"), []byte("inert"), 0600))
	requireWorkflowSuccess(t, os.Symlink("vendor", filepath.Join(root, "alias")))
	requireWorkflowSuccess(t, os.Symlink("vendor/lock", filepath.Join(root, "link")))
	requireWorkflowSuccess(t, os.WriteFile(filepath.Join(root, "oversized"), make([]byte, maxReuseDependencyBytes+1), 0600))
	first, ok := dependencyEvidence(root, []string{"vendor/lock"})
	if !ok || first == "" {
		t.Fatal("regular dependency file has no evidence")
	}
	requireWorkflowSuccess(t, os.Chmod(filepath.Join(root, "vendor", "lock"), 0700))
	second, ok := dependencyEvidence(root, []string{"vendor/lock"})
	if !ok || second == first {
		t.Fatal("dependency mode change did not invalidate the fingerprint")
	}
	for _, name := range []string{"missing", "vendor", "link", "alias/lock", "oversized", ".", ".git/config", "../outside", "/outside", "vendor/../vendor/lock"} {
		if digest, ok := dependencyEvidence(root, []string{"vendor/lock", name}); ok || digest != "" {
			t.Errorf("unknown dependency %q supplied evidence", name)
		}
	}
}

func TestReusableEvidenceKeepsLargeOutputInArtifact(t *testing.T) {
	e, task, repo := testEngine(t)
	task.Worktree = repo
	run, err := e.startVerification(context.Background(), model.Project{}, &task)
	if err != nil {
		t.Fatal(err)
	}
	key := evidenceKey{Tree: "tree"}
	if err = run.cacheResult(context.Background(), key, verification.Result{Name: "output", Passed: true, Output: strings.Repeat("large", 30000)}); err != nil {
		t.Fatal(err)
	}
	record, err := e.Store.Get(context.Background(), "check_cache", task.ID+":"+evidenceDigest(key))
	if err != nil {
		t.Fatal(err)
	}
	if len(record.Data) > 8192 {
		t.Fatal("cache inlined full logs into resource events")
	}
}

func TestQltyChecksAlwaysRunAgainstCurrentBaseline(t *testing.T) {
	for _, check := range []model.Check{
		{Name: "qlty-check", Command: []string{"qlty", "check", "--all", "--sarif"}, Reusable: true, FreshnessSeconds: 300},
		{Name: "qlty-smells", Command: []string{"qlty", "smells", "--all", "--sarif"}, Reusable: true, FreshnessSeconds: 300},
	} {
		if reusableCheck(check) {
			t.Errorf("%s reused stale quality output instead of checking the current candidate", check.Name)
		}
	}
}

func TestReusableCheckUsesEvidenceButDirtySourceForcesExecution(t *testing.T) {
	fixture := openshell.Install(t)
	fixture.EnableCommandExecution()
	t.Setenv("WHIRLWIND_OPENSHELL_CLI", fixture.Binary)
	e, task, repo := testEngine(t)
	task.Worktree = repo
	policy := model.Policy{Checks: []model.Check{{Name: "pure", Command: []string{"/usr/bin/true"}, Reusable: true, FreshnessSeconds: 60}}}
	project := model.Project{Policy: policy, PolicyHash: "policy"}
	first, err := e.startVerification(context.Background(), project, &task)
	if err != nil {
		t.Fatal(err)
	}
	report, err := first.runChecks(policy, policy.Checks, func(verification.Result) error { return nil })
	if err != nil || !report.Passed {
		t.Fatalf("initial check: %+v %v", report, err)
	}
	// A saved check is not reusable until the containing verification completes.
	key, _ := first.checkKey(policy, policy.Checks[0])
	if _, reused := first.cachedResult(key, policy.Checks[0]); reused {
		t.Fatal("incomplete verification reused")
	}
	if err = first.finish(report, report, nil); err != nil {
		t.Fatal(err)
	}
	second, err := e.startVerification(context.Background(), project, &task)
	if err != nil {
		t.Fatal(err)
	}
	report, err = second.runChecks(policy, policy.Checks, func(verification.Result) error { return nil })
	if err != nil || report.Results[0].ReusedFrom != first.id {
		t.Fatalf("missing reuse provenance: %+v %v", report, err)
	}
	if err = os.WriteFile(filepath.Join(repo, "untracked.txt"), []byte("changed"), 0600); err != nil {
		t.Fatal(err)
	}
	report, err = second.runChecks(policy, policy.Checks, func(verification.Result) error { return nil })
	if err != nil || report.Results[0].ReusedFrom != "" {
		t.Fatalf("dirty source reused: %+v %v", report, err)
	}
}
