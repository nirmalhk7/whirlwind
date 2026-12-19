package verification

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"whirlwind/internal/execution"
	"whirlwind/internal/model"
)

type BrowserPreview struct {
	Root, Checkout, Repository string
	BrowsersPath, ModulePath   string
	NpmBundle                  string
	Start                      []string
}

func (preview BrowserPreview) Run(ctx context.Context, request model.BrowserPreviewRequest) (result model.BrowserPreviewResult, err error) {
	if err := request.Validate(); err != nil {
		return result, err
	}
	start, err := resolveJobCommand(preview.Checkout, JobCommand{Command: preview.Start})
	if err != nil {
		return result, fmt.Errorf("resolve browser preview start command: %w", err)
	}
	profile, err := preview.profile(start)
	if err != nil {
		return result, err
	}
	if preview.NpmBundle != "" {
		if err := preview.stageNpm(ctx); err != nil {
			return result, err
		}
	}
	script := filepath.Join(filepath.Dir(profile.Launcher), "playwright-preview.mjs")
	payload, err := json.Marshal(request)
	if err != nil {
		return result, err
	}
	command := JobCommand{Command: append([]string{"node", script, preview.ModulePath, string(payload)}, start...)}
	var out, diagnostics capped
	_, err = executeJobProcess(ctx, preview.Checkout, command, profile, &out, &diagnostics)
	if err != nil {
		return result, fmt.Errorf("browser preview: %w: %s", err, strings.TrimSpace(offlinePreview(diagnostics.String())))
	}
	if out.total > out.Len() || json.Unmarshal(out.data, &result) != nil {
		return result, errors.New("browser preview returned invalid or incomplete evidence")
	}
	return result, nil
}

func (preview BrowserPreview) profile(start []string) (execution.Profile, error) {
	module, err := filepath.EvalSymlinks(preview.ModulePath)
	if err != nil || filepath.Base(module) != "playwright" || !filepath.IsAbs(module) {
		return execution.Profile{}, errors.New("browser preview requires an installed playwright module")
	}
	core := filepath.Join(filepath.Dir(module), "playwright-core")
	profile, err := execution.ForPolicy(preview.Checkout, true, "browser-preview", &model.SandboxPolicy{ReadRoots: []string{module, core}})
	if err != nil {
		return profile, err
	}
	profile.Launcher = execution.NativeNonoLauncher()
	profile, err = execution.ForPlaywright(profile, preview.BrowsersPath)
	if err != nil {
		return profile, err
	}
	profile, err = execution.ForCommand(profile, start)
	if err != nil {
		return profile, err
	}
	// Dependencies and framework build caches are written only inside the snapshot.
	profile.WriteRoots = append(profile.WriteRoots, profile.CWD)
	profile.RuntimeDir = filepath.Join(preview.Root, "runtime")
	if err := os.Mkdir(profile.RuntimeDir, 0700); err != nil {
		return profile, err
	}
	return profile, nil
}

func (preview BrowserPreview) stageNpm(ctx context.Context) error {
	bundle, err := FreezeNpmDependencies(preview.NpmBundle)
	if err != nil {
		return err
	}
	root, err := os.OpenRoot(preview.Root)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	runner := &jobRunner{root: root, manifest: JobManifest{Repository: preview.Repository, NpmDependencies: bundle}}
	return runner.stageNpmDependencies(ctx, preview.Checkout)
}
