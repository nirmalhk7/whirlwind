package dashboard

import (
	"encoding/json"

	"github.com/gdamore/tcell/v2"

	"whirlwind/internal/control"
)

const keyboardShortcuts = `[aqua::b]Dashboard[-::-]
Tab/Shift-Tab panels · Home/End first/last · PgUp/PgDn page
? keyboard help · Esc back · q/Ctrl-C quit
x stop/resume runners · ! refresh or dispatch details

[aqua::b]Runs and agent queues[-::-]
Shift+R all runs · Enter/click opens selected run logs or details
Esc or Ctrl-C returns from logs · Enter in Agents opens queues

[aqua::b]Inbox, plans and tasks[-::-]
v/click open Inbox item · a choose direction or prepare plan
d delete · h rejected history · o earlier directions · t tasks
r plan review (approve / request changes / reject)
c questions · p permissions · f finalization
r retry failed stage (Task details)
v Vim editor (plan review, plan view) · F6 switch review focus

[aqua::b]Projects[-::-]
Enter setup details · r retry/recheck setup

[aqua::b]Reading and editing[-::-]
j/k/g/G/h/l scroll (text) · Ctrl-B/Ctrl-F page (text)
Vim: :wq keeps edits and :cq cancels. Review decisions use separate controls.

[aqua::b]Mouse[-::-]
Click to open, right-click for actions, scroll to browse.
[Menu] opens actions for the focused pane. Dialog actions and [Close] are clickable.
Set dashboard.hover_select in settings.yaml to select rows on hover, including
in action menus. Changes apply while the dashboard is open.`

func (d *Dashboard) updateRunnerStatus(snapshot control.Snapshot) {
	online := supervisorOnline(snapshot)
	ready := online
	stopped := false
	for _, record := range snapshot["settings"] {
		if record.ID != "global" {
			continue
		}
		var settings struct {
			Stopped bool `json:"stopped"`
		}
		if json.Unmarshal(record.Data, &settings) != nil {
			ready = false
		} else if settings.Stopped {
			stopped, ready = true, false
		}
	}
	label, foreground, background := "[ DOWN ]", tcell.ColorBlack, tcell.ColorRed
	if state, present := snapshotDispatchHealth(snapshot); online && state.BlockReason != "" {
		label = "[BLOCK ]"
	} else if online && stopped {
		label, background = "[PAUSED]", tcell.ColorYellow
	} else if ready && state.Warning != "" {
		label, foreground, background = "[ WARN ]", tcell.ColorBlack, tcell.ColorYellow
	} else if ready && present && !state.Checked {
		label, foreground, background = "[ WAIT ]", tcell.ColorBlack, tcell.ColorYellow
	} else if ready {
		label, foreground, background = "[  OK  ]", tcell.ColorBlack, tcell.ColorGreen
	}
	d.setRunnerStatus(label, foreground, background)
}

func (d *Dashboard) setRunnerStatus(label string, foreground, background tcell.Color) {
	changed := d.snapshot != nil && d.runnerStatus.GetText(false) != label
	d.runnerStatus.SetText(label).SetTextStyle(tcell.StyleDefault.Foreground(foreground).Bold(changed)).SetBackgroundColor(background)
}

func supervisorOnline(snapshot control.Snapshot) bool {
	for _, record := range snapshot["supervisor"] {
		var value struct {
			Online bool `json:"online"`
		}
		if json.Unmarshal(record.Data, &value) == nil && value.Online {
			return true
		}
	}
	return false
}
