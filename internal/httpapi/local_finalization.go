package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"

	"whirlwind/internal/control"
	"whirlwind/internal/model"
	"whirlwind/internal/process"
	"whirlwind/internal/store"
)

const finalizationDiffPageBytes = 64 * 1024
const finalizationDiffScanLimit = 64 * 1024 * 1024
const finalizationDiffLineLimit = 256 * 1024

type boundedOutput struct {
	data     []byte
	limit    int
	overflow bool
}

func (output *boundedOutput) Write(value []byte) (int, error) {
	remaining := output.limit - len(output.data)
	if remaining > 0 {
		if remaining > len(value) {
			remaining = len(value)
		}
		output.data = append(output.data, value[:remaining]...)
	}
	if remaining < len(value) {
		output.overflow = true
	}
	return len(value), nil
}

func (output *boundedOutput) String() string { return string(output.data) }

func safeGitEnvironment(environment []string) []string {
	result := make([]string, 0, len(environment)+2)
	for _, entry := range environment {
		key, _, _ := strings.Cut(entry, "=")
		if key == "GIT_CONFIG" || strings.HasPrefix(key, "GIT_CONFIG_") || strings.HasPrefix(key, "GIT_OBJECT_") || strings.HasPrefix(key, "GIT_ALTERNATE_") || strings.Contains(" GIT_DIR GIT_WORK_TREE GIT_INDEX_FILE GIT_EXTERNAL_DIFF GIT_PAGER GIT_DIFF_OPTS ", " "+key+" ") {
			continue
		}
		result = append(result, entry)
	}
	result = append(result, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_OPTIONAL_LOCKS=0")
	return result
}

func (s *Server) approveLocalFinalization(ctx context.Context, command LocalCommand) (json.RawMessage, error) {
	if command.ExpectedVersion < 1 || command.IdempotencyKey == "" {
		return nil, errors.New("local finalization approval requires expected task version and idempotency key")
	}
	if _, err := localID(command.PlanID); err != nil {
		return nil, err
	}
	var approval model.LocalFinalizationApproval
	if err := json.Unmarshal(localPayload(command.Payload), &approval); err != nil {
		return nil, err
	}
	if err := validateFinalizationApproval(approval); err != nil {
		return nil, err
	}
	if s.Engine == nil {
		return nil, errors.New("local workflow engine unavailable")
	}
	task, err := s.Engine.ApproveLocalFinalization(ctx, command.PlanID, command.ExpectedVersion, approval, command.IdempotencyKey)
	if err != nil {
		return nil, err
	}
	body, err := json.Marshal(task)
	return body, err
}

func validateFinalizationApproval(approval model.LocalFinalizationApproval) error {
	if approval.PlanVersion < 1 || approval.ApprovedPlanHash == "" || approval.ReviewedCommit == "" || approval.ReviewID == "" || approval.VerificationID == "" || approval.PolicyHash == "" {
		return errors.New("local finalization approval requires the exact approved plan, candidate, review, verification, and policy identities")
	}
	return nil
}

func (s *Server) inspectFinalization(ctx context.Context, command LocalCommand) (json.RawMessage, error) {
	if command.DiffOffset < 0 || command.DiffOffset > finalizationDiffScanLimit {
		return nil, errors.New("finalization diff offset is outside the supported range")
	}
	record, err := s.Store.Get(ctx, "execution_plans", command.PlanID)
	if err != nil {
		return nil, err
	}
	task, err := store.Decode[model.ExecutionPlan](record)
	if err != nil {
		return nil, err
	}
	review, adherence, accepted, err := s.Engine.LoadAcceptedReviewReport(ctx, command.PlanID)
	if err != nil {
		return nil, err
	}
	project, err := s.Engine.Project(ctx, task.ProjectID)
	if err != nil {
		return nil, err
	}
	view := control.FinalizationReport{Task: task, Review: review, Adherence: adherence, ApprovedPlanHash: task.ApprovedPlanHash(), PolicyHash: project.PolicyHash, Accepted: accepted}
	if task.Stage == "approval" {
		if !accepted {
			return nil, errors.New("critical candidate no longer has an accepted review report")
		}
		view.Diff, err = exactCandidateDiffPage(ctx, task, command.DiffOffset)
		if err != nil {
			return nil, err
		}
	} else if task.Delivery != nil {
		view.Diff, err = pageStoredDiff(task.Delivery.Diff, command.DiffOffset)
		if err != nil {
			return nil, err
		}
		if task.Delivery.Stage == "complete" {
			preview, previewErr := control.BuildLocalPushPreview(task, project)
			if previewErr == nil && !accepted {
				previewErr = errors.New("stored delivery no longer has accepted review and verification evidence")
			}
			if previewErr == nil {
				previewErr = verifyLocalPushReference(ctx, project.Path, task.Delivery)
			}
			if previewErr != nil {
				preview = control.LocalPushPreview{Reason: previewErr.Error()}
			}
			view.Push = &preview
		}
	}
	return json.Marshal(view)
}

func verifyLocalPushReference(ctx context.Context, checkout string, delivery *model.LocalDelivery) error {
	if checkout == "" || delivery == nil || delivery.Branch == "" {
		return errors.New("stored local delivery is missing its checkout or branch")
	}
	return verifyLocalPushReferenceWith(delivery, func(args ...string) (string, error) {
		output, _, err := runBoundedGit(ctx, checkout, 256, args...)
		return strings.TrimSpace(output), err
	})
}

func verifyLocalPushReferenceWith(delivery *model.LocalDelivery, run func(...string) (string, error)) error {
	if delivery == nil || delivery.Branch == "" {
		return errors.New("stored local delivery is missing its checkout or branch")
	}
	ref := "refs/heads/" + delivery.Branch
	if _, err := run("check-ref-format", ref); err != nil {
		return fmt.Errorf("stored local delivery branch is invalid: %w", err)
	}
	commit, err := run("rev-parse", "--verify", "--end-of-options", ref+"^{commit}")
	if err != nil || commit != delivery.DeliveryCommit {
		return errors.Join(errors.New("stored local delivery branch no longer points at the receipt commit"), err)
	}
	tree, err := run("rev-parse", "--verify", "--end-of-options", delivery.DeliveryCommit+"^{tree}")
	if err != nil || tree != delivery.Tree {
		return errors.Join(errors.New("stored local delivery commit no longer matches the receipt tree"), err)
	}
	return nil
}

func exactCandidateDiffPage(ctx context.Context, task model.ExecutionPlan, offset int64) (control.FinalizationDiffPage, error) {
	if task.Worktree == "" || !model.ValidGitObjectID(task.Base) || !model.ValidGitObjectID(task.ReviewedCommit) {
		return control.FinalizationDiffPage{}, errors.New("critical candidate is missing its worktree or pinned commit identities")
	}
	head, _, err := runBoundedGit(ctx, task.Worktree, finalizationDiffScanLimit, "rev-parse", "HEAD")
	if err != nil {
		return control.FinalizationDiffPage{}, err
	}
	if strings.TrimSpace(head) != task.ReviewedCommit {
		return control.FinalizationDiffPage{}, fmt.Errorf("critical candidate changed after review: expected %s, found %s", task.ReviewedCommit, head)
	}
	status, statusOverflow, err := runBoundedGit(ctx, task.Worktree, finalizationDiffScanLimit, "status", "--porcelain", "--untracked-files=all")
	if err != nil {
		return control.FinalizationDiffPage{}, err
	}
	if status != "" || statusOverflow {
		return control.FinalizationDiffPage{}, errors.New("critical candidate worktree changed after review; refresh review before local finalization")
	}
	return runCandidateDiffPage(ctx, task, offset)
}

func runCandidateDiffPage(ctx context.Context, task model.ExecutionPlan, offset int64) (control.FinalizationDiffPage, error) {
	output := &diffPageWriter{offset: offset}
	diagnostics := &boundedOutput{limit: 4096}
	command := process.Command(ctx, "git", "-c", "core.pager=cat", "-c", "diff.external=", "diff", "--no-ext-diff", "--no-textconv", "--binary", task.Base+"..."+task.ReviewedCommit)
	command.Dir = task.Worktree
	command.Env = safeGitEnvironment(command.Env)
	command.Stdout, command.Stderr = output, diagnostics
	if err := process.Run(command); err != nil {
		return control.FinalizationDiffPage{}, fmt.Errorf("git candidate diff failed: %w: %s", err, diagnostics.String())
	}
	return output.page()
}

type diffPageWriter struct {
	line        []byte
	content     []byte
	offset      int64
	total       int64
	nextOffset  int64
	pageFull    bool
	hasMore     bool
	overflow    bool
	lineTooLong bool
}

func (writer *diffPageWriter) Write(value []byte) (int, error) {
	for _, char := range value {
		position := writer.total
		writer.total++
		if writer.total > finalizationDiffScanLimit {
			writer.overflow = true
			continue
		}
		if position < writer.offset {
			continue
		}
		if writer.pageFull {
			writer.hasMore = true
			continue
		}
		writer.line = append(writer.line, char)
		if len(writer.line) > finalizationDiffLineLimit {
			writer.lineTooLong = true
			writer.line = nil
			writer.pageFull = true
			writer.hasMore = true
			continue
		}
		if char == '\n' {
			writer.appendLine()
		}
	}
	return len(value), nil
}

func (writer *diffPageWriter) appendLine() {
	if len(writer.content) > 0 && len(writer.content)+len(writer.line) > finalizationDiffPageBytes {
		writer.pageFull = true
		writer.hasMore = true
		writer.line = nil
		return
	}
	writer.content = append(writer.content, writer.line...)
	writer.line = nil
	writer.nextOffset = writer.total
	if len(writer.content) >= finalizationDiffPageBytes {
		writer.pageFull = true
	}
}

func (writer *diffPageWriter) page() (control.FinalizationDiffPage, error) {
	if writer.overflow {
		return control.FinalizationDiffPage{}, fmt.Errorf("exact candidate diff exceeds the %d-byte scan limit", finalizationDiffScanLimit)
	}
	if writer.lineTooLong {
		return control.FinalizationDiffPage{}, fmt.Errorf("exact candidate diff contains a line longer than %d bytes", finalizationDiffLineLimit)
	}
	if writer.offset > writer.total {
		return control.FinalizationDiffPage{}, errors.New("finalization diff offset is past the end of the exact candidate diff")
	}
	if len(writer.line) > 0 && !writer.pageFull {
		if len(writer.content) > 0 && len(writer.content)+len(writer.line) > finalizationDiffPageBytes {
			writer.hasMore = true
		} else {
			writer.content = append(writer.content, writer.line...)
			writer.nextOffset = writer.total
		}
	}
	if writer.nextOffset == 0 {
		writer.nextOffset = writer.offset
	}
	return control.FinalizationDiffPage{Content: string(writer.content), Offset: writer.offset, NextOffset: writer.nextOffset, HasMore: writer.hasMore}, nil
}

func pageStoredDiff(diff string, offset int64) (control.FinalizationDiffPage, error) {
	writer := &diffPageWriter{offset: offset}
	_, _ = writer.Write([]byte(diff))
	return writer.page()
}

func runBoundedGit(ctx context.Context, worktree string, limit int, args ...string) (string, bool, error) {
	command := process.Command(ctx, "git", args...)
	command.Dir = worktree
	command.Env = safeGitEnvironment(command.Env)
	output := &boundedOutput{limit: limit}
	diagnostics := &boundedOutput{limit: 4096}
	command.Stdout, command.Stderr = output, diagnostics
	if err := process.Run(command); err != nil {
		return "", false, fmt.Errorf("git %v failed: %w: %s", args, err, diagnostics.String())
	}
	return output.String(), output.overflow, nil
}
