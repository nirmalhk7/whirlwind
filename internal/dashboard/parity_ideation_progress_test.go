package dashboard

import (
	"strings"
	"testing"

	"whirlwind/internal/control"
	"whirlwind/internal/model"
)

func TestParityRunsDisplayDurableIdeationProgressWithoutActiveAgent(t *testing.T) {
	d := New()
	d.Present(control.Snapshot{
		"projects": {record("p", model.Project{ID: "p", Name: "Repository"})},
		"operations": {record("source", map[string]any{"kind": "ideation", "subject": "p", "stage": "partial", "failure_kind": model.IdeationNoQualifyingDirection, "error": "No qualifying idea for harden", "ideation_directions": []map[string]any{
			{"direction": "expand", "candidate_count": 2, "status": "completed", "idea_id": "accepted-idea"},
			{"direction": "harden", "candidate_count": 5, "status": "error", "error_reason": "No qualifying candidate"},
		}})},
	})
	if len(d.runRows) != 1 {
		t.Fatalf("durable ideation run disappears without an ACP process: %d", len(d.runRows))
	}
	d.selectRun(0, "", "", 0)
	for _, want := range []string{"source", "Partial result", "Ideas saved: 1 of 4 directions", "Outcome: No qualifying idea for harden", "expand: 2/5", "harden: 5/5", "accepted-idea", "No qualifying candidate", "Current uniqueness policy: Deferred"} {
		if !strings.Contains(d.detail.GetText(false), want) {
			t.Fatalf("run progress missing %q: %s", want, d.detail.GetText(false))
		}
	}
	d.showRunLogs(0)
	if d.modal == nil {
		t.Fatal("source run tried to tail a nonexistent agent log instead of inspecting durable progress")
	}
}

func TestIdeationPartialRunRetainsProviderFailure(t *testing.T) {
	run := ideationRunView{
		Operation:  model.Operation{Stage: "partial", Error: "provider transport disconnected"},
		Directions: []model.IdeationDirectionProgress{{Direction: "harden", IdeaID: "accepted-idea"}},
	}
	detail := ideationRunDetails("run", run)
	for _, want := range []string{"Partial result with run error", "Ideas saved: 1 of 4 directions", "Run error: provider transport disconnected"} {
		if !strings.Contains(detail, want) {
			t.Fatalf("partial run with provider failure omitted %q: %s", want, detail)
		}
	}
}

func TestIdeationLegacyAbstentionIsNotReportedAsRunFailure(t *testing.T) {
	run := ideationRunView{
		Operation:  model.Operation{Stage: "partial", Error: "ideation incomplete: no worthwhile new direction for categories: expand, optimize, simplify"},
		Directions: []model.IdeationDirectionProgress{{Direction: "harden", IdeaID: "accepted-idea"}},
	}
	detail := ideationRunDetails("legacy", run)
	if !strings.Contains(detail, "Status: Partial result\n") || !strings.Contains(detail, "Outcome: ideation incomplete") {
		t.Fatalf("legacy abstention lost its result: %s", detail)
	}
	run.Error += "\nprovider transport disconnected"
	if got := ideationRunStatus(run); got != "Partial result with run error" {
		t.Fatalf("legacy run lost its transport failure: %s", got)
	}
}
