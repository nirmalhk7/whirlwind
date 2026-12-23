package dashboard

import (
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/rivo/tview"

	"whirlwind/internal/model"
	"whirlwind/internal/store"
)

type runRow struct {
	id        string
	projectID string
	attempt   model.Attempt
	started   time.Time
	order     int64
	operation *ideationRunView
}

type ideationRunView struct {
	model.Operation
	Directions []model.IdeationDirectionProgress `json:"ideation_directions"`
}

func (d *Dashboard) refreshRuns(updateDetail bool) {
	rows := d.appendOperationRuns(make([]runRow, 0, len(d.snapshot["sessions"])))
	rows, err := d.appendAttemptRuns(rows)
	if err != nil {
		d.updating = true
		d.runRows = nil
		d.runID = ""
		d.runs.Clear().AddItem("Cannot read run history", "", 0, nil)
		d.updating = false
		d.detail.SetText("Cannot read run history: " + err.Error())
		return
	}
	sort.SliceStable(rows, func(i, j int) bool { return runBefore(rows[i], rows[j]) })
	d.renderRunRows(rows, updateDetail)
}

func runBefore(a, b runRow) bool {
	if !a.started.Equal(b.started) {
		return a.started.After(b.started)
	}
	if a.order != b.order {
		return a.order > b.order
	}
	return a.id > b.id
}

func (d *Dashboard) appendOperationRuns(rows []runRow) []runRow {
	for _, record := range d.snapshot["operations"] {
		var operation ideationRunView
		if err := json.Unmarshal(record.Data, &operation); err != nil {
			d.detail.SetText("Cannot read ID history: " + err.Error())
			continue
		}
		if !d.visibleOperation(operation) {
			continue
		}
		rows = append(rows, runRow{id: record.ID, projectID: operation.Subject, operation: &operation, started: runStart(operation.StartedAt, record.UpdatedAt), order: record.CreatedOrder})
	}
	return rows
}

func (d *Dashboard) visibleOperation(operation ideationRunView) bool {
	if d.runHistory != nil {
		return operation.Kind == "ideation" || operation.Kind == "project_setup"
	}
	if operation.Kind != "ideation" || ideationHadNoQualifyingDirection(operation) {
		return false
	}
	input, _ := operation.Input.(map[string]any)
	return visibleRunStatus(operation.Stage) ||
		operation.Stage == "queued" && input["trigger"] == "cron" ||
		operation.Stage == "partial" && operation.Error != ""
}

func (d *Dashboard) appendAttemptRuns(rows []runRow) ([]runRow, error) {
	for _, record := range d.snapshot["sessions"] {
		attempt, err := store.Decode[model.Attempt](record)
		if err != nil {
			return nil, err
		}
		if d.runHistory == nil && (agentRoleLabel(attempt.Role) == "" || !visibleRunStatus(attempt.Status)) {
			continue
		}
		if attempt.IdeaCRC32 == "" {
			_, plan, _ := d.planRecord(attempt.Task)
			attempt.IdeaCRC32 = model.IdeaCRC32(plan.IdeaID)
		}
		projectID := attempt.ProjectID
		if projectID == "" {
			_, task, ok := d.planRecord(attempt.Task)
			if ok {
				projectID = task.ProjectID
			}
		}
		rows = append(rows, runRow{id: record.ID, projectID: projectID, attempt: attempt, started: runStart(attempt.StartedAt, record.UpdatedAt), order: record.CreatedOrder})
	}
	return rows, nil
}

func visibleRunStatus(status string) bool {
	switch status {
	case "error", "failed", "in_process", "running", "interrupted", model.AttemptAwaitingPlanPublication:
		return true
	default:
		return false
	}
}

func runStart(start, updated string) time.Time {
	started, err := time.Parse(time.RFC3339Nano, start)
	if err != nil {
		started, _ = time.Parse(time.RFC3339Nano, updated)
	}
	return started
}

func (d *Dashboard) renderRunRows(rows []runRow, updateDetail bool) {
	d.updating = true
	d.runs.Clear()
	if d.runHistory != nil {
		d.runs.SetTitle(fmt.Sprintf(" All runs (%d) · Enter/click to open · Esc back ", len(rows)))
	} else {
		d.runs.SetTitle(" Runs ")
	}
	d.runRows = rows
	selected := 0
	for index, row := range rows {
		if row.id == d.runID {
			selected = index
		}
		label, details := runRowText(row)
		if project := d.projectName(row.projectID); project != "" && len(d.projectRows) > 1 {
			label += " · " + tview.Escape(project)
		}
		d.runs.AddItem(label, tview.Escape(details), 0, nil)
	}
	if len(rows) == 0 {
		d.runID = ""
		d.runs.AddItem("No runs", "", 0, nil)
	} else {
		d.runID = rows[selected].id
		d.runs.SetCurrentItem(selected)
	}
	d.updating = false
	// Leave the task chooser highlight and the plan selections for inspections to the operator.
	if updateDetail && d.canRefreshRunSelection() {
		d.selectRun(selected, "", "", 0)
	}
}

