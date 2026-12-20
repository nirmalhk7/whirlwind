package dashboard

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"

	"whirlwind/internal/control"
	"whirlwind/internal/model"
)

func TestMouseHoverSelectsModalRowOnlyWhenEnabled(t *testing.T) {
	d := New()
	dashboardScreen(t, d)
	menu := tview.NewList().
		ShowSecondaryText(false).
		AddItem("First", "", 0, nil).
		AddItem("Second", "", 0, nil)
	menu.SetBorder(true)
	d.modal = menu
	d.SetRoot(menu, true).SetFocus(menu)
	d.ForceDraw()
	x, y, _, _ := menu.GetInnerRect()
	event := tcell.NewEventMouse(x, y+1, tcell.ButtonNone, tcell.ModNone)
	d.captureDashboardMouse(event, tview.MouseMove)
	if menu.GetCurrentItem() != 0 {
		t.Fatal("hover should not select without the operator setting")
	}
	d.SetHoverSelect(true)
	d.captureDashboardMouse(tcell.NewEventMouse(x, y+1, tcell.Button1, tcell.ModNone), tview.MouseMove)
	if menu.GetCurrentItem() != 0 {
		t.Fatal("dragging should not change modal selection")
	}
	d.captureDashboardMouse(event, tview.MouseMove)
	if menu.GetCurrentItem() != 1 {
		t.Fatal("enabled hover did not select the modal row")
	}
}

func TestMouseCanOpenIdeaChooserFromReadOnlyRationale(t *testing.T) {
	d := New()
	screen := dashboardScreen(t, d)
	d.Present(control.Snapshot{
		"projects":   {record("p", model.Project{ID: "p"})},
		"directions": {record("idea", model.Direction{ID: "idea", ProjectID: "p", GroupID: "current", Day: "2026-11-10", Title: "Idea"})},
	})
	d.SetFocus(d.inbox)
	d.viewMessage(0)
	d.ForceDraw()
	top := strings.Split(screenText(screen), "\n")[0]
	x := strings.Index(top, "[Choose idea]")
	if x < 0 {
		t.Fatalf("rationale has no clickable chooser: %q", top)
	}
	x = utf8.RuneCountInString(top[:x])
	event := tcell.NewEventMouse(x, 0, tcell.ButtonNone, tcell.ModNone)
	d.captureDashboardMouse(event, tview.MouseMove)
	d.ForceDraw()
	_, _, style, _ := screen.GetContent(x, 0)
	_, _, attrs := style.Decompose()
	if attrs&tcell.AttrReverse == 0 {
		t.Fatal("pointer affordance was not drawn")
	}
	if _, open := d.modal.(*tview.TextView); !open {
		t.Fatal("hover activated a modal action")
	}
	d.captureDashboardMouse(event, tview.MouseLeftClick)
	if _, open := d.modal.(*tview.List); !open {
		t.Fatal("click did not open the explicit direction chooser")
	}
}
