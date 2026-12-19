package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"

	"whirlwind/internal/model"
)

func (s *providerSession) hasBrowserPreview() bool {
	return s.input.Role == "code" && !s.input.ReadOnly && s.hooks.BrowserPreview != nil
}

func browserPreviewTool() map[string]any {
	action := map[string]any{
		"type": "object", "required": []string{"kind", "selector"}, "additionalProperties": false,
		"properties": map[string]any{
			"kind":     map[string]any{"type": "string", "enum": []string{"click", "fill", "press"}},
			"selector": map[string]any{"type": "string"},
			"value":    map[string]any{"type": "string"},
		},
	}
	return map[string]any{
		"type": "function", "name": "browser_preview",
		"description": "Inspect a local page in a fresh Chromium browser on the current Coding snapshot. Takes a project-relative URL path, optional viewport, and ordered locator actions. Returns an accessibility snapshot. Repeat earlier actions to reproduce state.",
		"inputSchema": map[string]any{
			"type": "object", "required": []string{"path"}, "additionalProperties": false,
			"properties": map[string]any{
				"path":    map[string]any{"type": "string"},
				"width":   map[string]any{"type": "integer", "default": 390},
				"height":  map[string]any{"type": "integer", "default": 844},
				"actions": map[string]any{"type": "array", "items": action, "maxItems": 10},
			},
		},
	}
}

func (s *providerSession) runBrowserPreviewTool(ctx context.Context, raw json.RawMessage) (model.BrowserPreviewResult, error) {
	var request model.BrowserPreviewRequest
	if !s.hasBrowserPreview() {
		return model.BrowserPreviewResult{}, errors.New("browser preview requires a configured Coding attempt")
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&request); err != nil {
		return model.BrowserPreviewResult{}, err
	}
	if decoder.Decode(new(any)) != io.EOF {
		return model.BrowserPreviewResult{}, errors.New("single browser preview request required")
	}
	if err := request.Validate(); err != nil {
		return model.BrowserPreviewResult{}, err
	}
	return s.hooks.BrowserPreview(ctx, request)
}
