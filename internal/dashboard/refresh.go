package dashboard

import (
	"context"
	"sync/atomic"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"

	"whirlwind/internal/control"
	"whirlwind/internal/store"
)

type inspection struct {
	snapshot control.Snapshot
	err      error
}

// Watch reads state outside the event loop. Redraws consume only the latest
// completed read, so database delays cannot freeze keyboard handling. The
// context controls the reader lifetime.
func (d *Dashboard) Watch(ctx context.Context, load func(context.Context) (control.Snapshot, error)) <-chan struct{} {
	d.stateUnavailable = true
	var latest atomic.Pointer[inspection]
	d.SetBeforeDrawFunc(func(tcell.Screen) bool {
		if d.modal != nil {
			d.inboxMarqueeActive.Store(false)
		}
		if result := latest.Swap(nil); result != nil {
			previousError := d.stateReadError
			d.stateUnavailable = result.err != nil
			d.stateReadError = result.err
			if result.err != nil {
				if d.actionLogger != nil && (previousError == nil || previousError.Error() != result.err.Error()) {
					d.actionLogger.Printf("state refresh failed: %q", store.RedactText(result.err.Error()))
				}
				d.showStateReadError()
				if d.taskView && d.modal == d.detail {
					d.detail.SetTitle(" Task details (last known state) ")
				}
			} else {
				d.status.showState(d.supervisorStatus(result.snapshot))
				d.Present(result.snapshot)
				d.refreshOpenTaskRecovery()
			}
		}
		return false
	})
	go func() {
		ticker := time.NewTicker(inboxMarqueeInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if d.inboxMarqueeActive.Load() {
					d.QueueEvent(tcell.NewEventResize(0, 0))
				}
			}
		}
	}()
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			snapshot, err := load(ctx)
			if ctx.Err() != nil {
				return
			}
			latest.Store(&inspection{snapshot, err})
			d.QueueEvent(tcell.NewEventResize(0, 0))
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
	return done
}

func (d *Dashboard) showStateReadError() {
	label, message := "[STALE ]", "Live refresh failed (! details) · last saved view"
	if d.snapshot == nil {
		label, message = "[ERROR ]", "Live refresh failed (! details) · no state loaded"
		d.inbox.SetItemText(0, "Local state unavailable · ! details", "")
	}
	d.setRunnerStatus(label, tcell.ColorBlack, tcell.ColorYellow)
	d.status.showState("Whirlwind | " + message)
}

func (d *Dashboard) openStateReadError() bool {
	if d.stateReadError == nil {
		return false
	}
	summary := "Showing the last successful view. Decisions are read-only until local state refreshes."
	if d.snapshot == nil {
		summary = "No local state has loaded. The dashboard will retry automatically."
	}
	view := tview.NewTextView().SetScrollable(true).SetText(summary + "\n\n" + d.stateReadError.Error())
	view.SetBorder(true).SetTitle(" Live refresh failed · Esc back ")
	d.modal = view
	d.SetRoot(view, true).SetFocus(view)
	return true
}
