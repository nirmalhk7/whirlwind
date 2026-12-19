package execution

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

func PlaywrightBrowserCache(path string) (string, error) {
	if !filepath.IsAbs(path) || strings.ContainsAny(path, "*?[]{}\x00\r\n") {
		return "", errors.New("set workers.playwright.browsers_path to an absolute browser cache directory")
	}
	dir, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", fmt.Errorf("resolve Playwright browser cache: %w", err)
	}
	info, err := os.Stat(dir)
	if err != nil || !info.IsDir() || dir == "/" {
		return "", errors.New("Playwright browser cache must be an existing bounded directory")
	}
	return dir, nil
}

func ForPlaywright(profile Profile, cache string) (Profile, error) {
	if !IsNonoLauncher(profile.Launcher) {
		return profile, errors.New("Playwright requires native nono verification")
	}
	root, err := PlaywrightBrowserCache(cache)
	if err != nil {
		return profile, err
	}
	profile.PlaywrightBrowsersPath = root
	// Serve the disposable candidate locally without credential routes or egress.
	profile.Domains, profile.Credentials = nil, nil
	return profile, nil
}
