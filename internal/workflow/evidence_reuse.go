package workflow

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"time"

	"whirlwind/internal/execution"
	"whirlwind/internal/github"
	"whirlwind/internal/model"
	"whirlwind/internal/store"
	"whirlwind/internal/verification"
)

type evidenceKey struct {
	Tree         string `json:"tree"`
	Base         string `json:"base"`
	Policy       string `json:"policy"`
	PlanVersion  int    `json:"plan_version"`
	Command      string `json:"command"`
	Environment  string `json:"environment"`
	Executable   string `json:"executable"`
	Dependencies string `json:"dependencies,omitempty"`
}
type cachedCheck struct {
	Key            evidenceKey         `json:"key"`
	VerificationID string              `json:"verification_id"`
	FinishedAt     string              `json:"finished_at"`
	Result         verification.Result `json:"result"`
}

func (c cachedCheck) valid(key evidenceKey, now time.Time, freshness int) bool {
	at, err := time.Parse(time.RFC3339Nano, c.FinishedAt)
	return err == nil && cacheIdentityMatches(c, key) && cacheFreshnessMatches(at, now, freshness)
}

func cacheIdentityMatches(check cachedCheck, key evidenceKey) bool {
	return check.Key == key && check.VerificationID != "" && check.Result.Passed
}

