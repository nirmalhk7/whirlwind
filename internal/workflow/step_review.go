package workflow

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	ctxengine "whirlwind/internal/context"
	"whirlwind/internal/github"
	"whirlwind/internal/model"
	"whirlwind/internal/store"
	"whirlwind/internal/verification"
	"whirlwind/prompts/agents"
)

type reviewSnapshot struct {
	Commit, Prompt  string
	AdditionalFiles []string
}

type reviewerPreparation struct {
	PlanID       string            `json:"plan_id"`
	PlanVersion  int               `json:"plan_version"`
	DocumentHash string            `json:"document_hash"`
	Base         string            `json:"base"`
	AttemptID    string            `json:"attempt_id"`
	Checklist    []preparationItem `json:"checklist"`
}

type preparationItem struct {
	RequirementID string `json:"requirement_id"`
	Inspection    string `json:"inspection"`
}

func (step *taskStep) review() (bool, error) {
	if err := step.verifyReviewReadiness(); err != nil {
		return step.failedReviewVerification(err)
	}
	review, commit, err := step.performReview()
	if err != nil {
		return true, err
	}
	if err = step.ensureReadOnly(commit); err != nil {
		return true, err
	}
	step.task.ReviewedCommit = commit
	if err = step.saveReview(review); err != nil {
		return true, err
	}
	return false, step.applyReview(review)
}

func (step *taskStep) verifyReviewReadiness() error {
	if err := step.requireTDDEvidence(step.ctx, step.task); err != nil {
		return err
	}
	if err := step.verify(step.ctx, step.project, &step.task); err != nil {
		return err
	}
	if step.task.IdeaID == "" {
		return nil
	}
	tree, err := submissionGitRun(step.ctx, step.task.Worktree, "rev-parse", "--verify", "HEAD^{tree}")
	if err != nil {
		return err
	}
	if step.task.VerifiedQltyTree != tree {
		return step.requireIntegratedQlty(step.ctx, step.project, &step.task)
	}
	return nil
}

func (step *taskStep) failedReviewVerification(err error) (bool, error) {
	if errors.Is(err, store.ErrPersistence) || errors.Is(err, verification.ErrJobSetup) || errors.Is(err, errCodingQlty) && !errors.Is(err, verification.ErrQltyRegression) {
		return true, err
	}
	if !errors.Is(err, errMissingTDDEvidence) {
		if err := scheduleHostCheckRepair(&step.task, err); err != nil {
			return true, err
		}
	}
	step.task.ChecksPassed = false
	step.task.Stage = "repair"
	step.task.Error = err.Error()
	return true, step.Store.Put(step.ctx, "execution_plans", step.task.ID, step.task, step.record.Version)
}

