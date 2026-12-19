package model

// RoleLesson is a local operator's note linked to one completed agent attempt.
// Its project and role are the scope of the enclosing SQLite record.
type RoleLesson struct {
	AttemptID                  string `json:"attempt_id"`
	PlanID                     string `json:"plan_id,omitempty"`
	PlanVersion                int    `json:"plan_version,omitempty"`
	OperationID                string `json:"operation_id,omitempty"`
	SourcePolicy               string `json:"source_policy,omitempty"`
	SourceCommit               string `json:"source_commit,omitempty"`
	SourceAttemptEvidence      string `json:"source_attempt_evidence,omitempty"`
	SourcePlanEvidence         string `json:"source_plan_evidence,omitempty"`
	SourceVerificationID       string `json:"source_verification_id,omitempty"`
	SourceVerificationEvidence string `json:"source_verification_evidence,omitempty"`
	RecordedAt                 string `json:"recorded_at"`
	Note                       string `json:"note"`
}

const (
	LessonQuarantined = "quarantined"
	LessonDisabled    = "disabled"
	LessonCorrection  = "explicit_correction"
)

// RoleLessonCandidate captures an explicit correction awaiting validation.
type RoleLessonCandidate struct {
	RoleLesson
	State                string               `json:"state"`
	Trigger              string               `json:"trigger"`
	SourceAttemptVersion int                  `json:"source_attempt_version"`
	Validation           *LessonEvidenceCheck `json:"validation,omitempty"`
}

// LessonEvidenceCheck records a provenance check on one snapshot of the evidence.
// Even attributable task verification may be inconclusive about the correction.
type LessonEvidenceCheck struct {
	Status               string `json:"status"`
	Reason               string `json:"reason"`
	SourceAttemptVersion int    `json:"source_attempt_version,omitempty"`
	TaskVersion          int    `json:"task_version,omitempty"`
	VerificationID       string `json:"verification_id,omitempty"`
	VerificationVersion  int    `json:"verification_version,omitempty"`
}
