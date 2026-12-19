package settingsfile

import (
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"

	"go.yaml.in/yaml/v3"

	"whirlwind/internal/model"
	"whirlwind/internal/policy"
)

func (p projectSetting) hasFlatPolicy() bool {
	return p.Root != "" || p.Allow != "" || p.Block != "" || p.Checks != nil || p.PlaywrightChecks != nil || p.PreCoding != nil || p.PostCoding != nil || len(p.VerificationAllowedDomains) > 0
}

func (p projectSetting) validateCodingSkills() error {
	for name, directory := range p.CodingSkills {
		if !validCodingSkill(name, directory) {
			return fmt.Errorf("projects[%q].coding_skills entry %q needs a skill name and an absolute skill directory", p.Path, name)
		}
	}
	return nil
}

func (p projectSetting) validateMapping() error {
	if err := p.validateCodingSkills(); err != nil {
		return err
	}
	if !filepath.IsAbs(p.Path) || p.ID == "" {
		return errors.New("projects mapping requires an absolute path and id")
	}
	if !p.hasFlatPolicy() {
		if p.Policy == nil && p.BaseBranch == "" && len(p.CodingSkills) == 0 {
			return errors.New("projects mapping requires project policy")
		}
		if !model.ValidProjectID(p.ID) {
			return errors.New("project mapping requires a valid id")
		}
		return nil
	}
	if !model.ValidProjectID(p.ID) {
		return errors.New("flat project policy requires a valid id")
	}
	if p.Policy != nil || !filepath.IsAbs(p.Root) {
		return errors.New("flat project policy requires an absolute qlty_root and cannot include a nested policy")
	}
	_, err := p.flatApproval(p.ID)
	return err
}

// Translate operator-authored rules into the same durable policy document
// used by setup, plan approval, and final verification.
func (p projectSetting) flatApproval(id string) (projectPolicySetting, error) {
	rules := model.Policy{
		VerificationAllowedDomains: p.VerificationAllowedDomains,
		AllowedPaths:               []string{p.Allow},
		Quality:                    &model.QualityPolicy{Root: p.Root},
		RiskRules:                  []model.RiskRule{{Level: "medium", Paths: []string{"**"}}},
	}
	if p.Block != "" {
		rules.BlockedPaths = []string{p.Block}
	}
	var err error
	rules.Checks, err = p.flatCommands("check", p.Checks)
	if err != nil {
		return projectPolicySetting{}, err
	}
	for _, check := range p.PlaywrightChecks {
		check.Playwright = true
		rules.Checks = append(rules.Checks, check)
	}
	if len(p.PreCoding)+len(p.PostCoding) > 0 {
		before, err := p.flatCommands("pre_coding", p.PreCoding)
		if err != nil {
			return projectPolicySetting{}, err
		}
		after, err := p.flatCommands("post_coding", p.PostCoding)
		if err != nil {
			return projectPolicySetting{}, err
		}
		rules.CodingHooks = &model.AgentHookChecks{Before: before, After: after}
	}
	hasQlty := false
	for i, check := range rules.Checks {
		if len(check.Command) > 1 && filepath.Base(check.Command[0]) == "qlty" && check.Command[1] == "check" {
			rules.Checks[i].ReportFormat = "sarif"
			hasQlty = true
		}
	}
	if !hasQlty {
		rules.Checks = append([]model.Check{{
			Name: "qlty", Command: []string{"qlty", "check", "--all", "--no-fix", "--no-upgrade-check", "--no-progress", "--sarif"}, ReportFormat: "sarif",
		}}, rules.Checks...)
	}
	content, err := yaml.Marshal(rules)
	if err != nil {
		return projectPolicySetting{}, err
	}
	_, hash, err := policy.ParseManagedPolicy(id, string(content))
	if err != nil {
		return projectPolicySetting{}, fmt.Errorf("projects[%q]: %w", p.Path, err)
	}
	return projectPolicySetting{Content: string(content), ApprovedSHA256: hash}, nil
}

var flatEnvironmentName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

func (p projectSetting) flatCommands(label string, commands []string) ([]model.Check, error) {
	var checks []model.Check
	for i, command := range commands {
		check := model.Check{Name: fmt.Sprintf("%s-%d", label, i+1)}
		argv := strings.Fields(command)
		// Keep the executable as argv[0] so the sandbox can resolve its
		// runtime dependencies and validate the explicit environment separately.
		for len(argv) > 0 {
			name, value, assignment := strings.Cut(argv[0], "=")
			if !assignment || !flatEnvironmentName.MatchString(name) {
				break
			}
			if check.Environment == nil {
				check.Environment = make(map[string]string)
			}
			check.Environment[name] = value
			argv = argv[1:]
		}
		if len(argv) == 0 || strings.ContainsAny(command, "'\"\\`|&;<>\r\n") {
			return nil, fmt.Errorf("projects[%q]: %s %d must be a whitespace-separated command and arguments", p.Path, label, i+1)
		}
		check.Command = argv
		checks = append(checks, check)
	}
	return checks, nil
}
