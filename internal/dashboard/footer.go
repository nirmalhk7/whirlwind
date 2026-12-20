package dashboard

import (
	"encoding/json"

	"github.com/gdamore/tcell/v2"

	"whirlwind/internal/control"
)

const keyboardShortcuts = "Tab/Shift-Tab panels | Home/End first/last | PgUp/PgDn page | Enter/click opens run logs | Shift+R all runs | v/click rationale (Inbox) | a choose direction / prepare plan (Inbox) | d delete (Inbox) | h rejected history (Inbox) | o earlier directions (Inbox) | t tasks (Inbox) | Enter setup details (Projects) | r retry/recheck setup (Projects) | r plan review (approve / request changes / reject) (Plans) | r retry failed stage (Task details) | v Vim editor (plan review, plan view) | c questions | p permissions | f finalization | x stop/resume runners | j/k/g/G/h/l scroll (text) | Ctrl-B/Ctrl-F page (text) | Esc close | ? all keys | q/Ctrl-C quit"

func (d *Dashboard) updateRunnerStatus(snapshot control.Snapshot) {
	online := supervisorOnline(snapshot)
	ready := online
	for _, record := range snapshot["settings"] {
		if record.ID != "global" {
			continue
		}
		var settings struct {
			Stopped bool `json:"stopped"`
		}
		if json.Unmarshal(record.Data, &settings) != nil || settings.Stopped {
			ready = false
		}
	}
	label, foreground, background := "[ DOWN ]", tcell.ColorWhite, tcell.ColorRed
	if state, present := snapshotDispatchHealth(snapshot); online && state.BlockReason != "" {
		label = "[BLOCK ]"
	} else if ready && state.Warning != "" {
		label, foreground, background = "[ WARN ]", tcell.ColorBlack, tcell.ColorYellow
	} else if ready && present && !state.Checked {
		label, foreground, background = "[ WAIT ]", tcell.ColorBlack, tcell.ColorYellow
	} else if ready {
		label, foreground, background = "[  OK  ]", tcell.ColorBlack, tcell.ColorGreen
	}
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
