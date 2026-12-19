package minilm

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

const (
	modelSnapshot        = "9f5ee1496aaea418996f8cd4fb1a03d5dbdde62d"
	artifactBase         = "https://raw.githubusercontent.com/skgreenstar/all-MiniLM-L6-v2/" + modelSnapshot + "/all-MiniLM-L6-v2"
	inspectModelDirError = "inspect existing MiniLM model directory: %w"
)

type setupOptions struct {
	root          string
	baseURL       string
	pythonCommand string
	client        *http.Client
	modelHash     string
	tokenizerHash string
}

// Setup installs the pinned local MiniLM runtime under the current user's
// Whirlwind data directory. A verified working installation is left untouched.
func Setup(ctx context.Context) error {
	if ctx == nil {
		return errors.New("MiniLM setup context is required")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return fmt.Errorf("locate MiniLM install directory: %w", err)
	}
	root := filepath.Join(home, ".whirlwind", "models")
	destination := filepath.Join(root, ModelID)
	if _, err := os.Lstat(destination); err == nil {
		return verifyExistingInstall(ctx, destination, modelSHA256, vocabularySHA256)
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf(inspectModelDirError, err)
	}
	python, err := exec.LookPath("python3.13")
	if err != nil {
		return errors.New("MiniLM setup requires Python 3.13 on PATH")
	}
	return setupWithOptions(ctx, setupOptions{
		root:          root,
		baseURL:       artifactBase,
		pythonCommand: python,
		client:        &http.Client{Timeout: 2 * time.Minute},
		modelHash:     modelSHA256,
		tokenizerHash: vocabularySHA256,
	})
}

// Installed reports whether the model directory exists. Full artifact and
// inference checks run when embedding or when Setup reuses an installation.
func Installed() (bool, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return false, fmt.Errorf("locate local MiniLM model: %w", err)
	}
	dir := filepath.Join(home, ".whirlwind", "models", ModelID)
	info, err := os.Lstat(dir)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("inspect local MiniLM model: %w", err)
	}
	if !info.IsDir() {
		return false, fmt.Errorf("local MiniLM model path exists but is not a directory: %s", dir)
	}
	return true, nil
}

func installedConfig(dir string) runnerConfig {
	return runnerConfig{
		modelDir:      dir,
		pythonPath:    filepath.Join(dir, "venv", "bin", "python"),
		modelHash:     modelSHA256,
		tokenizerHash: vocabularySHA256,
		timeout:       runnerTimeout,
	}
}

func setupWithOptions(ctx context.Context, options setupOptions) error {
	if err := validateSetupOptions(ctx, &options); err != nil {
		return err
	}
	if err := os.MkdirAll(options.root, 0700); err != nil {
		return fmt.Errorf("create MiniLM models directory: %w", err)
	}
	destination := filepath.Join(options.root, ModelID)
	if _, err := os.Lstat(destination); err == nil {
		return verifyExistingInstall(ctx, destination, options.modelHash, options.tokenizerHash)
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf(inspectModelDirError, err)
	}
	return installAndPublish(ctx, options, destination)
}

