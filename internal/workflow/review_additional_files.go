package workflow

import (
	"strings"

	"whirlwind/internal/github"
	"whirlwind/internal/model"
	"whirlwind/internal/policy"
)

func (step *taskStep) reviewAdditionalFiles(revision string) ([]string, error) {
	paths, err := github.Run(step.ctx, step.task.Worktree, "git", "diff", "--name-only", "--no-renames", "--no-relative", "--ignore-submodules=none", "-z", revision, "--")
	if err != nil {
		return nil, err
	}
	planned := model.Policy{AllowedPaths: append([]string(nil), step.task.Plan.Where...)}
	for _, unit := range step.task.Plan.Units {
		planned.AllowedPaths = append(planned.AllowedPaths, unit.AllowedPaths...)
	}
	additional := []string{}
	for path := range strings.SplitSeq(paths, "\x00") {
		if path != "" && !policy.AllowedPath(planned, path) {
			additional = append(additional, path)
		}
	}
	return additional, nil
}

func additionalFileFindings(paths []string, reviews []model.AdditionalFileReview, previous []model.Finding) []model.Finding {
	judgments := map[string][]model.AdditionalFileReview{}
	for _, review := range reviews {
		judgments[review.Path] = append(judgments[review.Path], review)
	}
	var findings []model.Finding
	blocked := map[string]bool{}
	for _, path := range paths {
		items := judgments[path]
		message := "Reviewer must assess whether this additional file is needed for the approved requirements."
		if len(items) == 1 && strings.TrimSpace(items[0].Reason) != "" {
			switch items[0].Status {
			case "needed":
				continue
			case "unnecessary":
				message = "Reviewer found this additional file unnecessary: " + items[0].Reason
			}
		}
		blocked[path] = true
		findings = append(findings, model.Finding{ID: additionalFileFindingID(path), File: path, Message: message, Blocking: true})
	}
	for _, finding := range previous {
		if finding.ID == additionalFileFindingID(finding.File) && !finding.Resolved && !blocked[finding.File] {
			finding.Resolved = true
			findings = append(findings, finding)
		}
	}
	return findings
}

func additionalFileFindingID(path string) string {
	return "additional-file-" + evidenceDigest(path)
}