func (d *Dashboard) canRefreshRunSelection() bool {
	if d.taskView || d.modal == d.plans {
		return false
	}
	return d.planReviewRequest == "" && d.planReviewForm == nil && d.finalizationRequest == ""
}

func runRowText(row runRow) (string, string) {
	when := "time not recorded"
	if !row.started.IsZero() {
		when = row.started.Local().Format("2006-01-02 15:04")
	}
	details := when + " · " + row.id
	if row.operation != nil {
		if row.operation.Kind == "project_setup" {
			return "Setup · " + runStatusLabel(row.operation.Stage), details
		}
		return agentRoleLabel("ideate") + " · " + runStatusLabel(ideationRunStatus(*row.operation)), details
	}
	attempt := row.attempt
	role := agentRoleLabel(attempt.Role)
	if role == "" {
		role = tview.Escape(attempt.Role)
		if role == "" {
			role = "Run"
		}
	}
	if attempt.IdeaCRC32 != "" {
		details = attempt.IdeaCRC32 + " · " + details
	}
	for _, tag := range attempt.IdeaCRC32s {
		details = tag + " · " + details
	}
	name := attempt.ProviderName
	if name == "" {
		name = attempt.Provider
	}
	modelName := attempt.ResolvedModel
	if modelName == "" {
		modelName = attempt.Model
	}
	if modelName == "" {
		modelName = "unknown model"
	}
	thinking := attempt.EffectiveThinking
	if thinking == nil {
		thinking = attempt.Thinking
	}
	effort := "not recorded"
	if thinking != nil {
		effort = thinking.Value
	}
	return fmt.Sprintf("%s · %s · %s", role, tview.Escape(name), runStatusLabel(runStatus(attempt))), details + " · " + modelName + " · " + effort
}

func runStatusLabel(status string) string {
	switch status {
	case "failed":
		return "[red::b]failed[-::-]"
	case "running":
		return "[green::b]running[-::-]"
	default:
		return tview.Escape(status)
	}
}

func runStatus(attempt model.Attempt) string {
	if attempt.Status == model.AttemptAwaitingPlanPublication {
		return "awaiting plan publication"
	}
	if attempt.Status == "complete" {
		return "completed"
	}
	if attempt.Status == "" {
		return "unknown"
	}
	return attempt.Status
}

func (d *Dashboard) selectRun(index int, _, _ string, _ rune) {
	if d.updating || index < 0 || index >= len(d.runRows) {
		return
	}
	row := d.runRows[index]
	d.runID = row.id
	if d.runHistory != nil {
		return
	}
	d.taskView = false
	d.planID = ""
	if row.operation != nil {
		d.detail.SetText(runOperationDetails(row))
		return
	}
	taskDetails := ""
	for i, task := range d.planRows {
		if task.ID == row.attempt.Task {
			d.plans.SetCurrentItem(i)
			d.selectPlan(i, "", "", 0)
			taskDetails = d.detail.GetText(false)
			break
		}
	}
	attempt := row.attempt
	var text strings.Builder
	fmt.Fprintf(&text, "Run: %s\nAgent: %s\nRole: %s\nModel: %s\nThinking: %s\nStatus: %s\nStarted: %s\nFinished: %s\n", row.id, attempt.Provider, attempt.Role, attemptModelDisplay(attempt), attemptThinkingDisplay(attempt), runStatus(attempt), recordedRuntimeValue(attempt.StartedAt), recordedRuntimeValue(attempt.FinishedAt))
	fmt.Fprintf(&text, "ACP activity: %s\n", providerActivity(attempt, time.Now()))
	if attempt.Error != "" {
		fmt.Fprintf(&text, "Error: %s\n", attempt.Error)
	}
	if taskDetails != "" {
		text.WriteString("\n" + taskDetails)
	}
	d.detail.SetText(text.String())
}

func (d *Dashboard) chooseTask() {
	if len(d.planRows) == 0 {
		d.status.SetText("Whirlwind | no tasks for this project")
		return
	}
	d.taskChooserPlanID = ""
	if d.taskView {
		d.taskChooserPlanID = d.planID
	}
	d.modal = d.plans
	d.plans.SetTitle(" Tasks · Enter to inspect · Esc to close ")
	d.plans.SetSelectedFunc(func(index int, _, _ string, _ rune) {
		d.taskChooserPlanID = ""
		d.focus = 3
		d.closeModal()
		d.openTaskDetails(index)
	})
	d.SetRoot(d.plans, true).SetFocus(d.plans)
}

func (d *Dashboard) restoreTaskChooserSelection() {
	if d.taskChooserPlanID == "" {
		return
	}
	id := d.taskChooserPlanID
	d.taskChooserPlanID = ""
	index := slices.IndexFunc(d.planRows, func(plan model.ExecutionPlan) bool {
		return plan.ID == id
	})
	d.taskView = index >= 0
	if d.taskView {
		d.plans.SetCurrentItem(index)
		d.selectPlan(index, "", "", 0)
	}
}
