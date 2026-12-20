package settingsfile

import (
	"os"
	"reflect"
	"strings"
	"testing"

	"whirlwind/internal/model"
	"whirlwind/internal/store"
	"whirlwind/internal/workflow"
)

const minimalACPSettings = `mode: agentic
providers:
  - acp_profile: codex
agents:
  default: [{provider: codex, model: shared-model}]
  review: [{provider: codex, model: review-model}]
`

func TestMinimalOnboardingPreservesOperatorYAMLAndResolvesQueues(t *testing.T) {
	source := editorSource(t)
	ctx := t.Context()
	if err := os.WriteFile(source.path, []byte(minimalACPSettings), 0600); err != nil {
		t.Fatal(err)
	}
	if err := source.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	p, err := source.store.Get(ctx, "providers", "codex")
	if err != nil {
		t.Fatal(err)
	}
	resolved, err := store.Decode[model.Provider](p)
	if err != nil || resolved.Name != "Codex" || resolved.Kind != "acp" || resolved.ACPProfile != "codex" || !reflect.DeepEqual(resolved.Command, []string{"codex-acp"}) {
		t.Fatalf("provider = %+v, err=%v", resolved, err)
	}
	for _, role := range model.AgentRoles() {
		row, err := source.store.Get(ctx, "agents", role)
		if err != nil {
			t.Fatal(err)
		}
		config, err := store.Decode[model.AgentConfig](row)
		want := "shared-model"
		if role == "review" {
			want = "review-model"
		}
		if err != nil || !reflect.DeepEqual(config.Chain, []model.AgentChoice{{Provider: "codex", Model: want}}) {
			t.Fatalf("%s choice = %+v, err=%v", role, config, err)
		}
	}
	if records, err := source.store.List(ctx, "agents"); err != nil || len(records) != len(model.AgentRoles()) {
		t.Fatalf("shared settings created a role beyond the five ACP roles: %v, %v", records, err)
	}
	if raw, err := os.ReadFile(source.path); err != nil || string(raw) != minimalACPSettings {
		t.Fatalf("operator YAML was rewritten: %s, %v", raw, err)
	}
}

func TestMinimalOnboardingDefaultsAndExplicitErrors(t *testing.T) {
	doc, err := decode([]byte("projects: [/tmp/repo]\n"))
	if err != nil || doc.Version != 1 || !reflect.DeepEqual(doc.Workers, workflow.DefaultSettings()) {
		t.Fatalf("project-only settings = %+v, err=%v", doc, err)
	}
	for _, raw := range []string{
		"version: null\n",
		"version: 2\n",
		"workers: null\n",
		"providers: null\n",
		"agents: null\n",
		"workres: {}\n",
		"providers: [{acp_profile: misspelled}]\n",
		minimalACPSettings + "  plan: []\n",
		"agents: {default: []}\n",
		"agents: {default: [{provider: codex, model: selected}]}\n",
	} {
		if err := ValidateFile(raw); err == nil {
			t.Errorf("accepted invalid config %s", raw)
		}
	}
}

func TestSettingsSeedOmitsBoilerplateAndKeepsEffectiveDefaults(t *testing.T) {
	doc, err := decode([]byte(minimalACPSettings))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := encode(doc)
	if err != nil {
		t.Fatal(err)
	}
	fields, err := decodeYAML(raw)
	if err != nil {
		t.Fatal(err)
	}
	if want := map[string]any{"stopped": false}; !reflect.DeepEqual(fields["workers"], want) {
		t.Fatalf("keep the runner switch explicit, with other defaults implicit: %s", raw)
	}
	actual, err := decode(raw)
	if err != nil || !reflect.DeepEqual(doc, actual) {
		t.Fatalf("compact settings did not round trip: %s, %v", raw, err)
	}
}

func TestExplicitSettingsDoesNotInheritAnUnconfiguredDefaultQueue(t *testing.T) {
	raw := "version: 1\nworkers: {}\n" + strings.Replace(minimalACPSettings, "  default: [{provider: codex, model: shared-model}]\n", "", 1)
	doc, err := decode([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	queues := doc.agentQueues()
	want := []model.AgentChoice{{Provider: "codex", Model: "review-model"}}
	if len(queues) != 1 || !reflect.DeepEqual(queues["review"].Chain, want) {
		t.Fatalf("explicit queue settings changed: %+v", queues)
	}
}
