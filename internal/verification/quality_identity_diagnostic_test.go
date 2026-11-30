package verification

import (
	"strings"
	"testing"

	"whirlwind/internal/model"
)

func TestCaptureQualityIdentityNamesMissingCandidateEvidence(t *testing.T) {
	snapshot := &model.QualitySnapshot{}
	for _, tc := range []struct {
		name, output, runtime string
		snapshot              *model.QualitySnapshot
		want                  string
	}{
		{name: "configuration", runtime: "/unused", want: "frozen quality configuration is missing"},
		{name: "runtime", snapshot: snapshot, want: "isolated Qlty runtime directory is missing"},
		{name: "stdout", runtime: "/unused", snapshot: snapshot, want: "inspect its saved stderr"},
		{name: "oversized", output: strings.Repeat("x", (1<<20)+1), runtime: "/unused", snapshot: snapshot, want: "exceeds the runtime identity evidence limit"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			identity, err := captureQualityIdentity(tc.output, tc.runtime, "qlty", tc.snapshot, "")
			if identity != nil || err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("identity = %+v, error = %v; want no identity and %q", identity, err, tc.want)
			}
		})
	}
}

func TestAcceptQltyIdentityPreservesCommandErrorAndSavedStderr(t *testing.T) {
	runner := jobRunner{manifest: JobManifest{Quality: &model.QualitySnapshot{}}}
	var result JobResult
	result.Status, result.Error, result.Diagnostics = "fail", "exit status 3", "scanner stderr"
	runner.acceptQltyIdentity(&result, nil, t.TempDir(), jobQltyEvidence{})
	if result.Status != "error" || result.Passed || result.QualityIdentity != nil {
		t.Fatalf("missing identity did not fail closed: %+v", result)
	}
	if !strings.Contains(result.Error, "Qlty command produced no SARIF on stdout") ||
		!strings.Contains(result.Error, "exit status 3") {
		t.Fatalf("missing identity did not preserve the command error: %q", result.Error)
	}
	if result.Diagnostics != "scanner stderr" {
		t.Fatalf("missing identity did not preserve stderr: %q", result.Diagnostics)
	}
}
