package workflow

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/mod/modfile"

	"whirlwind/internal/model"
	"whirlwind/internal/policy"
	"whirlwind/internal/process"
	"whirlwind/internal/store"
	"whirlwind/internal/verification"
)

const reviewRegressionKind = "review_regression_lessons"
const maxRegressionRecall = 3

type reviewRegressionLesson struct {
	Project    string        `json:"project_id"`
	Policy     string        `json:"policy_hash"`
	Review     string        `json:"review_id"`
	Plan       string        `json:"plan_id"`
	Head       string        `json:"head"`
	TestSource string        `json:"test_source"`
	Finding    model.Finding `json:"finding"`
}

func namedRegressionResult(data []byte, ref model.FindingRegression, want string) bool {
	type event struct{ Action, Package, Test string }
	scan := bufio.NewScanner(bytes.NewReader(data))
	var runs, outcomes, packageOutcomes int
	for scan.Scan() {
		var entry event
		if json.Unmarshal(scan.Bytes(), &entry) != nil || entry.Action == "" || entry.Action == "build-fail" {
			return false
		}
		if entry.Test == "" && (entry.Action == "pass" || entry.Action == "fail" || entry.Action == "skip") {
			if entry.Package == ref.Package {
				if entry.Action != want {
					return false
				}
				packageOutcomes++
			} else if entry.Action == "fail" {
				return false
			}
		}
		if entry.Test != "" && entry.Action == "fail" && (entry.Package != ref.Package || entry.Test != ref.Test) {
			return false
		}
		if entry.Package != ref.Package || entry.Test != ref.Test {
			continue
		}
		switch entry.Action {
		case "run":
			runs++
		case "pass", "fail", "skip":
			if entry.Action != want || runs != 1 {
				return false
			}
			outcomes++
		}
	}
	return scan.Err() == nil && runs == 1 && outcomes == 1 && packageOutcomes == 1
}

func reviewRegressionEnabled(p model.Project) bool {
	return p.ManagedPolicy && p.Policy.ProjectMemory && p.PolicyHash != ""
}

func supportedReviewRegression(project model.Project, finding model.Finding) bool {
	r := finding.Regression
	if r == nil || !finding.Blocking || !safeRegressionPath(finding.File) || !safeRegressionPath(r.TestFile) ||
		!strings.HasSuffix(finding.File, ".go") || strings.HasSuffix(finding.File, "_test.go") ||
		!strings.HasSuffix(r.TestFile, "_test.go") || path.Dir(finding.File) != path.Dir(r.TestFile) ||
		!strings.HasPrefix(r.Test, "Test") || len(r.Test) > 128 || !token.IsIdentifier(r.Test) ||
		len(r.Package) > 256 || !safeRegressionPath(r.Package) {
		return false
	}
	for _, c := range project.Policy.Checks {
		if c.Name == r.CheckID && !c.Reusable && (c.Required == nil || *c.Required) && len(c.Command) >= 4 &&
			c.Command[0] == "go" && c.Command[1] == "test" && slices.Contains(c.Command[2:], "-json") &&
			slices.Contains(c.Command[2:], "-count=1") {
			return true
		}
	}
	return false
}

func safeRegressionPath(s string) bool {
	return s != "." && len(s) <= 256 && fs.ValidPath(s) && !strings.ContainsAny(s, ":\\\x00\r\n")
}