func (step *taskStep) performReview() (model.Review, string, error) {
	snapshot, err := step.reviewSnapshot()
	if err != nil {
		return model.Review{}, "", err
	}
	review, err := step.primaryReview(snapshot.Prompt, snapshot.Commit)
	if err != nil {
		return review, "", err
	}
	if err = step.supplementReview(snapshot.Prompt, snapshot.Commit, &review); err != nil {
		return review, "", err
	}
	if step.task.Plan == nil {
		return model.Review{}, "", errors.New("review requires the frozen approved plan")
	}
	provenance := model.Provenance{Task: step.task.ID, PlanVersion: step.task.PlanVersion, Head: snapshot.Commit, Base: step.task.Base, PolicyHash: step.project.PolicyHash, VerificationID: step.task.VerificationID}
	report, err := EvaluateAdherence(step.task.Plan.Requirements, review.Requirements, provenance, provenance, step.task.ChecksPassed)
	if err != nil {
		return model.Review{}, "", err
	}
	review.Adherence = &report
	var previous model.Review
	_ = json.Unmarshal([]byte(step.latestReview(step.ctx, fmt.Sprintf("%s:%d", step.task.ID, step.task.PlanVersion))), &previous)
	review.Findings = append(review.Findings, additionalFileFindings(snapshot.AdditionalFiles, review.AdditionalFiles, previous.Findings)...)
	review.Findings = MergeFindings(previous.Findings, review.Findings)
	return review, snapshot.Commit, nil
}
func (step *taskStep) reviewSnapshot() (reviewSnapshot, error) {
	commit, err := github.Run(step.ctx, step.task.Worktree, "git", "rev-parse", "HEAD")
	if err != nil {
		return reviewSnapshot{}, err
	}
	if step.task.IdeaID != "" {
		tree, err := submissionGitRun(step.ctx, step.task.Worktree, "rev-parse", "--verify", commit+"^{tree}")
		if err != nil || tree != step.task.VerifiedQltyTree {
			return reviewSnapshot{}, errors.Join(errCodingQlty, errors.New("Reviewer source differs from host-verified Qlty tree"), err)
		}
		if err := step.validateReviewRunnerReport(commit); err != nil {
			return reviewSnapshot{}, err
		}
	}
	previous := step.latestReview(step.ctx, fmt.Sprintf("%s:%d", step.task.ID, step.task.PlanVersion))
	fullDiff := step.task.Base + "..." + commit
	additionalFiles, err := step.reviewAdditionalFiles(fullDiff)
	if err != nil {
		return reviewSnapshot{}, err
	}
	base := fullDiff
	intro := ""
	if prior := step.reusableReview(previous, commit); prior != nil {
		base = prior.Head + ".." + commit
		intro = fmt.Sprintf("Repair delta since review %s at %s. Prior review covers the unchanged source. Review changed code and its interactions against every acceptance criterion; resolve or retain every previous finding. Inspect source or the full base diff whenever needed.\n", prior.ReviewID, prior.Head)
	}
	diff, err := github.Run(step.ctx, step.task.Worktree, "git", "diff", base)
	if err != nil {
		return reviewSnapshot{}, err
	}
	evidence, err := step.reviewExecutionEvidence()
	if err != nil {
		return reviewSnapshot{}, err
	}
	preparation, err := step.approvedReviewerPreparation()
	if err != nil {
		return reviewSnapshot{}, err
	}
	values := map[string]string{"Plan": step.approvedPlanPrompt(), "Requirements": jsonText(step.task.Plan.Requirements), "Previous": previous, "Diff": intro + diff, "Evidence": evidence, "Source": jsonText(step.task.Issue), "AdditionalFiles": jsonText(additionalFiles), "FullDiff": fullDiff}
	prompt, err := agents.Render("review.md", values)
	if err != nil {
		return reviewSnapshot{}, err
	}
	allowance := step.project.Policy.ContextInputTokens
	if allowance <= 0 {
		allowance = ctxengine.DefaultInputAllowance
	}
	// Leave room for role instructions, the handoff, and context pack metadata.
	const contextOverhead = 2048
	if len(diff) > 0 && len(prompt)+len(preparation)+contextOverhead > allowance {
		values["Diff"] = intro + "Read the diff in this read-only worktree before judging the candidate. Run: git diff " + base + "\n"
		prompt, err = agents.Render("review.md", values)
		if err != nil {
			return reviewSnapshot{}, err
		}
	}
	if len(prompt)+len(preparation)+contextOverhead > allowance {
		evidence, err := step.renderReviewEvidence(false)
		if err != nil {
			return reviewSnapshot{}, err
		}
		values["Evidence"] = "Execution logs are retained with the host evidence below. Use run_check for further check output.\n" + evidence
		if previous != "[]" {
			var prior struct {
				Findings []model.Finding `json:"findings"`
			}
			if err := json.Unmarshal([]byte(previous), &prior); err != nil {
				return reviewSnapshot{}, fmt.Errorf("read previous review findings: %w", err)
			}
			values["Previous"] = jsonText(prior)
		}
		if step.task.IdeaID != "" {
			values["Source"] = "The approved idea plan above is the source specification."
		}
		prompt, err = agents.Render("review.md", values)
	}
	return reviewSnapshot{Commit: commit, Prompt: prompt + preparation, AdditionalFiles: additionalFiles}, err
}

func (step *taskStep) approvedPlanPrompt() string {
	plan := step.task.Plan
	if localPlanApproved(step.task) && localPlanHash(plan.Specification) == step.task.PlanDocument.ApprovedHash {
		// The approved Markdown already contains the plan fields. Keep its
		// complete text and let the host validate approval metadata.
		return plan.Specification
	}
	return jsonText(plan)
}

