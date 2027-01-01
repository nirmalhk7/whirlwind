package dashboard

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"

	"whirlwind/internal/control"
	"whirlwind/internal/model"
)

func parityIdeaDashboard(t *testing.T, status string) (*Dashboard, model.Idea, chan control.Request) {
	t.Helper()
	d := New(t.TempDir())
	dashboardScreen(t, d)
	i := model.Idea{Title: "Invoice export", ID: "idea", ProjectID: "p", ProjectName: "Project", RunID: "source-run", Direction: "expand", What: "Export invoices", Why: "Reconcile monthly totals", Where: "billing", HowItHelps: "Keep audit history", DecisionStatus: status, NoveltyMethod: "legacy_llm"}
	r := record(i.ID, i)
	r.Version = 4
	d.Present(control.Snapshot{"projects": {record("p", model.Project{ID: "p", Name: "Project"})}, "ideas": {r}})
	requests := make(chan control.Request, 2)
	d.SetCommandHandler(func(_ context.Context, r control.Request) (json.RawMessage, error) {
		requests <- r
		return json.RawMessage(`{}`), nil
	})
	return d, i, requests
}

func pressIdeaButton(t *testing.T, form *tview.Form, label string) {
	t.Helper()
	for index := 0; index < form.GetButtonCount(); index++ {
		button := form.GetButton(index)
		if button.GetLabel() == label {
			button.InputHandler()(tcell.NewEventKey(tcell.KeyEnter, 0, tcell.ModNone), nil)
			return
		}
	}
	t.Fatalf("missing %s button", label)
}

func readOnlyIdeaForm(t *testing.T, d *Dashboard) (*tview.Form, *tview.TextView) {
	t.Helper()
	form, ok := d.modal.(*tview.Form)
	if !ok || form.GetFormItemCount() != 1 {
		t.Fatalf("expected one read-only idea body, got %T", d.modal)
	}
	body, ok := form.GetFormItem(0).(*tview.TextView)
	if !ok {
		t.Fatal("idea body should be read-only")
	}
	return form, body
}

func TestParityIdeaEditorSavesFourFieldsWithCapturedVersion(t *testing.T) {
	d, i, requests := parityIdeaDashboard(t, "draft")
	if len(d.directionRows) != 1 || d.directionRows[0].ID != i.ID {
		t.Fatal("canonical idea registry missing from Inbox")
	}
	d.confirmDirection()
	form, ok := d.modal.(*tview.Form)
	if !ok || form.GetFormItemCount() != 4 {
		t.Fatalf("four-field draft editor unavailable: %T", d.modal)
	}
	what, ok := form.GetFormItem(0).(*tview.TextArea)
	if !ok {
		t.Fatal("draft field cannot preserve multiline content")
	}
	what.SetText("Export monthly invoices\nPreserve totals", false)
	pressIdeaButton(t, form, "Save")
	select {
	case request := <-requests:
		var draft model.IdeaDraft
		if err := json.Unmarshal(request.Payload, &draft); err != nil {
			t.Fatal(err)
		}
		if request.Operation != "idea.update" || request.ResourceID != i.ID || request.ProjectID != i.ProjectID || request.ExpectedVersion != 4 || draft.What != "Export monthly invoices\nPreserve totals" || draft.Why != i.Why || draft.Where != i.Where || draft.HowItHelps != i.HowItHelps {
			t.Fatalf("editor lost captured identity/content: %+v %+v", request, draft)
		}
	case <-time.After(time.Second):
		t.Fatal("draft save was not sent to supervisor")
	}
}

func TestUnifiedInboxApprovesAnIdeaForItsOwnProject(t *testing.T) {
	d, first, requests := parityIdeaDashboard(t, "draft")
	second := first
	second.ID, second.ProjectID, second.ProjectName, second.Title = "second", "site", "Site", "Site draft"
	d.snapshot["projects"] = append(d.snapshot["projects"], record("site", model.Project{ID: "site", Name: "Site"}))
	d.snapshot["ideas"] = append(d.snapshot["ideas"], record(second.ID, second))
	d.Present(d.snapshot)
	if labels := inboxLabels(d); len(labels) != 2 || !strings.Contains(labels[0], first.Title) || !strings.Contains(labels[1], "Site draft") {
		t.Fatalf("Inbox did not show both projects' ideas: %q", labels)
	}
	d.inbox.GetSelectedFunc()(1, "", "", 0)
	form, ok := d.modal.(*tview.Form)
	if !ok {
		t.Fatal("could not open Site idea from Inbox")
	}
	pressIdeaButton(t, form, "Approve")
	request := receivePlanReviewRequest(t, requests)
	if request.Operation != "idea.approve" || request.ResourceID != second.ID || request.ProjectID != second.ProjectID {
		t.Fatalf("Site idea action targeted the wrong project: %+v", request)
	}
}

