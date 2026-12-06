package dashboard

import (
	"strings"
	"testing"
	"time"

	"github.com/gdamore/tcell/v2"
)

func TestInboxMarqueeScrollsOnlyOverflowingTitles(t *testing.T) {
	d := New()
	screen := dashboardScreen(t, d)
	screen.SetSize(100, 28)
	d.inboxRows = []inboxRow{
		{id: "long", status: "draft", kind: "Idea", title: "PREFIX " + strings.Repeat("long title ", 14) + "SUFFIX"},
		{id: "short", status: "draft", kind: "Idea", title: "Short title"},
	}
	d.renderInboxRows("long", 0)
	d.ForceDraw()
	if view := screenText(screen); !strings.Contains(view, "draft · Idea · PREFIX") || !strings.Contains(view, "draft · Idea · Short title") {
		t.Fatalf("Inbox did not start with readable titles: %s", view)
	}
	deadline := time.Now().Add(2 * time.Second)
	for strings.Contains(screenText(screen), "draft · Idea · PREFIX") && time.Now().Before(deadline) {
		time.Sleep(25 * time.Millisecond)
		d.ForceDraw()
	}
	if view := screenText(screen); strings.Contains(view, "draft · Idea · PREFIX") || !strings.Contains(view, "draft · Idea · Short title") {
		t.Fatalf("expected overflowing title to move while metadata and short title stay put: %s", view)
	}
	d.SetFocus(d.inbox)
	for _, key := range []tcell.Key{tcell.KeyLeft, tcell.KeyRight} {
		if event := d.input(tcell.NewEventKey(key, 0, tcell.ModNone)); event != nil {
			t.Fatalf("Inbox allowed manual horizontal scrolling with %v", key)
		}
	}
}
