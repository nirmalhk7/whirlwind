package settingsyaml

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"

	"go.yaml.in/yaml/v3"
)

const maxBytes = 1024 * 1024

// Fields decodes one bounded YAML mapping. Runtime validation stays with the supervisor.
func Fields(raw []byte) (map[string]any, error) {
	if len(raw) > maxBytes {
		return nil, errors.New("settings.yaml exceeds 1 MiB")
	}
	decoder := yaml.NewDecoder(bytes.NewReader(raw))
	var fields map[string]any
	if err := decoder.Decode(&fields); err != nil {
		return nil, err
	}
	if fields == nil {
		return nil, errors.New("settings.yaml must be a mapping")
	}
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		return nil, errors.New("settings.yaml must contain one document")
	}
	return fields, nil
}

type DashboardPreferences struct {
	HoverSelect bool `json:"hover_select,omitempty"`
}

// ReadDashboardPreferences reads presentation-only settings. It does not apply
// worker, provider or project configuration.
func ReadDashboardPreferences(path string) (DashboardPreferences, error) {
	var prefs DashboardPreferences
	source, err := os.Open(path)
	if err != nil {
		return prefs, err
	}
	defer source.Close()
	raw, err := io.ReadAll(io.LimitReader(source, maxBytes+1))
	if err != nil {
		return prefs, err
	}
	fields, err := Fields(raw)
	if err != nil {
		return prefs, err
	}
	dashboard := fields["dashboard"]
	if dashboard == nil {
		return prefs, nil
	}
	if _, ok := dashboard.(map[string]any); !ok {
		return prefs, errors.New("dashboard must be a mapping")
	}
	encoded, err := json.Marshal(dashboard)
	if err != nil {
		return prefs, err
	}
	decoder := json.NewDecoder(bytes.NewReader(encoded))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&prefs); err != nil {
		return DashboardPreferences{}, err
	}
	return prefs, nil
}
