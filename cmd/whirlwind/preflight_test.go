package main

import (
	"bytes"
	"context"
	"errors"
	"math"
	"strings"
	"testing"
	"time"
)

const (
	localIdeaWarningPrefix = "WARN Local idea screening"
	ideationBlockedText    = "ideation blocked"
)

func TestLocalIdeaScreeningPreflightRequiresSuccessfulInference(t *testing.T) {
	valid := func(_ context.Context, texts []string) ([][]float64, error) {
		if len(texts) != 2 || texts[0] == "" || texts[0] != texts[1] {
			t.Fatalf("expected two identical synthetic inputs, got %#v", texts)
		}
		first := make([]float64, 384)
		first[0] = 1
		second := make([]float64, 384)
		second[0] = 1
		return [][]float64{first, second}, nil
	}
	if status := localIdeaScreeningStatus(context.Background(), time.Second, valid); !strings.Contains(status, "OK Local idea screening") {
		t.Fatalf("valid local inference was not ready: %s", status)
	}

	cases := []struct {
		name string
		fn   func(context.Context, []string) ([][]float64, error)
	}{
		{name: "runner error", fn: func(context.Context, []string) ([][]float64, error) { return nil, errors.New("model unavailable") }},
		{name: "wrong result count", fn: func(context.Context, []string) ([][]float64, error) { return [][]float64{{1}}, nil }},
		{name: "wrong dimensions", fn: func(context.Context, []string) ([][]float64, error) {
			return [][]float64{make([]float64, 383), make([]float64, 383)}, nil
		}},
		{name: "non-finite", fn: func(context.Context, []string) ([][]float64, error) {
			first, second := make([]float64, 384), make([]float64, 384)
			first[0], second[0] = math.NaN(), 1
			return [][]float64{first, second}, nil
		}},
		{name: "zero vector", fn: func(context.Context, []string) ([][]float64, error) {
			first, second := make([]float64, 384), make([]float64, 384)
			second[0] = 1
			return [][]float64{first, second}, nil
		}},
		{name: "inconsistent repeat", fn: func(context.Context, []string) ([][]float64, error) {
			first, second := make([]float64, 384), make([]float64, 384)
			first[0], second[1] = 1, 1
			return [][]float64{first, second}, nil
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			status := localIdeaScreeningStatus(context.Background(), time.Second, tc.fn)
			if !strings.Contains(status, localIdeaWarningPrefix) || !strings.Contains(status, ideationBlockedText) || !strings.Contains(status, "Restore valid model files") {
				t.Fatalf("invalid inference did not report blocked ideation and guidance: %s", status)
			}
		})
	}
}

func TestSetupCommandReportsSuccessOnlyAfterInstallerReturns(t *testing.T) {
	var output bytes.Buffer
	err := executeSetupCommand(context.Background(), func(context.Context) error { return nil }, &output)
	if err != nil {
		t.Fatalf("setup command failed: %v", err)
	}
	if !strings.Contains(output.String(), "MiniLM") || !strings.Contains(output.String(), "ready") {
		t.Fatalf("setup command did not report successful installation: %q", output.String())
	}

	output.Reset()
	err = executeSetupCommand(context.Background(), func(context.Context) error { return errors.New("download checksum mismatch") }, &output)
	if err == nil || !strings.Contains(err.Error(), "download checksum mismatch") || output.Len() != 0 {
		t.Fatalf("failed installer should return actionable error without success output: err=%v output=%q", err, output.String())
	}
}

func TestLocalIdeaScreeningPreflightBoundsInference(t *testing.T) {
	status := localIdeaScreeningStatus(context.Background(), 10*time.Millisecond, func(ctx context.Context, _ []string) ([][]float64, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	})
	if !strings.Contains(status, localIdeaWarningPrefix) || !strings.Contains(status, "deadline exceeded") || !strings.Contains(status, ideationBlockedText) {
		t.Fatalf("timed out inference did not report blocked ideation: %s", status)
	}
}

func TestLocalIdeaScreeningPreflightSkipsCosineWhenModelIsAbsent(t *testing.T) {
	status := localIdeaScreeningStatusWithInstalled(context.Background(), time.Second,
		func() (bool, error) { return false, nil },
		func(context.Context, []string) ([][]float64, error) {
			t.Fatal("absent model must skip inference")
			return nil, nil
		})
	if !strings.Contains(status, "SKIP Local idea screening") || !strings.Contains(status, "cosine checks skipped") || !strings.Contains(status, "exact duplicate and repository checks remain active") || !strings.Contains(status, "whirlwind setup") {
		t.Fatalf("absent model did not report setup guidance: %s", status)
	}
}

func TestLocalIdeaScreeningPreflightStillChecksInstalledModel(t *testing.T) {
	status := localIdeaScreeningStatusWithInstalled(context.Background(), time.Second,
		func() (bool, error) { return true, nil },
		func(context.Context, []string) ([][]float64, error) { return nil, errors.New("corrupt model") })
	if !strings.Contains(status, localIdeaWarningPrefix) || !strings.Contains(status, ideationBlockedText) || !strings.Contains(status, "corrupt model") {
		t.Fatalf("broken installed model did not warn that ideation is blocked: %s", status)
	}
}
