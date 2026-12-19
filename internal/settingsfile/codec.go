package settingsfile

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"reflect"

	"go.yaml.in/yaml/v3"

	"whirlwind/internal/workflow"
)

func encode(doc Document) ([]byte, error) {
	doc.Workers.ProjectCodingSkills = nil
	b, err := json.Marshal(doc)
	if err != nil {
		return nil, err
	}
	var fields map[string]any
	if err = json.Unmarshal(b, &fields); err != nil {
		return nil, err
	}
	if reflect.DeepEqual(doc.Workers, workflow.DefaultSettings()) {
		fields["workers"] = map[string]bool{"stopped": doc.Workers.Stopped}
	}
	b, err = yaml.Marshal(fields)
	return append([]byte("# Whirlwind configuration. UI saves update this file; valid edits apply without restart.\n"), b...), err
}

func decode(raw []byte) (Document, error) {
	doc := Document{Version: 1, Workers: workflow.DefaultSettings()}
	fields, err := decodeYAML(raw)
	if err != nil {
		return doc, err
	}
	b, err := json.Marshal(fields)
	if err != nil {
		return doc, err
	}
	decoder := json.NewDecoder(bytes.NewReader(b))
	decoder.DisallowUnknownFields()
	if err = decoder.Decode(&doc); err != nil {
		return doc, err
	}
	return doc, validate(doc)
}

func decodeYAML(raw []byte) (map[string]any, error) {
	if len(raw) > 1024*1024 {
		return nil, errors.New("settings.yaml exceeds 1 MiB")
	}
	var fields map[string]any
	decoder := yaml.NewDecoder(bytes.NewReader(raw))
	if err := decoder.Decode(&fields); err != nil {
		return nil, err
	}
	if err := validateShape(fields); err != nil {
		return nil, err
	}
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		return nil, errors.New("settings.yaml must contain one document")
	}
	return fields, nil
}

func validateShape(fields map[string]any) error {
	if fields == nil {
		return errors.New("settings.yaml must be a mapping")
	}
	if value, exists := fields["version"]; exists && value == nil {
		return errors.New("settings.yaml version must be 1")
	}
	if value, exists := fields["workers"]; exists {
		if _, ok := value.(map[string]any); !ok {
			return errors.New("workers must be a mapping")
		}
	}
	if value, exists := fields["providers"]; exists {
		if _, ok := value.([]any); !ok {
			return errors.New("providers must be a list")
		}
	}
	if value, exists := fields["agents"]; exists {
		if _, ok := value.(map[string]any); !ok {
			return errors.New("agents must be a mapping")
		}
	}
	return nil
}

// ReadDashboardPreferences reads the operator's preferences from the selected settings file.
func ReadDashboardPreferences(path string) (DashboardPreferences, error) {
	doc, err := ReadDocument(path)
	return doc.Dashboard, err
}

// ReadDocument validates launcher settings without opening operator state.
func ReadDocument(path string) (Document, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Document{}, err
	}
	return decode(data)
}
