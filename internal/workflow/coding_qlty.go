package workflow

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"whirlwind/internal/execution"
	"whirlwind/internal/github"
	"whirlwind/internal/model"
	"whirlwind/internal/store"
	"whirlwind/internal/verification"
)

var errCodingQlty = errors.New("Coding Qlty gate")
var errCodingQltyRepair = errors.New("Coding Qlty remediation required")

type codingCheckRunner func(context.Context, string, model.Check, execution.Profile, runtimeCheckOwner) (verification.Result, error)

type codingQlty struct {
	engine  *Engine
	project model.Project
	task    model.ExecutionPlan
	cwd     string
	check   model.Check
	quality *model.QualitySnapshot
	base    *verification.Result
}

func (e *Engine) newCodingQlty(ctx context.Context, project model.Project, task model.ExecutionPlan, cwd string) (*codingQlty, error) {
	if task.Base == "" {
		return nil, errors.New("the execution plan has no pinned Git base")
	}
	// Unit workers carry only the immutable plan reference.
	if task.IdeaID != "" && task.Plan == nil {
		record, err := e.Store.Get(ctx, "plan_versions", fmt.Sprintf("%s:%d", task.ID, task.PlanVersion))
		if err != nil {
			return nil, err
		}
		plan, err := store.Decode[model.PlanSpecification](record)
		if err != nil {
			return nil, err
		}
		task.Plan = &plan
	}
	quality, err := approvedQualitySnapshot(task)
	if err != nil {
		return nil, err
	}
	binary := "qlty"
	for _, check := range project.Policy.Checks {
		if isQltyCommand(check.Command) {
			binary = check.Command[0]
			break
		}
	}
	check := model.Check{Name: "coding-qlty", ReportFormat: "sarif", TimeoutSeconds: 120,
		Command: []string{binary, "check", "--all", "--no-fix", "--no-progress", "--sarif", "--no-upgrade-check"}}
	return &codingQlty{engine: e, project: project, task: task, cwd: cwd, check: check, quality: quality}, nil
}

func (q *codingQlty) scan(ctx context.Context, compare bool) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	if _, err := github.CheckoutRoot(ctx, q.cwd); err != nil {
		return err
	}
	scratch, err := os.MkdirTemp(q.engine.Root, "coding-qlty-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(scratch) }()
	source := filepath.Join(scratch, "source")
	fingerprint, _, _, files, err := codingSnapshotManifest(ctx, q.cwd)
	if err != nil {
		return err
	}
	if err := freezeCodingCheck(ctx, q.cwd, scratch, source, fingerprint, files); err != nil {
		return err
	}
	if err := q.validateConfiguration(ctx, source); err != nil {
		return err
	}
	head, err := submissionCommit(ctx, source, "HEAD")
	if err != nil {
		return err
	}
	if q.base == nil {
		base, err := q.run(ctx, source, q.task.Base)
		if err != nil {
			return fmt.Errorf("scan pinned base: %w", err)
		}
		q.base = &base
	}
	current, err := q.run(ctx, source, head)
	if err != nil {
		return err
	}
	after, _, _, err := codingSnapshot(ctx, q.cwd)
	if err != nil {
		return fmt.Errorf("recheck coding workspace after Qlty: %w", err)
	}
	if after != fingerprint {
		return errors.New("coding workspace changed during Qlty scan")
	}
	err = verification.CompareQltyScans(*q.base, current)
	if !compare && errors.Is(err, verification.ErrQltyRegression) {
		// A resumed coder may still need to remove findings from an earlier try.
		return nil
	}
	return err
}

func (q *codingQlty) validateConfiguration(ctx context.Context, source string) error {
	files, err := tddChangedFiles(ctx, source, q.task.Base, "HEAD")
	if err != nil {
		return err
	}
	for _, file := range files {
		switch filepath.Base(file) {
		case ".gitignore", ".ignore", ".gitleaks.toml":
			return fmt.Errorf("restore scanner input %s to its approved version", file)
		}
		if verification.ChangesQltyConfiguration([]string{file}) || q.quality != nil && q.quality.Files[file] != "" {
			return fmt.Errorf("restore scanner configuration %s to its approved version", file)
		}
	}
	return nil
}

