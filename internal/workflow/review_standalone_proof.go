package workflow

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"unicode/utf8"

	"whirlwind/internal/model"
	"whirlwind/internal/store"
	"whirlwind/internal/verification"
)

// Standalone jobs own their journal and lifecycle evidence. Never manufacture
// legacy in-process runtime rows to make a standalone result look accepted.
func (e *Engine) validateStandaloneCheckProof(ctx context.Context, input runtimeProofInput) error {
	project, err := e.Project(ctx, input.task.ProjectID)
	if err != nil {
		return err
	}
	step := taskStep{Engine: e, ctx: ctx, task: input.task, project: project}
	qualified, err := step.validatedReviewRunnerReport(input.provenance.Head)
	if err != nil {
		return err
	}
	for _, result := range qualified.Results {
		if result.Name != input.check.Name {
			continue
		}
		if !runtimeIdentityComplete(result.Runtime) || !reflect.DeepEqual(result.Runtime, input.result.Runtime) || !reflect.DeepEqual(result.Command, input.result.Command) || !reflect.DeepEqual(result.ExitCode, input.result.ExitCode) {
			return errors.New("standalone check proof does not match retained command result")
		}
		return e.validateStandaloneResultContent(ctx, result, input.result)
	}
	return errors.New("standalone check missing from complete runner report")
}

func (e *Engine) validateStandaloneResultContent(ctx context.Context, result, saved verification.Result) error {
	artifact, err := e.Store.ArtifactMetadata(ctx, saved.OutputArtifact)
	if err != nil {
		return fmt.Errorf("standalone check %q output artifact unavailable: %w", saved.Name, err)
	}
	full := result.Output
	if utf8.ValidString(full) {
		full = store.RedactText(full)
	}
	// The compact report keeps a preview, while the artifact binds the full
	// output. Qlty has already restored its full artifact for SARIF validation.
	wantOutput := full
	if !isQltyCommand(result.Command) {
		wantOutput = store.RedactText(verificationOutputPreview(result.Output))
	}
	if artifact.SHA256 != model.Fingerprint([]byte(full)) || artifact.Bytes != len(full) ||
		result.Passed != saved.Passed || store.RedactText(result.Error) != saved.Error ||
		wantOutput != saved.Output || store.RedactText(result.Diagnostics) != saved.Diagnostics ||
		(result.Truncated || artifact.Truncated) != saved.Truncated {
		return errors.New("standalone check outcome or content changed after verification")
	}
	return nil
}
