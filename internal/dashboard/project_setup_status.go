package dashboard

import (
	"strings"

	"github.com/rivo/tview"

	"whirlwind/internal/model"
	"whirlwind/internal/store"
)

func (d *Dashboard) addProjectSetupNotices() {
	for _, project := range d.projectRows {
		if project.Status != "error" {
			continue
		}
		text := "Setup failed"
		if path, ok := d.projectHealth[project.ID]; ok {
			text += " (Git path: " + path.Status + ")"
		}
		row := d.latestSetupFailure(project.ID)
		if row.operation != nil {
			if reason := strings.Join(strings.Fields(row.operation.Error), " "); reason != "" {
				text += ": " + reason
			}
		}
		d.inboxRows = append(d.inboxRows, inboxRow{
			id: "setup:" + project.ID, projectID: project.ID, setup: true, at: row.started,
			status: "failed", kind: "Setup", title: text + " · Enter for details", message: text,
		})
	}
}

func (d *Dashboard) latestSetupFailure(projectID string) runRow {
	var latest runRow
	for _, record := range d.snapshot["operations"] {
		operation, err := store.Decode[model.Operation](record)
		if err != nil || d.checkoutProjectID(operation.Subject) != projectID || operation.Kind != "project_setup" || operation.Stage != "failed" {
			continue
		}
		row := runRow{id: record.ID, operation: &ideationRunView{Operation: operation}, started: runStart(operation.StartedAt, record.UpdatedAt), order: record.CreatedOrder}
		if latest.operation == nil || runBefore(row, latest) {
			latest = row
		}
	}
	return latest
}

func (d *Dashboard) openProjectSetupNotice(index int) bool {
	if index < 0 || index >= len(d.inboxRows) || !d.inboxRows[index].setup {
		return false
	}
	projectID := d.inboxRows[index].projectID
	d.selectInboxProject(projectID)
	for i, row := range d.runRows {
		if d.checkoutProjectID(row.projectID) == projectID && row.operation != nil && row.operation.Kind == "project_setup" && row.operation.Stage == "failed" {
			d.runs.SetCurrentItem(i)
			d.showRunLogs(i)
			return true
		}
	}
	view := tview.NewTextView().SetText("Project setup failed. No failed setup operation is retained. Inspect Runs or the supervisor logs before retrying.")
	view.SetBorder(true).SetTitle(" Project setup · Esc to close ")
	d.modal = view
	d.SetRoot(view, true).SetFocus(view)
	return true
}
