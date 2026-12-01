package workflow

import (
	"context"
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"
	"unicode/utf8"

	"whirlwind/internal/model"
	"whirlwind/internal/store"
	"whirlwind/internal/verification"
)

const maxFlightAssociations = 64
const maxFlightChecks = 24

// TraceDelivery joins immutable evidence by commit and record identity. It can
// inspect a completed delivery after the checkout or the project policy moves.
func (e *Engine) TraceDelivery(ctx context.Context, planID string, version int, query model.FlightQuery) (model.FlightTrace, error) {
	result := model.FlightTrace{PlanID: planID, PlanVersion: version, Commit: query.Commit, Path: query.Path, Side: query.Side, Line: query.Line}
	if planID == "" || len(planID) > 128 || version < 1 || !flightObjectID(query.Commit) ||
		!flightPath(query.Path) || (query.Side != "old" && query.Side != "new") || query.Line < 1 {
		return result, errors.New("trace requires a plan ID, plan version, full commit ID, relative file path, side and positive line")
	}
	receipt, err := e.flightDelivery(ctx, planID, version)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return missingFlight(result, "delivery_unavailable"), nil
	case err != nil:
		return result, err
	case receipt.PlanID != planID || receipt.PlanVersion != version || receipt.Commit != query.Commit:
		return missingFlight(result, "delivery_commit_mismatch"), nil
	}
	if receipt.ReviewID == "" || receipt.VerificationID == "" || receipt.PolicyHash == "" ||
		!flightObjectID(receipt.Base) || !flightObjectID(receipt.Tree) || !flightObjectID(receipt.ReviewedCommit) {
		return missingFlight(result, "delivery_provenance_unavailable"), nil
	}
	result.Base, result.ReviewedCommit = receipt.Base, receipt.ReviewedCommit
	result.PolicyHash, result.ReviewID, result.VerificationID = receipt.PolicyHash, receipt.ReviewID, receipt.VerificationID
	hunk, found, err := e.locateFlightHunk(ctx, receipt, query)
	if err != nil {
		return result, err
	}
	if !found {
		return missingFlight(result, "git_snapshot_unavailable"), nil
	}
	if hunk == nil {
		return missingFlight(result, "no_changed_text_line"), nil
	}
	result.Hunk = hunk
	review, verification, reason, err := e.flightEvidence(ctx, receipt)
	if err != nil {
		return result, err
	}
	if reason != "" {
		return missingFlight(result, reason), nil
	}
	result.ApprovedHash = receipt.DocumentHash
	result = mapFlight(result, query, review, verification)
	e.attachFlightArtifacts(ctx, &result, verification)
	return result, nil
}

