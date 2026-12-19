package minilm

import (
	"context"
	"crypto/sha256"
	"fmt"
	"math"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestEmbedUsesBoundedOfflineRunnerAndValidatesVectors(t *testing.T) {
	t.Setenv("API_TOKEN", "fixture-secret")
	config := newRunnerFixture(t, `printf '%s' '`+validReply()+`'`)
	vectors, err := embedWithConfig(context.Background(), []string{"first", "second"}, config)
	if err != nil {
		t.Fatal(err)
	}
	if len(vectors) != 2 || len(vectors[0]) != vectorDimensions || vectors[0][vectorDimensions-1] != 1 || vectors[1][vectorDimensions-2] != 1 {
		t.Fatalf("unexpected vectors: %#v", vectors)
	}
}

func TestInstalledReportsDirectoryPresenceWithoutMaskingInvalidPaths(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	installed, err := Installed()
	if err != nil || installed {
		t.Fatalf("Installed() = %v, %v; want false, nil for an absent model", installed, err)
	}

	modelDir := filepath.Join(os.Getenv("HOME"), ".whirlwind", "models", ModelID)
	if err := os.MkdirAll(modelDir, 0700); err != nil {
		t.Fatal(err)
	}
	installed, err = Installed()
	if err != nil || !installed {
		t.Fatalf("Installed() = %v, %v; want true, nil when the model directory exists", installed, err)
	}
	if err := os.RemoveAll(modelDir); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(modelDir, []byte("not a directory"), 0600); err != nil {
		t.Fatal(err)
	}
	if installed, err = Installed(); err == nil || installed {
		t.Fatalf("Installed() = %v, %v; want an error for a non-directory model path", installed, err)
	}
}

func TestSetupDownloadsVerifiedArtifactsAndReusesWorkingInstall(t *testing.T) {
	server := newInstallServer(t, true)
	root := t.TempDir()
	options := fixtureSetupOptions(t, root, server, fakePython(t, validReplyOne()))
	if err := setupWithOptions(context.Background(), options); err != nil {
		t.Fatal(err)
	}
	modelDir := filepath.Join(root, ModelID)
	for _, name := range []string{"model.onnx", "tokenizer.json", "venv"} {
		if _, err := os.Stat(filepath.Join(modelDir, name)); err != nil {
			t.Fatalf("installed artifact %s is missing: %v", name, err)
		}
	}
	if server.requests() != 2 {
		t.Fatalf("first setup made %d downloads, want 2", server.requests())
	}
	if err := setupWithOptions(context.Background(), options); err != nil {
		t.Fatal(err)
	}
	if server.requests() != 2 {
		t.Fatalf("verified reinstall made network requests; count = %d", server.requests())
	}
}

func TestSetupPreservesExistingCorruptModelDirectory(t *testing.T) {
	server := newInstallServer(t, true)
	root := t.TempDir()
	modelDir := filepath.Join(root, ModelID)
	if err := os.MkdirAll(modelDir, 0700); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(modelDir, "operator-data")
	if err := os.WriteFile(marker, []byte("keep me"), 0600); err != nil {
		t.Fatal(err)
	}
	err := setupWithOptions(context.Background(), fixtureSetupOptions(t, root, server, fakePython(t, validReplyOne())))
	if err == nil {
		t.Fatal("setup replaced an existing corrupt model directory")
	}
	if contents, readErr := os.ReadFile(marker); readErr != nil || string(contents) != "keep me" {
		t.Fatalf("existing user data changed: contents=%q err=%v", contents, readErr)
	}
	if server.requests() != 0 {
		t.Fatalf("corrupt existing install triggered %d downloads", server.requests())
	}
}

func TestSetupRejectsSymlinkToValidModelDirectory(t *testing.T) {
	fixture := newRunnerFixture(t, `printf '%s' '`+validReplyOne()+`'`)
	python := filepath.Join(fixture.modelDir, "venv", "bin", "python")
	if err := os.MkdirAll(filepath.Dir(python), 0700); err != nil {
		t.Fatal(err)
	}
	runner, err := os.ReadFile(fixture.pythonPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(python, runner, 0700); err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	root := filepath.Join(home, ".whirlwind", "models")
	if err := os.MkdirAll(root, 0700); err != nil {
		t.Fatal(err)
	}
	destination := filepath.Join(root, ModelID)
	if err := os.Symlink(fixture.modelDir, destination); err != nil {
		t.Fatal(err)
	}
	err = setupWithOptions(context.Background(), setupOptions{
		root: root, baseURL: "https://fixture.invalid", pythonCommand: fakePython(t, validReplyOne()),
		modelHash: fixture.modelHash, tokenizerHash: fixture.tokenizerHash,
	})
	if err == nil {
		t.Fatal("setup accepted a symlink as the installed model directory")
	}
	if installed, err := Installed(); err == nil || installed {
		t.Fatalf("Installed() = %v, %v; want symlinked model path to be unavailable", installed, err)
	}
	info, err := os.Lstat(destination)
	if err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("setup changed the existing model symlink: info=%v err=%v", info, err)
	}
}

func TestSetupRejectsArtifactChecksumMismatchAndCleansStaging(t *testing.T) {
	server := newInstallServer(t, true)
	root := t.TempDir()
	options := fixtureSetupOptions(t, root, server, fakePython(t, validReplyOne()))
	options.modelHash = fixtureDigest([]byte("wrong onnx"))
	if err := setupWithOptions(context.Background(), options); err == nil {
		t.Fatal("setup accepted an artifact with a mismatched SHA-256 digest")
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("failed setup left partial staging data: %v", entries)
	}
}

func fixtureSetupOptions(t *testing.T, root string, server *installTestServer, python string) setupOptions {
	t.Helper()
	return setupOptions{
		root: root, baseURL: server.URL, pythonCommand: python, client: server.Client(),
		modelHash: fixtureDigest([]byte("fixture onnx")), tokenizerHash: fixtureDigest([]byte("fixture tokenizer")),
	}
}

func fixtureDigest(value []byte) string { return fmt.Sprintf("%x", sha256.Sum256(value)) }

func TestRealPinnedSetupSmoke(t *testing.T) {
	if os.Getenv("WHIRLWIND_MINILM_SETUP_SMOKE") != "1" {
		t.Skip("set WHIRLWIND_MINILM_SETUP_SMOKE=1 to download and verify the pinned GitHub model")
	}
	python, err := exec.LookPath("python3.13")
	if err != nil {
		t.Fatal("Python 3.13 is required for the real MiniLM setup smoke test:", err)
	}
	root := t.TempDir()
	if err := setupWithOptions(context.Background(), setupOptions{
		root: root, baseURL: artifactBase, pythonCommand: python,
		client:    &http.Client{Timeout: 2 * time.Minute},
		modelHash: modelSHA256, tokenizerHash: vocabularySHA256,
	}); err != nil {
		t.Fatal(err)
	}
	config := installedConfig(filepath.Join(root, ModelID))
	if _, err := embedWithConfig(context.Background(), []string{"A cat sits on a mat."}, config); err != nil {
		t.Fatalf("published model failed local inference: %v", err)
	}
}

func TestEmbedRejectsMalformedOrInvalidVectors(t *testing.T) {
	for _, test := range []struct {
		name   string
		output string
	}{
		{name: "malformed JSON", output: `printf '{'`},
		{name: "wrong count", output: `printf '%s' '{"vectors":[[` + unitVector(0) + `]]}'`},
		{name: "wrong dimensions", output: `printf '%s' '{"vectors":[[1,0,0],[0,1,0]]}'`},
		{name: "non-finite", output: `printf '%s' '{"vectors":[[1e999],[0,1]]}'`},
		{name: "zero vector", output: `printf '%s' '{"vectors":[[` + zeroVector() + `],[` + unitVector(vectorDimensions-1) + `]]}'`},
	} {
		t.Run(test.name, func(t *testing.T) {
			config := newRunnerFixture(t, test.output)
			if _, err := embedWithConfig(context.Background(), []string{"first", "second"}, config); err == nil {
				t.Fatal("invalid runner result was accepted")
			}
		})
	}
}

func TestEmbedEnforcesInputAndModelIntegrity(t *testing.T) {
	config := newRunnerFixture(t, `printf '%s' '`+validReplyOne()+`'`)
	if _, err := embedWithConfig(context.Background(), []string{strings.Repeat("x", maxTextBytes+1)}, config); err == nil {
		t.Fatal("oversized text was accepted")
	}
	config.modelHash = strings.Repeat("0", 64)
	if _, err := embedWithConfig(context.Background(), []string{"text"}, config); err == nil {
		t.Fatal("model with an unexpected digest was accepted")
	}
}

func TestEmbedRejectsEmptyAndOversizedBatches(t *testing.T) {
	config := newRunnerFixture(t, `printf '%s' '`+validReplyOne()+`'`)
	for _, texts := range [][]string{nil, {""}, make([]string, maxBatch+1)} {
		if _, err := embedWithConfig(context.Background(), texts, config); err == nil {
			t.Fatalf("invalid batch of %d texts was accepted", len(texts))
		}
	}
}

func TestEmbedHonorsContextCancellation(t *testing.T) {
	config := newRunnerFixture(t, `/bin/sleep 5; printf '%s' '`+validReplyOne()+`'`)
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := embedWithConfig(ctx, []string{"text"}, config); err == nil {
		t.Fatal("runner ignored context timeout")
	}
}

func TestRealModelSemanticSmoke(t *testing.T) {
	if os.Getenv("WHIRLWIND_MINILM_REAL_SMOKE") != "1" {
		t.Skip("set WHIRLWIND_MINILM_REAL_SMOKE=1 to run installed-model smoke test")
	}
	vectors, err := Embed(context.Background(), []string{"A cat sits on a mat.", "A kitten rests on a rug.", "A spacecraft launched into orbit."})
	if err != nil {
		t.Fatal(err)
	}
	if len(vectors) != 3 || len(vectors[0]) != vectorDimensions {
		dimensions := 0
		if len(vectors) > 0 {
			dimensions = len(vectors[0])
		}
		t.Fatalf("unexpected output shape: rows=%d dimensions=%d", len(vectors), dimensions)
	}
	if cosine(vectors[0], vectors[1]) <= cosine(vectors[0], vectors[2]) {
		t.Fatal("semantically similar fixture was not closer than unrelated fixture")
	}
}

func newRunnerFixture(t *testing.T, output string) runnerConfig {
	t.Helper()
	dir := t.TempDir()
	model := []byte("fixture model")
	tokenizer := []byte("fixture tokenizer")
	if err := os.WriteFile(filepath.Join(dir, "model.onnx"), model, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "tokenizer.json"), tokenizer, 0600); err != nil {
		t.Fatal(err)
	}
	python := filepath.Join(dir, "python")
	script := fmt.Sprintf("#!/bin/sh\n[ \"$1\" = \"-I\" ] && [ \"$2\" = \"-B\" ] || exit 41\n[ -z \"${API_TOKEN+x}\" ] || exit 42\n/bin/cat >/dev/null\n%s\n", output)
	if err := os.WriteFile(python, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	modelDigest := fmt.Sprintf("%x", sha256.Sum256(model))
	tokenizerDigest := fmt.Sprintf("%x", sha256.Sum256(tokenizer))
	return runnerConfig{modelDir: dir, pythonPath: python, modelHash: modelDigest, tokenizerHash: tokenizerDigest, timeout: time.Second}
}

func cosine(a, b []float64) float64 {
	var dot, aa, bb float64
	for i := range a {
		dot += a[i] * b[i]
		aa += a[i] * a[i]
		bb += b[i] * b[i]
	}
	return dot / (math.Sqrt(aa) * math.Sqrt(bb))
}

func validReply() string {
	return `{"vectors":[[` + unitVector(vectorDimensions-1) + `],[` + unitVector(vectorDimensions-2) + `]]}`
}

func validReplyOne() string {
	return `{"vectors":[[` + unitVector(vectorDimensions-1) + `]]}`
}

func unitVector(position int) string {
	values := make([]string, vectorDimensions)
	for i := range values {
		values[i] = "0"
	}
	values[position] = "1"
	return strings.Join(values, ",")
}

func zeroVector() string {
	return strings.TrimSuffix(strings.Repeat("0,", vectorDimensions), ",")
}
