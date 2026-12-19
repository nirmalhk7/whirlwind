package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"whirlwind/internal/github"
	"whirlwind/internal/httpapi"
	"whirlwind/internal/model"
	"whirlwind/internal/store"
	"whirlwind/internal/testutil/openshell"
	"whirlwind/internal/workflow"
)

func onboardingReply(repositoryRevision string) string {
	type evidence struct {
		Kind     string `json:"kind"`
		Ref      string `json:"ref"`
		Revision string `json:"revision"`
	}
	type citation struct {
		Kind      string `json:"kind"`
		Ref       string `json:"ref"`
		Revision  string `json:"revision"`
		StartLine int    `json:"start_line"`
		EndLine   int    `json:"end_line"`
		Quote     string `json:"quote"`
	}
	type proposal struct {
		Direction                 string     `json:"direction"`
		What                      string     `json:"what"`
		Why                       string     `json:"why"`
		Where                     string     `json:"where"`
		HowItHelps                string     `json:"how_it_helps"`
		Mechanism                 string     `json:"mechanism"`
		Components                []string   `json:"components"`
		Scope                     []string   `json:"scope"`
		Evidence                  []evidence `json:"evidence"`
		RepositoryRevision        string     `json:"repository_revision"`
		ExpectedBenefit           string     `json:"expected_benefit"`
		EffortEstimate            string     `json:"effort_estimate"`
		Uncertainty               []string   `json:"uncertainty"`
		ProblemKind               string     `json:"problem_kind"`
		ImplementationState       string     `json:"implementation_state"`
		ImplementationExplanation string     `json:"implementation_explanation"`
		ImplementationCitations   []citation `json:"implementation_citations"`
	}

	const quote = "func main() {}"
	proposals := []proposal{
		{Direction: "expand", What: "Add a clear startup result", Why: "The entry point has no explicit user-facing startup result.", Where: "main.go", HowItHelps: "Give callers a clear signal that the command started successfully.", Mechanism: "Return a bounded startup status from the command entry point.", Components: []string{"main.go"}, Scope: []string{"main.go"}, Evidence: []evidence{{Kind: "code", Ref: "main.go", Revision: repositoryRevision}}, RepositoryRevision: repositoryRevision, ExpectedBenefit: "Make command startup easier to observe.", EffortEstimate: "Small", Uncertainty: []string{"Confirm the desired output with CLI users."}, ProblemKind: "opportunity", ImplementationState: "not_established", ImplementationExplanation: "The complete captured entry point contains no startup status behavior.", ImplementationCitations: []citation{{Kind: "code", Ref: "main.go", Revision: repositoryRevision, StartLine: 2, EndLine: 2, Quote: quote}}},
		{Direction: "optimize", What: "Avoid redundant entry point setup", Why: "The entry point currently has no explicit reusable setup path.", Where: "main.go", HowItHelps: "Keep startup work focused as command initialization grows.", Mechanism: "Group startup initialization behind one call from the entry point.", Components: []string{"main.go"}, Scope: []string{"main.go"}, Evidence: []evidence{{Kind: "code", Ref: "main.go", Revision: repositoryRevision}}, RepositoryRevision: repositoryRevision, ExpectedBenefit: "Reduce repeated startup work.", EffortEstimate: "Small", Uncertainty: []string{"Measure startup work before changing initialization."}, ProblemKind: "opportunity", ImplementationState: "not_established", ImplementationExplanation: "The complete captured entry point contains no reusable initialization path.", ImplementationCitations: []citation{{Kind: "code", Ref: "main.go", Revision: repositoryRevision, StartLine: 2, EndLine: 2, Quote: quote}}},
		{Direction: "harden", What: "Handle startup failures explicitly", Why: "The entry point has no visible startup failure handling.", Where: "main.go", HowItHelps: "Make startup errors actionable for command users.", Mechanism: "Check initialization errors and return a concise failure status.", Components: []string{"main.go"}, Scope: []string{"main.go"}, Evidence: []evidence{{Kind: "code", Ref: "main.go", Revision: repositoryRevision}}, RepositoryRevision: repositoryRevision, ExpectedBenefit: "Make startup failures easier to diagnose.", EffortEstimate: "Small", Uncertainty: []string{"Identify initialization failures that need user-facing detail."}, ProblemKind: "opportunity", ImplementationState: "not_established", ImplementationExplanation: "The complete captured entry point contains no startup error handling behavior.", ImplementationCitations: []citation{{Kind: "code", Ref: "main.go", Revision: repositoryRevision, StartLine: 2, EndLine: 2, Quote: quote}}},
		{Direction: "simplify", What: "Keep startup delegation explicit", Why: "The entry point is the only visible boundary for command startup.", Where: "main.go", HowItHelps: "Keep command startup behavior easy to follow.", Mechanism: "Use one named startup function as the entry point's sole delegation.", Components: []string{"main.go"}, Scope: []string{"main.go"}, Evidence: []evidence{{Kind: "code", Ref: "main.go", Revision: repositoryRevision}}, RepositoryRevision: repositoryRevision, ExpectedBenefit: "Make startup flow easier to maintain.", EffortEstimate: "Small", Uncertainty: []string{"Review the complete command flow before consolidating it."}, ProblemKind: "opportunity", ImplementationState: "not_established", ImplementationExplanation: "The complete captured entry point contains no named startup delegation.", ImplementationCitations: []citation{{Kind: "code", Ref: "main.go", Revision: repositoryRevision, StartLine: 2, EndLine: 2, Quote: quote}}},
	}
	encoded, err := json.Marshal(proposals)
	if err != nil {
		panic(err)
	}
	if len(encoded) > 4096 {
		panic("onboarding fixture reply exceeds provider output limit")
	}
	return string(encoded)
}

