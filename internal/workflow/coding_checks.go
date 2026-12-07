package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"whirlwind/internal/execution"
	"whirlwind/internal/model"
	"whirlwind/internal/provider"
	"whirlwind/internal/store"
	"whirlwind/internal/verification"
)

type tddCheck struct {
	RawResult        *verification.Result `json:"raw_result,omitempty"`
	BaselineAccepted bool                 `json:"baseline_accepted,omitempty"`
	Files            map[string]string    `json:"files,omitempty"`
	Task             string               `json:"plan_id"`
	Unit             string               `json:"unit"`
	PlanVersion      int                  `json:"plan_version"`
	CheckID          string               `json:"check_id"`
	Passed           bool                 `json:"passed"`
	Phase            string               `json:"phase"`
	ValidationError  string               `json:"validation_error,omitempty"`
	Snapshot         string               `json:"snapshot"`
	Production       string               `json:"production"`
	Tests            string               `json:"tests"`
	AttemptID        string               `json:"attempt_id"`
	OutputArtifact   string               `json:"output_artifact"`
	At               string               `json:"at"`
}

func (a *agentAttempt) runCodingCheck(ctx context.Context, id string) (provider.CheckResult, error) {
	check, err := committedCheck(a.project.Policy, id)
	if err != nil {
		return provider.CheckResult{}, err
	}
	a.checkMu.Lock()
	defer a.checkMu.Unlock()
	run := codingCheckRun{attempt: a, check: check}
	if err = run.prepare(ctx); err != nil {
		return provider.CheckResult{}, err
	}
	if err = run.execute(ctx); err != nil {
		return provider.CheckResult{}, err
	}
	if err = run.persist(ctx); err != nil {
		return provider.CheckResult{}, err
	}
	output := run.output()
	a.event("whirlwind/tdd_check", map[string]any{"phase": run.phase, "result": output})
	return output, nil
}

type codingCheckRun struct {
	attempt    *agentAttempt
	check      model.Check
	current    model.Project
	entry      tddCheck
	report     verification.Report
	result     verification.Result
	artifact   model.Artifact
	phase      string
	gatePassed bool
}

func (r *codingCheckRun) prepare(ctx context.Context) error {
	current, err := r.attempt.trustedProject(ctx, r.attempt.project.ID)
	if err != nil {
		return err
	}
	if current.PolicyHash != r.attempt.project.PolicyHash {
		return errors.New("coding check policy changed")
	}
	r.current = current
	r.entry.Snapshot, r.entry.Production, r.entry.Tests, r.entry.Files, err = codingSnapshotManifest(ctx, r.attempt.input.CWD)
	return err
}

func (r *codingCheckRun) execute(ctx context.Context) error {
	profile, err := execution.ForPolicy(r.attempt.input.CWD, true, r.current.PolicyHash, r.current.Policy.Sandbox)
	if err != nil {
		return err
	}
	checks := structuredChecks([]model.Check{r.check})
	var result verification.Result
	if r.attempt.task.IdeaID != "" {
		result, err = r.attempt.runIndependentCodingCheck(ctx, checks[0], r.entry.Snapshot, r.entry.Files)
	} else {
		result, err = r.attempt.runOwnedCheck(ctx, r.attempt.input.CWD, checks[0], profile, runtimeCheckOwner{TaskID: r.attempt.task.ID, AttemptID: r.attempt.id, Role: "code"})
	}
	if err != nil {
		return fmt.Errorf("coding check returned no complete result: %w", err)
	}
	r.report = verification.Report{Passed: result.Passed, Results: []verification.Result{result}}
	after, _, _, err := codingSnapshot(ctx, r.attempt.input.CWD)
	if err != nil || after != r.entry.Snapshot {
		return errors.New("source changed while coding check ran")
	}
	r.result = r.report.Results[0]
	return nil
}

func (r *codingCheckRun) persist(ctx context.Context) error {
	a := r.attempt
	artifact, err := a.Store.Capture(ctx, a.id, "tdd_check:"+r.check.Name, "text/plain", []byte(r.result.Output), store.MessagePayloadLimit, false)
	if err != nil {
		return err
	}
	r.artifact = artifact
	raw := r.result
	raw.Output, raw.OutputArtifact = "", artifact.ID
	r.entry.RawResult = &raw
	r.phase, err = r.determinePhase(ctx)
	if err != nil {
		return err
	}
	r.entry.Task, r.entry.Unit, r.entry.PlanVersion = a.task.ID, a.codingEvidenceUnit(), a.task.PlanVersion
	r.entry.CheckID, r.entry.Passed, r.entry.Phase = r.check.Name, r.qualifiedPass(), r.phase
	r.entry.AttemptID, r.entry.OutputArtifact, r.entry.At = a.id, artifact.ID, time.Now().UTC().Format(time.RFC3339Nano)
	return a.Store.Put(ctx, "tdd_checks", store.ID(), r.entry, 0)
}

