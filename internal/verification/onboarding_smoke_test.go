package verification

import (
	"path/filepath"
	"strings"
	"testing"

	"whirlwind/internal/policy"
)

func TestOnboardingSmokeOnlyAcceptsOneBoundOfflineGoTest(t *testing.T) {
	commit := strings.Repeat("a", 40)
	root := t.TempDir()
	m := JobManifest{
		Purpose: OnboardingSmokePurpose, Version: 1, JobID: "onboarding-smoke",
		ConfigurationHash: strings.Repeat("b", 64), CandidateCommit: commit, BaseCommit: commit,
		CandidateTree: strings.Repeat("c", 40), Repository: root, Root: filepath.Join(root, "evidence"),
		OfflineDockerImage: offlineFixtureImage,
		Commands: []JobCommand{{
			Name: "go-test", Command: policy.OnboardingGoTestCommand(), ReportFormat: "go-test-json",
			TimeoutSeconds: OnboardingSmokeTimeout,
		}},
	}
	if err := m.validateDefinition(); err != nil {
		t.Fatal(err)
	}
	for name, alter := range map[string]func(*JobManifest){
		"no offline runtime": func(m *JobManifest) { m.OfflineDockerImage = "" },
		"stale source":       func(m *JobManifest) { m.BaseCommit = strings.Repeat("d", 40) },
		"no approval":        func(m *JobManifest) { m.ConfigurationHash = "" },
		"multiple checks":    func(m *JobManifest) { m.Commands = append(m.Commands, m.Commands[0]) },
		"long timeout":       func(m *JobManifest) { m.Commands[0].TimeoutSeconds++ },
		"host environment":   func(m *JobManifest) { m.Commands[0].Environment = map[string]string{"TOKEN": "fixture"} },
		"arbitrary argv":     func(m *JobManifest) { m.Commands[0].Command = []string{"npm", "run", "test"} },
		"argument suffix":    func(m *JobManifest) { m.Commands[0].Command = append(m.Commands[0].Command, "-v") },
		"directory escape": func(m *JobManifest) {
			m.Commands[0].Command = append([]string{"go", "-C", "../outside"}, m.Commands[0].Command[1:]...)
		},
	} {
		t.Run(name, func(t *testing.T) {
			copy := m
			copy.Commands = append([]JobCommand(nil), m.Commands...)
			alter(&copy)
			if err := copy.validateDefinition(); err == nil {
				t.Fatal("unexpected smoke authority")
			}
		})
	}
}
