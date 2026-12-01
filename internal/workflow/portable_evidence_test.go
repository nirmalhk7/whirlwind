package workflow

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"whirlwind/internal/model"
	"whirlwind/internal/store"
	"whirlwind/internal/verification"
)

func TestPortableEvidenceDeliveryFixture(t *testing.T) {
	f := newFlightDemo(t)
	db := f.open()
	engine := Engine{Store: db}
	ctx := t.Context()
	f.put(db, "execution_plans", flightDemoPlan, f.plan, 0)
	f.put(db, "plan_versions", flightDemoPlan+":1", f.spec, 0)
	f.put(db, "verification", flightDemoVerification, flightVerification{Stage: "running"}, 0)
	project := model.Project{ID: f.plan.ProjectID, Path: f.repo}
	f.put(db, "projects", project.ID, project, 0)
	f.complete(db)

	bundle, err := engine.ExportDeliveryEvidence(ctx, flightDemoPlan, 1, f.head)
	requireWorkflowSuccess(t, err)
	tree := f.git("rev-parse", "HEAD^{tree}")
	if bundle.Status != "available" || bundle.Revision == nil ||
		bundle.Revision.CandidateTree != tree || bundle.Revision.DeliveredTree != tree ||
		bundle.Revision.BaseCommit != f.base || bundle.Revision.DocumentSHA256 != f.spec.Approval.DocumentHash ||
		bundle.Revision.ConfigurationSHA256 != f.spec.Approval.ConfigurationHash ||
		bundle.Revision.PolicySHA256 != f.provenance.PolicyHash {
		t.Fatalf("unexpected revision: %+v", bundle)
	}
	if len(bundle.Criteria) != 1 || len(bundle.Criteria[0].Checks) != 1 ||
		bundle.Criteria[0].Checks[0].ResultIndex == nil || *bundle.Criteria[0].Checks[0].ResultIndex != 0 ||
		len(bundle.Checks) != 1 || bundle.Checks[0].Status != "passed" ||
		bundle.Checks[0].Artifact.State != "recorded" || len(bundle.Checks[0].Artifact.SHA256) != 64 {
		t.Fatalf("unexpected criterion and check evidence: %+v", bundle)
	}
	raw, err := json.Marshal(bundle)
	requireWorkflowSuccess(t, err)
	for _, private := range []string{flightDemoCanary, f.repo, flightDemoPath, flightDemoPlan, flightDemoCheck, flightDemoVerification, "REQ-READY"} {
		if bytes.Contains(raw, []byte(private)) {
			t.Fatal("private fixture content leaked into the bundle")
		}
	}
	assertPortableEvidenceIgnoresPrivateLabels(t, f, db, &engine, raw)
	receipt, err := engine.flightDelivery(ctx, flightDemoPlan, 1)
	requireWorkflowSuccess(t, err)
	scopedCommit := f.git("commit-tree", tree, "-p", f.base, "-m", "Fixture scoped delivery")
	receipt.Commit = scopedCommit
	f.put(db, "finalizations", flightDemoPlan+":1", receipt, 0)
	scoped, err := engine.ExportDeliveryEvidence(ctx, flightDemoPlan, 1, scopedCommit)
	requireWorkflowSuccess(t, err)
	// A legacy result carries insufficient runner evidence for a distinct delivery commit.
	if scoped.Reason != "verification_provenance_mismatch" || len(scoped.Checks) != 0 {
		t.Fatalf("unexpected legacy scoped evidence: %+v", scoped)
	}
	stale, err := engine.ExportDeliveryEvidence(ctx, flightDemoPlan, 1, f.head)
	requireWorkflowSuccess(t, err)
	if stale.Reason != "delivery_commit_mismatch" || stale.Revision != nil || len(stale.Checks) != 0 {
		t.Fatalf("unexpected stale evidence: %+v", stale)
	}
	record, err := db.Get(ctx, "verification", flightDemoVerification)
	requireWorkflowSuccess(t, err)
	v, err := store.Decode[flightVerification](record)
	requireWorkflowSuccess(t, err)
	check := v.Report.Results[0]
	v.Manifest = &verification.JobManifest{
		JobID: receipt.VerificationID, ProjectID: receipt.ProjectID, PlanID: receipt.PlanID,
		PlanVersion: receipt.PlanVersion, PlanHash: receipt.DocumentHash, ConfigurationHash: receipt.ConfigurationHash,
		PolicyHash: receipt.PolicyHash, BaseCommit: receipt.Base, CandidateCommit: receipt.ReviewedCommit,
		CandidateTree: receipt.Tree, Commands: []verification.JobCommand{{Name: check.Name, Command: check.Command}},
	}
	digest := v.Manifest.Digest()
	check.Runtime.CleanupVerified = true
	v.Runner = &verification.JobReport{
		ManifestHash: digest, ProjectID: receipt.ProjectID, PlanID: receipt.PlanID, PlanVersion: receipt.PlanVersion,
		PlanHash: receipt.DocumentHash, ConfigurationHash: receipt.ConfigurationHash, CandidateCommit: receipt.ReviewedCommit,
		CandidateTree: receipt.Tree, Passed: true, Results: []verification.JobResult{{
			Result: check, Status: "pass", ManifestHash: digest, CandidateCommit: receipt.ReviewedCommit,
			CandidateTree: receipt.Tree, ConfigurationHash: receipt.ConfigurationHash,
		}},
	}
	f.put(db, "verification", flightDemoVerification, v, record.Version)
	scoped, err = engine.ExportDeliveryEvidence(ctx, flightDemoPlan, 1, scopedCommit)
	requireWorkflowSuccess(t, err)
	if scoped.Status != "available" || scoped.Revision.CandidateCommit != f.head ||
		scoped.Revision.DeliveredCommit != scopedCommit || scoped.Revision.RunnerManifestSHA256 != digest ||
		scoped.Checks[0].Status != "passed" {
		t.Fatalf("unexpected scoped evidence: %+v", scoped)
	}
	v.Runner.Results[0].CandidateTree = f.git("rev-parse", f.base+"^{tree}")
	f.put(db, "verification", flightDemoVerification, v, record.Version+1)
	scoped, err = engine.ExportDeliveryEvidence(ctx, flightDemoPlan, 1, scopedCommit)
	requireWorkflowSuccess(t, err)
	if scoped.Status != "available" || scoped.Checks[0].Status != "stale" ||
		scoped.Criteria[0].Checks[0].Status != "stale" || scoped.Checks[0].Artifact.State != "unverified" {
		t.Fatalf("unexpected stale runner result: %+v", scoped)
	}

	reviewRecord, err := db.Get(ctx, "reviews", flightDemoReview)
	requireWorkflowSuccess(t, err)
	replayedReview, err := store.Decode[model.Review](reviewRecord)
	requireWorkflowSuccess(t, err)
	replayedReview.Provenance.Head = scopedCommit
	f.put(db, "reviews", flightDemoReview, replayedReview, reviewRecord.Version)
	wrongCandidate, err := engine.ExportDeliveryEvidence(ctx, flightDemoPlan, 1, scopedCommit)
	requireWorkflowSuccess(t, err)
	if wrongCandidate.Reason != "review_provenance_mismatch" || wrongCandidate.Revision != nil || len(wrongCandidate.Checks) != 0 {
		t.Fatalf("accepted replay relabeling the candidate with a same-tree commit: %+v", wrongCandidate)
	}

	if directory := os.Getenv("WHIRLWIND_SYNTHETIC_EVIDENCE_DIR"); directory != "" {
		requireWorkflowSuccess(t, os.WriteFile(filepath.Join(directory, "bundle.json"), append(raw, '\n'), 0600))
		// Supply only the known synthetic bytes. Export itself writes no artifact body.
		body := "ready\nkeep\nkeep\n" + flightDemoCanary + " on candidate\n"
		requireWorkflowSuccess(t, os.WriteFile(filepath.Join(directory, bundle.Checks[0].Artifact.SHA256), []byte(body), 0600))
	}
}

