package workflow

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"whirlwind/internal/github"
	"whirlwind/internal/model"
)

// Validate the literal cited file, not whether Make could compute a target.
func verifyPlannerMakefile(ctx context.Context, worktree, base string, plan model.PlanSpecification) error {
	if !plannerCitesMakefile(plan.RepositoryTestInventory) && !plannerCitesMakefile(plan.RepositoryBuildInventory) {
		return nil
	}
	entry, err := github.Run(ctx, worktree, "git", "ls-tree", base, "--", "Makefile")
	if err != nil {
		return fmt.Errorf("inspect planner inventory evidence at the pinned revision: %w", err)
	}
	if !strings.HasPrefix(entry, "100644 blob ") && !strings.HasPrefix(entry, "100755 blob ") {
		return errors.New("repository command inventory cites Makefile, but the pinned revision has no regular Makefile; cite the actual committed configuration instead")
	}
	return nil
}

func plannerCitesMakefile(inventory string) bool {
	line, _, _ := strings.Cut(strings.TrimSpace(inventory), "\n")
	if item := planDocumentList.FindStringSubmatch(line); item != nil {
		line = strings.TrimSpace(item[1])
	}
	const prefix = "configured:"
	if !strings.HasPrefix(strings.ToLower(line), prefix) {
		return false
	}
	source, _, _ := strings.Cut(line[len(prefix):], ":")
	return strings.Trim(strings.TrimSpace(source), "`") == "Makefile"
}
