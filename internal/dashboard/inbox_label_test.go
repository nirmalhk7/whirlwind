package dashboard

import (
	"strings"
	"testing"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"

	"whirlwind/internal/control"
	"whirlwind/internal/model"
)

func TestInboxRendersIdeaAndPlanStatuses(t *testing.T) {
	d := New()
	screen := dashboardScreen(t, d)
	d.Present(control.Snapshot{
		"projects": {record("p", model.Project{ID: "p", Name: "Project"})},
		"ideas": {
			record("draft", model.Idea{ID: "draft", ProjectID: "p", Title: "Draft idea", Direction: "expand", DecisionStatus: "draft"}),
			record("approved", model.Idea{ID: "approved", ProjectID: "p", Title: "Approved idea", Direction: "harden", DecisionStatus: "approved"}),
			record("in-process", model.Idea{ID: "in-process", ProjectID: "p", Title: "Active idea", Direction: "simplify", DecisionStatus: "in_process"}),
			record("error", model.Idea{ID: "error", ProjectID: "p", Title: "Failed idea", Direction: "optimize", DecisionStatus: "error"}),
		},
		"execution_plans": {record("plan", model.ExecutionPlan{ID: "plan", ProjectID: "p", Stage: "plan_approval", PlanDocument: &model.PlanDocument{Hash: "draft-hash"}})},
	})
	d.SetFocus(d.inbox)
	d.inbox.SetCurrentItem(0)
	d.ForceDraw()
	assertInboxStageStyles(t, screen, tcell.ColorBlack)
	d.inbox.SetCurrentItem(1)
	d.ForceDraw()
	assertInboxStageStyles(t, screen, tcell.ColorWhite)
}

func assertInboxStageStyles(t *testing.T, screen tcell.SimulationScreen, draftColor tcell.Color) {
	t.Helper()
	for _, want := range []struct {
		label string
		color tcell.Color
		bold  bool
	}{
		{"draft", draftColor, true},
		{"preapproved", tcell.ColorGreen, false},

		{"error", tcell.NewHexColor(0xff3333), true},
		{"awaiting_approval", tcell.ColorYellow, true},
	} {
		cells, width, _ := screen.GetContents()
		for start := 0; start < len(cells); start += width {
			var row strings.Builder
			for _, cell := range cells[start : start+width] {
				row.WriteString(string(cell.Runes))
				if len(cell.Runes) == 0 {
					row.WriteByte(' ')
				}
			}
			prefix, _, found := strings.Cut(row.String(), " · "+want.label+" · ")
			if !found {
				continue
			}
			first := start + len([]rune(prefix)) + 3
			for _, cell := range cells[first : first+len(want.label)] {
				foreground, background, attrs := cell.Style.Decompose()
				if foreground == background {
					t.Errorf("%q invisible on %v", want.label, background)
					break
				}
				if foreground != want.color || (attrs&tcell.AttrBold != 0) != want.bold {
					t.Errorf("%q style = %v, %v, want %v, bold=%t", want.label, foreground, attrs, want.color, want.bold)
					break
				}
			}
			break
		}
		if !strings.Contains(screenText(screen), " · "+want.label+" · ") {
			t.Errorf("Inbox did not render %q", want.label)
		}
	}
}

func TestDashboardRendersInboxPane(t *testing.T) {
	d := New()
	screen := tcell.NewSimulationScreen("UTF-8")
	d.SetScreen(screen)
	t.Cleanup(screen.Fini)
	screen.SetSize(140, 45)
	d.ForceDraw()
	if !strings.Contains(screenText(screen), " Inbox ") {
		t.Fatal("operator cannot find Inbox pane")
	}
	if strings.Contains(screenText(screen), " Directions ") || strings.Contains(screenText(screen), "No directions") {
		t.Fatal("Directions box still occupies Inbox")
	}
}

func TestInboxShowsIdeaIDOnProposalAndAgentNotice(t *testing.T) {
	d := New()
	screen := dashboardScreen(t, d)
	const ideaID = "idea_native_share"
	d.Present(control.Snapshot{
		"projects": {record("p", model.Project{ID: "p", Name: "Site"})},
		"ideas": {record(ideaID, model.Idea{
			ID: ideaID, ProjectID: "p", Title: "Native sharing", Direction: "expand", DecisionStatus: "approved",
		})},
		"execution_plans": {record("plan", model.ExecutionPlan{
			ID: "plan", IdeaID: ideaID, ProjectID: "p", Stage: "repair",
		})},
		"inbox": {record("notice", model.Notification{
			ID: "notice", TaskID: "plan", Kind: "permission", Role: "review", Message: "Reviewer needs permission",
		})},
	})
	d.ForceDraw()
	frame := screenText(screen)
	if len(d.inboxRows) != 1 || strings.Contains(frame, ideaID) || !strings.Contains(frame, "404b5bde") || !strings.Contains(d.inboxRows[0].message, "Reviewer needs permission") {
		t.Fatalf("expected one short ID with notice details: %+v", d.inboxRows)
	}
}

