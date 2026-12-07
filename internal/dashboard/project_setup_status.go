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
		row := d.latestProjectSetup(project.ID, "failed")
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

func (d *Dashboard) latestProjectSetup(projectID, stage string) runRow {
	var latest runRow
	for _, record := range d.snapshot["operations"] {
		operation, err := store.Decode[model.Operation](record)
		if err != nil || d.checkoutProjectID(operation.Subject) != projectID || operation.Kind != "project_setup" || stage != "" && operation.Stage != stage {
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
	row := d.latestProjectSetup(projectID, "failed")
	if row.operation != nil {
		d.showProjectSetup(projectSetupRunDetails(row.id, *row.operation))
	} else {
		d.showProjectSetup("Project setup failed. No failed setup operation is retained. Inspect the supervisor logs before retrying.")
	}
	return true
}

func (d *Dashboard) openSelectedProjectSetup() bool {
	row := d.latestProjectSetup(d.projectID, "")
	if row.operation == nil {
		return false
	}
	d.showProjectSetup(projectSetupRunDetails(row.id, *row.operation))
	return true
}

func (d *Dashboard) showProjectSetup(details string) {
	view := tview.NewTextView().SetText(details)
	view.SetBorder(true).SetTitle(" Project setup · Esc to close ")
	d.modal = view
	d.SetRoot(view, true).SetFocus(view)
}
