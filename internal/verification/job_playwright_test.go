package verification

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestVerificationManifestCannotMakePlaywrightFailureAdvisory(t *testing.T) {
	optional := false
	command := JobCommand{Name: "browser", Command: []string{"node", "browser.cjs"}, TimeoutSeconds: 10, Playwright: true, Required: &optional}
	if err := validateJobCommand(command, map[string]bool{}); err == nil {
		t.Fatal("manifest accepted an optional Playwright check")
	}
	ordinary := JobCommand{Name: "advisory", Command: []string{"sh", "-c", "exit 1"}, TimeoutSeconds: 10, Required: &optional}
	if err := validateJobCommand(ordinary, map[string]bool{}); err != nil {
		t.Fatalf("ordinary optional check was rejected: %v", err)
	}
}

func TestApprovedPlaywrightCommandUsesIsolatedRuntimeAndRetainsVerdict(t *testing.T) {
	binary, manifest := parityRunnerFixture(t)
	cache, err := filepath.EvalSymlinks(t.TempDir())
	requireVerificationSuccess(t, err)
	requireVerificationSuccess(t, os.WriteFile(filepath.Join(cache, "browser-marker"), []byte("fixture-browser"), 0600))
	script := `
const assert = require("node:assert/strict");
const fs = require("node:fs");
const http = require("node:http");
assert.equal(fs.readFileSync(process.env.PLAYWRIGHT_BROWSERS_PATH + "/browser-marker", "utf8"), "fixture-browser");
const port = Number(process.env.PORT);
const server = http.createServer((req, res) => res.end("<h1>Future discovery</h1>"));
server.listen(port, process.env.HOST, async () => {
  try {
    const response = await fetch("http://127.0.0.1:" + port);
    const content = await response.text();
    assert.ok(content.includes(process.argv[2]), content);
    process.stdout.write(content);
  } catch (error) {
    console.error(String(error));
    process.exitCode = 1;
  } finally { server.close(); }
});`
	requireVerificationSuccess(t, os.WriteFile(filepath.Join(manifest.Repository, "browser-test.cjs"), []byte(script), 0600))
	nativeDefaultGit(t, manifest.Repository, "add", ".")
	nativeDefaultGit(t, manifest.Repository, "-c", "commit.gpgsign=false", "commit", "-m", "browser scenario")
	manifest.CandidateCommit = nativeDefaultGit(t, manifest.Repository, "rev-parse", "HEAD")
	manifest.CandidateTree = nativeDefaultGit(t, manifest.Repository, "rev-parse", "HEAD^{tree}")

	for _, scenario := range []struct {
		expected string
		status   string
	}{
		{"Future discovery", "pass"},
		{"Missing content", "fail"},
	} {
		t.Run(scenario.status, func(t *testing.T) {
			configured, err := json.Marshal(map[string]any{
				"playwright_browsers_path": cache,
				"commands": []map[string]any{
					{"name": "plain", "command": []string{"/bin/sh", "-c", "test -z \"$PLAYWRIGHT_BROWSERS_PATH\""}, "timeout_seconds": 20},
					{"name": "browser", "command": []string{"node", "browser-test.cjs", scenario.expected}, "timeout_seconds": 20, "playwright": true},
				},
			})
			requireVerificationSuccess(t, err)
			config := manifest
			requireVerificationSuccess(t, json.Unmarshal(configured, &config))
			config.JobID, config.Root = "browser-"+scenario.status, filepath.Join(t.TempDir(), "browser-job")
			report, err := RunLocalJob(t.Context(), binary, config, nil)
			requireVerificationSuccess(t, err)
			if len(report.Results) != 2 || report.Results[0].Status != "pass" || report.Results[1].Status != scenario.status ||
				report.Passed != (scenario.status == "pass") || !report.Results[1].Runtime.CleanupVerified {
				t.Fatalf("unexpected browser gate verdict: %+v", report)
			}
			result, err := ReadJobResultEvidence(config, 1, report.Results[1])
			requireVerificationSuccess(t, err)
			if !strings.Contains(result.Output+result.Diagnostics, "Future discovery") {
				t.Fatalf("missing actual browser check evidence: %+v", result)
			}
		})
	}
}

