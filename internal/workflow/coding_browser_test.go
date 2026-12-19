package workflow

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"whirlwind/internal/model"
	"whirlwind/internal/provider"
)

func TestBrowserPreviewAdvertisedOnlyForConfiguredCodingProject(t *testing.T) {
	h := newRetryHarness(t)
	ctx := context.Background()
	config := h.engine.settings(ctx)
	config.Playwright = &PlaywrightSettings{
		BrowsersPath: t.TempDir(), ModulePath: t.TempDir(),
		Previews: map[string][]string{h.project.Path: {"node", "server.cjs"}},
	}
	record, err := h.engine.Store.Get(ctx, "settings", "global")
	if err != nil {
		t.Fatal(err)
	}
	if err := h.engine.Store.Put(ctx, "settings", "global", config, record.Version); err != nil {
		t.Fatal(err)
	}
	available := false
	h.engine.Adapter = func(model.Provider) provider.Adapter {
		return connectionAdapterFunc(func(_ context.Context, _ provider.Input, hooks provider.Hooks) (provider.Output, error) {
			available = hooks.BrowserPreview != nil
			return provider.Output{Text: `{"score":9,"findings":[],"summary":"fixture"}`}, nil
		})
	}
	for _, role := range []string{"code", "review"} {
		_, err := h.engine.agent(ctx, h.project, h.task, provider.Input{CWD: h.cwd, Role: role, ReadOnly: role == "review", Prompt: "fixture"})
		if err != nil {
			t.Fatal(err)
		}
		if want := role == "code"; available != want {
			t.Errorf("browser preview for %s = %t, want %t", role, available, want)
		}
	}
}

func TestBrowserPreviewRejectsChangedSettingsBeforeRunning(t *testing.T) {
	h := newRetryHarness(t)
	ctx := context.Background()
	moduleParent := t.TempDir()
	module := filepath.Join(moduleParent, "playwright")
	if err := os.Mkdir(module, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(moduleParent, "playwright-core"), 0700); err != nil {
		t.Fatal(err)
	}
	initial := &PlaywrightSettings{
		BrowsersPath: t.TempDir(), ModulePath: module,
		Previews: map[string][]string{h.project.Path: {"node", "server.cjs"}},
	}
	config := h.engine.settings(ctx)
	config.Playwright = initial
	record, err := h.engine.Store.Get(ctx, "settings", "global")
	if err != nil {
		t.Fatal(err)
	}
	if err := h.engine.Store.Put(ctx, "settings", "global", config, record.Version); err != nil {
		t.Fatal(err)
	}
	var previewErr error
	h.engine.Adapter = func(model.Provider) provider.Adapter {
		return connectionAdapterFunc(func(_ context.Context, _ provider.Input, hooks provider.Hooks) (provider.Output, error) {
			current := h.engine.settings(ctx)
			current.Playwright = &PlaywrightSettings{
				BrowsersPath: initial.BrowsersPath, ModulePath: module,
				Previews: map[string][]string{h.project.Path: {"node", "changed-server.cjs"}},
			}
			latest, err := h.engine.Store.Get(ctx, "settings", "global")
			if err != nil {
				return provider.Output{}, err
			}
			if err := h.engine.Store.Put(ctx, "settings", "global", current, latest.Version); err != nil {
				return provider.Output{}, err
			}
			_, previewErr = hooks.BrowserPreview(ctx, model.BrowserPreviewRequest{Path: "/"})
			return provider.Output{Text: "fixture complete"}, nil
		})
	}
	_, err = h.engine.agent(ctx, h.project, h.task, provider.Input{CWD: h.cwd, Role: "code", Prompt: "preview fixture"})
	if err != nil {
		t.Fatal(err)
	}
	if previewErr == nil || !strings.Contains(previewErr.Error(), "settings changed") {
		t.Fatalf("changed Playwright settings were not rejected: %v", previewErr)
	}
}