func TestDraftIdeaShowsProjectAndKeepsContentInEditor(t *testing.T) {
	d, _, _ := parityIdeaDashboard(t, "draft")
	d.confirmDirection()
	provenance := d.ideaDetailView.GetText(false)
	if !strings.Contains(provenance, "Project: Project\n") {
		t.Errorf("project name missing from provenance: %s", provenance)
	}
	form := d.modal.(*tview.Form)
	for index, field := range []struct{ label, value string }{
		{"What", "Export invoices"},
		{"Why", "Reconcile monthly totals"},
		{"Where", "billing"},
		{"How it helps", "Keep audit history"},
	} {
		if strings.Contains(provenance, "\n"+field.label+"\n") || strings.Contains(provenance, field.value) {
			t.Errorf("%s still appears in provenance", field.label)
		}
		input, ok := form.GetFormItem(index).(*tview.TextArea)
		if !ok || input.GetLabel() != field.label || input.GetText() != field.value {
			t.Errorf("%s missing from draft editor", field.label)
		}
	}
}

func TestParityCompletedPlannerShowsSeparatePlanApproval(t *testing.T) {
	d, idea, _ := parityIdeaDashboard(t, "complete")
	idea.PlanID = "linked-plan"
	d.snapshot["ideas"] = []model.Record{record(idea.ID, idea)}
	plan := model.ExecutionPlan{ID: idea.PlanID, ProjectID: idea.ProjectID, Stage: "plan_approval", PlanDocument: &model.PlanDocument{Hash: "document"}}
	d.snapshot["execution_plans"] = []model.Record{record(plan.ID, plan)}
	d.showIdeaRecord(idea, 1)
	if text := d.ideaDetailView.GetText(false); !strings.Contains(text, "PL completed") || !strings.Contains(text, "Awaiting approval") {
		t.Fatalf("authoring/approval states conflated: %s", text)
	}
	d.closeModal()
	plan.Stage = "coding"
	plan.PlanDocument.ApprovedHash = "document"
	d.snapshot["execution_plans"] = []model.Record{record(plan.ID, plan)}
	d.showIdeaRecord(idea, 1)
	if text := d.ideaDetailView.GetText(false); !strings.Contains(text, "PL completed") || !strings.Contains(text, "Plan Approved") {
		t.Fatalf("approval state unavailable: %s", text)
	}
}

