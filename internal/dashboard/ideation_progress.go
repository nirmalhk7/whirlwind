package dashboard

import (
	"fmt"
	"strings"

	"whirlwind/internal/model"
)

func ideationRunDetails(id string, run ideationRunView) string {
	var text strings.Builder
	fmt.Fprintf(&text, "ID run: %s\nProject: %s\nStatus: %s\nStarted: %s\nFinished: %s\nRepository snapshot: %s\nConfiguration: %s\nCurrent uniqueness policy: Deferred\n", id, run.Subject, ideationRunStatus(run), recordedRuntimeValue(run.StartedAt), recordedRuntimeValue(run.FinishedAt), recordedRuntimeValue(run.RepositoryRevision), recordedRuntimeValue(run.ConfigurationHash))
	if run.RegistrationIdeation() {
		text.WriteString("Trigger: project registration (automatic)\n")
	}
	if run.Stage == "complete" || len(run.Directions) > 0 || ideationHadNoQualifyingDirection(run) {
		accepted := make(map[string]bool)
		for _, direction := range run.Directions {
			if direction.IdeaID != "" {
				accepted[direction.IdeaID] = true
			}
		}
		fmt.Fprintf(&text, "Ideas saved: %d of %d directions\n", len(accepted), len(ideationDirectionCategories))
	}
	for _, direction := range run.Directions {
		fmt.Fprintf(&text, "\n%s: %d/5 · %s\n", direction.Direction, direction.CandidateCount, direction.Status)
		if direction.IdeaID != "" {
			fmt.Fprintf(&text, "Accepted idea: %s · %s\n", direction.IdeaID, model.IdeaCRC32(direction.IdeaID))
		}
		if direction.ErrorReason != "" {
			fmt.Fprintf(&text, "Reason: %s\n", direction.ErrorReason)
		}
	}
	if run.Error != "" {
		label := "Run error"
		if run.RegistrationIdeation() && run.Stage == "queued" {
			label = "Not started"
		} else if ideationHadNoQualifyingDirection(run) {
			label = "Outcome"
		}
		fmt.Fprintf(&text, "\n%s: %s\n", label, run.Error)
	}
	return text.String()
}

func ideationRunStatus(run ideationRunView) string {
	if ideationHadNoQualifyingDirection(run) {
		if run.Stage == "partial" {
			return "Partial result"
		}
		return "No qualifying ideas"
	}
	if run.Stage == "partial" && run.Error != "" {
		return "Partial result with run error"
	}
	return run.Stage
}

func ideationHadNoQualifyingDirection(run ideationRunView) bool {
	if run.FailureKind == model.IdeationNoQualifyingDirection {
		return true
	}
	// Runs saved before the typed outcome used a single-line diagnostic.
	if run.FailureKind != "" || strings.ContainsRune(run.Error, '\n') {
		return false
	}
	return strings.HasPrefix(run.Error, "ideation incomplete: no worthwhile new direction for categories: ") ||
		strings.HasPrefix(run.Error, "ideation incomplete: no new evidence-backed directions; missing categories: ")
}
