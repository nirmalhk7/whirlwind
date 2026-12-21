package workflow

import (
	"errors"
	"fmt"
	"strings"

	"whirlwind/internal/model"
	"whirlwind/internal/provider"
)

func validateReviewOutput(text string) error {
	var review model.Review
	if err := provider.JSON(text, &review); err != nil {
		return fmt.Errorf("review output must be valid Review JSON: %w", err)
	}
	if strings.TrimSpace(review.Summary) == "" {
		return errors.New("review output is missing its summary")
	}
	if err := validateReviewFindings(review.Findings); err != nil {
		return fmt.Errorf("review output has invalid findings: %w", err)
	}
	return validateRequirementJudgments(review.Requirements)
}

func validateRequirementJudgments(requirements []model.RequirementResult) error {
	for _, result := range requirements {
		if strings.TrimSpace(result.ID) == "" || strings.TrimSpace(result.Explanation) == "" {
			return errors.New("review requirement judgment needs an ID and explanation")
		}
		switch result.Status {
		case "pass", "fail", "unverified":
		default:
			return fmt.Errorf("review requirement %s has invalid status %q", result.ID, result.Status)
		}
	}
	return nil
}

func validateReviewerOutput(purpose, text string) error {
	if purpose == findingInspectionPurpose {
		_, err := decodeInspectionResult(text)
		return err
	}
	return validateReviewOutput(text)
}

func decodeInspectionResult(text string) (model.InspectionResult, error) {
	var result model.InspectionResult
	if len(text) > 4096 {
		return result, errors.New("inspection output exceeds the response limit")
	}
	if err := provider.JSON(text, &result); err != nil {
		return result, err
	}
	if result.Disposition != "confirmed" && result.Disposition != "dismissed" {
		return result, errors.New("inspection disposition is invalid")
	}
	if result.Line < 1 || !inspectionTextFits(result.Text, 512) || !inspectionTextFits(result.Summary, 1024) {
		return result, errors.New("inspection requires a file line, its verbatim text and a short summary")
	}
	return result, nil
}

func inspectionTextFits(value string, limit int) bool {
	return len(value) <= limit && strings.TrimSpace(value) != ""
}
