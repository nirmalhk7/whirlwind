package context

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestPackageDoesNotLeakVectorsOrBreakUnicode(t *testing.T) {
	idx := Index{Commit: "abc", Version: 1, Files: map[string]Entry{"a.go": {Path: "a.go", Text: "needle" + strings.Repeat("界", 5000), Vector: []float64{0.12345, 0.6789}}}}
	raw := idx.Package("needle")
	if strings.Contains(raw, "\"vector\"") {
		t.Fatal("retrieval vectors entered inference context")
	}
	if !utf8.ValidString(raw) || strings.Contains(raw, "�") {
		t.Fatal("source excerpt split a UTF-8 rune")
	}
	var pack map[string]any
	if err := json.Unmarshal([]byte(raw), &pack); err != nil {
		t.Fatal(err)
	}
}

func TestContextPackPreservesRequiredInputAndBoundsOptionalSources(t *testing.T) {
	idx := Index{Commit: "a", Version: 1, Files: map[string]Entry{"main.go": {Path: "main.go", Text: "Login " + strings.Repeat("界", 3000), Vector: []float64{.4}}, "test.go": {Path: "test.go", Text: "Login test", Tests: []string{"TestLogin"}}}}
	request := PackRequest{Required: "Must preserve acceptance: Login fails closed.", Query: "Login", Role: "review", PolicyHash: "policy-a", MaxInputTokens: 1600}
	pack, err := idx.Pack(request)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(pack.Prompt, request.Required) || len(pack.Prompt) > 1600 {
		t.Fatalf("required context lost or limit exceeded: %d", len(pack.Prompt))
	}
	if strings.Contains(pack.Prompt, "\"vector\"") || strings.Contains(pack.Prompt, "�") {
		t.Fatal("invalid source payload")
	}
	if len(pack.Omitted) == 0 || pack.CountMethod != "utf8_bytes_upper_estimate" {
		t.Fatalf("missing omission/measurement provenance: %+v", pack)
	}
	again, err := idx.Pack(request)
	if err != nil || pack.ID != again.ID || pack.Prompt != again.Prompt {
		t.Fatal("nondeterministic pack")
	}
	idx.Commit = "b"
	changed, _ := idx.Pack(request)
	if changed.ID == pack.ID {
		t.Fatal("revision did not invalidate pack")
	}
	request.PolicyHash = "policy-b"
	changed2, _ := idx.Pack(request)
	if changed2.ID == changed.ID {
		t.Fatal("policy did not invalidate pack")
	}
	request.MaxInputTokens = 10
	if _, err = idx.Pack(request); err == nil {
		t.Fatal("silently truncated required instructions")
	}
}

func TestContextPackRecordsOmissionsEvenWhenReferencesDoNotFitPrompt(t *testing.T) {
	path := strings.Repeat("long-directory/", 50) + "file.go"
	idx := Index{Commit: "c", Files: map[string]Entry{path: {Path: path, Text: "needle source"}}}
	pack, err := idx.Pack(PackRequest{Required: "mandatory", Query: "needle", MaxInputTokens: 220})
	if err != nil {
		t.Fatal(err)
	}
	if len(pack.Omitted) != 1 || pack.Omitted[0] != path {
		t.Fatal("stored pack silently lost omitted source provenance")
	}
	if len(pack.Prompt) > 220 {
		t.Fatal("omission metadata exceeded prompt bound")
	}
}

func TestContextPackRejectsMalformedPromptUTF8(t *testing.T) {
	for _, field := range []string{"required", "advisory"} {
		t.Run(field, func(t *testing.T) {
			request := PackRequest{Required: "Policy and human decision: keep the approved scope."}
			malformed := string([]byte{0xe7, 0x95})
			if field == "required" {
				request.Required += malformed
			} else {
				request.Advisory = malformed
			}
			pack, err := (Index{}).Pack(request)
			if err == nil || pack.Prompt != "" || pack.ID != "" {
				t.Fatalf("malformed prompt was returned: %q, %v", pack.Prompt, err)
			}
		})
	}
}

func TestContextPackCountsWholeUTF8AdvisoryAtAllowance(t *testing.T) {
	idx := Index{Commit: "fixture"}
	request := PackRequest{Required: "Policy and human decision: preserve 界."}
	required, err := idx.Pack(request)
	if err != nil {
		t.Fatal(err)
	}

	request.Advisory = "\nValidated fixture lesson: 界."
	request.MaxInputTokens = len(required.Prompt) + len(request.Advisory)
	fits, err := idx.Pack(request)
	if err != nil {
		t.Fatal(err)
	}
	if !fits.AdvisoryIncluded || !utf8.ValidString(fits.Prompt) ||
		!strings.HasPrefix(fits.Prompt, request.Required+request.Advisory) ||
		fits.EstimatedTokens != request.MaxInputTokens {
		t.Fatalf("complete advisory did not fit the exact allowance: %+v", fits)
	}

	request.MaxInputTokens--
	omitted, err := idx.Pack(request)
	if err != nil {
		t.Fatal(err)
	}
	if omitted.AdvisoryIncluded || omitted.Prompt != required.Prompt || omitted.ID != required.ID {
		t.Fatalf("advisory was not omitted as a whole: %+v", omitted)
	}

	request.MaxInputTokens = len(required.Prompt) - 1
	overflow, err := idx.Pack(request)
	if err == nil || overflow.Prompt != "" || overflow.ID != "" {
		t.Fatalf("required overflow emitted a pack: %+v, %v", overflow, err)
	}
}

func TestContextPackExactJSONAtAllowance(t *testing.T) {
	const (
		header = "Mandatory\nSelected repository context (excerpts; read referenced files for omitted content):\n"
		full   = header + `{"commit":"sha","role":"review","policy_hash":"policy","files":[{"path":"a\u003c.go","text":"needle 🧪\u003c","symbols":null,"todos":null},{"path":"b\u0026.go","text":"needle\n\u2028","symbols":null,"todos":null}],"omitted":[]}`
		omit   = header + `{"commit":"sha","role":"review","policy_hash":"policy","files":[{"path":"a\u003c.go","text":"needle 🧪\u003c","symbols":null,"todos":null}],"omitted":["b\u0026.go"]}`
	)
	index := Index{Commit: "sha", Files: map[string]Entry{
		"a<.go": {Path: "a<.go", Text: "needle 🧪<"},
		"b&.go": {Path: "b&.go", Text: "needle\n\u2028"},
	}}
	cases := []struct {
		prompt   string
		included []string
		omitted  []string
	}{
		{full, []string{"a<.go", "b&.go"}, []string{}},
		{omit, []string{"a<.go"}, []string{"b&.go"}},
	}
	for _, tc := range cases {
		pack, err := index.Pack(PackRequest{Required: "Mandatory", Advisory: strings.Repeat("x", len(full)), Query: "needle", Role: "review", PolicyHash: "policy", MaxInputTokens: len(tc.prompt)})
		if err != nil {
			t.Fatal(err)
		}
		if pack.Prompt != tc.prompt || pack.EstimatedTokens != len(tc.prompt) || pack.AdvisoryIncluded ||
			!slices.Equal(pack.Included, tc.included) || !slices.Equal(pack.Omitted, tc.omitted) {
			t.Fatalf("allowance %d: unexpected pack %+v", len(tc.prompt), pack)
		}
	}
}