func cacheFreshnessMatches(at, now time.Time, freshness int) bool {
	return freshness > 0 && !at.After(now) && now.Sub(at) <= time.Duration(freshness)*time.Second
}
func evidenceDigest(value any) string {
	raw, _ := json.Marshal(value)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func (run *verificationRun) checkKey(policy model.Policy, check model.Check) (evidenceKey, bool) {
	// Keep the dependency snapshot even when the rest of the key is ineligible
	// for caching. Fresh passes still need a comparable snapshot.
	var key evidenceKey
	if verifiesDeclaredDependencies(check) {
		dependencies, known := dependencyEvidence(run.task.Worktree, check.ReuseDependencyFiles)
		if !known {
			return key, false
		}
		key.Dependencies = dependencies
	}
	if !reusableCheck(check) || !hostToolchainEvidenceAvailable() {
		return key, false
	}
	// Shell command strings can hide untracked executables/toolchains; never reuse.
	name := check.Command[0]
	if slices.Contains([]string{"sh", "bash", "zsh", "fish", "env"}, filepath.Base(name)) {
		return key, false
	}
	if !run.cleanWorktree() {
		return key, false
	}
	cacheKey, cacheable := run.reusableEvidenceKey(policy, check, name)
	cacheKey.Dependencies = key.Dependencies
	return cacheKey, cacheable
}

func verifiesDeclaredDependencies(check model.Check) bool {
	return check.Reusable && check.FreshnessSeconds > 0 && len(check.ReuseDependencyFiles) > 0
}

func reusableCheck(check model.Check) bool {
	if !check.Reusable {
		return false
	}
	if check.FreshnessSeconds <= 0 {
		return false
	}
	if len(check.Command) > 1 && filepath.Base(check.Command[0]) == "qlty" && (check.Command[1] == "check" || check.Command[1] == "smells") {
		return false
	}
	// Per-check environment overrides are only applied by the independent idea runner.
	return len(check.Command) > 0 && len(check.Environment) == 0
}

func (run *verificationRun) cleanWorktree() bool {
	clean, err := github.Run(run.ctx, run.task.Worktree, "git", "status", "--porcelain", "-uall")
	return err == nil && clean == ""
}

func (run *verificationRun) reusableEvidenceKey(policy model.Policy, check model.Check, name string) (evidenceKey, bool) {
	tree, err := github.Run(run.ctx, run.task.Worktree, "git", "rev-parse", "HEAD^{tree}")
	if err != nil {
		return evidenceKey{}, false
	}
	environment, known := reuseEnvironmentEvidence(policy.Sandbox)
	if !known {
		return evidenceKey{}, false
	}
	executable, err := execution.ResolveCommandTarget(name)
	if err != nil || !filepath.IsAbs(executable) {
		return evidenceKey{}, false
	}
	bytes, err := os.ReadFile(executable)
	if err != nil {
		return evidenceKey{}, false
	}
	sum := sha256.Sum256(bytes)
	key := evidenceKey{Tree: tree, Base: run.task.Base, Policy: evidenceDigest(policy), PlanVersion: run.task.PlanVersion, Command: evidenceDigest(check), Environment: environment, Executable: evidenceDigest([]string{executable, hex.EncodeToString(sum[:])})}
	return key, true
}

func (run *verificationRun) cachedResult(key evidenceKey, check model.Check) (verification.Result, bool) {
	record, err := run.engine.Store.Get(run.ctx, "check_cache", run.task.ID+":"+evidenceDigest(key))
	if err != nil {
		return verification.Result{}, false
	}
	saved, err := store.Decode[cachedCheck](record)
	if err != nil || !saved.valid(key, time.Now(), check.FreshnessSeconds) {
		return verification.Result{}, false
	}
	verificationRecord, err := run.engine.Store.Get(run.ctx, "verification", saved.VerificationID)
	if err != nil {
		return verification.Result{}, false
	}
	var completed struct {
		Stage string `json:"stage"`
	}
	if json.Unmarshal(verificationRecord.Data, &completed) != nil || completed.Stage != "complete" {
		return verification.Result{}, false
	}
	result := saved.Result
	result.ReusedFrom = saved.VerificationID
	return result, true
}
func (run *verificationRun) cacheResult(ctx context.Context, key evidenceKey, result verification.Result) error {
	if !result.Passed {
		return nil
	}
	artifact, err := run.engine.Store.CaptureResource(ctx, store.ArtifactOwner{Kind: "verification", ID: run.id}, "cached_check:"+result.Name, "text/plain", []byte(result.Output), store.CaptureOptions{Limit: store.MessagePayloadLimit})
	if err != nil {
		return err
	}
	result.OutputArtifact = artifact.ID
	result.Output = string(store.Prefix([]byte(result.Output), 4096))
	result.Truncated = result.Truncated || artifact.Truncated
	id := run.task.ID + ":" + evidenceDigest(key)
	record, err := run.engine.Store.Get(ctx, "check_cache", id)
	if err != nil && err != store.ErrNotFound {
		return err
	}
	return run.engine.Store.Put(ctx, "check_cache", id, cachedCheck{Key: key, VerificationID: run.id, FinishedAt: result.FinishedAt, Result: result}, record.Version)
}

func (run *verificationRun) runChecks(policy model.Policy, checks []model.Check, observe func(verification.Result) error) (verification.Report, error) {
	if run.task.IdeaID != "" {
		return run.runLocalChecks(policy, checks, observe)
	}
	profile, err := execution.ForPolicy(run.task.Worktree, true, evidenceDigest(policy), policy.Sandbox)
	if err != nil {
		return verification.Report{}, err
	}
	owner := runtimeCheckOwner{TaskID: run.task.ID, VerificationID: run.id, Role: "verify"}
	return run.runIssueChecks(policy, checks, observe, func(check model.Check) (verification.Result, error) {
		return run.engine.runOwnedCheck(run.ctx, run.task.Worktree, check, profile, owner)
	})
}

func (run *verificationRun) runIssueChecks(policy model.Policy, checks []model.Check, observe func(verification.Result) error, execute func(model.Check) (verification.Result, error)) (verification.Report, error) {
	report := verification.Report{Passed: len(checks) > 0, Results: []verification.Result{}}
	for _, check := range checks {
		result, err := run.runCheck(policy, check, execute)
		if err != nil {
			return report, err
		}
		report.Results = append(report.Results, result)
		report.Passed = report.Passed && result.Passed
		if observe != nil {
			if err = observe(result); err != nil {
				return report, err
			}
		}
		if err = run.ctx.Err(); err != nil {
			return report, err
		}
	}
	return report, nil
}

func (run *verificationRun) runCheck(policy model.Policy, check model.Check, execute func(model.Check) (verification.Result, error)) (verification.Result, error) {
	key, cacheable := run.checkKey(policy, check)
	if cacheable {
		if result, reused := run.cachedResult(key, check); reused {
			current, known := run.checkKey(policy, check)
			if known && key == current {
				return result, nil
			}
			key, cacheable = current, known
		}
	}
	result, err := execute(check)
	if err != nil {
		return verification.Result{}, err
	}
	verifyDependencies := verifiesDeclaredDependencies(check)
	if !result.Passed || (!cacheable && !verifyDependencies) {
		return result, nil
	}
	after, stillCacheable := run.checkKey(policy, check)
	if verifyDependencies && (key.Dependencies == "" || key.Dependencies != after.Dependencies) {
		result.Passed = false
		result.Error = "declared dependency inputs changed or could not be verified during the check"
		return result, nil
	}
	if cacheable && stillCacheable && key == after {
		if err = run.cacheResult(run.ctx, key, result); err != nil {
			return verification.Result{}, err
		}
	}
	return result, nil
}