func TestLiveCodingBrowserRunsAgainstDirtySnapshot(t *testing.T) {
	bundle := os.Getenv("WHIRLWIND_TEST_PLAYWRIGHT_BUNDLE")
	if bundle == "" {
		t.Skip("set WHIRLWIND_TEST_PLAYWRIGHT_BUNDLE to a pinned npm bundle with a matching browsers directory")
	}
	h := newRetryHarness(t)
	ctx := t.Context()
	settings, err := h.engine.Store.Get(ctx, "settings", "global")
	if err != nil {
		t.Fatal(err)
	}
	config := h.engine.settings(ctx)
	config.Playwright = &PlaywrightSettings{
		BrowsersPath: filepath.Join(bundle, "browsers"), ModulePath: filepath.Join(bundle, "node_modules", "playwright"),
		Previews: map[string][]string{h.project.Path: {"node", "preview.cjs"}},
	}
	if err := h.engine.Store.Put(ctx, "settings", "global", config, settings.Version); err != nil {
		t.Fatal(err)
	}
	program := `
const fs = require("node:fs");
require("node:http").createServer((req, res) => {
  fs.writeFileSync("build-marker", "disposable only");
  res.setHeader("Content-Type", "text/html");
  res.end('<button onclick="document.querySelector(\'h1\').textContent=innerWidth">Reveal</button><h1>Dirty preview</h1>');
}).listen(Number(process.env.PORT), process.env.HOST);`
	if err := os.WriteFile(filepath.Join(h.cwd, "preview.cjs"), []byte(program), 0600); err != nil {
		t.Fatal(err)
	}
	var preview model.BrowserPreviewResult
	h.engine.Adapter = func(model.Provider) provider.Adapter {
		return connectionAdapterFunc(func(ctx context.Context, _ provider.Input, hooks provider.Hooks) (provider.Output, error) {
			current := h.engine.settings(ctx)
			current.Playwright.Previews["/unrelated/project"] = []string{"node", "other.cjs"}
			current.NpmDependencies = map[string]string{"/unrelated/project": "/unrelated/npm-bundle"}
			latest, err := h.engine.Store.Get(ctx, "settings", "global")
			if err != nil {
				return provider.Output{}, err
			}
			if err := h.engine.Store.Put(ctx, "settings", "global", current, latest.Version); err != nil {
				return provider.Output{}, err
			}
			preview, err = hooks.BrowserPreview(ctx, model.BrowserPreviewRequest{Path: "/", Actions: []model.BrowserAction{{Kind: "click", Selector: "button"}}})
			return provider.Output{Text: "fixture complete"}, err
		})
	}
	out, err := h.engine.agent(ctx, h.project, h.task, provider.Input{CWD: h.cwd, Role: "code", Prompt: "preview fixture"})
	if err != nil {
		t.Fatal(err)
	}
	manifest, _ := readCapabilityManifest(t, h.engine.Store, out.AttemptID)
	if !manifest.BrowserPreview || !strings.Contains(preview.Snapshot, `heading "390"`) || preview.SourceHash == "" {
		t.Fatalf("missing live browser evidence: %+v", preview)
	}
	if _, err := os.Stat(filepath.Join(h.cwd, "build-marker")); !os.IsNotExist(err) {
		t.Fatalf("preview wrote to the Coding worktree: %v", err)
	}
}

func TestLiveCodingBrowserRejectsSourceChangedAfterSnapshot(t *testing.T) {
	bundle := os.Getenv("WHIRLWIND_TEST_PLAYWRIGHT_BUNDLE")
	if bundle == "" {
		t.Skip("set WHIRLWIND_TEST_PLAYWRIGHT_BUNDLE to a pinned npm bundle with a matching browsers directory")
	}
	h := newRetryHarness(t)
	ctx := t.Context()
	settings, err := h.engine.Store.Get(ctx, "settings", "global")
	if err != nil {
		t.Fatal(err)
	}
	config := h.engine.settings(ctx)
	config.Playwright = &PlaywrightSettings{
		BrowsersPath: filepath.Join(bundle, "browsers"), ModulePath: filepath.Join(bundle, "node_modules", "playwright"),
		Previews: map[string][]string{h.project.Path: {"node", "preview.cjs"}},
	}
	if err := h.engine.Store.Put(ctx, "settings", "global", config, settings.Version); err != nil {
		t.Fatal(err)
	}
	program := `
require("node:http").createServer((req, res) => {
  res.setHeader("Content-Type", "text/html");
  res.end('<button onclick="document.querySelector(\'h1\').textContent=innerWidth">Reveal</button><h1>Frozen preview</h1>');
}).listen(Number(process.env.PORT), process.env.HOST);`
	if err := os.WriteFile(filepath.Join(h.cwd, "preview.cjs"), []byte(program), 0600); err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{})
	changed := make(chan error, 1)
	go func() {
		<-started
		deadline := time.Now().Add(15 * time.Second)
		for time.Now().Before(deadline) {
			staged, _ := filepath.Glob(filepath.Join(h.engine.Root, "browser-preview-*", "candidate", "preview.cjs"))
			if len(staged) > 0 {
				changed <- os.WriteFile(filepath.Join(h.cwd, "preview.cjs"), []byte("// changed after snapshot\n"), 0600)
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		entries, _ := os.ReadDir(h.engine.Root)
		changed <- fmt.Errorf("preview snapshot was never staged under %s: %v", h.engine.Root, entries)
	}()
	var preview model.BrowserPreviewResult
	h.engine.Adapter = func(model.Provider) provider.Adapter {
		return connectionAdapterFunc(func(ctx context.Context, _ provider.Input, hooks provider.Hooks) (provider.Output, error) {
			close(started)
			var err error
			preview, err = hooks.BrowserPreview(ctx, model.BrowserPreviewRequest{Path: "/", Actions: []model.BrowserAction{{Kind: "click", Selector: "button"}}})
			return provider.Output{Text: "fixture complete"}, err
		})
	}
	_, runErr := h.engine.agent(ctx, h.project, h.task, provider.Input{CWD: h.cwd, Role: "code", Prompt: "preview fixture"})
	if err := <-changed; err != nil {
		t.Fatal(err)
	}
	if runErr == nil || !strings.Contains(runErr.Error(), "source changed while browser preview ran") {
		t.Fatalf("stale browser preview was accepted: result=%+v err=%v", preview, runErr)
	}
	if preview.SourceHash != "" {
		t.Fatalf("stale browser evidence received a source hash: %+v", preview)
	}
	leftovers, err := filepath.Glob(filepath.Join(h.engine.Root, "browser-preview-*"))
	if err != nil {
		t.Fatal(err)
	}
	if len(leftovers) != 0 {
		t.Fatalf("browser preview left task-local snapshots behind: %v", leftovers)
	}
}
