package model

import "testing"

func TestPlaywrightChecksCannotBeOptional(t *testing.T) {
	optional := false
	check := Check{Name: "browser", Command: []string{"npx", "playwright", "test"}, Playwright: true, Required: &optional}
	if err := check.ValidatePlaywright(); err == nil {
		t.Fatal("explicitly optional Playwright check was accepted")
	}
	ordinary := Check{Name: "advisory", Command: []string{"sh", "-c", "exit 1"}, Required: &optional}
	if err := ordinary.ValidatePlaywright(); err != nil {
		t.Fatalf("ordinary optional check was rejected: %v", err)
	}
}
