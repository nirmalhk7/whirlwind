package workflow

import (
	"context"
	"encoding/json"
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

type codingHookRunner func(context.Context, execution.Profile, model.Policy, model.AgentHookChecks, bool) error

type codingCheckRunner func(context.Context, string, model.Check, execution.Profile, runtimeCheckOwner) (verification.Result, error)

type codingQlty struct {
	engine       *Engine
	project      model.Project
	task         model.ExecutionPlan
	cwd          string
	check        model.Check
	quality      *model.QualitySnapshot
	base         *verification.Result
	verifiedTree string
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

func (q *codingQlty) scan(ctx context.Context, phase string, compare bool) (scanErr error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	if _, err := github.CheckoutRoot(ctx, q.cwd); err != nil {
		return err
	}
	scratch, err := os.MkdirTemp(q.engine.Root, "coding-qlty-")
	if err != nil {
		return err
	}
	defer func() {
		if err := os.RemoveAll(scratch); err != nil {
			scanErr = errors.Join(scanErr, fmt.Errorf("remove owned Qlty scratch: %w", err))
		}
	}()
	return q.scanScratch(ctx, phase, compare, scratch)
}

func (q *codingQlty) scanScratch(ctx context.Context, phase string, compare bool, scratch string) error {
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
		base, err := q.run(ctx, source, q.task.Base, "baseline")
		if err != nil {
			return fmt.Errorf("scan pinned base: %w", err)
		}
		q.base = &base
	}
	current, err := q.run(ctx, source, head, phase)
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
	if err != nil {
		return err
	}
	tree, err := submissionGitRun(ctx, source, "rev-parse", "--verify", head+"^{tree}")
	if err == nil {
		q.verifiedTree = tree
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

func (q *codingQlty) run(ctx context.Context, source, commit, phase string) (result verification.Result, scanErr error) {
	tree, err := submissionGitRun(ctx, source, "rev-parse", "--verify", commit+"^{tree}")
	if err != nil {
		return result, err
	}
	defer func() {
		provenance := map[string]any{
			"project_id": q.project.ID, "plan_id": q.task.ID, "plan_version": q.task.PlanVersion,
			"policy_hash": q.project.PolicyHash, "phase": phase, "base": q.task.Base,
			"commit": commit, "tree": strings.TrimSpace(tree), "workspace": q.cwd,
			"command": q.check.Command, "recorded_at": time.Now().UTC(),
			"quality": q.quality, "result": result,
		}
		if json.Valid([]byte(result.Output)) {
			provenance["sarif"] = json.RawMessage(result.Output)
			resultCopy := result
			resultCopy.Output = ""
			provenance["result"] = resultCopy
		}
		if scanErr != nil {
			provenance["error"] = store.RedactText(scanErr.Error())
		}
		persistCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if err := q.engine.Store.Put(persistCtx, "coding_qlty_scans", store.ID(), provenance, 0); err != nil {
			scanErr = errors.Join(scanErr, fmt.Errorf("persist Qlty evidence: %w", err))
		}
	}()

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
	if err := q.scan(ctx, phase, compare); err != nil {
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

func (e *Engine) requireIntegratedQlty(ctx context.Context, p model.Project, task *model.ExecutionPlan) error {
	gate, err := e.newCodingQlty(ctx, p, *task, task.Worktree)
	if err != nil {
		return fmt.Errorf("%w (before review): %w", errCodingQlty, err)
	}
	if err := gate.gate(ctx, "before review", true); err != nil {
		return err
	}
	task.VerifiedQltyTree = gate.verifiedTree
	return nil
}

func (a *agentRun) runCodingHookPhase(before bool) error {
	if a.input.Execution == nil {
		return errors.New("Coding check sandbox profile is missing")
	}
	run := a.codingHookRunner
	if run == nil {
		run = execution.RunCodingHookPhase
	}
	return run(a.ctx, *a.input.Execution, a.project.Policy, a.input.AgentHooks, before)
}

func (a *agentRun) afterCoding() error {
	if err := a.codingPhase("post_coding"); err != nil {
		return err
	}
	hookErr := a.runCodingHookPhase(false)
	scanErr := a.codingQlty.gate(a.ctx, "after Coding", true)
	if scanErr != nil && !errors.Is(scanErr, verification.ErrQltyRegression) {
		return errors.Join(hookErr, scanErr)
	}
	if hookErr != nil || scanErr != nil {
		return errors.Join(errCodingQlty, errCodingQltyRepair, hookErr, scanErr)
	}
	return nil
}

func qltyRepairPrompt(issue error, plan *model.PlanSpecification, unitID string) string {
	const head, tail = 1000, 3000
	diagnostic := []rune(store.RedactText(issue.Error()))
	detail := string(diagnostic)
	if len(diagnostic) > head+tail {
		detail = string(diagnostic[:head]) + "\n[Middle of diagnostic omitted]\n" + string(diagnostic[len(diagnostic)-tail:])
	}
	return "Repair only the following host check failures in the existing candidate. Preserve its other changes and the approved scope. Report the changed path and the finding addressed; do not claim the host recheck passed. Add comments only for non-obvious rationale. Return the completion response expected for this coding task. Whirlwind will rerun the checks.\n\n" +
		hostRepairScope(plan, unitID) + detail
}

func hostRepairScope(plan *model.PlanSpecification, unitID string) string {
	if plan == nil {
		return ""
	}
	type unitScope struct {
		ID    string   `json:"id"`
		Paths []string `json:"paths"`
	}
	scope := struct {
		Objective  string      `json:"objective,omitempty"`
		Scope      []string    `json:"scope,omitempty"`
		Exclusions []string    `json:"exclusions,omitempty"`
		Units      []unitScope `json:"units,omitempty"`
	}{Objective: plan.Objective, Scope: plan.Scope, Exclusions: plan.Exclusions}
	for _, unit := range plan.Units {
		if unitID != "" && unit.ID != unitID {
			continue
		}
		if unitID != "" && unit.Objective != "" {
			scope.Objective = unit.Objective
		}
		scope.Units = append(scope.Units, unitScope{ID: unit.ID, Paths: unit.AllowedPaths})
	}
	if scope.Objective == "" && len(scope.Scope)+len(scope.Exclusions)+len(scope.Units) == 0 {
		return ""
	}
	return "Approved scope (does not authorize work beyond the current failure): " + jsonText(scope) + "\n\n"
}