func onboardingRepositoryRevision(t *testing.T, repo string) string {
	t.Helper()
	output, err := exec.Command("git", "-C", repo, "rev-parse", "HEAD").Output()
	if err != nil {
		t.Fatalf("read onboarding fixture revision: %v", err)
	}
	return strings.TrimSpace(string(output))
}

const (
	onboardingPolicyYAML    = ".whirlwind.yaml"
	onboardingPolicyYML     = ".whirlwind.yml"
	onboardingGitName       = "user.name=Fixture"
	onboardingGitEmail      = "user.email=fixture@localhost"
	onboardingGitSigning    = "commit.gpgsign=false"
	onboardingProvidersPath = "/providers"
	onboardingProjectsPath  = "/projects"
	onboardingSessionID     = "onboarding-session"
	onboardingTurnID        = "onboarding-turn"
	onboardingModelID       = "onboarding-test-model"
	onboardingProjectName   = "New project"
	onboardingUserFile      = "user.txt"
	onboardingBinaryFlag    = "--binary"
	onboardingCachedFlag    = "--cached"
	onboardingRevParse      = "rev-parse"
)

type onboardingFixture struct {
	server *httpapi.Server
	repo   string
	ctx    context.Context
}

// Keeps Git, SQLite, HTTP handlers, routing, and ProcessAdapter real; substitutes remote services only.
func newOnboardingFixture(t *testing.T, preferred string) onboardingFixture {
	t.Helper()
	ctx, finishSetup := context.WithTimeout(t.Context(), time.Minute)
	defer finishSetup()
	root := t.TempDir()
	repo := filepath.Join(root, "repo")
	mustSeedTerminal(t, os.Mkdir(repo, 0700))
	realGit, err := exec.LookPath("git")
	mustSeedTerminal(t, err)
	git := func(args ...string) {
		t.Helper()
		cmd := exec.CommandContext(ctx, realGit, args...)
		cmd.Dir = repo
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("prepare onboarding Git fixture (%v): %v: %s", args, err, out)
		}
	}
	git("init", "-b", "main")
	git("config", "user.name", "Fixture")
	git("config", "user.email", "fixture@localhost")
	git("config", "commit.gpgsign", "false")
	git("config", "core.hooksPath", ".git/hooks")
	policy := "checks:\n  - name: tests\n    command: [go, test, ./...]\nallowed_paths: ['**']\nrisk_rules:\n  - level: low\n    paths: ['**']\nproviders: [" + preferred + "]\n"
	writeFixtureFile(t, filepath.Join(repo, onboardingPolicyYAML), policy, 0600)
	writeFixtureFile(t, filepath.Join(repo, "main.go"), "package main\nfunc main() {}\n", 0600)
	git("add", ".")
	git("-c", onboardingGitName, "-c", onboardingGitEmail, "-c", onboardingGitSigning, "commit", "-m", "Fixture")
	git("remote", "add", "origin", "https://github.com/whirlwind-fixture/demo")
	remote := filepath.Join(root, "remote.git")
	git("clone", "--bare", repo, remote)
	bin := filepath.Join(root, "bin")
	mustSeedTerminal(t, os.Mkdir(bin, 0700))
	// Redirect only remote fetch to local bare fixture. Every other Git operation is unchanged.
	writeFixtureFile(t, filepath.Join(bin, "git"), "#!/bin/sh\nif [ \"$1\" = fetch ]; then exec "+quoteFixtureShell(realGit)+" fetch --no-tags "+quoteFixtureShell(remote)+" main:refs/remotes/origin/main; fi\nexec "+quoteFixtureShell(realGit)+" \"$@\"\n", 0700)
	writeFixtureFile(t, filepath.Join(bin, "gh"), `#!/bin/sh
case "$1 $2" in
  'auth status') exit 0 ;;
  'repo view')
    for arg in "$@"; do
      if [ "$arg" = defaultBranchRef ]; then printf 'main\n'; exit 0; fi
    done
    printf '{"nameWithOwner":"whirlwind-fixture/demo"}\n' ;;
  'issue list') printf '[]\n' ;;
  'api graphql') printf '{"data":{"repository":{"discussions":{"nodes":[]}}}}\n' ;;
  *) printf 'unexpected external command\n' >&2; exit 1 ;;
esac
`, 0700)
	writeFixtureFile(t, filepath.Join(bin, "qlty"), "#!/bin/sh\nif [ \"$*\" = 'config validate --no-upgrade-check' ]; then [ -s .qlty/qlty.toml ]; exit $?; fi\n[ \"$*\" = 'init --yes --no-upgrade-check' ] || exit 2\nmkdir -p .qlty\nprintf 'config_version = \"0\"\\n' > .qlty/qlty.toml\n", 0700)
	writeFixtureFile(t, filepath.Join(bin, "codegraph"), "#!/bin/sh\n[ \"$*\" = init ] || exit 2\nmkdir -p .codegraph\nprintf 'fixture index\\n' > .codegraph/codegraph.db\n", 0700)
	exe, err := os.Executable()
	mustSeedTerminal(t, err)
	writeFixtureFile(t, filepath.Join(bin, "codex"), "#!/bin/sh\nexec "+quoteFixtureShell(exe)+" -test.run=^TestOnboardingAgentHelper$ -- codex\n", 0700)
	parentPath := os.Getenv("PATH")
	t.Setenv("PATH", bin+string(os.PathListSeparator)+parentPath)
	s, err := store.Open(filepath.Join(root, "state.db"))
	mustSeedTerminal(t, err)
	t.Cleanup(func() { _ = s.Close() })
	mustSeedTerminal(t, initializeProviders(ctx, s, filepath.Join(root, "bridge.mjs")))
	openShell := openshell.Install(t)
	openShell.EnableCommandExecution()
	t.Setenv("WHIRLWIND_OPENSHELL_CLI", openShell.Binary)
	t.Setenv("WHIRLWIND_OPENSHELL_IMAGE", "onboarding-test-image")
	t.Setenv("PATH", bin+string(os.PathListSeparator)+openShell.Directory+string(os.PathListSeparator)+parentPath)
	providerRecord, err := s.Get(ctx, "providers", "codex")
	mustSeedTerminal(t, err)
	codex, err := store.Decode[model.Provider](providerRecord)
	mustSeedTerminal(t, err)
	executable, err := os.Executable()
	mustSeedTerminal(t, err)
	codex.Kind = "acp"
	codex.ACPProfile = ""
	codex.Command = []string{executable, "-test.run=^TestOnboardingAgentHelper$", "--", "acp"}
	codex.Available = true
	mustSeedTerminal(t, s.Put(ctx, "providers", "codex", codex, providerRecord.Version))
	// Keep tests independent of locally installed external agents.
	cursorRecord, err := s.Get(ctx, "providers", "cursor")
	mustSeedTerminal(t, err)
	cursor, err := store.Decode[model.Provider](cursorRecord)
	mustSeedTerminal(t, err)
	cursor.Available = false
	mustSeedTerminal(t, s.Put(ctx, "providers", "cursor", cursor, cursorRecord.Version))
	mustSeedTerminal(t, initializeSettings(ctx, s))
	record, err := s.Get(ctx, "settings", "global")
	mustSeedTerminal(t, err)
	settings := workflow.DefaultSettings()
	if err = json.Unmarshal(record.Data, &settings); err != nil {
		t.Fatal(err)
	}
	allowance := &model.BudgetPolicy{MaxAttempts: 100, MaxRuntimeSeconds: 3600, VerificationAttempts: 4, VerificationRuntimeSeconds: 60}
	settings.Admission = model.AdmissionSettings{DefaultBudget: allowance, DiscoveryBudget: allowance, Pools: map[string]model.QuotaReserve{"*": {MinRemainingPercent: 0, MaxAgeSeconds: 60, MaxConcurrent: 8}}}
	if err = s.Put(ctx, "settings", "global", settings, record.Version); err != nil {
		t.Fatal(err)
	}
	ideation := model.AgentConfig{Role: "ideate", Chain: []model.AgentChoice{{Provider: preferred, Model: onboardingModelID}}}
	mustSeedTerminal(t, s.Put(ctx, "agents", "ideate", ideation, 0))
	engine := workflow.New(s, github.CLI{}, filepath.Join(root, "work"))
	engine.IdeaEmbedder = onboardingTestEmbedder
	server := httpapi.New(s, engine, "fixture-secret")
	server.Context = t.Context()
	return onboardingFixture{server, repo, server.Context}
}

