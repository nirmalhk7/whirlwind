package workflow

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"whirlwind/internal/model"
	"whirlwind/internal/store"
	"whirlwind/internal/verification"
)

const (
	flightDemoPlan         = "fixture-flight-plan"
	flightDemoReview       = "fixture-flight-review"
	flightDemoVerification = "fixture-flight-verification"
	flightDemoPath         = "sample.txt"
	flightDemoCanary       = "fixture-body-only-canary"
	flightDemoCheck        = "result-ready"
)

type flightDemo struct {
	t                       *testing.T
	state, repo, base, head string
	plan                    model.ExecutionPlan
	spec                    model.PlanSpecification
	provenance              model.Provenance
	launcher                func(...string) string
}

func TestFlightRecorderInterruptedDelivery(t *testing.T) {
	if os.Getenv("WHIRLWIND_TEST_FLIGHT_RECORDER") != "1" {
		t.Skip("set WHIRLWIND_TEST_FLIGHT_RECORDER=1 for the shipped launcher demo")
	}
	f := newFlightDemo(t)
	f.launcher("start")
	t.Cleanup(func() { f.launcher("stop") })
	db := f.open()
	project := model.Project{ID: f.plan.ProjectID, Name: "Fixture", Path: f.repo, PolicyHash: f.provenance.PolicyHash}
	f.put(db, "projects", project.ID, project, 0)
	f.put(db, "execution_plans", flightDemoPlan, f.plan, 0)
	f.put(db, "plan_versions", flightDemoPlan+":1", f.spec, 0)
	running := flightVerification{Provenance: f.provenance, Stage: "running"}
	f.put(db, "verification", flightDemoVerification, running, 0)
	if pending := f.trace(f.head, "1"); pending.Reason != "delivery_unavailable" {
		t.Fatalf("premature evidence: %+v", pending)
	}
	f.launcher("stop")
	requireWorkflowSuccess(t, db.Close())
	t.Logf("Stopped supervisor with approved plan, candidate %s, and verification journal %s", f.head, flightDemoVerification)

	db = f.open()
	f.complete(db)
	f.launcher("start")
	trace := f.trace(f.head, "1", "--hunk")
	assertFlightDemoMapped(t, trace)
	raw := f.launcher("evidence", "scope", flightDemoPlan, "1", f.head)
	var scope model.PatchScopeReport
	requireWorkflowSuccess(t, json.Unmarshal([]byte(raw), &scope))
	if scope.Status != "available" || len(scope.Paths) != 1 || scope.Paths[0].Link != "direct" ||
		scope.Paths[0].Criteria[0].Checks[0].Status != "passed" || strings.Contains(raw, flightDemoCanary) {
		t.Fatalf("scope command lost exact evidence or exposed a fixture body: %s", raw)
	}
	f.launcher("restart")
	repeated := f.trace(f.head, "1", "--hunk")
	firstJSON, err := json.Marshal(trace)
	requireWorkflowSuccess(t, err)
	repeatedJSON, err := json.Marshal(repeated)
	requireWorkflowSuccess(t, err)
	if string(firstJSON) != string(repeatedJSON) {
		t.Fatal("trace changed after another supervisor restart")
	}
	t.Logf("Resumed the fixture and ran ./bin/whirlwind trace %s 1 %s %s new 1 --hunk\n%s", flightDemoPlan, f.head, flightDemoPath, repeatedJSON)
	f.assertMissingAndStale(db)
}

func newFlightDemo(t *testing.T) flightDemo {
	t.Helper()
	f := flightDemo{t: t, repo: t.TempDir(), state: t.TempDir()}
	f.git("init", "--quiet", "--template=", "--object-format=sha1", "-b", "fixture")
	f.writeCandidate("pending\nkeep\nkeep\n" + flightDemoCanary + "\n")
	f.git("commit", "--quiet", "--no-gpg-sign", "-m", "Fixture base")
	f.base = f.git("rev-parse", "HEAD")
	f.writeCandidate("ready\nkeep\nkeep\n" + flightDemoCanary + " on candidate\n")
	f.git("commit", "--quiet", "--no-gpg-sign", "-m", "Fixture candidate")
	f.head = f.git("rev-parse", "HEAD")
	spec := model.PlanSpecification{
		Specification: "# Approved fixture plan\n" + flightDemoCanary,
		Requirements:  []model.Requirement{{ID: "REQ-READY", Outcome: "The first line says ready.", EvidenceMethod: "Check the committed first line."}},
	}
	spec.Approval = &model.PlanApproval{PlanVersion: 1, DocumentHash: localPlanHash(spec.Specification), ConfigurationHash: localPlanHash("fixture configuration")}
	f.spec = spec
	doc := &model.PlanDocument{ApprovedHash: spec.Approval.DocumentHash}
	f.plan = model.ExecutionPlan{ID: flightDemoPlan, ProjectID: "fixture-flight-project", PlanVersion: 1, Stage: "review",
		Base: f.base, Worktree: f.repo, Plan: &f.spec, PlanDocument: doc}
	f.provenance = model.Provenance{Task: f.plan.ID, PlanVersion: 1, Head: f.head, Base: f.base, VerificationID: flightDemoVerification,
		PolicyHash: localPlanHash("fixture policy")}
	f.launcher = flightDemoLauncher(t, f.state)
	return f
}

