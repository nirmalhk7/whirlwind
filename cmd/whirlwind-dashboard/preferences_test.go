package main

import (
	"context"
	"log"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"

	"whirlwind/internal/dashboard"
)

type preferenceLog chan struct{}

func (ch preferenceLog) Write(p []byte) (int, error) {
	select {
	case ch <- struct{}{}:
	default:
	}
	return len(p), nil
}

func TestDashboardPreferencesResetAfterFileDeletion(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.yaml")
	write := func(data string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("version: 1\ndashboard:\n  hover_select: true\n")
	d := dashboard.New()
	screen := tcell.NewSimulationScreen("UTF-8")
	d.SetScreen(screen)
	defer screen.Fini()
	screen.SetSize(180, 50)
	d.ForceDraw()
	initialFocus := d.GetFocus()
	moveToAgents := func() {
		d.GetMouseCapture()(tcell.NewEventMouse(1, 18, tcell.ButtonNone, tcell.ModNone), tview.MouseMove)
	}
	ctx, cancel := context.WithCancel(context.Background())
	updates := make(chan bool, 16)
	errorsSeen := make(preferenceLog, 1)
	done := watchDashboardPreferences(ctx, path, func(v bool) { d.SetHoverSelect(v); updates <- v }, log.New(errorsSeen, "", 0))
	defer func() { cancel(); <-done }()
	await := func(want bool) {
		t.Helper()
		timer := time.NewTimer(4 * time.Second)
		defer timer.Stop()
		for {
			select {
			case v := <-updates:
				if v == want {
					return
				}
			case <-timer.C:
				t.Fatalf("no hover preference %v after poll", want)
			}
		}
	}
	await(true)
	moveToAgents()
	if d.GetFocus() == initialFocus {
		t.Fatal("enabled hover did not change focus")
	}
	d.SetFocus(initialFocus)
	write("dashboard: [invalid")
	select {
	case <-errorsSeen:
	case <-time.After(4 * time.Second):
		t.Fatal("invalid settings were not observed")
	}
	moveToAgents()
	if d.GetFocus() == initialFocus {
		t.Fatal("invalid settings changed the active hover preference")
	}
	d.SetFocus(initialFocus)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	await(false)
	moveToAgents()
	if d.GetFocus() != initialFocus {
		t.Fatal("hover changed focus after settings deletion")
	}
	write("version: 1\ndashboard:\n  hover_select: true\n")
	await(true)
	moveToAgents()
	if d.GetFocus() == initialFocus {
		t.Fatal("hover did not resume after settings recreation")
	}
}
