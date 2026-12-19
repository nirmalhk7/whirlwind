package model

import (
	"fmt"
	"net/url"
	"path/filepath"
	"strings"
)

type BrowserPreviewRequest struct {
	Path    string          `json:"path"`
	Width   int             `json:"width,omitempty"`
	Height  int             `json:"height,omitempty"`
	Actions []BrowserAction `json:"actions,omitempty"`
}

type BrowserAction struct {
	Kind     string `json:"kind"`
	Selector string `json:"selector"`
	Value    string `json:"value,omitempty"`
}

type BrowserPreviewResult struct {
	Path       string `json:"path"`
	Title      string `json:"title"`
	Snapshot   string `json:"snapshot"`
	SourceHash string `json:"source_hash,omitempty"`
}

func (request *BrowserPreviewRequest) Validate() error {
	parsed, err := url.ParseRequestURI(request.Path)
	if err != nil || !strings.HasPrefix(request.Path, "/") || strings.HasPrefix(request.Path, "//") ||
		strings.Contains(request.Path, "\\") || parsed.IsAbs() || parsed.Host != "" || len(request.Path) > 1024 {
		return fmt.Errorf("browser preview requires a local URL path")
	}
	if request.Width == 0 {
		request.Width = 390
	}
	if request.Height == 0 {
		request.Height = 844
	}
	if request.Width < 240 || request.Width > 1920 || request.Height < 240 || request.Height > 1600 || len(request.Actions) > 10 {
		return fmt.Errorf("invalid browser viewport or too many actions")
	}
	for _, action := range request.Actions {
		if action.Selector == "" || len(action.Selector) > 500 || len(action.Value) > 1000 {
			return fmt.Errorf("browser preview action requires a bounded selector and value")
		}
		switch action.Kind {
		case "click":
			if action.Value != "" {
				return fmt.Errorf("click does not accept a value")
			}
		case "fill":
		case "press":
			if action.Value == "" {
				return fmt.Errorf("press requires a key")
			}
		default:
			return fmt.Errorf("unsupported browser action %q", action.Kind)
		}
	}
	return nil
}

func (check Check) ValidatePlaywright() error {
	if !check.Playwright {
		return nil
	}
	if check.Required != nil && !*check.Required {
		return fmt.Errorf("Playwright check %q must be required", check.Name)
	}
	if check.Mode == "autofix" || check.Reusable || check.ReportFormat == "sarif" ||
		len(check.Command) == 0 || filepath.Base(check.Command[0]) == "qlty" {
		return fmt.Errorf("Playwright check %q requires a fresh verification command", check.Name)
	}
	for _, name := range []string{"PORT", "HOST", "PLAYWRIGHT_BROWSERS_PATH", "WHIRLWIND_PLAYWRIGHT_SOCKET"} {
		if _, exists := check.Environment[name]; exists {
			return fmt.Errorf("Playwright check %q: %s is set by the verification runner", check.Name, name)
		}
	}
	return nil
}
