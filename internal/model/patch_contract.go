package model

// PatchContract declares the optional machine-enforced part of an approved plan.
// Where and unit AllowedPaths supply the positive path permissions.
type PatchContract struct {
	ProtectedPaths []string                `json:"protected_paths,omitempty"`
	Checks         []PatchRequirementCheck `json:"checks,omitempty"`
}

type PatchRequirementCheck struct {
	Requirement string `json:"requirement"`
	Check       string `json:"check"`
}