func (q *codingQlty) run(ctx context.Context, source, commit string) (verification.Result, error) {
	var result verification.Result
	var err error
	if q.quality != nil {
		result, err = q.runVerifier(ctx, source, commit)
	} else {
		result, err = q.runCheckout(ctx, source, commit)
	}
	if err != nil {
		return result, err
	}
	if err := verification.ValidateQltyScan(result); err != nil {
		diagnostics := strings.TrimSpace(store.RedactText(result.Diagnostics))
		if diagnostics != "" {
			return result, fmt.Errorf("%w: %s", err, store.Prefix([]byte(diagnostics), 1000))
		}
		return result, err
	}
	return result, nil
}

func (q *codingQlty) runVerifier(ctx context.Context, source, commit string) (verification.Result, error) {
	binary, err := localVerifierBinary()
	if err != nil {
		return verification.Result{}, err
	}
	task := q.task
	task.Worktree = source
	run := verificationRun{engine: q.engine, ctx: ctx, task: &task, id: store.ID(), head: commit}
	manifest, err := run.localCheckManifest(q.project.Policy, []model.Check{q.check})
	if err != nil {
		return verification.Result{}, err
	}
	report, err := verification.RunLocalJob(ctx, binary, manifest, nil)
	if err != nil {
		return verification.Result{}, err
	}
	if len(report.Results) != 1 {
		return verification.Result{}, errors.New("verifier omitted the Coding Qlty scan")
	}
	return verification.ReadJobResultEvidence(manifest, 0, report.Results[0])
}

func (q *codingQlty) runCheckout(ctx context.Context, source, commit string) (verification.Result, error) {
	scanDir := filepath.Join(filepath.Dir(source), "scan-"+store.ID())
	if _, err := submissionGitRun(ctx, filepath.Dir(source), "-c", brokerNoHooksArgument, "clone", "--no-hardlinks", "--", source, scanDir); err != nil {
		return verification.Result{}, err
	}
	source = scanDir
	if _, err := submissionGitRun(ctx, source, "-c", brokerNoHooksArgument, "checkout", "--detach", commit); err != nil {
		return verification.Result{}, err
	}
	info, err := os.Lstat(filepath.Join(source, ".qlty", "qlty.toml"))
	if err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
		return verification.Result{}, errors.New("Qlty configuration missing or invalid; configure .qlty/qlty.toml or qualify external Qlty configuration")
	}
	check := q.check
	check.OutputPaths = []string{".qlty/configs", ".qlty/sources", ".qlty/out", ".qlty/logs", ".qlty/results", ".qlty/plugin_cachedir"}
	tracked, err := github.Run(ctx, source, "git", append([]string{"ls-files", "--"}, check.OutputPaths...)...)
	if err != nil {
		return verification.Result{}, fmt.Errorf("verify Qlty cache paths: %w", err)
	}
	if strings.TrimSpace(tracked) != "" {
		return verification.Result{}, errors.New("Qlty cache overlaps tracked checkout content")
	}
	profile, err := execution.ForPolicy(source, true, q.project.PolicyHash, q.project.Policy.Sandbox)
	if err != nil {
		return verification.Result{}, err
	}
	runCheck := q.engine.codingCheckRunner
	if runCheck == nil {
		runCheck = q.engine.runOwnedCheck
	}
	return runCheck(ctx, source, check, profile, runtimeCheckOwner{TaskID: q.task.ID, VerificationID: store.ID(), Role: "verify"})
}

func (q *codingQlty) gate(ctx context.Context, phase string, compare bool) error {
	if err := q.scan(ctx, compare); err != nil {
		return fmt.Errorf("%w (%s): %w", errCodingQlty, phase, err)
	}
	return nil
}

func (a *agentRun) beforeCodingQlty() error {
	if a.input.Role != "code" {
		return nil
	}
	if a.codingQlty == nil {
		gate, err := a.newCodingQlty(a.ctx, a.project, a.task, a.input.CWD)
		if err != nil {
			return fmt.Errorf("%w (before Coding): %w", errCodingQlty, err)
		}
		a.codingQlty = gate
	}
	return a.codingQlty.gate(a.ctx, "before Coding", false)
}

func (e *Engine) requireIntegratedQlty(ctx context.Context, p model.Project, task model.ExecutionPlan) error {
	gate, err := e.newCodingQlty(ctx, p, task, task.Worktree)
	if err != nil {
		return fmt.Errorf("%w (before review): %w", errCodingQlty, err)
	}
	return gate.gate(ctx, "before review", true)
}

func qltyRepairPrompt(prompt string, issue error) string {
	diagnostic := []rune(store.RedactText(issue.Error()))
	return prompt + "\n\nWhirlwind found a Qlty regression. Repair it within the approved scope before completing this attempt.\n" +
		string(diagnostic[:min(1200, len(diagnostic))])
}
