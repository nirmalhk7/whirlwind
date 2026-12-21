package workflow

import (
	"context"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
	"time"

	"whirlwind/internal/model"
	"whirlwind/internal/store"
	"whirlwind/internal/verification"
)

const (
	pilotCheckKind        = "candidate_pilot_checks"
	pilotObservationsKind = "candidate_pilot_observations"
	pilotCandidateLimit   = 8
	pilotTimeout          = 2 * time.Second
)

type pilotBinding struct {
	PlanID        string `json:"plan_id"`
	Version       int    `json:"plan_version"`
	Document      string `json:"approved_hash"`
	Configuration string `json:"configuration_hash"`
	Policy        string `json:"policy_hash"`
	Base          string `json:"base"`
}

type pilotRevision struct {
	Commit string `json:"commit"`
	Tree   string `json:"tree"`
}

// The case is data only. In particular Input and the expected values never
// become command arguments. The synthetic verifier owns the fixed fixture.
type pilotCase struct {
	ID           string            `json:"id"`
	Requirement  model.Requirement `json:"requirement"`
	Input        string            `json:"input"`
	Expected     string            `json:"expected"`
	ExpectedBase string            `json:"expected_base"`
}

// This seam is wired only by offline tests. Define opts in a single ordinary
// functional bug and receives a copy of the frozen requirements before coding.
// Measure returns an observed value only when the fixture completed normally.
type candidatePilotVerifier interface {
	Define(context.Context, pilotBinding, []model.Requirement) (pilotCase, bool)
	Measure(context.Context, pilotCase, string, pilotRevision) (pilotMeasurement, error)
}

type pilotMeasurement struct {
	CheckHash string        `json:"check_hash"`
	Revision  pilotRevision `json:"revision"`
	Value     string        `json:"value"`
}

type pilotCheckReceipt struct {
	Binding     pilotBinding      `json:"binding"`
	Case        pilotCase         `json:"case"`
	CheckHash   string            `json:"check_hash"`
	Base        pilotRevision     `json:"base"`
	Result      string            `json:"base_result"`
	Measurement *pilotMeasurement `json:"measurement,omitempty"`
}

type pilotObservation struct {
	Revision         pilotRevision     `json:"revision"`
	Verification     string            `json:"verification_id"`
	VerificationHash string            `json:"verification_hash"`
	Review           string            `json:"review_id"`
	ReviewHash       string            `json:"review_hash"`
	Result           string            `json:"result"`
	Measurement      *pilotMeasurement `json:"measurement,omitempty"`
	At               time.Time         `json:"at"`
}

type pilotObservations struct {
	CheckHash  string             `json:"check_hash"`
	Candidates []pilotObservation `json:"candidates"`
	First      *pilotObservation  `json:"first,omitempty"`
}

func candidatePilotBinding(p model.Project, t model.ExecutionPlan) (pilotBinding, bool) {
	if !localPlanApproved(t) || t.Plan == nil || t.Plan.Approval == nil || t.Base == "" ||
		t.Plan.Approval.DocumentHash != t.PlanDocument.ApprovedHash || t.Plan.Approval.PlanVersion != t.PlanVersion ||
		p.PolicyHash == "" || p.PolicyHash != t.PlanDocument.PolicyHash ||
		t.Plan.Approval.ConfigurationHash == "" {
		return pilotBinding{}, false
	}
	return pilotBinding{t.ID, t.PlanVersion, t.PlanDocument.ApprovedHash, t.Plan.Approval.ConfigurationHash, p.PolicyHash, t.Base}, true
}

func pilotKey(t model.ExecutionPlan) string {
	return fmt.Sprintf("%s:%d", t.ID, t.PlanVersion)
}

func resolvePilotRevision(ctx context.Context, worktree, commit string) (pilotRevision, error) {
	exact, err := submissionCommit(ctx, worktree, commit)
	if err != nil || exact != commit {
		return pilotRevision{}, errors.New("pilot requires an exact commit")
	}
	tree, err := submissionGitRun(ctx, worktree, "rev-parse", exact+submissionTree)
	return pilotRevision{Commit: exact, Tree: tree}, err
}

func (e *Engine) freezeCandidatePilot(ctx context.Context, p model.Project, t model.ExecutionPlan) {
	if e.candidatePilot == nil {
		return
	}
	binding, ok := candidatePilotBinding(p, t)
	if !ok {
		return
	}
	key := pilotKey(t)
	if _, err := e.Store.Get(ctx, pilotCheckKind, key); !errors.Is(err, store.ErrNotFound) {
		return
	}
	base, err := resolvePilotRevision(ctx, t.Worktree, t.Base)
	if err != nil {
		return
	}
	// A newly initialized workspace must still be an untouched checkout of base.
	head, err := submissionGitRun(ctx, t.Worktree, "rev-parse", "HEAD")
	if err != nil || head != t.Base {
		return
	}
	dirty, err := submissionGitRun(ctx, t.Worktree, "status", "--porcelain", "-uall")
	if err != nil || dirty != "" {
		return
	}
	pilotCtx, cancel := context.WithTimeout(ctx, pilotTimeout)
	defer cancel()
	check, selected := e.candidatePilot.Define(pilotCtx, binding, slices.Clone(t.Plan.Requirements))
	if !selected || !validPilotCase(check, t.Plan.Requirements) {
		return
	}
	receipt := pilotCheckReceipt{Binding: binding, Case: check, CheckHash: evidenceDigest(check), Base: base}
	receipt.Measurement, receipt.Result = measurePilot(pilotCtx, e.candidatePilot, receipt, base, check.ExpectedBase)
	if receipt.Result == "matched" {
		receipt.Result = "expected_failure"
	}
	if err := e.Store.Put(ctx, pilotCheckKind, key, receipt, 0); err != nil && !errors.Is(err, store.ErrConflict) {
		log.Printf("candidate pilot could not retain base receipt for plan %s", t.ID)
	}
}

