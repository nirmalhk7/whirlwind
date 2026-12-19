package main

import (
	"flag"
	"os"
	"path/filepath"
	"testing"
)

func TestDefaultRunModeIsDurableLocalSupervisor(t *testing.T) {
	previousFlags, previousArgs := flag.CommandLine, os.Args
	t.Setenv("WHIRLWIND_SETTINGS_FILE", "")
	t.Cleanup(func() { flag.CommandLine, os.Args = previousFlags, previousArgs })
	flag.CommandLine = flag.NewFlagSet("whirlwind", flag.ContinueOnError)
	os.Args = []string{"whirlwind", "--data", t.TempDir()}
	c, err := readConfig()
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(c.data, "settings.yaml"); c.settings != want {
		t.Fatalf("settings = %q, want %q", c.settings, want)
	}
	if !c.supervisor {
		t.Fatal("default process mode must be the durable local supervisor, not an HTTP UI server")
	}
}
