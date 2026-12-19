package dashboard

import (
	"context"
	"fmt"

	"github.com/rivo/tview"

	"whirlwind/internal/store"
)

func (d *Dashboard) showRunLogs(index int) {
	if index < 0 || index >= len(d.runRows) {
		return
	}
	d.selectRun(index, "", "", 0)
	row := d.runRows[index]
	if row.operation != nil {
		title := "ID run"
		if row.operation.Kind == "project_setup" {
			title = "Setup run"
		}
		d.showRunDetail(title, runOperationDetails(row))
		return
	}
	var err error
	if !d.Suspend(func() { err = followRunLogs(store.StateDatabasePath(d.dataDirectory), row.id) }) {
		err = fmt.Errorf("terminal cannot be suspended")
	}
	if err != nil {
		if d.runHistory != nil {
			d.showRunDetail("Run logs unavailable", err.Error())
		}
		d.status.SetText("Whirlwind | run logs failed: " + err.Error())
	} else {
		d.status.SetText("Whirlwind | returned from run logs")
	}
}

type runHistoryView struct {
	*runListView
	returnFocus int
	returnRunID string
}

func (d *Dashboard) showRunHistory() {
	d.runHistory = &runHistoryView{
		runListView: &runListView{List: d.runs, open: d.showRunLogs},
		returnFocus: d.focus,
		returnRunID: d.runID,
	}
	d.modal = d.runHistory
	d.taskView = false
	d.refreshRuns()
	d.SetRoot(d.runHistory, true).SetFocus(d.runs)
}

func (d *Dashboard) showRunDetail(title, content string) {
	view := tview.NewTextView().SetText(content)
	view.SetBorder(true).SetTitle(" " + title + " · Esc back ")
	d.modal = view
	d.SetRoot(view, true).SetFocus(view)
}

func runOperationDetails(row runRow) string {
	if row.operation.Kind == "project_setup" {
		return projectSetupRunDetails(row.id, *row.operation)
	}
	return ideationRunDetails(row.id, *row.operation)
}

func followRunLogs(path, id string) error {
	database, err := store.OpenReadOnly(path)
	if err != nil {
		return err
	}
	defer func() { _ = database.Close() }()
	logPath, err := database.RunLogPath(context.Background(), id)
	if err != nil {
		return err
	}
	return runTerminalTail(context.Background(), logPath)
}