func (e *Engine) locateFlightHunk(ctx context.Context, receipt model.LocalFinalization, query model.FlightQuery) (*model.FlightHunk, bool, error) {
	if receipt.Worktree != "" {
		hunk, err := findFlightHunk(ctx, receipt.Worktree, receipt, query)
		if err == nil {
			return hunk, true, nil
		}
	}
	projectRecord, err := e.Store.Get(ctx, "projects", receipt.ProjectID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	project, err := store.Decode[model.Project](projectRecord)
	if err != nil || project.Path == "" || project.Path == receipt.Worktree {
		return nil, false, err
	}
	hunk, err := findFlightHunk(ctx, project.Path, receipt, query)
	return hunk, err == nil, nil
}

func flightPath(file string) bool {
	return len(file) <= 4096 && utf8.ValidString(file) && !strings.ContainsRune(file, 0) &&
		file != "" && file != "." && file != ".." && !strings.HasPrefix(file, "../") && !path.IsAbs(file) && path.Clean(file) == file
}

func missingFlight(result model.FlightTrace, reason string) model.FlightTrace {
	result.Status, result.Reason = "missing", reason
	return result
}

func (e *Engine) flightDelivery(ctx context.Context, id string, version int) (model.LocalFinalization, error) {
	record, err := e.Store.Get(ctx, "finalizations", fmt.Sprintf("%s:%d", id, version))
	if err == nil {
		return store.Decode[model.LocalFinalization](record)
	}
	if !errors.Is(err, store.ErrNotFound) {
		return model.LocalFinalization{}, err
	}
	record, err = e.Store.Get(ctx, "execution_plans", id)
	if err != nil {
		return model.LocalFinalization{}, err
	}
	task, err := store.Decode[model.ExecutionPlan](record)
	if err != nil {
		return model.LocalFinalization{}, err
	}
	// Legacy local promotion keeps the reviewed commit and has no scoped receipt.
	d := task.Delivery
	if task.IdeaID != "" || task.PlanVersion != version || task.PlanDocument == nil || d == nil ||
		d.Stage != "complete" || d.PlanVersion != version || d.ReviewedCommit != task.ReviewedCommit ||
		d.Base != task.Base || d.ReviewID != task.ReviewID || d.VerificationID != task.VerificationID {
		return model.LocalFinalization{}, store.ErrNotFound
	}
	return finalizationIntent(task), nil
}

type flightVerification struct {
	AttemptID  string                    `json:"attempt_id"`
	Runner     *verification.JobReport   `json:"runner_report"`
	Stage      string                    `json:"stage"`
	Provenance model.Provenance          `json:"provenance"`
	Report     verification.Report       `json:"report"`
	Manifest   *verification.JobManifest `json:"runner_manifest"`
}

func (e *Engine) flightEvidence(ctx context.Context, receipt model.LocalFinalization) (model.Adherence, flightVerification, string, error) {
	plan, reason, err := e.flightApprovedPlan(ctx, receipt)
	if err != nil || reason != "" {
		return model.Adherence{}, flightVerification{}, reason, err
	}
	return e.flightReview(ctx, receipt, plan.Requirements)
}

func (e *Engine) flightApprovedPlan(ctx context.Context, receipt model.LocalFinalization) (model.PlanSpecification, string, error) {
	planRecord, err := e.Store.Get(ctx, "plan_versions", fmt.Sprintf("%s:%d", receipt.PlanID, receipt.PlanVersion))
	if errors.Is(err, store.ErrNotFound) {
		return model.PlanSpecification{}, "approved_plan_unavailable", nil
	}
	if err != nil {
		return model.PlanSpecification{}, "", err
	}
	plan, err := store.Decode[model.PlanSpecification](planRecord)
	if err != nil {
		return model.PlanSpecification{}, "", err
	}
	approval := plan.Approval
	if approval == nil || receipt.DocumentHash == "" || receipt.ConfigurationHash == "" || approval.DocumentHash != receipt.DocumentHash ||
		approval.PlanVersion != receipt.PlanVersion || approval.ConfigurationHash != receipt.ConfigurationHash ||
		localPlanHash(plan.Specification) != receipt.DocumentHash {
		return model.PlanSpecification{}, "approved_plan_mismatch", nil
	}
	return plan, "", nil
}

func (e *Engine) flightReviewRecord(ctx context.Context, receipt model.LocalFinalization) (model.Review, string, error) {
	reviewRecord, err := e.Store.Get(ctx, "reviews", receipt.ReviewID)
	if errors.Is(err, store.ErrNotFound) {
		return model.Review{}, "review_unavailable", nil
	}
	if err != nil {
		return model.Review{}, "", err
	}
	review, err := store.Decode[model.Review](reviewRecord)
	if err != nil {
		return model.Review{}, "", err
	}
	if review.Provenance == nil || !flightProvenance(*review.Provenance, receipt) || review.Provenance.ReviewID != receipt.ReviewID {
		return model.Review{}, "review_provenance_mismatch", nil
	}
	return review, "", nil
}

func (e *Engine) flightReview(ctx context.Context, receipt model.LocalFinalization, requirements []model.Requirement) (model.Adherence, flightVerification, string, error) {
	review, reason, err := e.flightReviewRecord(ctx, receipt)
	if err != nil || reason != "" {
		return model.Adherence{}, flightVerification{}, reason, err
	}
	v, reason, err := e.flightVerification(ctx, receipt)
	if err != nil || reason != "" {
		return model.Adherence{}, flightVerification{}, reason, err
	}
	adherence, err := EvaluateAdherence(requirements, review.Requirements, *review.Provenance, v.Provenance, true)
	if err != nil || !Accepted(model.Review{Adherence: &adherence, Findings: review.Findings}, true) {
		return model.Adherence{}, flightVerification{}, "accepted_review_unavailable", nil
	}
	return adherence, v, "", nil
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
	return p.Task == receipt.PlanID && p.PlanVersion == receipt.PlanVersion && p.Head == receipt.ReviewedCommit &&
		p.Base == receipt.Base && p.VerificationID == receipt.VerificationID && p.PolicyHash == receipt.PolicyHash
}

func (v flightVerification) matchesRunner(receipt model.LocalFinalization) bool {
	m, report := v.Manifest, v.Runner
	if m == nil {
		return report == nil && receipt.Commit == receipt.ReviewedCommit
	}
	if report == nil || m.JobID != receipt.VerificationID || m.PlanID != receipt.PlanID ||
		m.PlanVersion != receipt.PlanVersion || m.PlanHash != receipt.DocumentHash ||
		m.ConfigurationHash != receipt.ConfigurationHash || m.CandidateCommit != receipt.ReviewedCommit ||
		m.CandidateTree != receipt.Tree || m.BaseCommit != receipt.Base {
		return false
	}
	if !flightOptionalIdentity(m.ProjectID, receipt.ProjectID, m.OfflineDockerImage != "") ||
		!flightOptionalIdentity(m.PolicyHash, receipt.PolicyHash, m.OfflineDockerImage != "") {
		return false
	}
	return report.ManifestHash == m.Digest() && report.ProjectID == m.ProjectID && report.PlanID == m.PlanID &&
		report.PlanVersion == m.PlanVersion && report.PlanHash == m.PlanHash && report.ConfigurationHash == m.ConfigurationHash &&
		report.CandidateCommit == m.CandidateCommit && report.CandidateTree == m.CandidateTree &&
		len(report.Results) == len(v.Report.Results) && len(report.Results) == len(m.Commands)
}

func flightOptionalIdentity(value, expected string, required bool) bool {
	return value == expected || (value == "" && !required)
}

func mapFlight(result model.FlightTrace, query model.FlightQuery, review model.Adherence, evidence flightVerification) model.FlightTrace {
	hunkStart, count := flightHunkRange(*result.Hunk, query.Side)
	hunkEnd := hunkStart + count - 1
	start, end := query.Line, query.Line
	if query.Hunk {
		start, end = hunkStart, hunkEnd
	}
	result.Status = "mapped"
	var requirement string
	for _, feedback := range review.Results {
		for _, trace := range feedback.Trace {
			if trace.Path != query.Path || trace.Side != query.Side || trace.Start < hunkStart || trace.End > hunkEnd ||
				trace.Start > trace.End || trace.Start > end || trace.End < start {
				continue
			}
			if len(result.Associations) == maxFlightAssociations || len(trace.Checks) > maxFlightChecks {
				result.Associations = nil
				result.Status, result.Reason = "ambiguous", "association_limit"
				return result
			}
			if requirement != "" && requirement != feedback.ID {
				result.Status, result.Reason = "ambiguous", "multiple_requirements"
			}
			requirement = feedback.ID
			association := flightAssociation(feedback, trace, evidence)
			result.Associations = append(result.Associations, association)
		}
	}
	if len(result.Associations) == 0 {
		return missingFlight(result, "no_explicit_association")
	}
	if result.Status == "mapped" && !flightRangeCovered(result.Associations, start, end) {
		result.Status, result.Reason = "partial", "unmapped_hunk_lines"
	}
	return result
}

func flightRangeCovered(associations []model.FlightAssociation, start, end int) bool {
	ordered := slices.Clone(associations)
	slices.SortFunc(ordered, func(a, b model.FlightAssociation) int { return a.Start - b.Start })
	for _, association := range ordered {
		if association.Start > start {
			return false
		}
		if association.End >= end {
			return true
		}
		start = max(start, association.End+1)
	}
	return false
}

func flightAssociation(feedback model.RequirementResult, trace model.RequirementTrace, evidence flightVerification) model.FlightAssociation {
	association := model.FlightAssociation{RequirementID: feedback.ID, Judgment: feedback.Status, Start: trace.Start, End: trace.End}
	seen := make(map[string]bool, len(trace.Checks))
	for _, check := range trace.Checks {
		if check != "" && !seen[check] {
			seen[check] = true
			association.Checks = append(association.Checks, evidence.check(check))
		}
	}
	if len(association.Checks) == 0 {
		association.CheckStatus = "missing"
	}
	return association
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
	return check.Passed && check.ExitCode != nil && *check.ExitCode == 0 && check.Error == "" && len(check.Command) != 0
}

func (v flightVerification) matchesRunnerResult(index int, check verification.Result) bool {
	if v.Manifest == nil {
		return true
	}
	raw, command := v.Runner.Results[index], v.Manifest.Commands[index]
	return raw.Name == check.Name && raw.Name == command.Name &&
		slices.Equal(raw.Command, check.Command) && slices.Equal(raw.Command, command.Command) &&
		raw.ManifestHash == v.Runner.ManifestHash && raw.CandidateCommit == v.Manifest.CandidateCommit &&
		raw.CandidateTree == v.Manifest.CandidateTree && raw.ConfigurationHash == v.Manifest.ConfigurationHash &&
		raw.FinishedAt == check.FinishedAt
}

func (v flightVerification) runnerPassed(index int) bool {
	if v.Runner == nil {
		return true
	}
	raw := v.Runner.Results[index]
	return raw.Status == "pass" && flightPassed(raw.Result) && raw.Runtime.CleanupVerified
}

func (e *Engine) attachFlightArtifacts(ctx context.Context, trace *model.FlightTrace, v flightVerification) {
	for i := range trace.Associations {
		for j := range trace.Associations[i].Checks {
			check := &trace.Associations[i].Checks[j]
			if check.Status != "passed" || check.ResultIndex == nil {
				continue
			}
			artifact, err := e.flightArtifact(ctx, trace.VerificationID, v, *check)
			if err == nil {
				check.ArtifactID, check.ArtifactHash, check.Truncated = artifact.ID, artifact.SHA256, artifact.Truncated
			}
		}
	}
}

func (e *Engine) flightArtifact(ctx context.Context, verificationID string, v flightVerification, check model.FlightCheck) (model.Artifact, error) {
	if check.ResultIndex == nil {
		return model.Artifact{}, store.ErrNotFound
	}
	result := v.Report.Results[*check.ResultIndex]
	if result.OutputArtifact == "" {
		return model.Artifact{}, store.ErrNotFound
	}
	artifact, err := e.Store.ArtifactMetadata(ctx, result.OutputArtifact)
	if err != nil {
		return model.Artifact{}, err
	}
	owner, id := "verification", verificationID
	if v.AttemptID != "" {
		owner, id = "sessions", v.AttemptID
	}
	if artifact.OwnerKind != owner || artifact.AttemptID != id || artifact.Kind != "check:"+check.Name {
		return model.Artifact{}, errors.New("artifact provenance mismatch")
	}
	return artifact, nil
}