func (r *codingCheckRun) determinePhase(ctx context.Context) (string, error) {
	a := r.attempt
	// Only structured assertion failures, never crashes/timeouts, establish a red phase.
	originRecord, err := a.Store.Get(ctx, "tdd_origins", codingOriginKey(a.task, a.codingEvidenceUnit()))
	if err != nil {
		return "", err
	}
	origin, err := store.Decode[codingOrigin](originRecord)
	if err != nil {
		return "", err
	}
	baseline, err := r.codingPhaseBaseline(ctx)
	if err != nil {
		return "", err
	}
	origin, err = r.repairRedOrigin(ctx, origin)
	if err != nil {
		return "", err
	}
	phase, err := r.phaseAgainstBaseline(ctx, origin, baseline)
	if err != nil {
		return "", err
	}
	if phase == "green" {
		err = r.advanceOrigin(ctx, originRecord.Version)
	}
	return phase, err
}

func (r *codingCheckRun) codingPhaseBaseline(ctx context.Context) (verification.Report, error) {
	a := r.attempt
	var err error
	checks := structuredChecks([]model.Check{r.check})
	if a.task.IdeaID != "" {
		checks, err = brokerCheckCommands(r.current.Policy, r.check.Name)
		if err != nil {
			return verification.Report{}, err
		}
	}
	baseline, err := a.qualityBaseline(ctx, r.current, a.task, checks)
	if err != nil {
		return verification.Report{}, err
	}
	if a.task.IdeaID == "" {
		return baseline, nil
	}
	return singleBrokerBaseline(baseline, r.check.Name)
}

func singleBrokerBaseline(baseline verification.Report, checkName string) (verification.Report, error) {
	selected := verification.Report{Passed: baseline.Passed}
	for _, result := range baseline.Results {
		if result.Name == checkName {
			selected.Results = append(selected.Results, result)
		}
	}
	if len(selected.Results) != 1 {
		return verification.Report{}, errors.New("baseline omitted requested broker check")
	}
	return selected, nil
}

func (r *codingCheckRun) advanceOrigin(ctx context.Context, version int) error {
	a := r.attempt
	rows, err := a.Store.List(ctx, "tdd_checks")
	if err != nil {
		return err
	}
	for i := len(rows) - 1; i >= 0; i-- {
		var prior tddCheck
		if json.Unmarshal(rows[i].Data, &prior) != nil || !r.matchesRed(prior) {
			continue
		}
		return a.Store.Put(ctx, "tdd_origins", codingOriginKey(a.task, a.codingEvidenceUnit()), codingOrigin{Production: r.entry.Production, Tests: r.entry.Tests}, version)
	}
	return nil
}

func (r *codingCheckRun) matchesRed(prior tddCheck) bool {
	a := r.attempt
	sameUnit := prior.Task == a.task.ID && prior.PlanVersion == a.task.PlanVersion && prior.Unit == a.codingEvidenceUnit()
	sameCheck := prior.CheckID == r.check.Name && prior.Phase == "red"
	implemented := prior.Tests == r.entry.Tests && prior.Production != r.entry.Production
	return sameUnit && sameCheck && implemented
}

func (r *codingCheckRun) output() provider.CheckResult {
	output := r.result.Output
	if r.check.Environment["JEST_JUNIT_OUTPUT_DIR"] != "" && r.result.Diagnostics != "" {
		output = r.result.Diagnostics
	}
	output = string(store.Prefix([]byte(output), 4096))
	if r.entry.BaselineAccepted {
		output += "\nBaseline comparison: preexisting failures remain visible; no new or worsened findings. Raw exit status retained."
	}
	return provider.CheckResult{CheckID: r.check.Name, Snapshot: r.entry.Snapshot, Passed: r.qualifiedPass(), Phase: r.phase, ValidationError: r.entry.ValidationError,
		BaselineAccepted: r.entry.BaselineAccepted, ExitCode: r.result.ExitCode, Output: output, OutputArtifact: r.artifact.ID, DurationMS: r.result.DurationMS, Truncated: r.result.Truncated}
}

func (r *codingCheckRun) qualifiedPass() bool {
	return r.phase == "green" && r.gatePassed
}

type codingOrigin struct {
	Production string `json:"production"`
	Tests      string `json:"tests"`
}

func tddPhase(origin codingOrigin, production, tests string, result verification.Result, newFailure bool) string {
	if !result.Passed {
		if newFailure && verification.IsStructuredTestFailure(result) && production == origin.Production && tests != origin.Tests {
			return "red"
		}
		return "invalid"
	}
	return "green"
}
func (a *agentRun) codingEvidenceUnit() string {
	// An integrated repair of a single unit can continue that unit's original TDD check.
	if a.input.UnitID == "" && a.task.Stage == "repair" && a.task.IdeaID != "" &&
		a.task.Plan != nil && len(a.task.Plan.Units) == 1 {
		return a.task.Plan.Units[0].ID
	}
	return a.input.UnitID
}

func codingOriginKey(t model.ExecutionPlan, unit string) string {
	return fmt.Sprintf("%s:%d:%s", t.ID, t.PlanVersion, unit)
}
func (e *Engine) recordCodingOrigin(ctx context.Context, t model.ExecutionPlan, cwd, unit string) error {
	key := codingOriginKey(t, unit)
	if _, err := e.Store.Get(ctx, "tdd_origins", key); err == nil {
		return nil
	} else if err != store.ErrNotFound {
		return err
	}
	_, production, tests, err := codingSnapshot(ctx, cwd)
	if err != nil {
		return err
	}
	return e.Store.Put(ctx, "tdd_origins", key, codingOrigin{Production: production, Tests: tests}, 0)
}