func TestLivePlaywrightSuiteBlocksDeliveryOnFailedBrowserAssertion(t *testing.T) {
	bundle := os.Getenv("WHIRLWIND_TEST_PLAYWRIGHT_BUNDLE")
	if bundle == "" {
		t.Skip("set WHIRLWIND_TEST_PLAYWRIGHT_BUNDLE to a pinned npm bundle with a matching browsers directory")
	}
	binary, manifest := parityRunnerFixture(t)
	content := map[string]string{
		".gitignore": "/node_modules\n/test-results\n",
		"playwright.config.cjs": `
module.exports = {
  workers: 1,
  use: { baseURL: "http://127.0.0.1:" + process.env.PORT, viewport: { width: 390, height: 844 } },
  webServer: { command: "node web.cjs", url: "http://127.0.0.1:" + process.env.PORT }
};
`,
		"web.cjs": `
require("node:http").createServer((req, res) => {
  res.setHeader("Content-Type", "text/html");
  res.end('<button onclick="document.querySelector(\'h1\').textContent=innerWidth">Reveal</button><h1>Hidden</h1>');
}).listen(Number(process.env.PORT), process.env.HOST);
`,
		"mobile.spec.cjs": `
const { test, expect } = require("@playwright/test");
test("view changes at mobile width", async ({ page }) => {
  await page.goto("/");
  await page.getByRole("button", { name: "Reveal" }).click();
  await expect(page.getByRole("heading")).toHaveText(process.env.EXPECT_WIDTH, { timeout: 1500 });
});
`,
	}
	for _, name := range []string{"package.json", "package-lock.json"} {
		raw, err := os.ReadFile(filepath.Join(bundle, name))
		requireVerificationSuccess(t, err)
		content[name] = string(raw)
	}
	for path, data := range content {
		requireVerificationSuccess(t, os.WriteFile(filepath.Join(manifest.Repository, path), []byte(data), 0600))
	}
	nativeDefaultGit(t, manifest.Repository, "add", ".")
	nativeDefaultGit(t, manifest.Repository, "-c", "commit.gpgsign=false", "commit", "-m", "mobile browser fixture")
	manifest.CandidateCommit = nativeDefaultGit(t, manifest.Repository, "rev-parse", "HEAD")
	manifest.CandidateTree = nativeDefaultGit(t, manifest.Repository, "rev-parse", "HEAD^{tree}")
	seed, err := FreezeNpmDependencies(bundle)
	requireVerificationSuccess(t, err)
	manifest.NpmDependencies = seed
	manifest.PlaywrightBrowsersPath = filepath.Join(seed.Root, "browsers")
	for _, scenario := range []struct {
		expected string
		pass     bool
	}{
		{"390", true},
		{"500", false},
	} {
		t.Run(scenario.expected, func(t *testing.T) {
			job := manifest
			job.Root, job.JobID = filepath.Join(t.TempDir(), "browser-job"), "mobile-"+scenario.expected
			job.Commands = []JobCommand{{Name: "mobile", Playwright: true, Command: []string{"npm", "exec", "--offline", "--", "playwright", "test", "--reporter=junit"}, TimeoutSeconds: 45, Environment: map[string]string{"EXPECT_WIDTH": scenario.expected}}}
			report, err := RunLocalJob(t.Context(), binary, job, nil)
			requireVerificationSuccess(t, err)
			result, err := ReadJobResultEvidence(job, 0, report.Results[0])
			requireVerificationSuccess(t, err)
			if report.Passed != scenario.pass || !strings.Contains(result.Output, "view changes at mobile width") ||
				!result.Runtime.CleanupVerified || (!scenario.pass && !IsStructuredTestFailure(result)) {
				t.Fatalf("browser verdict or assertion evidence is wrong: %+v", result)
			}
		})
	}
}
