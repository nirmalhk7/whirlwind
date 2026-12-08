package httpapi

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"whirlwind/internal/model"
	"whirlwind/internal/projectregistry"
)

func TestIdeationChecksSelectedGitHubAccessBeforeQueueing(t *testing.T) {
	for _, tc := range []ideationPrerequisiteCase{
		{name: "local checkout does not need gh"},
		{name: "agentic hosted uses scoped connections", hosted: true, agentic: true},
		{name: "legacy hosted without gh", hosted: true, wantError: "require the gh executable"},
		{name: "legacy hosted without read access", hosted: true, githubCLI: "exit 1", wantError: "require read access to https://github.com/review-fixture/hosted-project"},
		{name: "legacy hosted with active read access", hosted: true, githubCLI: "printf '%s\n' '[{\"number\":1}]'"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assertIdeationPrerequisite(t, tc)
		})
	}
}

type ideationPrerequisiteCase struct {
	name, githubCLI, wantError string
	hosted, agentic            bool
}

func assertIdeationPrerequisite(t *testing.T, tc ideationPrerequisiteCase) {
	t.Helper()
	repository, tools := t.TempDir(), t.TempDir()
	mustCommand(t, repository, "git", "init", "--quiet")
	mustCommand(t, repository, "git", "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "--quiet", "--allow-empty", "-m", "Seed local repository")
	if tc.hosted {
		mustCommand(t, repository, "git", "remote", "add", "origin", "https://github.com/review-fixture/hosted-project.git")
	}
	project, err := projectregistry.Load(t.Context(), "Ideation fixture", repository)
	requireAPISuccess(t, err)
	project.Status = "approved"
	server := setup(t)
	requireAPISuccess(t, server.Store.Put(t.Context(), "projects", project.ID, project, 0))
	if tc.agentic {
		requireAPISuccess(t, server.Store.Put(t.Context(), "workflow_config", "global", model.WorkflowConfig{ActiveMode: model.AgenticMode}, 0))
	}
	git, err := exec.LookPath("git")
	requireAPISuccess(t, err)
	requireAPISuccess(t, os.Symlink(git, filepath.Join(tools, "git")))
	if tc.githubCLI != "" {
		body := "#!/bin/sh\n[ \"$*\" = 'issue list --repo https://github.com/review-fixture/hosted-project --limit 1 --json number' ] || exit 99\n" + tc.githubCLI + "\n"
		requireAPISuccess(t, os.WriteFile(filepath.Join(tools, "gh"), []byte(body), 0700))
	}
	t.Setenv("PATH", tools)
	startErr := server.Engine.CheckIdeationPrerequisites(t.Context(), project)
	if tc.wantError != "" {
		if startErr == nil || !strings.Contains(startErr.Error(), tc.wantError) {
			t.Fatalf("expected prerequisite %q: %v", tc.wantError, startErr)
		}
	} else {
		requireAPISuccess(t, startErr)
	}
	operations, err := server.Store.List(t.Context(), "operations")
	requireAPISuccess(t, err)
	if len(operations) != 0 {
		t.Fatalf("prerequisite check created %d operations", len(operations))
	}
}
