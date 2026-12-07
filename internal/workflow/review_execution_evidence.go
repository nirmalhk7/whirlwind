package workflow

import (
	"encoding/json"
	"fmt"

	"whirlwind/internal/model"
	"whirlwind/internal/store"
	"whirlwind/internal/verification"
)

// Reviewers receive host records, never a coding agent's claim that tests ran.
func (step *taskStep) reviewExecutionEvidence() (string, error) {
	return step.renderReviewEvidence(true)
}

func (step *taskStep) renderReviewEvidence(includeLogs bool) (string, error) {
	record, err := step.Store.Get(step.ctx, "verification", step.task.VerificationID)
	if err != nil {
		return "", err
	}
	var checks struct {
		Provenance model.Provenance    `json:"provenance"`
		Stage      string              `json:"stage"`
		Report     verification.Report `json:"report"`
		Baseline   verification.Report `json:"baseline"`
	}
	if err := json.Unmarshal(record.Data, &checks); err != nil {
		return "", err
	}
	checks.Report = compactReviewReport(checks.Report, includeLogs)
	checks.Baseline = compactReviewReport(checks.Baseline, includeLogs)
	pairs, _, err := step.loadTDDEvidence(step.ctx, step.task)
	if err != nil {
		return "", err
	}
	var phases []map[string]any
	for _, pair := range pairs {
		for _, check := range []tddCheck{pair.red, pair.green} {
			phase, err := step.reviewTDDPhase(check, includeLogs)
			if err != nil {
				return "", err
			}
			phases = append(phases, phase)
		}
	}
	return jsonText(map[string]any{"verification_id": record.ID, "checks": checks, "tdd_phases": phases}), nil
}

func compactReviewReport(report verification.Report, includeLogs bool) verification.Report {
	for i := range report.Results {
		report.Results[i] = compactReviewResult(report.Results[i], includeLogs)
	}
	return report
}

func compactReviewResult(result verification.Result, includeLogs bool) verification.Result {
	if !includeLogs {
		result.Output, result.Diagnostics = "", ""
		result.Error = reviewOutputExcerpt(result.Error)
		return result
	}
	result.Output = reviewOutputExcerpt(result.Output)
	result.Diagnostics = reviewOutputExcerpt(result.Diagnostics)
	return result
}

func reviewOutputExcerpt(output string) string {
	const maximumExcerptBytes = 896
	const marker = "\n[output excerpt; full output retained in host artifact]\n"
	if len(output) <= maximumExcerptBytes {
		return output
	}
	retained := maximumExcerptBytes - len(marker)
	head := retained / 2
	tail := retained - head
	return output[:head] + marker + output[len(output)-tail:]
}

func (step *taskStep) reviewTDDPhase(check tddCheck, includeLogs bool) (map[string]any, error) {
	artifact, output, err := step.Store.Artifact(step.ctx, check.OutputArtifact)
	if err != nil {
		return nil, fmt.Errorf("TDD execution log unavailable: %w", err)
	}
	check.Files = nil
	if check.RawResult != nil {
		result := compactReviewResult(*check.RawResult, includeLogs)
		check.RawResult = &result
	}
	phase := map[string]any{"phase": check, "artifact": artifact}
	if includeLogs {
		phase["output_excerpt"] = reviewOutputExcerpt(store.RedactText(string(output)))
	}
	return phase, nil
}