// A model resolution is advisory. Once a blocker has a supported regression
// reference, keep its original identity until the current repair proves it.
func (step *taskStep) checkReviewRegressions(review *model.Review, head string) error {
	for i := range review.Findings {
		review.Findings[i].RegressionTestSource = ""
	}
	if step.task.IdeaID == "" || !reviewRegressionEnabled(step.project) {
		for i := range review.Findings {
			review.Findings[i].Regression, review.Findings[i].RegressionOrigin = nil, ""
		}
		return nil
	}
	var previous model.Review
	if step.task.ReviewID != "" {
		row, err := step.Store.Get(step.ctx, "reviews", step.task.ReviewID)
		if err != nil {
			return err
		}
		previous, err = store.Decode[model.Review](row)
		if err != nil {
			return err
		}
		if slices.ContainsFunc(previous.Findings, trackedReviewRegression) &&
			(previous.Provenance == nil || !provenanceMatchesTask(previous.Provenance, step.task) ||
				previous.Provenance.ReviewID != step.task.ReviewID || previous.Provenance.Head != step.task.ReviewedCommit) {
			return errors.New("previous review does not match the active repair")
		}
	}
	prior := map[string]model.Finding{}
	for _, f := range previous.Findings {
		if trackedReviewRegression(f) {
			prior[f.ID] = f
			if !slices.ContainsFunc(review.Findings, func(current model.Finding) bool { return current.ID == f.ID }) {
				review.Findings = append(review.Findings, f)
			}
		}
	}
	var verify []verification.Result
	if slices.ContainsFunc(previous.Findings, func(f model.Finding) bool { return f.RegressionTestSource != "" }) {
		verify = step.regressionVerification(head)
	}
	for i, f := range review.Findings {
		if original, exists := prior[f.ID]; exists {
			wantsResolved := f.Resolved
			f = original
			f.Resolved = false
			if wantsResolved && previous.Provenance.PolicyHash == step.project.PolicyHash {
				if original.RegressionTestSource != "" && step.recheckReviewRegression(f, head, verify) {
					f.Resolved = true
				} else if source := step.proveReviewRegression(f, f.RegressionOrigin, head); source != "" {
					f.Resolved, f.RegressionTestSource = true, source
				}
			}
			if f.Resolved {
				step.verifiedRegressions = append(step.verifiedRegressions, reviewRegressionLesson{
					Project: step.task.ProjectID, Policy: step.project.PolicyHash, Plan: step.task.ID,
					Head: head, TestSource: f.RegressionTestSource, Finding: regressionFindingReference(f),
				})
			}
		} else {
			f.RegressionOrigin = ""
			if f.Resolved || step.task.Risk == "high" || step.task.Risk == "critical" || !supportedReviewRegression(step.project, f) {
				f.Regression = nil
			} else {
				// Agent output may declare the test but cannot set its baseline.
				f.RegressionOrigin = head
			}
		}
		review.Findings[i] = f
	}
	return nil
}

func trackedReviewRegression(f model.Finding) bool {
	return f.Blocking && f.Regression != nil && (!f.Resolved || f.RegressionTestSource != "")
}

// Only the host report for this exact candidate can carry a green witness
// forward. An earlier round's passing result is not evidence for this round.
func (step *taskStep) regressionVerification(head string) []verification.Result {
	if !step.task.ChecksPassed || step.task.VerificationID == "" {
		return nil
	}
	row, err := step.Store.Get(step.ctx, "verification", step.task.VerificationID)
	if err != nil {
		return nil
	}
	var saved struct {
		Stage      string
		Provenance model.Provenance
		Report     verification.Report
	}
	if json.Unmarshal(row.Data, &saved) != nil || saved.Stage != "complete" || !saved.Report.Passed ||
		saved.Provenance.VerificationID != row.ID || saved.Provenance.Head != head ||
		!provenanceMatchesTask(&saved.Provenance, step.task) || !provenanceMatchesProject(&saved.Provenance, step.project) {
		return nil
	}
	return saved.Report.Results
}

func (step *taskStep) recheckReviewRegression(f model.Finding, head string, checks []verification.Result) bool {
	if !supportedReviewRegression(step.project, f) {
		return false
	}
	r := *f.Regression
	approved, err := committedCheck(step.project.Policy, r.CheckID)
	if err != nil {
		return false
	}
	for _, result := range checks {
		if result.Name != r.CheckID || !result.Passed || result.Truncated || result.ReusedFrom != "" ||
			result.Error != "" || result.ExitCode == nil || *result.ExitCode != 0 ||
			!slices.Equal(result.Command, approved.Command) {
			continue
		}
		artifact, output, err := step.Store.Artifact(step.ctx, result.OutputArtifact)
		if err != nil || artifact.Truncated || artifact.Kind != "check:"+r.CheckID ||
			artifact.OwnerKind != "sessions" || artifact.AttemptID != step.task.LastAttemptID ||
			step.task.LastAttemptID == "" || !namedRegressionResult(output, r, "pass") {
			continue
		}
		source, _ := regressionRevisionFile(step.ctx, step.task.Worktree, head, r.TestFile)
		return source == f.RegressionTestSource && regressionPackage(step.ctx, step.task.Worktree, head, path.Dir(r.TestFile)) == r.Package
	}
	return false
}

// The source review keeps the message; the memory record is a reference only.
func regressionFindingReference(f model.Finding) model.Finding {
	return model.Finding{ID: f.ID, File: f.File, Blocking: f.Blocking, Resolved: f.Resolved, Regression: f.Regression}
}

