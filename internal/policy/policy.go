package policy

import (
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"whirlwind/internal/model"
)

var verificationDomain = regexp.MustCompile(`(?i)^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?(\.[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?)+$`)

// Validate rejects missing baseline checks, malformed risk rules, negative run budgets, and allowed paths outside the repository.
func Validate(p model.Policy) error {
	if err := validatePolicyLimits(p); err != nil {
		return err
	}
	if len(p.Checks) == 0 || len(p.AllowedPaths) == 0 || len(p.RiskRules) == 0 {
		return errors.New("policy requires checks, allowed_paths and risk_rules")
	}
	if err := model.ValidateChecks(p.Checks); err != nil {
		return err
	}
	if p.CodingHooks != nil {
		if _, err := model.ResolveAgentHooks(*p.CodingHooks); err != nil {
			return fmt.Errorf("coding_hooks: %w", err)
		}
	}
	if err := validateRiskRules(p.RiskRules); err != nil {
		return err
	}
	if err := validateAllowedPaths(p.AllowedPaths); err != nil {
		return err
	}
	for _, blocked := range p.BlockedPaths {
		if _, err := filepath.Match(blocked, "scope-probe"); err != nil || !filepath.IsLocal(blocked) {
			return fmt.Errorf("invalid blocked path pattern %q", blocked)
		}
	}
	return nil
}

func validatePolicyLimits(policy model.Policy) error {
	if len(policy.VerificationAllowedDomains) > 0 && policy.OfflineDockerImage != "" {
		return errors.New("verification_allowed_domains requires native verification")
	}
	for _, domain := range policy.VerificationAllowedDomains {
		if len(domain) > 253 || !verificationDomain.MatchString(domain) {
			return fmt.Errorf("verification_allowed_domains requires explicit hostnames: %q", domain)
		}
	}
	if policy.ContextInputTokens < 0 {
		return errors.New("context_input_tokens must be nonnegative")
	}
	if policy.RunTimeoutSeconds < 0 {
		return errors.New("run_timeout_seconds must be nonnegative")
	}
	return nil
}

// AllowedCommand allows only commands whose argument arrays begin with an explicitly configured prefix.
func AllowedCommand(p model.Policy, args []string) bool {
	for _, prefix := range p.Commands {
		if len(prefix) == 0 || len(args) < len(prefix) {
			continue
		}
		if slices.Equal(args[:len(prefix)], prefix) {
			return true
		}
	}
	return false
}

// Match matches normalized paths using ordinary globs, repository-wide **, or a recursive directory suffix.
func Match(pattern, path string) bool {
	pattern = filepath.ToSlash(pattern)
	path = filepath.ToSlash(path)
	if pattern == "**" {
		return true
	}
	if strings.HasSuffix(pattern, "/**") {
		base := strings.TrimSuffix(pattern, "/**")
		return path == base || strings.HasPrefix(path, base+"/")
	}
	ok, _ := filepath.Match(pattern, path)
	return ok
}

// AllowedPath checks configured path patterns while always denying Git metadata, policy edits, and paths outside the repository.
func AllowedPath(p model.Policy, path string) bool {
	path = filepath.ToSlash(filepath.Clean(path))
	if unsafePath(path) {
		return false
	}
	for _, blocked := range p.BlockedPaths {
		if Match(blocked, path) {
			return false
		}
	}
	for _, a := range p.AllowedPaths {
		if Match(a, path) {
			return true
		}
	}
	return false
}

func validateRiskRules(rules []model.RiskRule) error {
	for _, rule := range rules {
		if err := validateRiskRule(rule); err != nil {
			return err
		}
	}
	return nil
}
func validateRiskRule(r model.RiskRule) error {
	switch r.Level {
	case "low", "medium", "high", "critical":
	default:
		return errors.New("invalid risk level")
	}
	if len(r.Paths) == 0 && len(r.APISymbols) == 0 && len(r.CodeTypes) == 0 {
		return errors.New("risk selector required")
	}
	for _, c := range r.Checks {
		if err := c.ValidatePlaywright(); err != nil {
			return err
		}
		if !slices.Contains([]string{"", "verify", "autofix"}, c.Mode) {
			return errors.New("verification command mode must be verify or autofix")
		}
		if c.FreshnessSeconds < 0 || (c.Reusable && c.FreshnessSeconds == 0) {
			return errors.New("reusable risk checks require positive freshness_seconds")
		}
		if c.Name == "" || len(c.Command) == 0 {
			return errors.New("risk check command required")
		}
	}
	return nil
}

func unsafePath(path string) bool {
	switch path {
	case policyYAML, policyYML, ".git", "..":
		return true
	}
	return !filepath.IsLocal(path) || strings.HasPrefix(path, ".git/")
}

func validateAllowedPaths(paths []string) error {
	for _, a := range paths {
		if !filepath.IsLocal(a) {
			return errors.New("allowed paths must stay inside repository")
		}
	}
	return nil
}
