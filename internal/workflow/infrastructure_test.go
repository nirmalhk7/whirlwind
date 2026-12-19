package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"whirlwind/internal/model"
	"whirlwind/internal/verification"
)

func TestWaitingQuotaIsNeverDispatched(t *testing.T) {
	if runnableStage("waiting_quota") {
		t.Fatal("quota wait entered ordinary dispatch")
	}
}
func TestResumeRestoresQuota(t *testing.T) {
	wait := &model.ExecutionPlanWait{Kind: "capacity", Provider: "codex", ResumeStage: "coding", PlanVersion: 1, PolicyHash: "policy", Reason: "waiting"}
	plan := model.ExecutionPlan{Stage: "paused", ResumeStage: "waiting_quota", Wait: wait, Selection: &model.SelectionAuthorization{CandidateID: "approved", SelectedAt: "now"}}
	if err := resumePlanState(&plan); err != nil {
		t.Fatal(err)
	}
	if plan.Stage != "waiting_quota" || plan.Wait != wait || plan.ResumeStage != "coding" || plan.Error != "waiting" {
		t.Fatal("lost quota wake metadata")
	}
}
func TestDiskAdmissionAndRecovery(t *testing.T) {
	e, _, _ := testEngine(t)
	ctx := context.Background()
	s := DefaultSettings()
	if err := json.Unmarshal([]byte(`{"disk_stop_gib":100000,"disk_resume_gib":100001}`), &s); err != nil {
		t.Fatal(err)
	}
	r, _ := e.Store.Get(ctx, "settings", "global")
	if err := e.Store.Put(ctx, "settings", "global", s, r.Version); err != nil {
		t.Fatal(err)
	}
	if err := e.checkDispatchRecovery(ctx); err == nil || !strings.Contains(e.DispatchHealth().BlockReason, "GiB") {
		t.Fatal("low disk allowed dispatch")
	}
	if err := e.Store.Put(ctx, "settings", "global", DefaultSettings(), r.Version+1); err != nil {
		t.Fatal(err)
	}
	if err := e.checkDispatchRecovery(ctx); err != nil {
		t.Fatal(err)
	}
}
func TestDiskFullIsNotTaskFailure(t *testing.T) {
	if stepFailed(errors.Join(errors.New("write state"), syscall.ENOSPC)) {
		t.Fatal("disk outage blamed on plan")
	}
}
func TestQltyOnlyIgnoresMissingBundle(t *testing.T) {
	e, task, _ := testEngine(t)
	ctx := context.Background()
	p, err := e.Project(ctx, task.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	s := DefaultSettings()
	s.NpmDependencies = map[string]string{p.Path: filepath.Join(e.Root, "missing")}
	r, _ := e.Store.Get(ctx, "settings", "global")
	if err := e.Store.Put(ctx, "settings", "global", s, r.Version); err != nil {
		t.Fatal(err)
	}
	run := verificationRun{engine: e, ctx: ctx, task: &task}
	m := verification.JobManifest{Commands: []verification.JobCommand{{Command: []string{"qlty", "check"}}}}
	if err := run.bindNpmDependencies(&m); err != nil {
		t.Error(err)
	}
	m.Commands = append(m.Commands, verification.JobCommand{Command: []string{"npm", "test"}})
	if err := run.bindNpmDependencies(&m); err == nil || !strings.Contains(err.Error(), "deps prepare") {
		t.Errorf("no repair command: %v", err)
	}
}

func TestMissingNpmReportedBeforeCoding(t *testing.T) {
	e, task, repo := testEngine(t)
	ctx := t.Context()
	p, err := e.Project(ctx, task.ProjectID)
	requireWorkflowSuccess(t, err)
	p.Policy.Checks = []model.Check{{Name: "test", Command: []string{"npm", "test"}}}
	settings := e.settings(ctx)
	settings.NpmDependencies = map[string]string{repo: filepath.Join(e.Root, "missing")}
	r, _ := e.Store.Get(ctx, "settings", "global")
	requireWorkflowSuccess(t, e.Store.Put(ctx, "settings", "global", settings, r.Version))
	task.Plan = &model.PlanSpecification{}
	err = e.executeUnits(ctx, p, &task)
	if !errors.Is(err, ErrProjectSetup) || !strings.Contains(err.Error(), "deps prepare p --commit "+task.Base) || stepFailed(err) {
		t.Fatalf("missing dependency reached coding: %v", err)
	}
	task.Stage = "coding"
	scheduled, _ := e.dispatchTask(ctx, task, map[string]int{}, 0)
	e.background.Wait()
	if scheduled {
		t.Fatal("known missing bundle consumed a dispatch slot")
	}
}

func TestDiskPressureSurvivesRestart(t *testing.T) {
	e, _, _ := testEngine(t)
	ctx := t.Context()
	s := e.settings(ctx)
	s.DiskResumeGiB = 100000
	row, _ := e.Store.Get(ctx, "settings", "global")
	requireWorkflowSuccess(t, e.Store.Put(ctx, "settings", "global", s, row.Version))
	requireWorkflowSuccess(t, e.checkDispatchRecovery(ctx))
	if e.DispatchHealth().Warning == "" {
		t.Fatal("missing warning")
	}
	e.diskFailure(syscall.ENOSPC)
	restarted := New(e.Store, e.GitHub, e.Root)
	if restarted.checkDispatchRecovery(ctx) == nil {
		t.Fatal("restart lost disk hold below recovery threshold")
	}
}

func TestGlobalStopKeepsQuotaWait(t *testing.T) {
	wait := &model.ExecutionPlanWait{Kind: "capacity", ResumeStage: "coding", Reason: "quota", PlanVersion: 1}
	p := model.ExecutionPlan{Stage: "waiting_quota", ResumeStage: "coding", Wait: wait, Selection: &model.SelectionAuthorization{CandidateID: "ok", SelectedAt: "now"}}
	for _, stop := range []bool{true, false} {
		_, err := setGlobalPlanActivity(&p, stop)
		requireWorkflowSuccess(t, err)
	}
	if p.Wait != wait || p.Stage != "waiting_quota" || p.ResumeStage != "coding" {
		t.Fatalf("global pause lost wait: %s %+v", p.Stage, p.Wait)
	}
}

func TestSetupWaitsForMissingBundle(t *testing.T) {
	e, _, repo := testEngine(t)
	ctx := t.Context()
	settings := e.settings(ctx)
	settings.NpmDependencies = map[string]string{repo: filepath.Join(e.Root, "absent")}
	r, _ := e.Store.Get(ctx, "settings", "global")
	requireWorkflowSuccess(t, e.Store.Put(ctx, "settings", "global", settings, r.Version))
	project, err := e.Project(ctx, "p")
	requireWorkflowSuccess(t, err)
	project.Policy.Checks = []model.Check{{Name: "npm", Command: []string{"npm", "test"}}}
	manifest, err := e.frozenProjectSetupManifest(ctx, project, "fixture")
	requireWorkflowSuccess(t, err)
	_, err = e.nativeProjectSetupManifest(ctx, manifest, project, project.Policy, projectSetupEvidence{})
	if !errors.Is(err, ErrProjectSetup) || !strings.Contains(e.DispatchHealth().Warning, "deps prepare p --commit "+manifest.CandidateCommit) {
		t.Fatalf("no actionable setup warning: %v %+v", err, e.DispatchHealth())
	}
}
