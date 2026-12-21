package dashboard

import (
	"strings"
	"testing"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"

	"whirlwind/internal/control"
)

func TestRunsScrollbarTracksKeyboardSelection(t *testing.T) {
	d := New()
	screen := dashboardScreen(t, d)
	d.runs.Clear()
	for range 40 {
		d.runs.AddItem("run", "model", 0, nil)
	}
	d.ForceDraw()
	x, y, width, height := d.runs.GetInnerRect()
	assertThumb := func(row int) {
		t.Helper()
		char, _, _, _ := screen.GetContent(x+width, row)
		if char != '█' {
			t.Fatalf("missing scrollbar thumb at row %d: %q", row, char)
		}
	}
	assertThumb(y)
	d.runs.InputHandler()(tcell.NewEventKey(tcell.KeyEnd, 0, tcell.ModNone), func(p tview.Primitive) { d.SetFocus(p) })
	d.ForceDraw()
	assertThumb(y + height - 1)
}

func TestRunsScrollbarClickScrollsWithoutOpeningLogs(t *testing.T) {
	d := New()
	dashboardScreen(t, d)
	d.runs.Clear()
	for range 40 {
		d.runs.AddItem("run", "model", 0, nil)
	}
	opened := false
	d.runs.SetSelectedFunc(func(int, string, string, rune) { opened = true })
	d.ForceDraw()
	x, y, width, height := d.runs.GetInnerRect()
	d.root.MouseHandler()(tview.MouseLeftClick, tcell.NewEventMouse(x+width, y+height-1, tcell.Button1, tcell.ModNone), func(p tview.Primitive) { d.SetFocus(p) })
	if opened || d.runs.GetCurrentItem() != 39 {
		t.Fatalf("scrollbar click opened logs=%v, selected=%d; want last run", opened, d.runs.GetCurrentItem())
	}
	_, capture := d.root.MouseHandler()(tview.MouseLeftDown, tcell.NewEventMouse(x+width, y+height-1, tcell.Button1, tcell.ModNone), func(p tview.Primitive) { d.SetFocus(p) })
	if capture == nil {
		t.Fatal("scrollbar did not capture drag")
	}
	capture.MouseHandler()(tview.MouseMove, tcell.NewEventMouse(x+width, y, tcell.Button1, tcell.ModNone), func(p tview.Primitive) { d.SetFocus(p) })
	if d.runs.GetCurrentItem() != 0 || opened {
		t.Fatal("dragging scrollbar to top did not select first run without opening logs")
	}
}

func TestDashboardStatusBoxReflectsRunnerAvailability(t *testing.T) {
	d := New()
	screen := dashboardScreen(t, d)
	for _, test := range []struct {
		name            string
		online, stopped bool
		label           string
		color           tcell.Color
	}{
		{"enabled", true, false, "OK", tcell.ColorGreen},
		{"stopped", true, true, "PAUSED", tcell.ColorYellow},
		{"offline", false, false, "DOWN", tcell.ColorRed},
		{"resumed", true, false, "OK", tcell.ColorGreen},
	} {
		t.Run(test.name, func(t *testing.T) {
			d.Present(control.Snapshot{
				"supervisor": {record("local", map[string]bool{"online": test.online})},
				"settings":   {record("global", map[string]bool{"stopped": test.stopped})},
			})
			d.ForceDraw()
			_, row, _, _ := d.status.GetRect()
			width, _ := screen.Size()
			var box strings.Builder
			for col := width - 8; col < width; col++ {
				char, _, style, _ := screen.GetContent(col, row)
				box.WriteRune(char)
				fg, bg, _ := style.Decompose()
				if fg != test.color && bg != test.color {
					t.Errorf("status box lacks %s color at column %d", test.name, col)
				}
			}
			if !strings.Contains(box.String(), test.label) {
				t.Fatalf("status box = %q, want %s", box.String(), test.label)
			}
		})
	}
}

func TestDashboardOmitsShortcutFooterAcrossTerminalSizes(t *testing.T) {
	d := New()
	screen := dashboardScreen(t, d)
	for _, size := range [][2]int{{213, 50}, {160, 50}, {100, 30}, {60, 20}} {
		width, height := size[0], size[1]
		screen.SetSize(width, height)
		d.ForceDraw()
		view := screenText(screen)
		for _, shortcut := range []string{"Tab/Shift-Tab panels", "retry failed setup", "? all keys", "q/Ctrl-C quit"} {
			if strings.Contains(view, shortcut) {
				t.Errorf("%dx%d dashboard shows shortcut footer text %q", width, height, shortcut)
			}
		}
		_, row, _, _ := d.status.GetRect()
		if row != height-1 {
			t.Errorf("%dx%d dashboard status is at row %d, want %d", width, height, row, height-1)
		}
	}
}

func TestLDoesNotOpenPanelLogs(t *testing.T) {
	for _, panel := range []int{2, 3} {
		t.Run(string(rune('0'+panel)), func(t *testing.T) {
			d := New(t.TempDir())
			dashboardScreen(t, d)
			d.focus = panel
			d.SetFocus(d.focusedPanel())
			event := tcell.NewEventKey(tcell.KeyRune, 'l', tcell.ModNone)
			before := d.status.GetText(false)
			if got := d.input(event); got != event {
				t.Fatal("l was captured as a panel action instead of remaining available for navigation")
			}
			if d.modal != nil || d.status.GetText(false) != before {
				t.Fatal("l opened or attempted to load logs")
			}
		})
	}
}

func TestShortTerminalKeepsRunsVisible(t *testing.T) {
	d := New()
	screen := dashboardScreen(t, d)
	screen.SetSize(60, 20)
	d.ForceDraw()
	view := screenText(screen)
	for _, want := range []string{"No runs", "Whirlwind |"} {
		if !strings.Contains(view, want) {
			t.Errorf("60x20 dashboard missing %q\n%s", want, view)
		}
	}
}

func TestRunnerStatusEmphasisSettlesOnNextRefresh(t *testing.T) {
	d := New()
	screen := dashboardScreen(t, d)
	for _, step := range []struct{ online, emphasized bool }{
		{true, false}, {false, true}, {false, false}, {true, true}, {true, false},
	} {
		d.Present(control.Snapshot{"supervisor": {record("local", map[string]bool{"online": step.online})}})
		d.ForceDraw()
		x, y, _, _ := d.runnerStatus.GetRect()
		_, _, style, _ := screen.GetContent(x+3, y)
		_, _, attrs := style.Decompose()
		if (attrs&tcell.AttrBold != 0) != step.emphasized {
			t.Errorf("online=%v: want emphasis=%v, attributes=%v", step.online, step.emphasized, attrs)
		}
	}
}
