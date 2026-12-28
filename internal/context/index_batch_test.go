package context

import (
	"bufio"
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestSourceBatchReadsExactBlobsAndSkipsLargePayload(t *testing.T) {
	dir := t.TempDir()
	testGit(t, dir, "init")
	writeWorkingFile(t, dir, "file with spaces.go", "package example\n\nfunc Example(){}\n")
	writeWorkingFile(t, dir, "empty.go", "")
	writeWorkingFile(t, dir, "binary", "\x00ignored")
	writeWorkingFile(t, dir, "huge", strings.Repeat(" ", maxSourceBlobBytes+1))
	writeWorkingFile(t, dir, "node_modules/ignored.ts", "export const x = 0")
	if err := os.Symlink("file with spaces.go", filepath.Join(dir, "link.go")); err != nil {
		t.Fatal(err)
	}
	testGit(t, dir, "add", ".")
	testGit(t, dir, "commit", "-m", "initial")
	paths := []string{"file with spaces.go", "empty.go", "missing", "huge", "binary", "node_modules/ignored.ts", "link.go"}
	read, closeBatch := sourceReader(t.Context(), dir, "HEAD", paths)
	defer closeBatch()
	for _, p := range paths {
		got, ok := read(p)
		want, found := readSourceEntry(t.Context(), dir, "HEAD", p)
		if ok != found || !reflect.DeepEqual(got, want) {
			t.Errorf("batched entry differs for %q", p)
		}
	}
	var request bytes.Buffer
	batch := sourceBatch{&request, bufio.NewReader(strings.NewReader("123 blob 262145\n"))}
	body, fallback, err := batch.blob("HEAD:huge")
	if err != nil || fallback || body != nil || request.String() != "info HEAD:huge\n" {
		t.Fatalf("oversized blob should never be requested: %q %v %v", request.String(), fallback, err)
	}
}

func TestBatchIndexColdAndIncrementalProduceSamePrompts(t *testing.T) {
	dir := t.TempDir()
	testGit(t, dir, "init")
	writeWorkingFile(t, dir, "old.go", "package example\nfunc RenameMe() {}\n")
	writeWorkingFile(t, dir, "delete.go", "package example\nfunc DeleteMe() {}\n")
	writeWorkingFile(t, dir, "edit.go", "package example\nfunc Before() {}\n")
	testGit(t, dir, "add", ".")
	testGit(t, dir, "commit", "-m", "initial")
	before, err := Build(t.Context(), dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	testGit(t, dir, "mv", "old.go", "new.go")
	testGit(t, dir, "rm", "delete.go")
	writeWorkingFile(t, dir, "edit.go", "package example\nfunc After() {}\n")
	writeWorkingFile(t, dir, "example_test.go", "package example\nfunc TestExample() {}\n")
	testGit(t, dir, "add", ".")
	testGit(t, dir, "commit", "-m", "changed")
	cold, err := Build(t.Context(), dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	warm, err := Build(t.Context(), dir, &before)
	if err != nil {
		t.Fatal(err)
	}
	assertIndexPathsAbsent(t, warm, "old.go", "delete.go")
	if !reflect.DeepEqual(warm.Files, cold.Files) || warm.Version != before.Version+1 {
		t.Fatal("incremental source index differs from cold index after rename, delete and edit")
	}
	assertBatchPackParity(t, dir, cold)
}

func assertBatchPackParity(t *testing.T, dir string, actual Index) {
	t.Helper()
	paths, err := git(t.Context(), dir, "ls-tree", "-r", "--name-only", actual.Commit)
	if err != nil {
		t.Fatal(err)
	}
	direct := Index{Commit: actual.Commit, Files: map[string]Entry{}}
	for _, p := range strings.Split(paths, "\n") {
		if entry, ok := readSourceEntry(t.Context(), dir, actual.Commit, p); ok {
			direct.Files[p] = entry
		}
	}
	for _, role := range []string{"ideate", "plan", "code", "review", "finalize"} {
		req := PackRequest{Required: "Follow the approved plan.", Query: "example RenameMe After", Role: role}
		want, err := direct.Pack(req)
		if err != nil {
			t.Fatal(err)
		}
		got, err := actual.Pack(req)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("context pack changed for %s", role)
		}
	}
}

func TestSourceBatchFallsBackWhenBatchCommandIsUnavailable(t *testing.T) {
	dir := t.TempDir()
	testGit(t, dir, "init")
	writeWorkingFile(t, dir, "one.go", "package one")
	writeWorkingFile(t, dir, "two.go", "package two")
	testGit(t, dir, "add", ".")
	testGit(t, dir, "commit", "-m", "initial")
	interceptBatchCommand(t, "exit 129")
	got, err := Build(t.Context(), dir, nil)
	if err != nil || len(got.Files) != 2 {
		t.Fatalf("fallback lost source entries: %+v, %v", got, err)
	}
}

func interceptBatchCommand(t *testing.T, command string) {
	t.Helper()
	binary, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	wrapper := t.TempDir()
	if err := os.WriteFile(filepath.Join(wrapper, "git"), []byte("#!/bin/sh\nif [ \"$3\" = cat-file ]; then "+command+"; fi\nexec \"$REAL_GIT\" \"$@\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("REAL_GIT", binary)
	t.Setenv("PATH", wrapper+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func TestCancelledBlobReadCannotPublishPartialIndex(t *testing.T) {
	dir := t.TempDir()
	testGit(t, dir, "init")
	writeWorkingFile(t, dir, "one.go", "package one")
	testGit(t, dir, "add", ".")
	testGit(t, dir, "commit", "-m", "initial")
	marker := filepath.Join(t.TempDir(), "reading")
	t.Setenv("READ_MARKER", marker)
	interceptBatchCommand(t, `: > "$READ_MARKER"; exec sleep 30`)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := Build(ctx, dir, nil)
		done <- err
	}()
	for {
		if _, err := os.Stat(marker); err == nil {
			break
		}
		select {
		case err := <-done:
			t.Fatalf("build finished before blob read: %v", err)
		case <-time.After(10 * time.Millisecond):
		}
	}
	cancel()
	if err := <-done; err != context.Canceled {
		t.Fatalf("cancelled build returned %v, want context.Canceled", err)
	}
}

func BenchmarkSourceIndex(b *testing.B) {
	dir := filepath.Join("..", "..")
	head, err := git(b.Context(), dir, "rev-parse", "HEAD")
	if err != nil {
		b.Fatal(err)
	}
	raw, err := git(b.Context(), dir, "ls-tree", "-r", "--name-only", head)
	if err != nil {
		b.Fatal(err)
	}
	paths := strings.Split(raw, "\n")
	b.Run("PerFile", func(b *testing.B) {
		benchmarkSourceIndex(b, dir, head, paths, func(ctx context.Context, cwd, head string, _ []string) (func(string) (Entry, bool), func()) {
			return func(path string) (Entry, bool) { return readSourceEntry(ctx, cwd, head, path) }, func() {}
		})
	})
	b.Run("Batched", func(b *testing.B) { benchmarkSourceIndex(b, dir, head, paths, sourceReader) })
}

func benchmarkSourceIndex(b *testing.B, dir, head string, paths []string, open func(context.Context, string, string, []string) (func(string) (Entry, bool), func())) {
	b.Helper()
	b.ReportAllocs()
	for b.Loop() {
		read, closeBatch := open(b.Context(), dir, head, paths)
		for _, p := range paths {
			_, _ = read(p)
		}
		closeBatch()
	}
}