func (step *taskStep) proveReviewRegression(f model.Finding, before, after string) string {
	if !supportedReviewRegression(step.project, f) || before == after || step.task.LastAttemptID == "" ||
		!slices.Contains(step.task.ImplementationAttempts, step.task.LastAttemptID) {
		return ""
	}
	r := *f.Regression
	source, body := regressionRevisionFile(step.ctx, step.task.Worktree, after, r.TestFile)
	original, _ := regressionRevisionFile(step.ctx, step.task.Worktree, before, f.File)
	if source == "" || original == "" || !declaresRegressionTest(body, r.Test) ||
		regressionPackage(step.ctx, step.task.Worktree, after, path.Dir(r.TestFile)) != r.Package {
		return ""
	}
	pairs, current, err := step.loadTDDEvidence(step.ctx, step.task)
	if err != nil {
		return ""
	}
	for _, p := range pairs {
		if p.red.AttemptID != step.task.LastAttemptID || p.green.AttemptID != step.task.LastAttemptID ||
			p.red.CheckID != r.CheckID || p.green.CheckID != r.CheckID ||
			p.red.Files[f.File] != original || !p.covers(f.File, current) || !isolatedRegressionChange(p, f.File) ||
			p.red.Files[r.TestFile] != source || p.green.Files[r.TestFile] != source || current[r.TestFile] != source {
			continue
		}
		if step.regressionCheckResult(p.red, r, "fail", 1) && step.regressionCheckResult(p.green, r, "pass", 0) {
			return source
		}
	}
	return ""
}

// Don't attribute a successful assertion to a particular finding when several
// files changed between the red and green snapshots, including test helpers.
func isolatedRegressionChange(p tddPair, target string) bool {
	for path, content := range p.red.Files {
		if path != target && content != tddFileValue(p.green.Files, path) {
			return false
		}
	}
	for path, content := range p.green.Files {
		if path != target && content != tddFileValue(p.red.Files, path) {
			return false
		}
	}
	return true
}

func (step *taskStep) regressionCheckResult(check tddCheck, ref model.FindingRegression, want string, exit int) bool {
	result := check.RawResult
	approved, err := committedCheck(step.project.Policy, ref.CheckID)
	if err != nil || result == nil || !slices.Equal(result.Command, approved.Command) || result.Name != ref.CheckID || !regressionResultError(result.Error, exit) || result.Truncated || result.ReusedFrom != "" ||
		result.Passed != (exit == 0) || result.ExitCode == nil || *result.ExitCode != exit ||
		result.OutputArtifact != check.OutputArtifact || check.OutputArtifact == "" {
		return false
	}
	artifact, data, err := step.Store.Artifact(step.ctx, check.OutputArtifact)
	return err == nil && !artifact.Truncated && artifact.OwnerKind == "sessions" && artifact.AttemptID == check.AttemptID &&
		artifact.Kind == "tdd_check:"+ref.CheckID && namedRegressionResult(data, ref, want)
}

func regressionResultError(message string, exit int) bool {
	return message == "" || exit == 1 && message == "exit status 1"
}

func declaresRegressionTest(body []byte, name string) bool {
	file, err := parser.ParseFile(token.NewFileSet(), "", body, 0)
	if err != nil {
		return false
	}
	return slices.ContainsFunc(file.Decls, func(decl ast.Decl) bool {
		fn, ok := decl.(*ast.FuncDecl)
		return ok && fn.Recv == nil && fn.Name.Name == name
	})
}

func regressionPackage(ctx context.Context, cwd, commit, dir string) string {
	for at := dir; ; at = path.Dir(at) {
		_, body := regressionRevisionFile(ctx, cwd, commit, path.Join(at, "go.mod"))
		if module := modfile.ModulePath(body); module != "" {
			if at == "." {
				return path.Join(module, dir)
			}
			return path.Join(module, strings.TrimPrefix(strings.TrimPrefix(dir, at), "/"))
		}
		if at == "." {
			return ""
		}
	}
}

// Match the trusted TDD manifest format against exact tracked bytes. Refuse
// symlinks, non-files, and large content before reading from Git.
func regressionRevisionFile(ctx context.Context, cwd, commit, file string) (string, []byte) {
	if !safeRegressionPath(file) || !validRegressionCommit(commit) {
		return "", nil
	}
	run := func(args ...string) ([]byte, bool) {
		cmd := process.Command(ctx, "git", args...)
		cmd.Dir = cwd
		var out bytes.Buffer
		cmd.Stdout = &out
		err := process.Run(cmd)
		return out.Bytes(), err == nil
	}
	raw, ok := run("--literal-pathspecs", "ls-tree", "-z", commit, "--", file)
	entry, name, found := strings.Cut(strings.TrimSuffix(string(raw), "\x00"), "\t")
	fields := strings.Fields(entry)
	if !ok || !found || name != file || len(fields) != 3 || fields[1] != "blob" ||
		(fields[0] != "100644" && fields[0] != "100755") || !validRegressionCommit(fields[2]) {
		return "", nil
	}
	size, ok := run("cat-file", "-s", fields[2])
	length, err := strconv.Atoi(strings.TrimSpace(string(size)))
	if !ok || err != nil || length < 0 || length > 1024*1024 {
		return "", nil
	}
	body, ok := run("cat-file", "blob", fields[2])
	if !ok || len(body) != length {
		return "", nil
	}
	return fields[0] + ":" + model.Fingerprint(body), body
}