func onboardingTestEmbedder(_ context.Context, texts []string) ([][]float64, error) {
	vectors := make([][]float64, len(texts))
	for index, text := range texts {
		vector := make([]float64, 384)
		for block := 0; block < 12; block++ {
			sum := sha256.Sum256([]byte(text + string(rune(block))))
			for offset, value := range sum {
				vector[block*32+offset] = float64(int(value) - 127)
			}
		}
		vectors[index] = vector
	}
	return vectors, nil
}

func writeFixtureFile(t *testing.T, path, text string, mode os.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, []byte(text), mode); err != nil {
		t.Fatal(err)
	}
}

func quoteFixtureShell(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\"'\"'") + "'"
}

func (f onboardingFixture) request(t *testing.T, method, path string, body any, status int) []byte {
	t.Helper()
	ctx, cancel := context.WithTimeout(f.ctx, 30*time.Second)
	defer cancel()
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(method, "http://localhost/api/v1"+path, bytes.NewReader(encoded)).WithContext(ctx)
	request.Header.Set("Idempotency-Key", store.ID())
	response := httptest.NewRecorder()
	f.server.Handler().ServeHTTP(response, request)
	if response.Code != status {
		t.Fatalf("onboarding request %s %s: got %d, want %d (request context: %v): %s", method, path, response.Code, status, ctx.Err(), response.Body)
	}
	return response.Body.Bytes()
}