func (f flightDemo) writeCandidate(body string) {
	f.t.Helper()
	requireWorkflowSuccess(f.t, os.WriteFile(filepath.Join(f.repo, flightDemoPath), []byte(body), 0600))
	f.git("add", "--", flightDemoPath)
}

func (f flightDemo) git(args ...string) string {
	f.t.Helper()
	cmd := exec.CommandContext(f.t.Context(), "git", args...)
	cmd.Dir = f.repo
	cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull,
		"GIT_AUTHOR_NAME=Fixture", "GIT_AUTHOR_EMAIL=fixture@example.invalid", "GIT_COMMITTER_NAME=Fixture",
		"GIT_COMMITTER_EMAIL=fixture@example.invalid", "GIT_AUTHOR_DATE=2026-01-01T00:00:00Z", "GIT_COMMITTER_DATE=2026-01-01T00:00:00Z")
	raw, err := cmd.CombinedOutput()
	if err != nil {
		f.t.Fatalf("fixture Git %s: %v: %s", args[0], err, raw)
	}
	return strings.TrimSpace(string(raw))
}

func (f flightDemo) open() *store.Store {
	f.t.Helper()
	db, err := store.Open(filepath.Join(f.state, "whirlwind.db"))
	requireWorkflowSuccess(f.t, err)
	f.t.Cleanup(func() { _ = db.Close() })
	return db
}

func (f flightDemo) put(db *store.Store, kind, id string, value any, expected int) {
	f.t.Helper()
	requireWorkflowSuccess(f.t, db.Put(f.t.Context(), kind, id, value, expected))
}

// The test supplies plan and Reviewer output. A real Git command inspects the
// committed candidate and the existing local promotion creates the delivery.
func (f flightDemo) complete(db *store.Store) {
	f.t.Helper()
	ctx := f.t.Context()
	command := []string{"sh", "-c", `value=$(git show "$1") || exit 1
printf '%s\n' "$value"
test "$(printf '%s\n' "$value" | head -n 1)" = ready`, "fixture-check", f.head + ":" + flightDemoPath}
	checkCommand := exec.CommandContext(ctx, command[0], command[1:]...)
	checkCommand.Dir = f.repo
	output, err := checkCommand.Output()
	requireWorkflowSuccess(f.t, err)
	artifact, err := db.CaptureResource(ctx, store.ArtifactOwner{Kind: "verification", ID: flightDemoVerification},
		"check:"+flightDemoCheck, "text/plain", output, store.CaptureOptions{Limit: store.MessagePayloadLimit})
	requireWorkflowSuccess(f.t, err)
	zero := 0
	check := verification.Result{Name: flightDemoCheck, Command: command, ExitCode: &zero,
		Passed: true, Output: string(output), OutputArtifact: artifact.ID, FinishedAt: time.Now().UTC().Format(time.RFC3339Nano)}
	f.put(db, "verification", flightDemoVerification, flightVerification{Stage: "complete", Provenance: f.provenance,
		Report: verification.Report{Passed: true, Results: []verification.Result{check}}}, 1)

	reviewProvenance := f.provenance
	reviewProvenance.ReviewID = flightDemoReview
	review := model.Review{Provenance: &reviewProvenance, Summary: flightDemoCanary, Requirements: []model.RequirementResult{{
		ID: "REQ-READY", Status: "pass", Code: []string{flightDemoPath + ":1"}, Evidence: []string{flightDemoCheck}, Explanation: flightDemoCanary,
		Trace: []model.RequirementTrace{{Path: flightDemoPath, Side: "new", Start: 1, End: 1, Checks: []string{flightDemoCheck}}},
	}}}
	f.put(db, "reviews", flightDemoReview, review, 0)

	deliveryPath := filepath.Join(f.state, "fixture-delivery")
	branch := "codex/delivery/fixture-flight"
	commit, err := promoteReviewedSnapshot(ctx, f.repo, deliveryPath, branch, f.base, f.head)
	requireWorkflowSuccess(f.t, err)
	plan := f.plan
	plan.Stage, plan.ReviewID, plan.VerificationID, plan.ReviewedCommit = "complete", flightDemoReview, flightDemoVerification, f.head
	plan.Delivery = &model.LocalDelivery{Stage: "complete", PlanVersion: plan.PlanVersion, Base: f.base, ReviewedCommit: f.head,
		Tree: f.git("rev-parse", commit+"^{tree}"), ReviewID: flightDemoReview, VerificationID: flightDemoVerification,
		PolicyHash: f.provenance.PolicyHash, Worktree: deliveryPath, Branch: branch}
	f.put(db, "execution_plans", flightDemoPlan, plan, 1)
}

