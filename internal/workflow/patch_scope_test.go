package workflow

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"whirlwind/internal/model"
	"whirlwind/internal/verification"
)

func TestPatchScopeForReviewAndFinalization(t *testing.T) {
	f := newFlightDemo(t)
	for file, contents := range map[string]string{
		"app.go":        "package fixture\n",
		"app_test.go":   "package fixture\n",
		"notes.md":      "# Notes\n",
		"settings.json": "{}\n",
	} {
		requireWorkflowSuccess(t, os.WriteFile(filepath.Join(f.repo, file), []byte(contents), 0600))
	}
	f.git("add", ".")
	f.git("commit", "--amend", "--no-edit", "--no-gpg-sign", "--quiet")
	f.head = f.git("rev-parse", "HEAD")
	f.provenance.Head = f.head
	tree := f.git("rev-parse", "HEAD^{tree}")
	f.plan.VerificationID = flightDemoVerification

	db := f.open()
	engine := &Engine{Store: db}
	f.put(db, "projects", f.plan.ProjectID, model.Project{ID: f.plan.ProjectID, Path: f.repo, PolicyHash: f.provenance.PolicyHash}, 0)
	f.put(db, "execution_plans", f.plan.ID, f.plan, 0)
	f.put(db, "plan_versions", f.plan.ID+":1", f.spec, 0)

	manifest := verification.JobManifest{JobID: f.plan.VerificationID, ProjectID: f.plan.ProjectID, PlanID: f.plan.ID, PlanVersion: 1,
		PlanHash: f.spec.Approval.DocumentHash, ConfigurationHash: f.spec.Approval.ConfigurationHash,
		PolicyHash: f.provenance.PolicyHash, BaseCommit: f.base, CandidateCommit: f.head, CandidateTree: tree}
	exit := 0
	check := verification.Result{Name: "fixture-check", Command: []string{"fixture-only-" + flightDemoCanary}, ExitCode: &exit,
		Passed: true, Output: flightDemoCanary, Runtime: verification.RuntimeIdentity{CleanupVerified: true}}
	manifest.Commands = []verification.JobCommand{{Name: check.Name, Command: check.Command}}
	raw := verification.JobResult{Result: check, Status: "pass", ManifestHash: manifest.Digest(),
		CandidateCommit: f.head, CandidateTree: tree, ConfigurationHash: manifest.ConfigurationHash}
	runner := verification.JobReport{ProjectID: manifest.ProjectID, PlanID: manifest.PlanID, PlanVersion: 1, PlanHash: manifest.PlanHash,
		ConfigurationHash: manifest.ConfigurationHash, CandidateCommit: f.head, CandidateTree: tree,
		ManifestHash: manifest.Digest(), Results: []verification.JobResult{raw}}
	proof := flightVerification{Stage: "complete", Provenance: f.provenance, Manifest: &manifest, Runner: &runner,
		Report: verification.Report{Passed: true, Results: []verification.Result{check}}}
	f.put(db, "verification", f.plan.VerificationID, proof, 0)

	inspect := func(commit string) model.PatchScopeReport {
		t.Helper()
		report, err := engine.InspectPatchScope(t.Context(), f.plan.ID, 1, commit)
		requireWorkflowSuccess(t, err)
		return report
	}
	before := inspect(f.head)
	if before.Status != "available" || before.Review != "review_unavailable" || before.Verification != "available" ||
		len(before.Paths) != 5 || before.Paths[0].Link != "unlinked" {
		t.Fatalf("unexpected report before Review: %+v", before)
	}
	if wrong := inspect(f.base); wrong.Reason != "candidate_commit_mismatch" || len(wrong.Paths) != 0 {
		t.Fatalf("accepted an unpinned candidate: %+v", wrong)
	}

	f.plan.ReviewID, f.plan.ReviewedCommit = flightDemoReview, f.head
	reviewProof := f.provenance
	reviewProof.ReviewID = f.plan.ReviewID
	review := model.Review{Provenance: &reviewProof, Summary: flightDemoCanary, Requirements: []model.RequirementResult{{
		ID: "REQ-READY", Status: "pass", Explanation: flightDemoCanary, Evidence: []string{check.Name},
		Code: []string{"app_test.go:1", "notes.md is discussed in prose"},
		Trace: []model.RequirementTrace{
			{Path: "app.go", Side: "new", Start: 1, End: 1, Checks: []string{check.Name, "unknown-check"}},
			{Path: flightDemoPath, Side: "old", Start: 1, End: 1},
			{Path: "notes.md", Side: "new", Start: 1, End: 2, Checks: []string{check.Name}},
		},
	}}}
	f.put(db, "reviews", f.plan.ReviewID, review, 0)
	f.put(db, "execution_plans", f.plan.ID, f.plan, 1)
	// Only the committed snapshot counts even when the working copy changes.
	requireWorkflowSuccess(t, os.WriteFile(filepath.Join(f.repo, "app.go"), []byte(""), 0600))

	available := inspect(f.head)
	first := available.Paths[0]
	if available.Status != "available" || available.Tree != tree || available.Review != "available" ||
		first.Path != "app.go" || first.Kind != "source" || first.Link != "direct" ||
		len(first.Criteria) != 1 || len(first.Criteria[0].Checks) != 2 ||
		first.Criteria[0].Checks[0].Status != "passed" || *first.Criteria[0].Checks[0].ResultIndex != 0 ||
		first.Criteria[0].Checks[1].Status != "missing" || len(first.Questions) == 0 {
		t.Fatalf("direct links did not retain exact or missing evidence: %+v", available)
	}
	index := make(map[string]model.PatchScopePath)
	for _, entry := range available.Paths {
		index[entry.Path] = entry
	}
	if entry := index["app_test.go"]; entry.Kind != "test" || entry.Link != "indirect" || len(entry.Criteria[0].Checks) != 0 {
		t.Fatalf("path reference was credited with a direct check: %+v", entry)
	}
	if entry := index["notes.md"]; entry.Kind != "documentation" || entry.Link != "indirect" || len(entry.Questions) != 2 {
		t.Fatalf("out-of-range span was credited: %+v", entry)
	}
	if entry := index["settings.json"]; entry.Kind != "unknown" || entry.Link != "unlinked" {
		t.Fatalf("unknown path was mislabeled: %+v", entry)
	}
	if entry := index[flightDemoPath]; entry.Link != "direct" || entry.Criteria[0].Checks[0].Status != "missing" {
		t.Fatalf("old-side span or unnamed check was lost: %+v", entry)
	}
	encoded, err := json.Marshal(available)
	requireWorkflowSuccess(t, err)
	repeated, err := json.Marshal(inspect(f.head))
	requireWorkflowSuccess(t, err)
	if string(encoded) != string(repeated) || strings.Contains(string(encoded), flightDemoCanary) || strings.Contains(string(encoded), check.Name) {
		t.Fatalf("report changed between reads or emitted fixture bodies or check names: %s", encoded)
	}

	runner.Results[0].CandidateCommit = f.base
	f.put(db, "verification", f.plan.VerificationID, proof, 1)
	stale := inspect(f.head)
	if got := stale.Paths[0].Criteria[0].Checks[0]; got.Status != "stale" || got.ResultIndex == nil {
		t.Fatalf("stale runner result was promoted: %+v", got)
	}

	delivered := f.git("commit-tree", tree, "-p", f.base, "-m", "Fixture delivery")
	receipt := model.LocalFinalization{PlanID: f.plan.ID, PlanVersion: 1, ProjectID: f.plan.ProjectID,
		DocumentHash: f.spec.Approval.DocumentHash, ConfigurationHash: f.spec.Approval.ConfigurationHash,
		PolicyHash: f.provenance.PolicyHash, Base: f.base, Commit: delivered, ReviewedCommit: f.head, Tree: tree,
		Worktree: f.repo, ReviewID: f.plan.ReviewID, VerificationID: f.plan.VerificationID}
	f.put(db, "finalizations", f.plan.ID+":1", receipt, 0)
	runner.Results[0] = raw
	f.put(db, "verification", f.plan.VerificationID, proof, 2)
	final := inspect(delivered)
	if final.Commit != delivered || final.CandidateCommit != f.head || final.Tree != tree ||
		final.Paths[0].Criteria[0].Checks[0].Status != "passed" {
		t.Fatalf("scoped delivery did not match the verified tree: %+v", final)
	}
	proof.Provenance.Head = f.base
	f.put(db, "verification", f.plan.VerificationID, proof, 3)
	stale = inspect(delivered)
	if stale.Verification != "verification_provenance_mismatch" || stale.Paths[0].Link != "direct" ||
		stale.Paths[0].Criteria[0].Checks[0].Status != "stale" {
		t.Fatalf("stale verification hid the criterion link or counted as evidence: %+v", stale)
	}
}

func TestPatchScopePathMetadata(t *testing.T) {
	raw := []byte(":000000 100644 0000000 abcd123 A\x00README.md\x00:120000 000000 abcd123 0000000 D\x00link.go\x00:100644 100644 abcd000 abcd111 M\x00literal\tpath.go\x00")
	paths, err := parseScopePaths(raw)
	requireWorkflowSuccess(t, err)
	if len(paths) != 3 || paths[0].name != "README.md" || !paths[0].regular ||
		paths[1].name != "link.go" || paths[1].regular || paths[2].name != "literal\tpath.go" {
		t.Fatalf("incorrect path metadata: %+v", paths)
	}
	if _, err := parseScopePaths(raw[:len(raw)-1]); err == nil {
		t.Fatal("accepted a truncated path inventory")
	}
}
