package workflow

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"whirlwind/internal/model"
)

func TestPlannerMakefileEvidenceUsesPinnedRevision(t *testing.T) {
	_, _, repo := testEngine(t)
	before := submissionGit(t, repo, "rev-parse", "HEAD")
	requireWorkflowSuccess(t, os.WriteFile(filepath.Join(repo, "Makefile"), []byte("check:\n\ttrue\n"), 0600))
	submissionGit(t, repo, "add", "Makefile")
	submissionGit(t, repo, "commit", "-m", "Add committed Makefile")
	after := submissionGit(t, repo, "rev-parse", "HEAD")
	plan := model.PlanSpecification{RepositoryTestInventory: "- Configured: `Makefile`: make check"}
	err := verifyPlannerMakefile(t.Context(), repo, before, plan)
	if err == nil || !strings.Contains(err.Error(), "no regular Makefile") {
		t.Fatalf("planner accepted a citation from a different revision: %v", err)
	}
	requireWorkflowSuccess(t, verifyPlannerMakefile(t.Context(), repo, after, plan))
	plan.RepositoryTestInventory = "Configured: package.json: npm test"
	requireWorkflowSuccess(t, verifyPlannerMakefile(t.Context(), repo, before, plan))
}
