package workflow

import (
	"context"
	"errors"
	"slices"

	"whirlwind/internal/model"
	"whirlwind/internal/store"
	"whirlwind/internal/verification"
)

type flightVerification struct {
	PatchReceipt *patchContractReceipt     `json:"patch_contract_receipt,omitempty"`
	AttemptID    string                    `json:"attempt_id"`
	Runner       *verification.JobReport   `json:"runner_report"`
	Stage        string                    `json:"stage"`
	Provenance   model.Provenance          `json:"provenance"`
	Report       verification.Report       `json:"report"`
	Manifest     *verification.JobManifest `json:"runner_manifest"`
}

func (e *Engine) flightVerification(ctx context.Context, receipt model.LocalFinalization) (flightVerification, string, error) {
	v, reason, err := e.flightVerificationRecord(ctx, receipt.VerificationID)
	if err != nil || reason != "" {
		return v, reason, err
	}
	if !flightProvenance(v.Provenance, receipt) || !flightOptionalIdentity(v.Provenance.ReviewID, receipt.ReviewID, false) || !v.matchesRunner(receipt) {
		return v, "verification_provenance_mismatch", nil
	}
	if v.Stage != "complete" || !v.Report.Passed {
		return v, "verification_incomplete", nil
	}
	return v, "", nil
}

func (e *Engine) flightVerificationRecord(ctx context.Context, id string) (flightVerification, string, error) {
	if id == "" {
		return flightVerification{}, "verification_unavailable", nil
	}
	record, err := e.Store.Get(ctx, "verification", id)
	if errors.Is(err, store.ErrNotFound) {
		return flightVerification{}, "verification_unavailable", nil
	}
	if err != nil {
		return flightVerification{}, "", err
	}
	v, err := store.Decode[flightVerification](record)
	return v, "", err
}

func flightProvenance(p model.Provenance, receipt model.LocalFinalization) bool {
	samePlan := p.Task == receipt.PlanID && p.PlanVersion == receipt.PlanVersion
	sameRevision := p.Head == receipt.ReviewedCommit && p.Base == receipt.Base
	sameVerification := p.VerificationID == receipt.VerificationID && p.PolicyHash == receipt.PolicyHash
	return samePlan && sameRevision && sameVerification
}

func (v flightVerification) matchesRunner(receipt model.LocalFinalization) bool {
	m, report := v.Manifest, v.Runner
	if m == nil {
		return report == nil && receipt.Commit == receipt.ReviewedCommit
	}
	if report == nil || m.JobID != receipt.VerificationID {
		return false
	}
	if m.PlanID != receipt.PlanID || m.PlanVersion != receipt.PlanVersion ||
		m.PlanHash != receipt.DocumentHash || m.ConfigurationHash != receipt.ConfigurationHash {
		return false
	}
	if m.CandidateCommit != receipt.ReviewedCommit || m.CandidateTree != receipt.Tree || m.BaseCommit != receipt.Base {
		return false
	}
	required := m.OfflineDockerImage != ""
	return flightOptionalIdentity(m.ProjectID, receipt.ProjectID, required) &&
		flightOptionalIdentity(m.PolicyHash, receipt.PolicyHash, required) &&
		matchesFlightReport(m, report, len(v.Report.Results))
}

func matchesFlightReport(m *verification.JobManifest, report *verification.JobReport, resultCount int) bool {
	if report.ManifestHash != m.Digest() || report.ProjectID != m.ProjectID {
		return false
	}
	if report.PlanID != m.PlanID || report.PlanVersion != m.PlanVersion ||
		report.PlanHash != m.PlanHash || report.ConfigurationHash != m.ConfigurationHash {
		return false
	}
	if report.CandidateCommit != m.CandidateCommit || report.CandidateTree != m.CandidateTree {
		return false
	}
	return len(report.Results) == resultCount && resultCount == len(m.Commands)
}

func flightOptionalIdentity(value, expected string, required bool) bool {
	return value == expected || (value == "" && !required)
}

func (v flightVerification) check(name string) model.FlightCheck {
	result := model.FlightCheck{Name: name, Status: "missing"}
	for index, check := range v.Report.Results {
		if check.Name != name {
			continue
		}
		if result.ResultIndex != nil {
			return model.FlightCheck{Name: name, Status: "ambiguous"}
		}
		result.ResultIndex = &index
		switch {
		case check.ReusedFrom != "":
			result.Status = "reused"
		case !v.matchesRunnerResult(index, check):
			result.Status = "stale"
		case flightPassed(check) && v.runnerPassed(index):
			result.Status = "passed"
		default:
			result.Status = "not_passed"
		}
		result.FinishedAt = check.FinishedAt
	}
	return result
}

func flightPassed(check verification.Result) bool {
	if !check.Passed || check.ExitCode == nil || *check.ExitCode != 0 {
		return false
	}
	return check.Error == "" && len(check.Command) != 0
}

func (v flightVerification) matchesRunnerResult(index int, check verification.Result) bool {
	if v.Manifest == nil {
		return true
	}
	raw, command := v.Runner.Results[index], v.Manifest.Commands[index]
	if raw.Name != check.Name || raw.Name != command.Name ||
		!slices.Equal(raw.Command, check.Command) || !slices.Equal(raw.Command, command.Command) {
		return false
	}
	if raw.ManifestHash != v.Runner.ManifestHash || raw.ConfigurationHash != v.Manifest.ConfigurationHash {
		return false
	}
	return raw.CandidateCommit == v.Manifest.CandidateCommit && raw.CandidateTree == v.Manifest.CandidateTree &&
		raw.FinishedAt == check.FinishedAt
}

func (v flightVerification) runnerPassed(index int) bool {
	if v.Runner == nil {
		return true
	}
	raw := v.Runner.Results[index]
	return raw.Status == "pass" && flightPassed(raw.Result) && raw.Runtime.CleanupVerified
}