func validateSetupOptions(ctx context.Context, options *setupOptions) error {
	if ctx == nil {
		return errors.New("MiniLM setup context is required")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if !filepath.IsAbs(options.root) {
		return errors.New("MiniLM setup directory must be absolute")
	}
	if options.baseURL == "" || options.pythonCommand == "" {
		return errors.New("MiniLM setup requires artifact source and Python 3.13")
	}
	if options.client == nil {
		options.client = &http.Client{Timeout: 2 * time.Minute}
	}
	if options.modelHash == "" {
		options.modelHash = modelSHA256
	}
	if options.tokenizerHash == "" {
		options.tokenizerHash = vocabularySHA256
	}
	return nil
}

func installAndPublish(ctx context.Context, options setupOptions, destination string) (resultErr error) {
	stage, err := os.MkdirTemp(options.root, "."+ModelID+"-install-")
	if err != nil {
		return fmt.Errorf("create private MiniLM staging directory: %w", err)
	}
	defer func() {
		if err := os.RemoveAll(stage); err != nil {
			resultErr = errors.Join(resultErr, fmt.Errorf("remove MiniLM staging directory: %w", err))
		}
	}()
	if err := os.Chmod(stage, 0700); err != nil {
		return fmt.Errorf("protect MiniLM staging directory: %w", err)
	}
	if err := downloadArtifact(ctx, options.client, strings.TrimRight(options.baseURL, "/")+"/onnx/model.onnx", filepath.Join(stage, "model.onnx"), maxModelBytes, options.modelHash); err != nil {
		return fmt.Errorf("download MiniLM model: %w", err)
	}
	if err := downloadArtifact(ctx, options.client, strings.TrimRight(options.baseURL, "/")+"/tokenizer.json", filepath.Join(stage, "tokenizer.json"), maxTokenizerSize, options.tokenizerHash); err != nil {
		return fmt.Errorf("download MiniLM tokenizer: %w", err)
	}
	if err := runInstallCommand(ctx, options.pythonCommand, "-I", "-m", "venv", filepath.Join(stage, "venv")); err != nil {
		return fmt.Errorf("create MiniLM Python environment: %w", err)
	}
	python := filepath.Join(stage, "venv", "bin", "python")
	if err := runInstallCommand(ctx, python, "-I", "-m", "pip", "install", "--only-binary=:all:", "onnxruntime==1.23.2", "tokenizers==0.22.1", "numpy==2.3.5"); err != nil {
		return fmt.Errorf("install pinned MiniLM Python dependencies: %w", err)
	}
	config := runnerConfig{modelDir: stage, pythonPath: python, modelHash: options.modelHash, tokenizerHash: options.tokenizerHash, timeout: runnerTimeout}
	if _, err := embedWithConfig(ctx, []string{"Whirlwind local MiniLM installation check."}, config); err != nil {
		return fmt.Errorf("MiniLM inference check failed; staged install was discarded: %w", err)
	}
	if _, err := os.Lstat(destination); err == nil {
		return fmt.Errorf("MiniLM model directory appeared during setup; preserved it at %s", destination)
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("recheck MiniLM destination before publish: %w", err)
	}
	if err := os.Rename(stage, destination); err != nil {
		return fmt.Errorf("publish verified MiniLM installation: %w", err)
	}
	return nil
}

func verifyExistingInstall(ctx context.Context, dir, modelHash, tokenizerHash string) error {
	info, err := os.Lstat(dir)
	if err != nil {
		return fmt.Errorf(inspectModelDirError, err)
	}
	if !info.IsDir() {
		return fmt.Errorf("existing MiniLM model path is not a real directory; its data was preserved: %s", dir)
	}
	config := runnerConfig{modelDir: dir, pythonPath: filepath.Join(dir, "venv", "bin", "python"), modelHash: modelHash, tokenizerHash: tokenizerHash, timeout: runnerTimeout}
	if _, err := embedWithConfig(ctx, []string{"Whirlwind local MiniLM installation check."}, config); err != nil {
		return fmt.Errorf("existing MiniLM model directory is invalid or failed inference; its data was preserved: %w", err)
	}
	return nil
}

func downloadArtifact(ctx context.Context, client *http.Client, url, path string, maximum int64, expected string) (resultErr error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	response, err := client.Do(request)
	if err != nil {
		return err
	}
	defer func() { resultErr = errors.Join(resultErr, response.Body.Close()) }()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("artifact server returned HTTP %d", response.StatusCode)
	}
	if response.ContentLength > maximum {
		return errors.New("artifact exceeds size limit")
	}
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	written, copyErr := io.Copy(file, io.LimitReader(response.Body, maximum+1))
	closeErr := file.Close()
	if copyErr != nil {
		return copyErr
	}
	if closeErr != nil {
		return closeErr
	}
	if written > maximum {
		return errors.New("artifact exceeds size limit")
	}
	if err := verifyFile(path, expected, maximum); err != nil {
		return err
	}
	return nil
}

func runInstallCommand(ctx context.Context, executable string, args ...string) error {
	command := exec.CommandContext(ctx, executable, args...)
	command.WaitDelay = 2 * time.Second
	command.Env = []string{"PATH=" + filepath.Dir(executable), "PYTHONNOUSERSITE=1", "PYTHONDONTWRITEBYTECODE=1", "PIP_DISABLE_PIP_VERSION_CHECK=1"}
	output, err := command.CombinedOutput()
	if err != nil {
		message := strings.TrimSpace(string(output))
		if len(message) > 1024 {
			message = message[:1024]
		}
		if message != "" {
			return fmt.Errorf("%w: %s", err, message)
		}
		return err
	}
	return nil
}