func TestInboxShowsPublishedPlanInPlaceOfCompletedIdea(t *testing.T) {
	d := New(t.TempDir())
	screen := tcell.NewSimulationScreen("UTF-8")
	d.SetScreen(screen)
	screen.SetSize(160, 50)
	requests := make(chan control.Request, 1)
	d.SetCommandHandler(func(_ context.Context, request control.Request) (json.RawMessage, error) {
		requests <- request
		return json.RawMessage(`{"hash":"saved-hash","content":"Keyboard coverage plan content"}`), nil
	})
	completed := model.Idea{ID: "idea", ProjectID: "p", Title: "Finished idea", DecisionStatus: "complete", PlanID: "linked-plan"}
	active := model.Idea{ID: "active", ProjectID: "p", Title: "Active draft", DecisionStatus: "draft"}
	plan := model.ExecutionPlan{
		ID: completed.PlanID, ProjectID: completed.ProjectID, Stage: "plan_approval",
		Plan:         &model.PlanSpecification{Objective: "Review exact keyboard coverage"},
		PlanDocument: &model.PlanDocument{Path: "plan.md", Hash: "saved-hash"},
	}
	unpublished := plan
	unpublished.ID, unpublished.PlanDocument = "unpublished-plan", nil
	otherProject := plan
	otherProject.ID, otherProject.ProjectID = "other-plan", "other"
	otherProject.Plan = &model.PlanSpecification{Objective: "Review site changes"}
	d.Present(control.Snapshot{
		"projects":        {record("p", model.Project{ID: "p", Name: "Project"}), record("other", model.Project{ID: "other", Name: "Site"})},
		"ideas":           {record(completed.ID, completed), record(active.ID, active)},
		"execution_plans": {record(plan.ID, plan), record(unpublished.ID, unpublished), record(otherProject.ID, otherProject)},
	})
	if d.inbox.GetItemCount() != 3 {
		t.Fatalf("want one active idea and two published plans, got %d Inbox items", d.inbox.GetItemCount())
	}
	draftLabel, _ := d.inbox.GetItemText(0)
	planLabel, _ := d.inbox.GetItemText(1)
	otherLabel, _ := d.inbox.GetItemText(2)
	if !strings.Contains(draftLabel, active.Title) || !strings.Contains(planLabel, plan.Plan.Objective) || !strings.Contains(otherLabel, "Site") || !strings.Contains(otherLabel, otherProject.Plan.Objective) {
		t.Fatalf("Inbox should show the active idea and both saved plans, got %q, %q and %q", draftLabel, planLabel, otherLabel)
	}
	done := make(chan error, 1)
	go func() { done <- d.Run() }()
	defer func() { d.Stop(); <-done }()
	d.QueueUpdateDraw(func() {
		d.inbox.SetCurrentItem(2)
		d.inbox.InputHandler()(tcell.NewEventKey(tcell.KeyEnter, 0, tcell.ModNone), nil)
	})
	select {
	case request := <-requests:
		if request.Operation != "inspect.plan" || request.PlanID != otherProject.ID {
			t.Fatalf("opening Inbox plan sent %+v", request)
		}
	case <-time.After(time.Second):
		t.Fatal("opening Inbox plan did not load its saved Markdown")
	}
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if readPlanReviewControlState(d).hasForm {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("Inbox plan did not open the review controls")
}

func TestParityIdeaDirtyDraftCannotBeApproved(t *testing.T) {
	d, _, requests := parityIdeaDashboard(t, "draft")
	d.confirmDirection()
	form, ok := d.modal.(*tview.Form)
	if !ok {
		t.Fatal("idea decision form missing")
	}
	form.GetFormItem(0).(*tview.TextArea).SetText("Unsaved new proposal", false)
	pressIdeaButton(t, form, "Approve")
	select {
	case request := <-requests:
		t.Fatalf("unsaved content was approved: %+v", request)
	default:
	}
	if !strings.Contains(strings.ToLower(d.status.GetText(false)), "save") {
		t.Fatal("approval did not explain unsaved draft")
	}
}

func TestParityApprovedIdeaIsReadOnlyAndShowsProvenance(t *testing.T) {
	d, _, _ := parityIdeaDashboard(t, "approved")
	d.confirmDirection()
	_, body := readOnlyIdeaForm(t, d)
	if !strings.Contains(body.GetText(false), "Where\nbilling") {
		t.Fatal("saved idea content missing from read-only body")
	}
	if d.ideaDetailView == nil {
		t.Fatal("idea details unavailable")
	}
	for _, text := range []string{"source-run", "approved", "Awaiting PL", "Recorded legacy assessment ()", "Project: Project"} {
		if !strings.Contains(d.ideaDetailView.GetText(false), text) {
			t.Fatalf("missing provenance %q", text)
		}
	}
	if strings.Contains(d.ideaDetailView.GetText(false), "billing") {
		t.Fatal("saved idea content repeated in provenance")
	}
}

func TestParityDeferredIdeaShowsUniquenessWasNotChecked(t *testing.T) {
	body := ideaDetails(model.Idea{NoveltyMethod: "not_checked", NoveltyOutcome: "deferred"})
	if !strings.Contains(body, "Uniqueness: Not checked (deferred)") {
		t.Fatalf("deferred comparison status is unclear: %s", body)
	}
}

func TestParityLegacyIdeaShowsItsRecordedAssessment(t *testing.T) {
	body := ideaDetails(model.Idea{NoveltyMethod: "legacy_llm", NoveltyOutcome: "accepted"})
	if !strings.Contains(body, "Uniqueness: Recorded legacy assessment (accepted)") {
		t.Fatalf("legacy assessment was reinterpreted: %s", body)
	}
}

func TestParityIdeaStaleFormCannotApprove(t *testing.T) {
	d, _, requests := parityIdeaDashboard(t, "draft")
	d.confirmDirection()
	form := d.modal.(*tview.Form)
	d.snapshot["ideas"][0].Version++
	pressIdeaButton(t, form, "Approve")
	select {
	case request := <-requests:
		t.Fatalf("stale decision submitted: %+v", request)
	default:
	}
	if !strings.Contains(d.status.GetText(false), "reopen") {
		t.Fatal("stale decision unexplained")
	}
}
func TestParityIdeaOfflineDraftRemainsInspectable(t *testing.T) {
	d, _, requests := parityIdeaDashboard(t, "draft")
	d.SetCommandHandler(nil)
	d.confirmDirection()
	form := d.modal.(*tview.Form)
	pressIdeaButton(t, form, "Save")
	if d.modal != form || !strings.Contains(d.status.GetText(false), "unavailable") {
		t.Fatal("offline draft lost")
	}
	select {
	case request := <-requests:
		t.Fatalf("offline command: %+v", request)
	default:
	}
}
func TestParityIdeaDeleteArchivesWithReason(t *testing.T) {
	d, _, requests := parityIdeaDashboard(t, "draft")
	d.deleteInboxProposal()
	form, ok := d.modal.(*tview.Form)
	if !ok {
		t.Fatal("archival reason missing")
	}
	form.GetFormItem(0).(*tview.TextArea).SetText("No longer needed", false)
	pressIdeaButton(t, form, "Archive")
	select {
	case request := <-requests:
		if request.Operation != "idea.archive" || request.ExpectedVersion != 4 || !strings.Contains(string(request.Payload), "No longer needed") {
			t.Fatalf("wrong archive: %+v", request)
		}
	case <-time.After(time.Second):
		t.Fatal("archive missing")
	}
}
func TestParityIdeaMessageOpensCanonicalEditor(t *testing.T) {
	d, _, _ := parityIdeaDashboard(t, "draft")
	d.viewMessage(0)
	form, ok := d.modal.(*tview.Form)
	if !ok || form.GetFormItemCount() != 4 {
		t.Fatal("idea message bypassed canonical content")
	}
}

func TestParityActiveIdeaOffersOnlyPlannerCancellation(t *testing.T) {
	d, i, requests := parityIdeaDashboard(t, "in_process")
	d.confirmDirection()
	form, _ := readOnlyIdeaForm(t, d)
	pressIdeaButton(t, form, "Cancel planning")
	select {
	case request := <-requests:
		if request.Operation != "planner.cancel" || request.ResourceID != i.ID || request.ExpectedVersion != 4 {
			t.Fatalf("wrong cancellation: %+v", request)
		}
	case <-time.After(time.Second):
		t.Fatal("cancel missing")
	}
}

func TestParityArchivedIdeaHistoryOffersReasonedReconsideration(t *testing.T) {
	d, i, requests := parityIdeaDashboard(t, "draft")
	i.ArchivedAt, i.ArchiveReason = "2026-11-11T00:00:00Z", "Priorities changed"
	r := record(i.ID, i)
	r.Version = 4
	d.snapshot["ideas"] = []model.Record{r}
	d.refreshDirections()
	d.reconsiderDirectionHistory()
	list, ok := d.modal.(*tview.List)
	if !ok || list.GetItemCount() != 1 {
		t.Fatal("archived canonical idea missing from history")
	}
	list.InputHandler()(tcell.NewEventKey(tcell.KeyEnter, 0, tcell.ModNone), nil)
	form, _ := readOnlyIdeaForm(t, d)
	pressIdeaButton(t, form, "Reconsider")
	reason := d.modal.(*tview.Form)
	reason.GetFormItem(0).(*tview.TextArea).SetText("Accounting requirements changed", false)
	pressIdeaButton(t, reason, "Request reconsideration")
	select {
	case request := <-requests:
		if request.Operation != "idea.reconsider" || request.ExpectedVersion != 4 || !strings.Contains(string(request.Payload), "Accounting requirements changed") {
			t.Fatalf("wrong reconsideration: %+v", request)
		}
	case <-time.After(time.Second):
		t.Fatal("reconsideration missing")
	}
}

func TestParityCompletedIdeaShowsPlannerCompletion(t *testing.T) {
	body := ideaDetails(model.Idea{ID: "idea_1e2feb89414c343c", DecisionStatus: "complete", PlanID: "plan_private"})
	if !strings.Contains(body, "Planning: PL completed") || !strings.Contains(body, "Linked plan: 0cb844d7") || strings.Contains(body, "plan_private") || strings.Contains(body, "idea_1e2feb89414c343c") {
		t.Fatalf("completed idea lost planning result: %s", body)
	}
}

func TestParityIdeaNavigationShowsSeparateDisplayTitle(t *testing.T) {
	d, idea, _ := parityIdeaDashboard(t, "draft")
	if len(d.directionRows) != 1 || d.directionRows[0].Title != idea.Title {
		t.Fatalf("navigation lost short idea title: %+v", d.directionRows)
	}
	main, _ := d.directions.GetItemText(0)
	if !strings.Contains(main, idea.Title) {
		t.Fatalf("navigation replaced title with What: %q", main)
	}
}

func TestParityApprovedIdeaOffersCancellationBeforeProviderStarts(t *testing.T) {
	d, idea, requests := parityIdeaDashboard(t, "approved")
	d.confirmDirection()
	form, _ := readOnlyIdeaForm(t, d)
	pressIdeaButton(t, form, "Cancel planning")
	select {
	case request := <-requests:
		if request.Operation != "planner.cancel" || request.ResourceID != idea.ID || request.ProjectID != idea.ProjectID || request.ExpectedVersion != 4 {
			t.Fatalf("wrong queued cancellation: %+v", request)
		}
	case <-time.After(time.Second):
		t.Fatal("queued cancellation unavailable")
	}
}