func validRegressionCommit(s string) bool {
	return (len(s) == 40 || len(s) == 64) &&
		strings.IndexFunc(s, func(r rune) bool { return !strings.ContainsRune("0123456789abcdef", r) }) < 0
}

func (step *taskStep) rememberReviewRegressions(review model.Review) error {
	if !reviewRegressionEnabled(step.project) || !Accepted(review, step.task.ChecksPassed) {
		return nil
	}
	seen := map[string]bool{}
	for _, lesson := range step.verifiedRegressions {
		lesson.Review = review.Provenance.ReviewID
		key := lesson.Project + ":" + evidenceDigest([]any{lesson.Finding.File, lesson.Finding.Regression})
		if seen[key] {
			continue
		}
		seen[key] = true
		record, err := step.Store.Get(step.ctx, reviewRegressionKind, key)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return err
		}
		step.pending = append(step.pending, store.Change{Kind: reviewRegressionKind, ID: key, Expected: record.Version, Value: lesson})
	}
	return nil
}

func (a *agentRun) reviewRegressionPrompt(budget int) string {
	if a.input.Role != "code" || a.input.Purpose != "" || a.task.Stage != "coding" || a.task.Plan == nil ||
		!reviewRegressionEnabled(a.project) || !validRegressionCommit(a.index.Commit) {
		return ""
	}
	rows, err := a.Store.ListReviewRegressionLessons(a.ctx, a.project.ID)
	if err != nil {
		return ""
	}
	var paths []string
	for _, unit := range a.task.Plan.Units {
		if unit.ID == a.input.UnitID {
			paths = unit.AllowedPaths
			break
		}
	}
	if len(paths) == 0 {
		return ""
	}
	const heading = "\nVerified past regressions (advisory; preserve these tests):\n"
	if budget <= len(heading) {
		return ""
	}
	prompt := heading
	selected := 0
	for _, row := range rows {
		if selected == maxRegressionRecall {
			break
		}
		lesson, err := store.Decode[reviewRegressionLesson](row)
		if err != nil || lesson.Project != a.project.ID || lesson.Policy != a.project.PolicyHash ||
			lesson.Plan == a.task.ID || !lesson.Finding.Resolved || !supportedReviewRegression(a.project, lesson.Finding) {
			continue
		}
		if !slices.ContainsFunc(paths, func(p string) bool { return policy.Match(p, lesson.Finding.File) }) {
			continue
		}
		r := lesson.Finding.Regression
		source, _ := regressionRevisionFile(a.ctx, a.input.CWD, a.index.Commit, r.TestFile)
		if source == "" || source != lesson.TestSource {
			continue
		}
		if regressionPackage(a.ctx, a.input.CWD, a.index.Commit, path.Dir(r.TestFile)) != r.Package {
			continue
		}
		note, ok := a.reviewRegressionSourceNote(lesson)
		if !ok {
			continue
		}
		line := jsonText(map[string]string{
			"path": lesson.Finding.File, "test_file": r.TestFile, "test": r.Test, "check_id": r.CheckID,
			"lesson": string(store.Prefix([]byte(store.RedactText(note)), 200)),
		}) + "\n"
		if len(prompt)+len(line) > budget {
			continue
		}
		prompt += line
		selected++
	}
	if selected == 0 {
		return ""
	}
	return prompt
}

func (a *agentRun) reviewRegressionSourceNote(lesson reviewRegressionLesson) (string, bool) {
	record, err := a.Store.Get(a.ctx, "reviews", lesson.Review)
	if err != nil {
		return "", false
	}
	source, err := store.Decode[model.Review](record)
	p := source.Provenance
	if err != nil || p == nil || p.ReviewID != lesson.Review || p.Task != lesson.Plan ||
		p.Head != lesson.Head || p.PolicyHash != lesson.Policy || !Accepted(source, true) {
		return "", false
	}
	for _, f := range source.Findings {
		if f.ID == lesson.Finding.ID && f.File == lesson.Finding.File && f.Blocking && f.Resolved &&
			f.Regression != nil && *f.Regression == *lesson.Finding.Regression {
			return f.Message, true
		}
	}
	return "", false
}
