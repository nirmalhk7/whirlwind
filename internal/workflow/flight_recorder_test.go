package workflow

import (
	"testing"

	"whirlwind/internal/model"
	"whirlwind/internal/verification"
)

func TestFlightRecorderAssociations(t *testing.T) {
	exit := 0
	check := verification.Result{Name: "test", Command: []string{"true"}, ExitCode: &exit, Passed: true}
	evidence := flightVerification{Report: verification.Report{Results: []verification.Result{check}}}
	hunk := model.FlightHunk{NewStart: 3, NewCount: 2}
	span := model.RequirementTrace{Path: "sample.txt", Side: "new", Start: 3, End: 3, Checks: []string{"test", "unknown"}}
	judgment := model.RequirementResult{ID: "REQ-1", Status: "pass", Trace: []model.RequirementTrace{span}}
	report := model.Adherence{Results: []model.RequirementResult{judgment}}
	query := model.FlightQuery{Path: span.Path, Side: span.Side, Line: 3, Hunk: true}
	result := mapFlight(model.FlightTrace{Hunk: &hunk}, query, report, evidence)
	if result.Status != "partial" || len(result.Associations) != 1 || len(result.Associations[0].Checks) != 2 ||
		result.Associations[0].Checks[0].Status != "passed" || result.Associations[0].Checks[1].Status != "missing" {
		t.Fatalf("partial hunk or unknown evidence misrepresented: %+v", result)
	}
	query.Hunk, query.Line = false, 4
	if result := mapFlight(model.FlightTrace{Hunk: &hunk}, query, report, evidence); result.Reason != "no_explicit_association" {
		t.Fatalf("inferred an association from a neighbor: %+v", result)
	}
	judgment.ID = "REQ-2"
	report.Results = append(report.Results, judgment)
	query.Line = 3
	if result := mapFlight(model.FlightTrace{Hunk: &hunk}, query, report, evidence); result.Status != "ambiguous" || len(result.Associations) != 2 {
		t.Fatalf("overlapping requirements were hidden: %+v", result)
	}
	evidence.Report.Results = append(evidence.Report.Results, check)
	if result := evidence.check("test"); result.Status != "ambiguous" || result.ResultIndex != nil {
		t.Fatalf("duplicate test was promoted to proof: %+v", result)
	}
}

func TestFlightDiffReadsOldAndNewCoordinates(t *testing.T) {
	query := model.FlightQuery{Side: "old", Line: 2}
	patch := []byte("@@ -2 +2,2 @@\n-old\n+new\n+extra\n@@ -8,0 +10 @@\n+added\n")
	if got := scanFlightHunk(patch, query); got == nil || got.OldCount != 1 || got.NewCount != 2 {
		t.Fatalf("could not resolve replacement on the old side: %+v", got)
	}
	query.Line = 8
	if got := scanFlightHunk(patch, query); got != nil {
		t.Fatalf("zero-length deletion matched an unchanged line: %+v", got)
	}
	query.Line, query.Side = 10, "new"
	if got := scanFlightHunk(patch, query); got == nil || got.OldCount != 0 || got.NewCount != 1 {
		t.Fatalf("could not resolve insertion on the new side: %+v", got)
	}
}

func TestFlightRecorderRejectsStaleRunnerResult(t *testing.T) {
	receipt := model.LocalFinalization{PlanID: "plan", PlanVersion: 1, Commit: "final", ReviewedCommit: "candidate",
		Tree: "tree", Base: "base", ProjectID: "project", DocumentHash: "approved", ConfigurationHash: "configuration",
		PolicyHash: "policy", VerificationID: "verify"}
	manifest := verification.JobManifest{JobID: receipt.VerificationID, PlanID: receipt.PlanID, PlanVersion: receipt.PlanVersion,
		CandidateCommit: receipt.ReviewedCommit, CandidateTree: receipt.Tree, BaseCommit: receipt.Base,
		ConfigurationHash: receipt.ConfigurationHash, PlanHash: receipt.DocumentHash,
		Commands: []verification.JobCommand{{Name: "test", Command: []string{"true"}}}}
	exit := 0
	result := verification.Result{Name: "test", Command: []string{"true"}, ExitCode: &exit, Passed: true,
		Runtime: verification.RuntimeIdentity{CleanupVerified: true}}
	hash := manifest.Digest()
	raw := verification.JobResult{Result: result, Status: "pass", ManifestHash: hash, CandidateCommit: manifest.CandidateCommit,
		CandidateTree: manifest.CandidateTree, ConfigurationHash: manifest.ConfigurationHash}
	runner := verification.JobReport{ManifestHash: hash, PlanID: manifest.PlanID, PlanVersion: manifest.PlanVersion,
		ConfigurationHash: manifest.ConfigurationHash, PlanHash: manifest.PlanHash, CandidateCommit: manifest.CandidateCommit,
		CandidateTree: manifest.CandidateTree, Results: []verification.JobResult{raw}}
	v := flightVerification{Manifest: &manifest, Runner: &runner, Report: verification.Report{Results: []verification.Result{result}}}
	if !v.matchesRunner(receipt) || v.check("test").Status != "passed" {
		t.Fatal("matching candidate, tree, manifest and finished check did not resolve")
	}
	runner.Results[0].CandidateCommit = "earlier-candidate"
	if got := v.check("test"); got.Status != "stale" {
		t.Fatalf("old runner result was promoted as proof: %+v", got)
	}
	runner.Results[0] = raw
	runner.Results[0].Status = "fail"
	if got := v.check("test"); got.Status != "not_passed" {
		t.Fatalf("effective report alone promoted a failed runner result: %+v", got)
	}
	runner.ManifestHash = "earlier-manifest"
	if v.matchesRunner(receipt) {
		t.Fatal("different manifest was accepted for final commit")
	}
}

func TestFlightRecorderRunnerIdentity(t *testing.T) {
	receipt := model.LocalFinalization{ProjectID: "project", PolicyHash: "policy", Commit: "final", ReviewedCommit: "candidate"}
	manifest := verification.JobManifest{CandidateCommit: receipt.ReviewedCommit, Commands: []verification.JobCommand{{Name: "test"}}}
	report := verification.JobReport{CandidateCommit: manifest.CandidateCommit, Results: make([]verification.JobResult, 1)}
	v := flightVerification{Manifest: &manifest, Runner: &report, Report: verification.Report{Results: make([]verification.Result, 1)}}
	assertMatch := func(want bool) {
		t.Helper()
		report.ManifestHash = manifest.Digest()
		if v.matchesRunner(receipt) != want {
			t.Fatalf("expected runner match %v for manifest %+v and report %+v", want, manifest, report)
		}
	}
	assertMatch(true)
	manifest.OfflineDockerImage = "image"
	assertMatch(false)
	manifest.ProjectID, report.ProjectID = receipt.ProjectID, receipt.ProjectID
	assertMatch(false)
	manifest.PolicyHash = receipt.PolicyHash
	assertMatch(true)
	report.ProjectID = "other"
	assertMatch(false)
	report.ProjectID = receipt.ProjectID
	report.Results = nil
	assertMatch(false)
	v.Report.Results = nil
	assertMatch(false)
	v.Runner = nil
	assertMatch(false)
	v.Manifest = nil
	assertMatch(false)
	receipt.Commit = receipt.ReviewedCommit
	assertMatch(true)
}