// Older runs can supply a previously published checklist. The frozen requirements
// and candidate evidence are sufficient for new reviews.
func (step *taskStep) approvedReviewerPreparation() (string, error) {
	if step.task.IdeaID == "" {
		return "", nil
	}
	key := fmt.Sprintf("%s:%d", step.task.ID, step.task.PlanVersion)
	row, err := step.Store.Get(step.ctx, "review_preparations", key)
	if errors.Is(err, store.ErrNotFound) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	prepared, err := store.Decode[reviewerPreparation](row)
	if err != nil {
		return "", err
	}
	if prepared.PlanID != step.task.ID || prepared.PlanVersion != step.task.PlanVersion || prepared.DocumentHash != step.task.PlanDocument.ApprovedHash || prepared.Base != step.task.Base {
		return "", store.ErrConflict
	}
	return "\nCompleted Reviewer preparation against approved base (evaluate each checklist item against this immutable candidate and the complete runner report):\n" + jsonText(prepared), nil
}

func (step *taskStep) reusableReview(raw, head string) *model.Provenance {
	p, ok := step.reviewEvidence(raw, head)
	if !ok {
		return nil
	}
	if _, err := github.Run(step.ctx, step.task.Worktree, "git", "merge-base", "--is-ancestor", p.Head, head); err != nil {
		return nil
	}
	return p
}

func (step *taskStep) reviewEvidence(raw, head string) (*model.Provenance, bool) {
	var previous model.Review
	if !decodeReviewProvenance(raw, &previous) {
		return nil, false
	}
	p := previous.Provenance
	if !reviewProvenanceMatches(p, step.task, step.project, head) {
		return nil, false
	}
	record, err := step.Store.Get(step.ctx, "verification", p.VerificationID)
	if err != nil {
		return nil, false
	}
	var evidence struct {
		Stage      string           `json:"stage"`
		Risk       string           `json:"risk"`
		Provenance model.Provenance `json:"provenance"`
	}
	if !reviewEvidenceMatches(record.Data, evidence, p, step.task.Risk) {
		return nil, false
	}
	return p, true
}

func decodeReviewProvenance(raw string, review *model.Review) bool {
	return json.Unmarshal([]byte(raw), review) == nil && review.Provenance != nil
}

func reviewProvenanceMatches(provenance *model.Provenance, task model.ExecutionPlan, project model.Project, head string) bool {
	return provenanceMatchesTask(provenance, task) && provenanceMatchesProject(provenance, project) && provenanceMatchesHead(provenance, head)
}

func provenanceMatchesTask(provenance *model.Provenance, task model.ExecutionPlan) bool {
	return provenance.Task == task.ID && provenance.PlanVersion == task.PlanVersion && provenance.Base == task.Base
}

func provenanceMatchesProject(provenance *model.Provenance, project model.Project) bool {
	return provenance.PolicyHash == project.PolicyHash
}

func provenanceMatchesHead(provenance *model.Provenance, head string) bool {
	return provenance.Head != "" && provenance.Head != head && provenance.ReviewID != "" && provenance.VerificationID != ""
}

func reviewEvidenceMatches(raw []byte, evidence struct {
	Stage      string           `json:"stage"`
	Risk       string           `json:"risk"`
	Provenance model.Provenance `json:"provenance"`
}, provenance *model.Provenance, risk string) bool {
	if json.Unmarshal(raw, &evidence) != nil || evidence.Stage != "complete" || evidence.Risk != risk {
		return false
	}
	return sameEvidenceTask(evidence.Provenance, provenance) && sameEvidenceReview(evidence.Provenance, provenance)
}

func sameEvidenceTask(actual model.Provenance, expected *model.Provenance) bool {
	return actual.Task == expected.Task && actual.PlanVersion == expected.PlanVersion && actual.Base == expected.Base
}