func TestSavedIdeaShowsGitHubSource(t *testing.T) {
	const issueURL = "https://github.com/example/site/issues/42"
	idea := model.Idea{ID: "idea_native_share", Evidence: []model.EvidenceRef{{
		Kind: "integration", Ref: "app://github:42", URL: issueURL, Summary: "Add device sharing",
	}}}
	details := ideaDetails(idea)
	if !strings.Contains(details, "GitHub") || !strings.Contains(details, issueURL) {
		t.Fatalf("saved idea does not identify its GitHub issue: %s", details)
	}
}

func TestInboxOrdersAcrossProjectsAndKeepsTheSelectedPlan(t *testing.T) {
	d := New()
	screen := dashboardScreen(t, d)
	idea := record("idea", model.Idea{ID: "idea", ProjectID: "a", Title: "Old idea", Direction: "expand", DecisionStatus: "draft"})
	idea.UpdatedAt = "2026-12-05T15:02:00+02:00"
	plan := record("plan", model.ExecutionPlan{ID: "plan", ProjectID: "b", Stage: "plan_approval",
		Plan:         &model.PlanSpecification{Objective: "Newest plan"},
		PlanDocument: &model.PlanDocument{Hash: "draft-hash", CreatedAt: "2026-12-05T13:03:10Z"}})
	snapshot := control.Snapshot{
		"projects": {record("a", model.Project{ID: "a", Name: "A"}), record("b", model.Project{ID: "b", Name: "Long Project"})},
		"ideas":    {idea}, "execution_plans": {plan},
	}
	d.Present(snapshot)
	d.ForceDraw()
	frame := screenText(screen)
	planLine := "Long Project · " + time.Date(2026, 12, 5, 13, 3, 10, 0, time.UTC).Local().Format("01/02 15:04") + " · awaiting_approval · PL · Newest plan"
	ideaLine := "A            · " + time.Date(2026, 12, 5, 13, 2, 0, 0, time.UTC).Local().Format("01/02 15:04") + " · draft · ID (expand) · Old idea"
	if p, i := strings.Index(frame, planLine), strings.Index(frame, ideaLine); p < 0 || i < p {
		t.Errorf("Inbox rows not ordered or aligned: %q", inboxLabels(d))
	}
	d.inbox.SetCurrentItem(0)
	newer := record("new", model.Idea{ID: "new", ProjectID: "a", Title: "Later in the same minute", DecisionStatus: "approved"})
	newer.UpdatedAt = "2026-12-05T13:03:20Z"
	snapshot["ideas"] = append(snapshot["ideas"], newer)
	d.Present(snapshot)
	if index := d.inbox.GetCurrentItem(); index != 1 || d.selectInboxPlan(index) < 0 || d.planID != "plan" {
		t.Errorf("selected plan lost after newer Inbox entry arrived: index=%d plan=%q", index, d.planID)
	}
}

func TestInboxRefreshKeepsTheOpenDirectionChooserOnItsOwnSelection(t *testing.T) {
	d := New()
	snapshot := control.Snapshot{
		"projects": {record("p", model.Project{ID: "p", Name: "Repo"})},
		"ideas": {
			record("a", model.Idea{ID: "a", ProjectID: "p", Title: "First", DecisionStatus: "draft"}),
			record("b", model.Idea{ID: "b", ProjectID: "p", Title: "Second", DecisionStatus: "draft"}),
		},
	}
	d.Present(snapshot)
	d.chooseDirection()
	d.directions.SetCurrentItem(1)
	d.Present(snapshot)
	if d.directionID != "b" || d.directions.GetCurrentItem() != 1 {
		t.Fatalf("refresh moved the active chooser to %q", d.directionID)
	}
}

func TestIdeaPlanKeepsOneInboxRowThroughCodingAndDelivery(t *testing.T) {
	d := New()
	project := model.Project{ID: "repo", Name: "Fixture"}
	plan := model.ExecutionPlan{ID: "stable", IdeaID: "accepted", ProjectID: project.ID, PlanVersion: 3}
	for _, tc := range []struct{ stage, phase, status string }{
		{"coding", "", "approved"},
		{"paused", "", "paused"},
		{"waiting_quota", "", "waiting"},
		{"coding", "verifying", "pre_coding"},
		{"coding", "coding", "coding"},
		{"coding", "post_coding", "post_coding"},
		{"review", "", "reviewing"},
		{"repair", "", "coding"},
		{"submitting", "", "finalizing"},
		{"complete", "", "finalizing"},
		{"error", "", "error"},
	} {
		plan.Stage = tc.stage
		snapshot := control.Snapshot{
			"projects":        {record(project.ID, project)},
			"execution_plans": {record(plan.ID, plan)},
			"inbox":           {record("delivery-note", model.Notification{TaskID: plan.ID, Kind: "delivery", Message: "Delivery evidence saved"})},
		}
		if tc.phase != "" {
			snapshot["operations"] = []model.Record{record("coding-phase:"+plan.ID, model.Operation{
				Kind: "coding_phase", Subject: plan.ID, Stage: tc.phase, Input: plan.PlanVersion,
			})}
		}
		d.Present(snapshot)
		if len(d.inboxRows) != 1 || d.inboxRows[0].id != "plan:"+plan.ID || d.inboxRows[0].status != tc.status {
			t.Fatalf("%s/%s: rows = %+v", tc.stage, tc.phase, d.inboxRows)
		}
	}
}

