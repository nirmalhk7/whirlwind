package settingsfile

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"go.yaml.in/yaml/v3"

	"whirlwind/internal/model"
	"whirlwind/internal/policy"
)

func (p projectSetting) hasFlatPolicy() bool {
	return p.Root != "" || p.Allow != "" || p.Block != "" || p.Checks != nil || len(p.VerificationAllowedDomains) > 0
}

func (p projectSetting) validateMapping() error {
	if !filepath.IsAbs(p.Path) || p.ID == "" {
		return errors.New("projects mapping requires an absolute path and id")
	}
	if !p.hasFlatPolicy() {
		if p.Policy == nil {
			return errors.New("projects mapping requires project policy")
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
	hasQlty := false
	for i, command := range p.Checks {
		argv := strings.Fields(command)
		if len(argv) == 0 || strings.ContainsAny(command, "'\"\\`|&;<>\r\n") {
			return projectPolicySetting{}, fmt.Errorf("projects[%q]: check %d must be a whitespace-separated command and arguments", p.Path, i+1)
		}
		check := model.Check{Name: fmt.Sprintf("check-%d", i+1), Command: argv}
		if len(argv) > 1 && filepath.Base(argv[0]) == "qlty" && argv[1] == "check" {
			check.ReportFormat = "sarif"
			hasQlty = true
		}
		rules.Checks = append(rules.Checks, check)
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
