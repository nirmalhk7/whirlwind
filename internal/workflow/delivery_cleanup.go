package workflow

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"whirlwind/internal/model"
	"whirlwind/internal/store"
	"whirlwind/internal/verification"
)

const deliveryCleanupPending = "cleanup_pending"

func (step *taskStep) saveDeliveryAndClean(commit, attempt string) (bool, error) {
	delivery := step.task.Delivery
	delivery.DeliveryCommit = commit
	delivery.Message = delivery.CheckoutCommand(step.project.Path)
	delivery.CheckoutCommands = []string{delivery.Message}
	delivery.Stage = deliveryCleanupPending
	step.task.LastAttemptID = attempt
	if err := step.Store.Put(step.ctx, "execution_plans", step.task.ID, step.task, step.record.Version); err != nil {
		return true, err
	}
	step.record.Version++
	return step.completeDeliveryCleanup()
}

func (step *taskStep) completeDeliveryCleanup() (bool, error) {
	delivery := step.task.Delivery
	commit, err := submissionCommit(step.ctx, step.project.Path, "refs/heads/"+delivery.Branch)
	if err != nil || commit != delivery.DeliveryCommit {
		return true, errors.Join(err, errors.New("delivery branch no longer points at the accepted delivery"))
	}
	if err := step.releaseDeliveryStaging(); err != nil {
		return true, fmt.Errorf("clean finalized plan %s: %w", step.task.ID, err)
	}
	delivery.Stage, delivery.FinishedAt = "complete", time.Now().UTC().Format(time.RFC3339Nano)
	step.task.Stage, step.task.Error, step.task.Wait = "complete", "", nil
	step.task.Handoff.NextAction = delivery.Message
	notice := model.Notification{ID: store.ID(), TaskID: step.task.ID, Kind: "delivery", Message: delivery.Message}
	return true, step.Store.Write(step.ctx, []store.Change{
		{Kind: "execution_plans", ID: step.task.ID, Value: step.task, Expected: step.record.Version},
		{Kind: "inbox", ID: notice.ID, Value: notice},
	}, nil)
}

func (step *taskStep) releaseDeliveryStaging() error {
	records, err := step.Store.List(step.ctx, "verification")
	if err != nil {
		return err
	}
	snapshots := map[string]bool{}
	snapshotRoot := filepath.Join(step.Root, "check-snapshots")
	for _, row := range records {
		saved, err := store.Decode[struct {
			Manifest *verification.JobManifest `json:"runner_manifest"`
			Digest   string                    `json:"runner_manifest_hash"`
		}](row)
		if err != nil {
			return err
		}
		m := saved.Manifest
		if m == nil || m.PlanID != step.task.ID || m.JobID != row.ID || m.Digest() != saved.Digest {
			continue
		}
		if err := verification.ReleaseJobStaging(*m); err != nil {
			return err
		}
		name := filepath.Base(m.Repository)
		if filepath.Dir(m.Repository) == snapshotRoot && snapshotDigestName(name) {
			snapshots[name] = true
		}
	}
	owned, err := step.Store.List(step.ctx, "coding_check_snapshots")
	if err != nil {
		return err
	}
	for _, row := range owned {
		planID, err := store.Decode[string](row)
		if err != nil {
			return err
		}
		if planID == step.task.ID && snapshotDigestName(row.ID) {
			snapshots[row.ID] = true
		}
	}
	if len(snapshots) > 0 {
		if err := removeFinalizedDirectories(snapshotRoot, snapshots); err != nil {
			return err
		}
	}
	if err := step.releaseDeliveryRuntimes(); err != nil {
		return err
	}
	return step.releaseDeliveryWorktrees()
}

func snapshotDigestName(name string) bool {
	if len(name) != 64 {
		return false
	}
	_, err := hex.DecodeString(name)
	return err == nil
}

func removeFinalizedDirectories(path string, names map[string]bool) error {
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("cleanup root is not a directory: %s", path)
	}
	root, err := os.OpenRoot(path)
	if err != nil {
		return err
	}
	defer root.Close()
	for name := range names {
		if err := root.RemoveAll(name); err != nil {
			return err
		}
	}
	return nil
}

func (step *taskStep) releaseDeliveryRuntimes() error {
	root := filepath.Join(step.Root, "sandbox")
	runtimes := map[string]bool{}
	records, err := step.Store.List(step.ctx, "sessions")
	if err != nil {
		return err
	}
	for _, row := range records {
		attempt, err := store.Decode[model.Attempt](row)
		if err != nil {
			return err
		}
		if attempt.Task != step.task.ID || attempt.ProjectID != step.project.ID {
			continue
		}
		name := filepath.Base(attempt.RuntimeDirectory)
		if filepath.Dir(attempt.RuntimeDirectory) != root || !snapshotDigestName(name) {
			continue
		}
		if !attempt.Finished {
			return fmt.Errorf("agent attempt %s is still active", row.ID)
		}
		runtimes[name] = true
	}
	if len(runtimes) == 0 {
		return nil
	}
	return removeFinalizedDirectories(root, runtimes)
}

func (step *taskStep) releaseDeliveryWorktrees() error {
	d := step.task.Delivery
	paths := []string{d.Worktree, step.task.Worktree}
	if step.task.Plan != nil {
		for _, unit := range step.task.Plan.Units {
			paths = append(paths, unit.Worktree)
		}
	}
	reviews, err := step.Store.List(step.ctx, "review_worktrees")
	if err != nil {
		return err
	}
	for _, row := range reviews {
		review, err := store.Decode[model.ReviewerWorktree](row)
		if err != nil {
			return err
		}
		if review.TaskID == step.task.ID {
			paths = append(paths, review.Worktree)
		}
	}
	project, err := submissionPath(step.project.Path)
	if err != nil {
		return err
	}
	step.gitMu.Lock()
	defer step.gitMu.Unlock()
	workspaces, err := step.Store.List(step.ctx, "workspaces")
	if err != nil {
		return err
	}
	for _, row := range workspaces {
		if !strings.HasPrefix(row.ID, step.task.ID+":") && !strings.HasPrefix(row.ID, "planning:"+step.task.ID+":v") {
			continue
		}
		saved, err := store.Decode[workspaceRecord](row)
		if err != nil {
			return err
		}
		if strings.HasPrefix(row.ID, "planning:") {
			if err := releasePlannerOutput(saved.Path, step.task.ID); err != nil {
				return err
			}
		}
		paths = append(paths, saved.Path)
	}
	for _, path := range paths {
		if err := removeDeliveryWorktree(step.ctx, project, path); err != nil {
			return err
		}
	}
	return nil
}

func releasePlannerOutput(path, id string) error {
	if path == "" || !localPlanID(id) {
		return errors.New("invalid planning workspace identity")
	}
	root, err := os.OpenRoot(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	defer root.Close()
	return root.RemoveAll(".whirlwind-plan-output-" + id)
}

func removeDeliveryWorktree(ctx context.Context, project, path string) error {
	if path == "" {
		return nil
	}
	resolved, err := canonicalPath(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil || resolved == project {
		return err
	}
	if err := submissionClean(ctx, resolved); err != nil {
		return fmt.Errorf("preserve worktree with uncommitted changes at %s: %w", path, err)
	}
	_, err = codingGit(ctx, project, "worktree", "remove", "--force", "--", resolved)
	return err
}
