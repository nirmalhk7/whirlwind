package main

import (
	"path/filepath"
	"testing"
)

func TestDefaultDataUsesWhirlwindHome(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("WHIRLWIND_DATA_DIR", "")
	if got, want := defaultData(), filepath.Join(home, ".whirlwind"); got != want {
		t.Fatalf("defaultData() = %s, want %s", got, want)
	}
}
