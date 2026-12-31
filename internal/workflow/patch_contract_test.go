package workflow

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"whirlwind/internal/model"
	"whirlwind/internal/store"
	"whirlwind/internal/verification"
)

func TestPatchContractChecksRequireFreshExactPass(t *testing.T) {
	contract := model.PatchContract{Checks: []model.PatchRequirementCheck{{Requirement: "behavior", Check: "regression"}}}
	p := model.Policy{Checks: []model.Check{{Name: "regression", Command: []string{"fixture"}}}}
	zero := 0
	pass := verification.Result{Name: "regression", Command: []string{"fixture"}, Passed: true, ExitCode: &zero}
	reused := pass
	reused.ReusedFrom = "prior"
	for _, tc := range []struct {
		name    string
		results []verification.Result
		want    bool
	}{
		{"fresh", []verification.Result{pass}, true},
		{"missing", nil, false},
		{"duplicate", []verification.Result{pass, pass}, false},
		{"reused", []verification.Result{reused}, false},
		{"wrong command", []verification.Result{{Name: "regression", Command: []string{"other"}, Passed: true, ExitCode: &zero}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := requirePatchChecks(&contract, p, tc.results) == nil; got != tc.want {
				t.Fatalf("accepted = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestPatchContractCommittedInventory(t *testing.T) {
	f := newFlightDemo(t)
	added := filepath.Join(f.repo, "renamed.txt")
	f.git("mv", flightDemoPath, "renamed.txt")
	f.git("update-index", "--chmod=+x", "renamed.txt")
	f.git("commit", "-qm", "Move and change mode")
	head := f.git("rev-parse", "HEAD")
	p := model.Policy{AllowedPaths: []string{"**"}}
	for _, tc := range []struct {
		name               string
		allowed, protected []string
		want               string
	}{
		{"rename requires both endpoints", []string{"renamed.txt"}, nil, flightDemoPath},
		{"protected deletion", []string{"**"}, []string{flightDemoPath}, flightDemoPath},
		{"allowed deletion and executable", []string{"**"}, nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := inspectContractDelta(t.Context(), f.repo, f.base, head, p, tc.protected, tc.allowed)
			assertPatchError(t, err, tc.want)
		})
	}
	requireWorkflowSuccess(t, os.Symlink("renamed.txt", filepath.Join(f.repo, "link")))
	f.git("add", "link")
	f.git("update-index", "--add", "--cacheinfo", "160000,"+f.base+",submodule")
	f.git("commit", "-qm", "Nonregular entries")
	newHead := f.git("rev-parse", "HEAD")
	_, err := inspectContractDelta(t.Context(), f.repo, head, newHead, p, nil, []string{"**"})
	assertPatchError(t, err, "120000")
	requireWorkflowSuccess(t, os.Remove(added))
	f.git("rm", "-f", "link", "renamed.txt")
	f.git("commit", "-qm", "Remove symlink and executable")
	_, err = inspectContractDelta(t.Context(), f.repo, head, f.git("rev-parse", "HEAD"), p, nil, []string{"**"})
	assertPatchError(t, err, "160000")
}

func TestPatchContractInventoryLimits(t *testing.T) {
	for _, tc := range []struct {
		name      string
		entries   int
		pathBytes int
		wantError string
	}{
		{"entry limit", 512, 64, ""},
		{"over entry limit", 513, 64, "patch scope path limit exceeded"},
		{"byte limit", 512, 128, ""},
		{"over byte limit", 512, 129, "patch scope path limit exceeded"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var inventory bytes.Buffer
			for i := range tc.entries {
				fmt.Fprintf(&inventory, ":100644 100644 abcdef0 abcdef1 M\x00%s/%04d\x00", strings.Repeat("x", tc.pathBytes-5), i)
			}
			files, err := parseScopePaths(inventory.Bytes())
			assertPatchError(t, err, tc.wantError)
			if tc.wantError == "" && len(files) != tc.entries {
				t.Fatalf("parsed %d paths, want %d", len(files), tc.entries)
			}
		})
	}
	var output flightGitOutput
	written, err := output.Write(make([]byte, 8<<20))
	requireWorkflowSuccess(t, err)
	if written != 8<<20 {
		t.Fatalf("retained %d bytes at Git output limit", written)
	}
	_, err = output.Write([]byte("x"))
	assertPatchError(t, err, "Git output exceeds the inspection limit")
}

func TestPatchContractVerificationJournalReplay(t *testing.T) {
	ctx := t.Context()
	f := newFlightDemo(t)
	f.spec.PatchContract = &model.PatchContract{Checks: []model.PatchRequirementCheck{{Requirement: "REQ-READY", Check: flightDemoCheck}}}
	f.spec.Approval.PatchBase = f.base
	f.spec.Where = []string{flightDemoPath}
	f.spec.Units = []model.Unit{{ID: "main", AllowedPaths: f.spec.Where}}
	f.plan.Plan = &f.spec
	f.plan.PlanDocument.PolicyHash = f.provenance.PolicyHash
	f.plan.PlanDocument.Hash = f.plan.PlanDocument.ApprovedHash
	f.plan.ReviewedCommit = f.head
	p := model.Project{ID: f.plan.ProjectID, Path: f.repo, PolicyHash: f.provenance.PolicyHash}
	p.Policy = model.Policy{AllowedPaths: []string{"**"}, Checks: []model.Check{{Name: flightDemoCheck, Command: []string{"fixture"}}, {Name: "qlty-check", Command: []string{"qlty", "check", "--sarif"}}}}
	cli := os.Getenv("WHIRLWIND_TEST_PATCH_CONTRACT_CLI") == "1"
	if cli {
		f.launcher("start")
		t.Cleanup(func() { f.launcher("stop") })
	}
	db := f.open()
	t.Cleanup(func() { _ = db.Close() })
	engine := &Engine{Store: db}

	// A check result from an agent or an incomplete host journal has no receipt.
	f.plan.VerificationID = flightDemoVerification
	f.put(db, "verification", flightDemoVerification, flightVerification{Stage: "complete", Provenance: f.provenance, Report: verification.Report{Passed: true}}, 0)
	_, _, err := engine.loadVerificationEvidence(ctx, f.plan, p)
	assertPatchError(t, err, "receipt missing")

	run, err := engine.startVerificationAt(ctx, p, &f.plan, f.head)
	requireWorkflowSuccess(t, err)
	_, _, err = run.inspectPatchContract(p)
	requireWorkflowSuccess(t, err)
	fixture := acceptedReviewFixture{ctx: ctx, engine: engine, task: f.plan, project: p}
	report := fixture.completeReport(t)
	omitted := report
	omitted.Results = report.Results[1:]
	assertPatchError(t, run.finish(omitted, omitted, nil), "needs one fresh passing result")
	_, _, err = engine.loadVerificationEvidence(ctx, f.plan, p)
	assertPatchError(t, err, "needs one fresh passing result")
	requireWorkflowSuccess(t, run.finish(report, report, nil))
	_, _, err = engine.loadVerificationEvidence(ctx, f.plan, p)
	requireWorkflowSuccess(t, err)

	if cli {
		f.put(db, "projects", p.ID, p, 0)
		f.put(db, "execution_plans", f.plan.ID, f.plan, 0)
		f.put(db, "plan_versions", f.plan.ID+":1", f.spec, 0)
		var scope model.PatchScopeReport
		requireWorkflowSuccess(t, json.Unmarshal([]byte(f.launcher("evidence", "scope", f.plan.ID, "1", f.head)), &scope))
		if scope.PatchContract != "receipt_matches" {
			t.Fatalf("launcher reported patch receipt %q", scope.PatchContract)
		}
	}

	// The verification entry point must refuse an old receipt even when the
	// journal envelope is rewritten to name a different candidate.
	f.writeCandidate("corrected\n")
	f.git("commit", "-qm", "Repair")
	f.plan.ReviewedCommit = f.git("rev-parse", "HEAD")
	envelope := f.provenance
	envelope.Head, envelope.VerificationID = f.plan.ReviewedCommit, f.plan.VerificationID
	run.value["provenance"] = envelope
	requireWorkflowSuccess(t, run.save())
	_, _, err = engine.loadVerificationEvidence(ctx, f.plan, p)
	assertPatchError(t, err, "differs from the approved candidate tree")
}

func assertPatchError(t *testing.T, err error, want string) {
	t.Helper()
	if want == "" {
		requireWorkflowSuccess(t, err)
	} else if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("got %v, want error containing %q", err, want)
	}
}

func TestPatchContractPublicationTrace(t *testing.T) {
	ctx := t.Context()
	f := newFlightDemo(t)
	db := f.open()
	t.Cleanup(func() { _ = db.Close() })
	attempt := model.Attempt{AttemptID: "finalizer", ExecutionID: "finalizer", ExecutionGeneration: 1,
		Task: f.plan.ID, ProjectID: f.plan.ProjectID, PlanVersion: 1, Owner: "fixture",
		Role: "finalizer", Purpose: "local_finalization", Status: "running",
		LeaseExpiresAt: time.Now().Add(time.Minute).Format(time.RFC3339Nano), DeadlineAt: time.Now().Add(time.Minute).Format(time.RFC3339Nano)}
	f.put(db, "execution_plans", f.plan.ID, f.plan, 0)
	f.put(db, "sessions", attempt.AttemptID, attempt, 0)
	f.put(db, "verification", flightDemoVerification, "old", 0)
	plan, err := db.Get(ctx, "execution_plans", f.plan.ID)
	requireWorkflowSuccess(t, err)
	session, err := db.Get(ctx, "sessions", attempt.AttemptID)
	requireWorkflowSuccess(t, err)

	tree := f.git("rev-parse", "HEAD^{tree}")
	root, err := canonicalPath(f.state)
	requireWorkflowSuccess(t, err)
	worktree := filepath.Join(root, "delivery")
	requireWorkflowSuccess(t, ensureDetachedDeliveryWorktree(ctx, f.repo, worktree, f.head))
	intent := model.LocalFinalization{PlanID: f.plan.ID, ProjectID: f.plan.ProjectID, PlanVersion: 1,
		ReviewedCommit: f.head, Tree: tree, Base: f.base, Commit: f.head, Branch: "codex/delivery/patch-contract-test"}
	f.put(db, "verification", flightDemoVerification, "current", 1)
	owner := store.LocalDeliveryOwner{Owner: attempt.Owner, Generation: 1}
	key := f.plan.ID + ":1"
	publish := func() error { return publishFinalizationReference(ctx, f.repo, worktree, intent) }
	commit := func(version int, callback func() error) error {
		owner.Preconditions = []store.Change{store.VersionPrecondition("verification", flightDemoVerification, version)}
		return db.CommitLocalDelivery(ctx, plan, session, owner, key, intent, callback)
	}

	if err := commit(1, func() error { t.Fatal("stale evidence reached Git publication"); return nil }); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("stale evidence was accepted: %v", err)
	}
	wrong := intent
	wrong.Commit = f.base
	assertPatchError(t, commit(2, func() error { return publishFinalizationReference(ctx, f.repo, worktree, wrong) }), "changed accepted tree")
	interrupted := errors.New("interrupt after Git before SQLite receipt")
	err = commit(2, func() error {
		if err := publish(); err != nil {
			return err
		}
		return interrupted
	})
	if !errors.Is(err, interrupted) {
		t.Fatalf("interruption did not reach Git: %v", err)
	}
	requireWorkflowSuccess(t, validateFinalizationReference(ctx, f.repo, intent))
	if _, err := db.Get(ctx, "finalizations", key); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("partial finalization recorded in SQLite: %v", err)
	}
	requireWorkflowSuccess(t, commit(2, publish))
	if _, err := db.Get(ctx, "finalizations", key); err != nil {
		t.Fatal(err)
	}
	if err := commit(2, publish); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("duplicate SQLite receipt was accepted: %v", err)
	}
	requireWorkflowSuccess(t, validateFinalizationReference(ctx, f.repo, intent))
	f.git("worktree", "remove", worktree)
	requireWorkflowSuccess(t, validateFinalizationReference(ctx, f.repo, intent))
}
