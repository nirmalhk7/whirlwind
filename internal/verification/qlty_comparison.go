package verification

import (
	"errors"
	"fmt"

	"whirlwind/internal/model"
)

var ErrQltyRegression = errors.New("new or worsened Qlty finding")

// ValidateQltyScan accepts a completed read-only analysis with or without findings.
func ValidateQltyScan(result Result) error {
	_, err := qltyScanFindings(result)
	return err
}

// CompareQltyScans compares completed scans from the same trusted configuration.
// An analyzer failure takes precedence over findings and cannot authorize review.
func CompareQltyScans(base, candidate Result) error {
	old, err := qltyScanFindings(base)
	if err != nil {
		return fmt.Errorf("unusable Qlty baseline: %w", err)
	}
	current, err := qltyScanFindings(candidate)
	if err != nil {
		return err
	}
	if !sameBaselineCheck(base, candidate) ||
		(base.QualityIdentity != nil || candidate.QualityIdentity != nil) && !model.SameQualityIdentity(base.QualityIdentity, candidate.QualityIdentity) {
		return errors.New("Qlty runtime differs from the baseline")
	}
	baseVersion, err := qltyReportVersion(base.Output)
	if err != nil {
		return err
	}
	candidateVersion, err := qltyReportVersion(candidate.Output)
	if err != nil || baseVersion != candidateVersion {
		return errors.New("Qlty analyzer version differs from the baseline")
	}
	if err := matchBaselineFindings(old, current); err != nil {
		return fmt.Errorf("%w: %s", ErrQltyRegression, err)
	}
	return nil
}

func qltyScanFindings(result Result) ([]baselineFinding, error) {
	if !baselineQlty(result) || !completeQltyProcessEvidence(result) || result.Autofix != nil ||
		(*result.ExitCode != 0 && *result.ExitCode != 1) ||
		(!cleanQltyProcess(result) && (*result.ExitCode != 1 || result.Passed || result.Error != "exit status 1")) {
		return nil, fmt.Errorf("Qlty scan did not complete: %s", result.Error)
	}
	if _, err := qltyReportVersion(result.Output); err != nil {
		return nil, err
	}
	findings, err := baselineSARIF(result.Output)
	if err != nil {
		return nil, err
	}
	if len(findings) == 0 && !cleanQltyProcess(result) {
		return nil, errors.New("Qlty failed without identifiable findings")
	}
	return findings, nil
}