func assertPortableEvidenceIgnoresPrivateLabels(t *testing.T, f flightDemo, db *store.Store, engine *Engine, expected []byte) {
	t.Helper()
	ctx := t.Context()
	verificationRecord, err := db.Get(ctx, "verification", flightDemoVerification)
	requireWorkflowSuccess(t, err)
	reviewRecord, err := db.Get(ctx, "reviews", flightDemoReview)
	requireWorkflowSuccess(t, err)
	proof, err := store.Decode[flightVerification](verificationRecord)
	requireWorkflowSuccess(t, err)
	review, err := store.Decode[model.Review](reviewRecord)
	requireWorkflowSuccess(t, err)

	const private = "synthetic-private-identifier@example.invalid"
	check := &proof.Report.Results[0]
	artifact, err := db.CaptureResource(ctx, store.ArtifactOwner{Kind: "verification", ID: flightDemoVerification},
		"check:"+private, "text/plain", []byte(check.Output), store.CaptureOptions{Limit: store.MessagePayloadLimit})
	requireWorkflowSuccess(t, err)
	check.Name, check.OutputArtifact = private, artifact.ID
	check.Diagnostics, check.Runtime.Workspace, check.Runtime.ExecutionID = private, private, private
	check.FinishedAt = "2026-02-01T00:00:00Z"
	review.Summary = private
	review.Requirements[0].Trace[0].Checks = []string{private}
	f.put(db, "verification", flightDemoVerification, proof, verificationRecord.Version)
	f.put(db, "reviews", flightDemoReview, review, reviewRecord.Version)

	repeated, err := engine.ExportDeliveryEvidence(ctx, flightDemoPlan, 1, f.head)
	requireWorkflowSuccess(t, err)
	raw, err := json.Marshal(repeated)
	requireWorkflowSuccess(t, err)
	if !bytes.Equal(raw, expected) {
		t.Fatal("changing private identifiers or runtime metadata changed the exported bytes")
	}
}

func TestPortableEvidenceCheckLinksUseResultOrderAndCollapseUnknownLabels(t *testing.T) {
	proof := flightVerification{Report: verification.Report{Results: []verification.Result{
		{Name: "first"}, {Name: "second"}, {Name: "ambiguous"}, {Name: "ambiguous"},
	}}}
	makeLinks := func(names ...string) []byte {
		criteria, ok := portableCriteria(model.Adherence{Results: []model.RequirementResult{{
			Status: "pass", Trace: []model.RequirementTrace{{Checks: names}},
		}}}, proof)
		if !ok {
			t.Fatal("small fixture exceeded evidence limits")
		}
		raw, err := json.Marshal(criteria[0].Checks)
		requireWorkflowSuccess(t, err)
		return raw
	}
	first := makeLinks("second", "unknown", "ambiguous", "first", "another")
	second := makeLinks("different-private-label", "first", "ambiguous", "second")
	want := `[{"status":"not_passed","result_index":0},{"status":"not_passed","result_index":1},{"status":"ambiguous"},{"status":"missing"}]`
	if string(first) != want || !bytes.Equal(first, second) {
		t.Fatal("private check names influenced normalized evidence links")
	}
}
