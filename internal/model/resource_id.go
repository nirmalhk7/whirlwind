package model

import (
	"regexp"

	"github.com/google/uuid"
)

var projectIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$`)

// ValidProjectID accepts project keys that can also be used as a directory name.
func ValidProjectID(id string) bool {
	return projectIDPattern.MatchString(id)
}

// ProjectID creates a stable identifier from a checkout path or legacy repository key.
func ProjectID(identity string) string {
	return "project_" + uuid.NewSHA1(uuid.NameSpaceURL, []byte(identity)).String()
}

// PlanID preserves the one-plan-per-source claim across concurrent intake polls.
func PlanID(source string) string {
	return "plan_" + uuid.NewSHA1(uuid.NameSpaceURL, []byte("whirlwind:plan:"+source)).String()
}

func NewIdeaID() string { return "idea_" + uuid.NewString() }
func NewPlanID() string { return "plan_" + uuid.NewString() }
