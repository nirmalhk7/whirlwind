package model

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
)

type Direction struct {
	IdeaFields                *IdeaDraft               `json:"idea_fields,omitempty"`
	ExpectedBenefit           string                   `json:"expected_benefit,omitempty"`
	Problem                   string                   `json:"problem,omitempty"`
	Mechanism                 string                   `json:"mechanism,omitempty"`
	ImplementationState       string                   `json:"implementation_state,omitempty"`
	ImplementationExplanation string                   `json:"implementation_explanation,omitempty"`
	ImplementationCitations   []ImplementationCitation `json:"implementation_citations,omitempty"`
	RepositoryRevision        string                   `json:"repository_revision,omitempty"`
	RejectionReason           string                   `json:"rejection_reason,omitempty"`
	DeferralReason            string                   `json:"deferral_reason,omitempty"`
	RevisitReason             string                   `json:"revisit_reason,omitempty"`
	PredecessorID             string                   `json:"predecessor_id,omitempty"`
	Components                []string                 `json:"components,omitempty"`
	RelatedProposalIDs        []string                 `json:"related_proposal_ids,omitempty"`
	ApprovedPlanIDs           []string                 `json:"approved_plan_ids,omitempty"`
	Uncertainty               []string                 `json:"uncertainty,omitempty"`
	EffortEstimate            string                   `json:"effort_estimate,omitempty"`
	ProblemKind               string                   `json:"problem_kind,omitempty"`
	Rank                      int                      `json:"rank,omitempty"`
	Status                    string                   `json:"status,omitempty"`
	TaskID                    string                   `json:"plan_id,omitempty"`
	SourceIssue               *Issue                   `json:"source_issue,omitempty"`
	Fingerprint               string                   `json:"fingerprint,omitempty"`
	Scope                     []string                 `json:"scope,omitempty"`
	Evidence                  []EvidenceRef            `json:"evidence,omitempty"`
	GroupID                   string                   `json:"group_id,omitempty"`
	Category                  string                   `json:"category,omitempty"`
	ID                        string                   `json:"id"`
	ProjectID                 string                   `json:"project_id"`
	Title                     string                   `json:"title"`
	Description               string                   `json:"description"`
	Day                       string                   `json:"day"`
	Selected                  bool                     `json:"selected"`
}

// ImplementationCitation identifies captured current source or a commit in the
// pinned repository history. Quote is prompt-only evidence and is never stored.
type ImplementationCitation struct {
	Kind      string `json:"kind"`
	Ref       string `json:"ref"`
	Revision  string `json:"revision,omitempty"`
	StartLine int    `json:"start_line,omitempty"`
	EndLine   int    `json:"end_line,omitempty"`
	QuoteHash string `json:"quote_hash,omitempty"`
	Quote     string `json:"-"`
}

// UnmarshalJSON keeps exact prompt-only source quotes out of durable records,
// retaining a digest so the pinned source can be checked after a restart.
func (citation *ImplementationCitation) UnmarshalJSON(data []byte) error {
	var raw struct {
		Kind      string `json:"kind"`
		Ref       string `json:"ref"`
		Revision  string `json:"revision"`
		StartLine int    `json:"start_line"`
		EndLine   int    `json:"end_line"`
		QuoteHash string `json:"quote_hash"`
		Quote     string `json:"quote"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	*citation = ImplementationCitation{Kind: raw.Kind, Ref: raw.Ref, Revision: raw.Revision, StartLine: raw.StartLine, EndLine: raw.EndLine, QuoteHash: raw.QuoteHash}
	if raw.Quote != "" {
		digest := sha256.Sum256([]byte(raw.Quote))
		citation.QuoteHash = hex.EncodeToString(digest[:])
	}
	return nil
}

type Handoff struct {
	AutofixProposals  []AutofixHandoff `json:"autofix_proposals,omitempty"`
	Version           int              `json:"version"`
	Worktree          string           `json:"worktree"`
	Branch            string           `json:"branch"`
	Commits           []string         `json:"commits"`
	Checkpoints       []string         `json:"checkpoints"`
	CompletedWork     []string         `json:"completed_work"`
	CompletedCriteria []string         `json:"completed_criteria"`
	FailingTests      []string         `json:"failing_tests"`
	NextAction        string           `json:"next_action"`
}