func TestInboxOnlyShowsLatestPlanForIdea(t *testing.T) {
	dashboard := New()
	old := record("old", model.ExecutionPlan{ID: "old", IdeaID: "idea_x", Stage: "paused"})
	old.UpdatedAt = "2026-12-01T00:00:00Z"
	latest := record("latest", model.ExecutionPlan{ID: "latest", IdeaID: "idea_x", Stage: "plan_approval", PlanDocument: &model.PlanDocument{Hash: "hash"}})
	latest.UpdatedAt = "2026-12-02T00:00:00Z"
	dashboard.Present(control.Snapshot{"execution_plans": {latest, old}})
	if len(dashboard.inboxRows) != 1 || dashboard.inboxRows[0].taskID != "latest" {
		t.Fatalf("rows = %+v", dashboard.inboxRows)
	}
	dashboard.verifyingPlan = "latest"
	dashboard.renderInboxRows("", 0)
	label, _ := dashboard.inbox.GetItemText(0)
	if !strings.Contains(label, "[#666666]verifying[-::-]") {
		t.Fatal(label)
	}
}

func TestInboxQuestionShortcutRequiresSelectedPlan(t *testing.T) {
	for _, name := range []string{
		"highlighted proposal", "left click on same row", "right click on same row",
		"removed task selection", "removed open task selection",
	} {
		t.Run(name, func(t *testing.T) {
			d := New(t.TempDir())
			fallback := model.ExecutionPlan{
				ID: "paused", ProjectID: "p", IdeaID: "idea_paused", Stage: "paused",
				Wait: &model.ExecutionPlanWait{AttemptID: "attempt"},
			}
			other := model.ExecutionPlan{ID: "other", ProjectID: "p", Stage: "coding"}
			snapshot := control.Snapshot{
				"projects":        {record("p", model.Project{ID: "p"})},
				"directions":      {record("proposal", model.Direction{ID: "proposal", ProjectID: "p", Title: "Unrelated proposal"})},
				"execution_plans": {record(fallback.ID, fallback), record(other.ID, other)},
				"questions": {record("question-set", model.QuestionSet{
					ID: "question-set", TaskID: fallback.ID, AttemptID: fallback.Wait.AttemptID, Status: "pending",
					Questions: []model.Question{{ID: "question", Text: "Which encoding?"}},
				})},
			}
			d.Present(snapshot)
			d.SetFocus(d.inbox)
			if len(d.inboxRows) < 2 || d.inboxRows[0].directionID != "proposal" || d.inboxRows[1].taskID != fallback.ID {
				t.Fatalf("unexpected fixture Inbox rows: %+v", d.inboxRows)
			}
			switch name {
			case "highlighted proposal":
				d.inbox.SetCurrentItem(1)
				if d.selectInboxPlan(1) < 0 {
					t.Fatal("could not select the fixture's paused plan")
				}
				d.inbox.SetCurrentItem(0)
			case "left click on same row", "right click on same row":
				dashboardScreen(t, d)
				d.taskView = true
				d.ForceDraw()
				x, y, _, _ := d.inbox.GetInnerRect()
				// The proposal already has the highlight when the operator clicks it.
				if name == "left click on same row" {
					d.captureInboxClick(tview.MouseLeftClick, tcell.NewEventMouse(x, y, tcell.Button1, tcell.ModNone))
				} else {
					d.captureDashboardMouse(tcell.NewEventMouse(x, y, tcell.Button3, tcell.ModNone), tview.MouseRightClick)
				}
				if d.modal == nil || d.inbox.GetCurrentItem() != 0 {
					t.Fatal("click did not open the highlighted proposal's view or menu")
				}
				d.closeModal()
			default:
				d.plans.SetCurrentItem(1)
				d.taskView = true
				if name == "removed open task selection" {
					d.modal = d.detail
				}
				snapshot["execution_plans"] = snapshot["execution_plans"][:1]
				d.Present(snapshot)
				if d.modal != nil {
					d.closeModal()
				}
			}
			key := tcell.NewEventKey(tcell.KeyRune, 'c', tcell.ModNone)
			d.input(key)
			if d.modal != nil {
				t.Fatalf("question shortcut opened a modal for the unrelated plan %q", d.planID)
			}
			if status := d.status.GetText(false); !strings.Contains(status, "highlight a plan in Inbox") {
				t.Fatalf("missing plan selection guidance: %q", status)
			}
			d.inbox.SetCurrentItem(1)
			d.input(key)
			if d.modal == nil || d.planID != fallback.ID {
				t.Fatal("question shortcut did not open the highlighted plan's questions")
			}
		})
	}
}
