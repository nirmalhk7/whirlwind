package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"time"

	"whirlwind/internal/model"
	"whirlwind/internal/store"
	"whirlwind/internal/verification"
)

func (a *agentAttempt) runBrowserPreview(ctx context.Context, request model.BrowserPreviewRequest) (result model.BrowserPreviewResult, resultErr error) {
	a.checkMu.Lock()
	defer a.checkMu.Unlock()
	if a.input.Role != "code" || a.input.ReadOnly || a.browserPreview == nil {
		return result, errors.New("browser preview is unavailable for this attempt")
	}
	if err := request.Validate(); err != nil {
		return result, err
	}
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	current, err := a.trustedProject(ctx, a.project.ID)
	if err != nil {
		return result, err
	}
	if current.PolicyHash != a.project.PolicyHash || current.Path != a.project.Path {
		return result, errors.New("browser preview project configuration changed")
	}
	settings := a.settings(ctx)
	config := a.browserPreview
	if browserPreviewConfigurationChanged(config, settings.Playwright, current.Path, a.browserNpmBundle, settings.NpmDependencies[current.Path]) {
		return result, errors.New("browser preview settings changed during this attempt")
	}
	if err := config.Validate(); err != nil {
		return result, err
	}
	command := config.Previews[current.Path]
	scratch, err := os.MkdirTemp(a.Root, "browser-preview-")
	if err != nil {
		return result, err
	}
	defer func() { resultErr = errors.Join(resultErr, os.RemoveAll(scratch)) }()
	stage := filepath.Join(scratch, "candidate")
	a.gitMu.Lock()
	fingerprint, _, _, files, err := codingSnapshotManifest(ctx, a.input.CWD)
	if err == nil {
		err = freezeCodingCheck(ctx, a.input.CWD, scratch, stage, fingerprint, files)
	}
	a.gitMu.Unlock()
	if err != nil {
		return result, err
	}
	bundle, err := verification.ResolvePreviewNpm(ctx, settings.NpmDependencies[current.Path], stage)
	if err != nil {
		return result, err
	}
	preview := verification.BrowserPreview{
		Root: scratch, Checkout: stage, Repository: current.Path,
		BrowsersPath: config.BrowsersPath, ModulePath: config.ModulePath,
		Start: command, NpmBundle: bundle,
	}
	result, err = preview.Run(ctx, request)
	if err != nil {
		return result, err
	}
	latest := a.settings(ctx)
	if browserPreviewConfigurationChanged(config, latest.Playwright, current.Path, a.browserNpmBundle, latest.NpmDependencies[current.Path]) {
		return result, errors.New("browser preview settings changed during this attempt")
	}
	a.gitMu.Lock()
	after, _, _, _, snapshotErr := codingSnapshotManifest(ctx, a.input.CWD)
	a.gitMu.Unlock()
	if snapshotErr != nil {
		return result, snapshotErr
	}
	if after != fingerprint {
		return result, errors.New("source changed while browser preview ran")
	}
	result.SourceHash = fingerprint
	evidence, err := json.Marshal(result)
	if err != nil {
		return result, err
	}
	_, err = a.Store.Capture(ctx, a.id, "browser_preview", "application/json", evidence, store.MessagePayloadLimit, false)
	return result, err
}

func browserPreviewConfigurationChanged(initial, current *PlaywrightSettings, project, initialBundle, currentBundle string) bool {
	if initial == nil || current == nil {
		return initial != current || initialBundle != currentBundle
	}
	return initial.BrowsersPath != current.BrowsersPath || initial.ModulePath != current.ModulePath ||
		!slices.Equal(initial.Previews[project], current.Previews[project]) || initialBundle != currentBundle
}
