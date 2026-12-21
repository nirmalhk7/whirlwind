package workflow

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"unicode/utf8"

	"whirlwind/internal/model"
)

const inspectionFileName = "evidence.txt"
const maxInspectionFileBytes = 128 << 10

var errInspectionFileUnavailable = errors.New("the pinned finding file is unavailable as bounded text evidence")

type inspectionView struct {
	directory string
	content   []byte
}

func (step *taskStep) openInspectionView(ctx context.Context, work *model.ReviewInspection) (inspectionView, error) {
	blob, err := step.inspectionBlob(ctx, work)
	if errors.Is(err, errInspectionFileUnavailable) {
		return inspectionView{}, nil
	}
	if err != nil {
		return inspectionView{}, err
	}
	directory, err := os.MkdirTemp("", "whirlwind-inspection-")
	if err != nil {
		return inspectionView{}, err
	}
	if err := os.WriteFile(filepath.Join(directory, inspectionFileName), blob, 0400); err != nil {
		return inspectionView{}, errors.Join(err, os.RemoveAll(directory))
	}
	return inspectionView{directory: directory, content: blob}, nil
}

func inspectionPrompt(work *model.ReviewInspection) string {
	return fmt.Sprintf("Independently inspect this blocking finding against %s, the sole file in your read-only view. "+
		"Return JSON {disposition,line,text,summary}. Use confirmed or dismissed, the exact 1-based line number and its verbatim text, "+
		"and a short explanation. If uncertain, use confirmed.\nCandidate: %s\nOriginal file: %q\nFinding: %q",
		inspectionFileName, work.Source.Head, work.Finding.File, work.Finding.Message)
}

func (step *taskStep) verifyInspectionView(view inspectionView, commit string) error {
	if err := step.ensureReadOnly(commit); err != nil {
		return err
	}
	if !view.unchanged() {
		return errors.New("read-only Reviewer changed the inspection view")
	}
	return nil
}

func (view inspectionView) unchanged() bool {
	files, err := os.ReadDir(view.directory)
	if err != nil || len(files) != 1 || files[0].Name() != inspectionFileName {
		return false
	}
	info, err := files[0].Info()
	if err != nil || !info.Mode().IsRegular() || info.Size() != int64(len(view.content)) {
		return false
	}
	root, err := os.OpenRoot(view.directory)
	if err != nil {
		return false
	}
	defer root.Close()
	file, err := root.ReadFile(inspectionFileName)
	return err == nil && bytes.Equal(file, view.content)
}

func (step *taskStep) inspectionBlob(ctx context.Context, work *model.ReviewInspection) ([]byte, error) {
	head, file := work.Source.Head, work.Finding.File
	meta, err := flightGit(ctx, step.task.Worktree, head, "ls-tree", "-l", head, "--", file)
	if err != nil {
		return nil, err
	}
	object, err := boundedInspectionBlobID(meta)
	if err != nil {
		return nil, err
	}
	blob, err := flightGit(ctx, step.task.Worktree, head, "cat-file", "blob", object)
	if err == nil && !isInspectionText(blob) {
		err = errInspectionFileUnavailable
	}
	return blob, err
}

func boundedInspectionBlobID(treeEntry []byte) (string, error) {
	fields := bytes.Fields(treeEntry)
	if len(fields) < 5 || !bytes.Equal(fields[1], []byte("blob")) {
		return "", errInspectionFileUnavailable
	}
	switch string(fields[0]) {
	case "100644", "100755":
	default:
		return "", errInspectionFileUnavailable
	}
	object := string(fields[2])
	size, err := strconv.Atoi(string(fields[3]))
	if err != nil || size > maxInspectionFileBytes || !flightObjectID(object) {
		return "", errInspectionFileUnavailable
	}
	return object, nil
}

func isInspectionText(blob []byte) bool {
	return len(blob) <= maxInspectionFileBytes && utf8.Valid(blob) && !bytes.ContainsRune(blob, 0)
}

func (step *taskStep) inspectionLineMatches(ctx context.Context, work *model.ReviewInspection, result model.InspectionResult) bool {
	blob, err := step.inspectionBlob(ctx, work)
	if err != nil {
		return false
	}
	line := 0
	for source := range bytes.SplitSeq(blob, []byte("\n")) {
		line++
		if line == result.Line {
			return string(source) == result.Text
		}
	}
	return false
}
