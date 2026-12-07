package provider

import (
	"whirlwind/internal/execution"
	"whirlwind/internal/model"
)

func (c *Client) executionProfile() (execution.Profile, error) {
	if c.input.Execution != nil {
		return *c.input.Execution, nil
	}
	p, err := execution.ForPolicy(c.input.CWD, c.input.ReadOnly, "", c.input.Policy.Sandbox)
	p.AllowedPaths = append([]string{}, c.input.WorktreeWritePolicy(c.input.Policy, &p).AllowedPaths...)
	return p, err
}

// WorktreeWritePolicy grants native Coder scratch access while the supervisor
// checks the delivered diff against the original project policy.
func (in Input) WorktreeWritePolicy(project model.Policy, profile *execution.Profile) model.Policy {
	// Cherry-pick recovery is authorized only for the conflicted files.
	if in.Role == "code" && in.Purpose != "integration" && !in.ReadOnly &&
		profile != nil && execution.IsNonoLauncher(profile.Launcher) {
		project.AllowedPaths = []string{"**"}
		project.BlockedPaths = nil
	}
	return project
}
