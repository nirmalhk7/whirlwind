package model

type FlightQuery struct {
	Commit string `json:"commit"`
	Path   string `json:"path"`
	Side   string `json:"side"`
	Line   int    `json:"line"`
	Hunk   bool   `json:"hunk,omitempty"`
}

type FlightTrace struct {
	Status         string              `json:"status"`
	Reason         string              `json:"reason,omitempty"`
	Base           string              `json:"base,omitempty"`
	Commit         string              `json:"commit"`
	PlanID         string              `json:"plan_id"`
	PlanVersion    int                 `json:"plan_version"`
	ApprovedHash   string              `json:"approved_document_hash,omitempty"`
	ReviewedCommit string              `json:"reviewed_commit,omitempty"`
	PolicyHash     string              `json:"policy_hash,omitempty"`
	ReviewID       string              `json:"review_id,omitempty"`
	VerificationID string              `json:"verification_id,omitempty"`
	Path           string              `json:"path"`
	Side           string              `json:"side"`
	Line           int                 `json:"line"`
	Hunk           *FlightHunk         `json:"hunk,omitempty"`
	Associations   []FlightAssociation `json:"associations,omitempty"`
}

type FlightHunk struct {
	OldStart int `json:"old_start"`
	OldCount int `json:"old_count"`
	NewStart int `json:"new_start"`
	NewCount int `json:"new_count"`
}

type FlightAssociation struct {
	RequirementID string        `json:"requirement_id"`
	Judgment      string        `json:"reviewer_judgment"`
	Start         int           `json:"start"`
	End           int           `json:"end"`
	CheckStatus   string        `json:"check_status,omitempty"`
	Checks        []FlightCheck `json:"checks,omitempty"`
}

type FlightCheck struct {
	Name         string `json:"name"`
	Status       string `json:"status"`
	ResultIndex  *int   `json:"result_index,omitempty"`
	FinishedAt   string `json:"finished_at,omitempty"`
	ArtifactID   string `json:"output_artifact_id,omitempty"`
	ArtifactHash string `json:"output_sha256,omitempty"`
	Truncated    bool   `json:"output_truncated,omitempty"`
}
