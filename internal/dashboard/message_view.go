package dashboard

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/rivo/tview"
)

// Preserve full multiline strings and literal terminal markup in the editor.
func messageText(message any) string {
	encoded, _ := json.Marshal(message)
	var fields map[string]json.RawMessage
	_ = json.Unmarshal(encoded, &fields)
	keys := slices.Sorted(maps.Keys(fields))
	var text strings.Builder
	for _, key := range keys {
		var value string
		if json.Unmarshal(fields[key], &value) != nil {
			value = string(fields[key])
		}
		fmt.Fprintf(&text, "%s:\n%s\n\n", key, value)
	}
	return text.String()
}

func (d *Dashboard) viewMessage(index int) {
	if index < 0 || index >= len(d.inboxRows) {
		return
	}
	d.taskView = false
	if d.openProjectSetupNotice(index) {
		return
	}
	if direction := d.inboxDirectionIndex(index); direction >= 0 {
		d.syncInboxDirection(index)
		if idea, version, ok := d.ideaRecord(d.directionRows[direction].ID); ok {
			d.showIdeaRecord(idea, version)
			return
		}
		d.showDirectionRationale(d.directionRows[direction])
		d.directionChoiceFromRationale = true
		return
	}
	row := d.inboxRows[index]
	task := d.inboxPlans[row.taskID]
	if row.id == "plan:"+row.taskID || (task.Stage == "plan_approval" && task.PlanDocument != nil) {
		d.openInboxSelection(index)
		return
	}
	d.viewSavedMessage(index)
}

func (d *Dashboard) viewSavedMessage(index int) {
	if index < 0 || index >= len(d.inboxRows) || d.inboxRows[index].message == "" {
		return
	}
	if err := d.viewVim(d.inboxRows[index].message, "whirlwind-message-*.txt", "text"); err != nil {
		d.status.SetText("Whirlwind | Vim failed: " + err.Error())
	}
}

func (d *Dashboard) showKeyboardHelp() {
	view := tview.NewTextView().SetScrollable(true).SetText(strings.ReplaceAll(keyboardShortcuts, " | ", "\n") + "\n\nMouse: click to open, right-click for actions, scroll to browse. [Menu] opens actions for the focused pane. Dialog actions and [Close] are clickable.\nSet dashboard.hover_select in settings.yaml to select rows on hover, including in action menus. Changes apply while the dashboard is open.\n\nVim: :wq keeps edits; :cq cancels. Review decisions use separate controls.\nRun logs: Esc or Ctrl-C returns to dashboard.")
	view.SetBorder(true).SetTitle(" Keyboard instructions · Esc to close ")
	d.modal = view
	d.SetRoot(view, true).SetFocus(view)
}