func sameEvidenceReview(actual model.Provenance, expected *model.Provenance) bool {
	return actual.Head == expected.Head && actual.PolicyHash == expected.PolicyHash
}
func (step *taskStep) ensureReadOnly(before string) error {
	after, err := github.Run(step.ctx, step.task.Worktree, "git", "rev-parse", "HEAD")
	if err != nil {
		return err
	}
	if after != before {
		return errors.New("read-only reviewer changed commit")
	}
	dirty, err := github.Run(step.ctx, step.task.Worktree, "git", "status", "--porcelain", "-uall")
	if err != nil {
		return err
	}
	if dirty != "" {
		return errors.New("read-only reviewer changed working tree")
	}
	return nil
}
func (step *taskStep) saveReview(review model.Review) error {
	if review.Adherence == nil || review.Adherence.Total == 0 {
		return errors.New("review is missing computed approved-requirement adherence")
	}
	step.task.ReviewPasses++
	step.task.Score = review.Adherence.Score
	key := fmt.Sprintf("%s:%d:%d", step.task.ID, step.task.PlanVersion, step.task.ReviewPasses)
	step.task.ReviewID = key
	record, err := step.Store.Get(step.ctx, "verification", step.task.VerificationID)
	if err != nil {
		return err
	}
	var v struct {
		Provenance model.Provenance `json:"provenance"`
	}
	if err = json.Unmarshal(record.Data, &v); err != nil {
		return err
	}
	attempts := append([]string{}, v.Provenance.AttemptIDs...)
	for _, id := range step.reviewAttempts {
		if !slices.Contains(attempts, id) {
			attempts = append(attempts, id)
		}
	}
	review.Provenance = &model.Provenance{Task: step.task.ID, PlanVersion: step.task.PlanVersion, Head: step.task.ReviewedCommit, Base: step.task.Base, PolicyHash: step.project.PolicyHash, VerificationID: step.task.VerificationID, ReviewID: key, AttemptIDs: attempts}
	review.Adherence.Provenance = *review.Provenance
	step.pending = append(step.pending, store.Change{Kind: "reviews", ID: key, Value: review})
	for _, finding := range review.Findings {
		key := fmt.Sprintf("%s:%d:%s", step.task.ID, step.task.PlanVersion, finding.ID)
		old, err := step.Store.Get(step.ctx, "findings", key)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return err
		}
		step.pending = append(step.pending, store.Change{Kind: "findings", ID: key, Value: finding, Expected: old.Version})
	}
	return nil
}

func (step *taskStep) applyReview(review model.Review) error {
	accepted := Accepted(review, step.task.ChecksPassed)
	step.observeCandidatePilot(review, accepted)
	if accepted {
		step.task.Handoff.CompletedCriteria = completedRequirementOutcomes(step.task.Plan.Requirements, review.Adherence.Results)
		if step.task.Submission == nil {
			step.task.Stage = "submitting"
			step.task.Handoff.NextAction = "stage accepted work for local finalization"
			return nil
		}
		step.task.Submission.Stage = "verified"
		step.task.Stage = "publishing"
		return nil
	}
	step.recordReviewChangesRequested(review)
	step.task.Stage = "repair"
	step.task.Handoff.NextAction = "correct unresolved review findings"
	// The new review, its progress, and the next stage share one fenced write.
	progress, err := step.collectProgress(step.ctx, &step.task, &review)
	if err != nil {
		return err
	}
	step.pending = append(step.pending, progress)
	return nil
}

func (step *taskStep) recordReviewChangesRequested(review model.Review) {
	details := []string{review.Summary}
	for _, finding := range review.Findings {
		if finding.Blocking && !finding.Resolved {
			details = append(details, finding.Message)
		}
	}
	for _, result := range review.Adherence.Results {
		if result.Status != "pass" && result.Explanation != "" {
			details = append(details, result.ID+": "+result.Explanation)
		}
	}
	notice := model.Notification{
		ID: store.ID(), TaskID: step.task.ID, Role: "review", EvidenceID: step.task.ReviewID,
		Kind: "Changes requested", Message: "Reviewer requested changes from Coder",
		Current: strings.TrimSpace(strings.Join(details, "\n")), NextAction: "Coder will receive this review in Repair",
	}
	step.pending = append(step.pending, store.Change{Kind: "inbox", ID: notice.ID, Value: notice})
}

func criticalApprovalMessage(task model.ExecutionPlan, policyHash string) string {
	return fmt.Sprintf("Approve local finalization only after reviewing candidate %s, plan version %d, review %s, verification %s, and policy %s.", task.ReviewedCommit, task.PlanVersion, task.ReviewID, task.VerificationID, policyHash)
}

func completedRequirementOutcomes(requirements []model.Requirement, results []model.RequirementResult) []string {
	passed := make(map[string]bool, len(results))
	for _, result := range results {
		if result.Status == "pass" {
			passed[result.ID] = true
		}
	}
	completed := make([]string, 0, len(passed))
	for _, requirement := range requirements {
		if passed[requirement.ID] {
			completed = append(completed, requirement.ID+": "+requirement.Outcome)
		}
	}
	return completed
}

func (step *taskStep) notify(kind, message string) {
	value := model.Notification{ID: store.ID(), TaskID: step.task.ID, Kind: kind, Message: message}
	step.pending = append(step.pending, store.Change{Kind: "inbox", ID: value.ID, Value: value})
}
