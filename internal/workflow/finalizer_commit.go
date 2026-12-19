package workflow

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"

	"whirlwind/internal/model"
	"whirlwind/internal/process"
)

// Replay the accepted first-parent snapshots as local delivery commits. Their
// order preserves unit dependencies and repairs. The final commit carries the
// approved plan and verification identity. Neither worktree nor source refs are
// edited, and creating the Git objects invokes no hooks or signer.
func createFinalizationCommit(ctx context.Context, source string, intent model.LocalFinalization) (string, error) {
	return writeDeliveryHistory(ctx, source, intent, "")
}
func writeDeliveryHistory(ctx context.Context, source string, intent model.LocalFinalization, tag string) (string, error) {
	ancestry, err := submissionGitRun(ctx, source, "rev-list", "--first-parent", "--reverse", intent.Base+".."+intent.ReviewedCommit)
	if err != nil {
		return "", err
	}
	snapshots := strings.Fields(ancestry)
	if len(snapshots) == 0 {
		if intent.Base != intent.ReviewedCommit {
			return "", errors.New("reviewed history does not descend from the approved base")
		}
		snapshots = []string{intent.ReviewedCommit}
	} else {
		firstParent, err := submissionCommit(ctx, source, snapshots[0]+"^")
		if err != nil || firstParent != intent.Base {
			return "", errors.Join(errors.New("approved base is outside the reviewed first-parent history"), err)
		}
	}
	parent := intent.Base
	for i, snapshot := range snapshots {
		raw, err := submissionGitRun(ctx, source, "cat-file", "commit", snapshot)
		if err != nil {
			return "", err
		}
		tree, attribution, message, err := finalizationCommitSnapshot(raw)
		if err != nil {
			return "", err
		}
		message += "\n\nCheckpoint: " + snapshot
		if tag != "" {
			message += "\nIdea-CRC32: " + tag
		}
		if i == len(snapshots)-1 {
			if tree != intent.Tree {
				return "", errors.New("delivery commit differs from accepted tree")
			}
			message += fmt.Sprintf("\n\nWhirlwind local delivery\n\nPlan: %s\nPlan-Version: %d\nApproved-Document: %s\nConfiguration: %s\nAccepted-Commit: %s\nVerification: %s\nReview: %s\nPolicy: %s",
				intent.PlanID, intent.PlanVersion, intent.DocumentHash, intent.ConfigurationHash, intent.ReviewedCommit, intent.VerificationID, intent.ReviewID, intent.PolicyHash)
		}
		object := "tree " + tree + "\nparent " + parent + "\n" + attribution + "\n\n" + message + "\n"
		parent, err = writeFinalizationCommit(ctx, source, object)
		if err != nil {
			return "", err
		}
	}
	return parent, nil
}

func finalizationCommitSnapshot(raw string) (tree, attribution, message string, err error) {
	headers, message, _ := strings.Cut(raw, "\n\n")
	var author, committer string
	for _, line := range strings.Split(headers, "\n") {
		switch {
		case strings.HasPrefix(line, "tree "):
			tree = strings.TrimPrefix(line, "tree ")
		case strings.HasPrefix(line, "author "):
			author = line
		case strings.HasPrefix(line, "committer "):
			committer = line
		}
	}
	if tree == "" || author == "" || committer == "" {
		return "", "", "", errors.New("accepted commit lacks valid tree or attribution")
	}
	return tree, author + "\n" + committer, strings.TrimSpace(message), nil
}

func writeFinalizationCommit(ctx context.Context, source, object string) (string, error) {
	cmd := process.Command(ctx, "git", "--literal-pathspecs", "hash-object", "-t", "commit", "-w", "--stdin")
	cmd.Dir = source
	cmd.Stdin = strings.NewReader(object)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := process.Run(cmd); err != nil {
		return "", fmt.Errorf("create exact-tree delivery commit: %w: %.4000s", err, stderr.Bytes())
	}
	return strings.TrimSpace(stdout.String()), nil
}