func (f flightDemo) trace(commit, line string, flags ...string) model.FlightTrace {
	f.t.Helper()
	raw := f.launcher(append([]string{"trace", flightDemoPlan, "1", commit, flightDemoPath, "new", line}, flags...)...)
	if strings.Contains(raw, flightDemoCanary) {
		f.t.Fatal("recorder emitted a fixture body or check output")
	}
	var trace model.FlightTrace
	requireWorkflowSuccess(f.t, json.Unmarshal([]byte(raw), &trace))
	return trace
}

func assertFlightDemoMapped(t *testing.T, trace model.FlightTrace) {
	t.Helper()
	if trace.Status != "mapped" || trace.Hunk == nil || trace.ReviewID != flightDemoReview || trace.VerificationID != flightDemoVerification ||
		trace.ApprovedHash == "" || len(trace.Associations) != 1 {
		t.Fatalf("missing exact mapped evidence: %+v", trace)
	}
	link := trace.Associations[0]
	if link.RequirementID != "REQ-READY" || link.Judgment != "pass" || len(link.Checks) != 1 || link.Checks[0].Status != "passed" ||
		link.Checks[0].Name != flightDemoCheck || link.Checks[0].ArtifactID == "" || link.Checks[0].ResultIndex == nil || *link.Checks[0].ResultIndex != 0 {
		t.Fatalf("missing exact check evidence: %+v", link)
	}
}

func (f flightDemo) assertMissingAndStale(db *store.Store) {
	f.t.Helper()
	if got := f.trace(f.head, "4"); got.Reason != "no_explicit_association" {
		f.t.Fatalf("unmapped changed line was treated as proof: %+v", got)
	}
	if got := f.trace(f.base, "1"); got.Reason != "delivery_commit_mismatch" {
		f.t.Fatalf("earlier revision was treated as the final commit: %+v", got)
	}
	record, err := db.Get(f.t.Context(), "verification", flightDemoVerification)
	requireWorkflowSuccess(f.t, err)
	stale, err := store.Decode[flightVerification](record)
	requireWorkflowSuccess(f.t, err)
	stale.Provenance.Head = f.base
	f.put(db, "verification", record.ID, stale, record.Version)
	if got := f.trace(f.head, "1"); got.Reason != "verification_provenance_mismatch" || len(got.Associations) != 0 {
		f.t.Fatalf("prior candidate verification was treated as proof: %+v", got)
	}
	f.t.Log("Confirmed unmapped changed line, wrong delivery SHA and stale verification produce explicit gaps")
}

func flightDemoLauncher(t *testing.T, state string) func(...string) string {
	t.Helper()
	root, err := filepath.Abs("../..")
	requireWorkflowSuccess(t, err)
	home := t.TempDir()
	settings := filepath.Join(state, "settings.yaml")
	requireWorkflowSuccess(t, os.WriteFile(settings, []byte("version: 1\nmode: agentic\nprojects: []\nworkers: {stopped: true}\nproviders: []\nagents: {}\n"), 0600))
	return func(args ...string) string {
		t.Helper()
		cmd := exec.Command(filepath.Join(root, "bin", "whirlwind"), args...)
		cmd.Dir = root
		cmd.Env = append(os.Environ(), "HOME="+home, "WHIRLWIND_ROOT="+root, "WHIRLWIND_DATA_DIR="+state, "WHIRLWIND_SETTINGS_FILE="+settings)
		raw, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("launcher command %s: %v\n%s", args[0], err, raw)
		}
		return string(raw)
	}
}
