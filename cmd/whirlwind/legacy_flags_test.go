package main

import (
	"flag"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestLegacyListenerFlagsThroughEntryPoint(t *testing.T) {
	if os.Getenv("WHIRLWIND_TEST_LEGACY_FLAGS_CHILD") == "1" {
		args := flag.Args()
		os.Args = append([]string{"whirlwind"}, args...)
		flag.CommandLine = flag.NewFlagSet("whirlwind", flag.ExitOnError)
		main()
		return
	}

	data := t.TempDir()
	preflight := []string{"--data", data, "--settings", filepath.Join(data, "settings.yaml"), "--check-prerequisites"}
	for _, tc := range []struct {
		name   string
		args   []string
		want   []string
		reject bool
		quiet  bool
	}{
		{
			name:  "help",
			args:  []string{"--help"},
			want:  []string{"-listen string", "starts no TCP REST listener", "-webhook-listen string", "starts no GitHub webhook listener"},
			quiet: true,
		},
		{
			name:  "defaults",
			args:  preflight,
			want:  []string{"OK Selected settings"},
			quiet: true,
		},
		{
			name: "explicit defaults",
			args: append(append([]string{}, preflight...), "--listen=127.0.0.1:9877", "--webhook-listen="),
			want: []string{"warning: --listen:", "warning: --webhook-listen:", "starts no TCP REST listener", "starts no GitHub webhook listener", "OK Selected settings"},
		},
		{
			name: "legacy values",
			args: append(append([]string{}, preflight...), "--listen", "[::1]:12345", "--webhook-listen", "ignored"),
			want: []string{"warning: --listen:", "warning: --webhook-listen:", "OK Selected settings"},
		},
		{
			name:   "non-loopback listen",
			args:   append(append([]string{}, preflight...), "--listen=0.0.0.0:9877"),
			want:   []string{"--listen is a legacy flag and requires a loopback host:port", "no TCP REST listener is started"},
			reject: true,
			quiet:  true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cmd := exec.CommandContext(t.Context(), os.Args[0], append([]string{"-test.run=^TestLegacyListenerFlagsThroughEntryPoint$", "--"}, tc.args...)...)
			cmd.Env = append(os.Environ(), "WHIRLWIND_TEST_LEGACY_FLAGS_CHILD=1")
			out, err := cmd.CombinedOutput()
			if (err != nil) != tc.reject {
				t.Fatalf("entry point returned %v, output %s", err, out)
			}
			for _, want := range tc.want {
				if !strings.Contains(string(out), want) {
					t.Errorf("missing %q in output: %s", want, out)
				}
			}
			if tc.quiet && strings.Contains(string(out), "warning: --") {
				t.Errorf("unexpected legacy flag warning: %s", out)
			}
		})
	}
}
