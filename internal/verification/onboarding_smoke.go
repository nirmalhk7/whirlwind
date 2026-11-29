package verification

import (
	"errors"
	"io/fs"
	"slices"
	"strings"

	"whirlwind/internal/policy"
)

const OnboardingSmokePurpose = "onboarding_smoke"
const OnboardingSmokeTimeout = 90

func (m JobManifest) validateOnboardingSmoke() error {
	if m.OfflineDockerImage == "" || m.ProjectID != "" || m.OperationID != "" || m.PlanID != "" || m.PlanHash != "" || m.PlanVersion != 0 ||
		len(m.ConfigurationHash) != 64 || !gitObject.MatchString(m.ConfigurationHash) || m.CandidateCommit != m.BaseCommit || len(m.Commands) != 1 {
		return errors.New("onboarding smoke requires an explicitly approved fingerprint, one source revision, and one offline check")
	}
	c := m.Commands[0]
	if c.Name != "go-test" || c.Mode != "" || c.ReportFormat != "go-test-json" ||
		c.TimeoutSeconds != OnboardingSmokeTimeout || len(c.DependsOn) != 0 || !supportedOnboardingCommand(c.Command) {
		return errors.New("onboarding smoke supports only the bounded built-in Go test command")
	}
	return nil
}

func supportedOnboardingCommand(argv []string) bool {
	expected := policy.OnboardingGoTestCommand()
	if slices.Equal(argv, expected) {
		return true
	}
	if len(argv) != len(expected)+2 || argv[0] != "go" || argv[1] != "-C" || !fs.ValidPath(argv[2]) || argv[2] == "." || strings.ContainsAny(argv[2], "\x00\r\n\\") {
		return false
	}
	return slices.Equal(argv[3:], expected[1:])
}

// OnboardingPassedTests reads the existing verifier's bounded, hashed stream
// before distinguishing a passing test from an empty or skipped suite.
func OnboardingPassedTests(root string, result JobResult) (int, error) {
	stdout, _, err := ReadJobStreams(root, 0)
	if err != nil || result.Truncated || streamHash([]byte(stdout)) != result.StdoutSHA256 {
		return 0, errors.New("verified Go test output is unavailable")
	}
	passed, err := goPassedOutcomes(stdout)
	if err != nil || len(passed) == 0 {
		return 0, errors.New("Go test completed without an explicit passing test")
	}
	return len(passed), nil
}
