package workflow

import (
	"errors"
	"path/filepath"
	"slices"
	"strings"

	"whirlwind/internal/execution"
	"whirlwind/internal/verification"
)

type PlaywrightSettings struct {
	BrowsersPath string              `json:"browsers_path"`
	ModulePath   string              `json:"module_path,omitempty"`
	Previews     map[string][]string `json:"previews,omitempty"`
}

func (s PlaywrightSettings) Validate() error {
	isDirectoryPath := func(path string) bool {
		return filepath.IsAbs(path) && filepath.Clean(path) != "/" && !strings.ContainsAny(path, "*?[]{}\x00\r\n")
	}
	if !isDirectoryPath(s.BrowsersPath) {
		return errors.New("workers.playwright.browsers_path must name an absolute browser cache directory")
	}
	if (len(s.Previews) > 0 || s.ModulePath != "") && (!isDirectoryPath(s.ModulePath) || filepath.Base(s.ModulePath) != "playwright") {
		return errors.New("workers.playwright.module_path must name the installed playwright package directory")
	}
	for path, command := range s.Previews {
		if !isDirectoryPath(path) || len(command) == 0 || strings.TrimSpace(command[0]) == "" ||
			slices.ContainsFunc(command, func(arg string) bool { return strings.ContainsRune(arg, 0) }) {
			return errors.New("workers.playwright.previews requires absolute project paths and start command arrays")
		}
	}
	return nil
}

func (s *PlaywrightSettings) browsersPath() string {
	if s == nil {
		return ""
	}
	return s.BrowsersPath
}

func (s *PlaywrightSettings) bind(manifest *verification.JobManifest) error {
	if !slices.ContainsFunc(manifest.Commands, func(command verification.JobCommand) bool { return command.Playwright }) {
		return nil
	}
	cache, err := execution.PlaywrightBrowserCache(s.browsersPath())
	if err == nil {
		manifest.PlaywrightBrowsersPath = cache
	}
	return err
}