func validPilotCase(check pilotCase, requirements []model.Requirement) bool {
	return strings.TrimSpace(check.ID) != "" && len(check.ID) <= 128 &&
		len(check.Input) <= 4096 && len(check.Expected) <= 4096 && len(check.ExpectedBase) <= 4096 &&
		check.Expected != check.ExpectedBase && slices.Contains(requirements, check.Requirement)
}

func measurePilot(ctx context.Context, verifier candidatePilotVerifier, receipt pilotCheckReceipt, revision pilotRevision, expected string) (*pilotMeasurement, string) {
	value, err := verifier.Measure(ctx, receipt.Case, receipt.CheckHash, revision)
	if err != nil || ctx.Err() != nil || len(value.Value) > 4096 {
		return nil, "infrastructure"
	}
	if value.CheckHash != receipt.CheckHash || value.Revision != revision {
		return nil, "binding_mismatch"
	}
	if value.Value != expected {
		return &value, "unexpected_value"
	}
	return &value, "matched"
}

func (step *taskStep) observeCandidatePilot(review model.Review, accepted bool) {
	if step.candidatePilot == nil || step.task.Risk == "critical" {
		return
	}
	ctx := step.ctx
	key := pilotKey(step.task)
	r, err := step.Store.Get(ctx, pilotCheckKind, key)
	if err != nil {
		return
	}
	receipt, err := store.Decode[pilotCheckReceipt](r)
	binding, ok := candidatePilotBinding(step.project, step.task)
	if err != nil || !ok || !qualifiedPilotBase(receipt, binding) {
		return
	}
	candidate, err := step.pilotReviewCandidate(review)
	if err != nil || candidate.Revision.Commit == receipt.Base.Commit {
		return
	}
	step.retainPilotObservation(key, receipt, candidate, accepted)
}

func qualifiedPilotBase(receipt pilotCheckReceipt, binding pilotBinding) bool {
	base := receipt.Measurement
	return receipt.Binding == binding && receipt.CheckHash == evidenceDigest(receipt.Case) &&
		receipt.Base.Commit == binding.Base && receipt.Base.Tree != "" &&
		receipt.Result == "expected_failure" && base != nil && base.CheckHash == receipt.CheckHash &&
		base.Revision == receipt.Base && base.Value == receipt.Case.ExpectedBase && base.Value != receipt.Case.Expected
}

func (step *taskStep) pilotReviewCandidate(review model.Review) (pilotObservation, error) {
	var result pilotObservation
	ctx, task := step.ctx, step.task
	r, err := step.Store.Get(ctx, "verification", task.VerificationID)
	if err != nil {
		return result, err
	}
	type completedVerification struct {
		Stage      string              `json:"stage"`
		Report     verification.Report `json:"report"`
		Provenance model.Provenance    `json:"provenance"`
	}
	evidence, err := store.Decode[completedVerification](r)
	p := evidence.Provenance
	if err != nil || evidence.Stage != "complete" || !evidence.Report.Passed || review.Provenance == nil ||
		!sameEvidenceTask(p, review.Provenance) || !sameEvidenceReview(p, review.Provenance) ||
		p.VerificationID != r.ID {
		return result, errors.New("pilot requires complete verification bound to the accepted review")
	}
	revision, err := resolvePilotRevision(ctx, task.Worktree, p.Head)
	if err != nil {
		return result, err
	}
	return pilotObservation{
		Revision: revision, Verification: r.ID, VerificationHash: evidenceDigest([]byte(r.Data)),
		Review: task.ReviewID, ReviewHash: evidenceDigest(review),
	}, nil
}

func (step *taskStep) retainPilotObservation(key string, receipt pilotCheckReceipt, candidate pilotObservation, accepted bool) {
	ctx := step.ctx
	r, err := step.Store.Get(ctx, pilotObservationsKind, key)
	journal := pilotObservations{CheckHash: receipt.CheckHash}
	if err == nil {
		journal, err = store.Decode[pilotObservations](r)
	} else if errors.Is(err, store.ErrNotFound) {
		err = nil
	}
	if err != nil || journal.CheckHash != receipt.CheckHash || len(journal.Candidates) >= pilotCandidateLimit {
		return
	}
	for _, prior := range journal.Candidates {
		if prior.Revision == candidate.Revision && (!accepted || prior.Result != "review_rejected") {
			return
		}
	}
	candidate.Result = "review_rejected"
	if accepted {
		pilotCtx, cancel := context.WithTimeout(ctx, pilotTimeout)
		defer cancel()
		candidate.Measurement, candidate.Result = measurePilot(pilotCtx, step.candidatePilot, receipt, candidate.Revision, receipt.Case.Expected)
		if candidate.Result == "unexpected_value" && candidate.Measurement.Value == receipt.Case.ExpectedBase {
			candidate.Result = "bug_persists"
		}
	}
	candidate.At = time.Now().UTC()
	journal.Candidates = append(journal.Candidates, candidate)
	if journal.First == nil && candidate.Result == "matched" {
		journal.First = &candidate
	}
	if err := step.Store.Put(ctx, pilotObservationsKind, key, journal, r.Version); err != nil {
		log.Printf("candidate pilot could not retain observation for plan %s", step.task.ID)
	}
}
