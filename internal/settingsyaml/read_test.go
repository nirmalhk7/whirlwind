package settingsyaml

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReadDashboardPreferencesIsIndependentOfWorkerConfiguration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "selected-settings.yaml")
	if _, err := ReadDashboardPreferences(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing file error: %v", err)
	}
	for _, tc := range []struct {
		yaml string
		want bool
		fail bool
	}{
		{"projects: []\n", false, false},
		{"dashboard: {hover_select: true}\nworkers: {global_slots: 2}", true, false},
		{"dashboard: {hover_select: false}", false, false},
		{"dashboard: {hover_select: 'true'}", false, true},
		{"dashboard: {hover_selet: true}", false, true},
		{"dashboard: []", false, true},
		{"dashboard: {}\n---\ndashboard: {}", false, true},
		{strings.Repeat(" ", maxBytes+1), false, true},
	} {
		if err := os.WriteFile(path, []byte(tc.yaml), 0600); err != nil {
			t.Fatal(err)
		}
		prefs, err := ReadDashboardPreferences(path)
		if prefs.HoverSelect != tc.want || (err != nil) != tc.fail {
			t.Fatalf("reading %q: preferences=%+v error=%v", tc.yaml[:min(100, len(tc.yaml))], prefs, err)
		}
	}
}