func TestGoOnboardingRunsRegisteredProvider(t *testing.T) {
	for _, kind := range []string{"codex", "acp"} {
		t.Run(kind, func(t *testing.T) {
			chosen := "codex"
			if kind == "acp" {
				chosen = "fixture"
			}
			f := newOnboardingFixture(t, chosen)
			f.verifyProvider(t, kind, chosen)
			var projectRecord model.Record
			if err := json.Unmarshal(f.request(t, "POST", onboardingProjectsPath, map[string]string{"name": "Fixture project", "path": f.repo}, 201), &projectRecord); err != nil {
				t.Fatal(err)
			}
			project, err := store.Decode[model.Project](projectRecord)
			if err != nil || project.Repo != "whirlwind-fixture/demo" || project.DefaultBranch != "main" || project.PolicyHash == "" {
				t.Fatalf("project setup lost: %+v, %v", project, err)
			}
			f.verifyIdeation(t, project, chosen)
		})
	}
}

func (f onboardingFixture) verifyProvider(t *testing.T, kind, chosen string) {
	t.Helper()
	expectedKind := kind
	if kind == "codex" {
		expectedKind = "acp"
	}
	if kind == "acp" {
		exe, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		f.request(t, "POST", onboardingProvidersPath, model.Provider{ID: chosen, Name: "Fixture ACP", Kind: "acp", Command: []string{exe, "-test.run=^TestOnboardingAgentHelper$", "--", "acp"}, Capabilities: []string{"ideate"}}, 201)
	}
	var inventory []model.Record
	if err := json.Unmarshal(f.request(t, "GET", onboardingProvidersPath, nil, 200), &inventory); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, record := range inventory {
		p, err := store.Decode[model.Provider](record)
		if err != nil {
			t.Fatal(err)
		}
		if p.ID == chosen {
			found = p.Available && p.Kind == expectedKind
		}
	}
	if !found {
		t.Fatal("registered provider missing/unavailable")
	}
}
