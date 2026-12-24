package model

// PatchScopeReport records available links and review questions for a pinned
// candidate. It carries no acceptance decision or coverage score.
type PatchScopeReport struct {
	Status          string           `json:"status"`
	Reason          string           `json:"reason,omitempty"`
	PlanVersion     int              `json:"plan_version"`
	Commit          string           `json:"commit"`
	Base            string           `json:"base,omitempty"`
	CandidateCommit string           `json:"candidate_commit,omitempty"`
	Tree            string           `json:"tree,omitempty"`
	ApprovedHash    string           `json:"approved_document_hash,omitempty"`
	ReviewID        string           `json:"review_id,omitempty"`
	VerificationID  string           `json:"verification_id,omitempty"`
	ApprovedPlan    string           `json:"approved_plan"`
	Review          string           `json:"review"`
	Verification    string           `json:"verification"`
	PatchContract   string           `json:"patch_contract,omitempty"`
	Paths           []PatchScopePath `json:"paths"`
}

type PatchScopePath struct {
	Path      string                `json:"path"`
	Kind      string                `json:"kind"`
	Link      string                `json:"link"`
	Criteria  []PatchScopeCriterion `json:"criteria,omitempty"`
	Questions []string              `json:"questions,omitempty"`
}

type PatchScopeCriterion struct {
	ID       string              `json:"id"`
	Link     string              `json:"link"`
	Judgment string              `json:"reviewer_judgment"`
	Checks   []EvidenceCheckLink `json:"checks,omitempty"`
}
