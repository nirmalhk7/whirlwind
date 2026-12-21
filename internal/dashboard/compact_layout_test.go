package dashboard

import (
	"strings"
	"testing"
	"time"

	"github.com/gdamore/tcell/v2"

	"whirlwind/internal/control"
	"whirlwind/internal/model"
)

func TestCompactLayoutPreservesRunAndAgentRowsAndKeyboardHelp(t *testing.T) {
	d := New(t.TempDir())
	screen := dashboardScreen(t, d)
	d.Present(control.Snapshot{
		"projects": {record("p", model.Project{ID: "p", Name: "Fixture with a long project name"})},
		"directions": {record("idea", model.Direction{
			ID: "idea", ProjectID: "p", Title: "Compact approval title", Category: "expand",
		})},
		"providers": {
			record("a", model.Provider{ID: "a", Name: "Alpha"}),
			record("b", model.Provider{ID: "b", Name: "Bravo"}),
			record("c", model.Provider{ID: "c", Name: "Charlie"}),
		},
		"provider_status": {
			record("a", model.ProviderStatus{ID: "a", Status: "working"}),
			record("b", model.ProviderStatus{ID: "b", Status: "failed"}),
		},
		"sessions": {
			record("3", model.Attempt{AttemptID: "3", ProjectID: "p", Role: "code", Provider: "a", ProviderName: "Long configured provider display name", Model: "model-one", Status: "running", StartedAt: time.Date(2026, 12, 6, 11, 30, 0, 0, time.Local).Format(time.RFC3339)}),
			record("2", model.Attempt{AttemptID: "2", ProjectID: "p", Role: "plan", Provider: "b", Model: "model-two", Status: "interrupted", StartedAt: time.Date(2026, 12, 6, 11, 29, 0, 0, time.Local).Format(time.RFC3339)}),
			record("1", model.Attempt{AttemptID: "1", ProjectID: "p", Role: "review", Provider: "c", Model: "model-three", Status: "failed"}),
		},
	})
	d.ForceDraw()
	screen.SetSize(80, 24)
	d.ForceDraw()
	view := screenText(screen)
	for _, item := range []string{"CD · running", "PL · interrupted", "2026-12-06 11:30", "2026-12-06 11:29", "Alpha · ■ up", "Bravo · ■ down", "unverified"} {
		if !strings.Contains(view, item) {
			t.Errorf("80×24 screen hid %q:\n%s", item, view)
		}
	}
	for _, rows := range []struct {
		name string
		read func() (int, int, int, int)
	}{
		{"Runs", d.runs.GetInnerRect},
		{"Agents", d.agents.GetInnerRect},
	} {
		if _, _, _, height := rows.read(); height < 4 {
			t.Errorf("80×24 screen reserved only %d inner rows for %s", height, rows.name)
		}
	}
	d.input(tcell.NewEventKey(tcell.KeyRune, '?', tcell.ModNone))
	d.ForceDraw()
	if help := screenText(screen); !strings.Contains(help, "Keyboard instructions") || !strings.Contains(help, "x stop/resume runners") {
		t.Fatal("question mark did not open complete keyboard help")
	}
	d.input(tcell.NewEventKey(tcell.KeyEscape, 0, tcell.ModNone))
	screen.SetSize(60, 20)
	d.ForceDraw()
	if view := screenText(screen); !strings.Contains(view, "draft · Compact approval title") {
		t.Fatalf("compact Inbox hid the idea title behind its metadata:\n%s", view)
	}
	screen.SetSize(160, 50)
	d.ForceDraw()
	if view := screenText(screen); strings.Contains(view, "x stop/resume runners") {
		t.Fatal("shortcut footer appeared after closing help and enlarging the terminal")
	}
}
