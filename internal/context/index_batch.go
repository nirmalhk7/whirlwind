package context

import (
	"bufio"
	"context"
	"errors"
	"io"
	"os/exec"
	"strconv"
	"strings"
)

type sourceBatch struct {
	in  io.Writer
	out *bufio.Reader
}

// A single Git process streams bounded blobs. Keep the per-path reader for
// small deltas, non-blob objects, and Git installations without batch-command.
func sourceReader(ctx context.Context, cwd, head string, paths []string) (func(string) (Entry, bool), func()) {
	direct := func(path string) (Entry, bool) { return readSourceEntry(ctx, cwd, head, path) }
	idle := func() {}
	if len(paths) < 2 {
		return direct, idle
	}
	batch, stop, err := openSourceBatch(ctx, cwd)
	if err != nil {
		return direct, idle
	}
	closeBatch := func() {
		if batch != nil {
			stop()
			batch = nil
		}
	}
	read := func(path string) (Entry, bool) {
		if batch == nil || strings.ContainsAny(path, "\n\r") {
			return direct(path)
		}
		if !sourcePathAllowed(path) {
			return Entry{}, false
		}
		body, fallback, err := batch.blob(head + ":" + path)
		if err != nil {
			closeBatch()
			return direct(path)
		}
		if fallback {
			return direct(path)
		}
		if body == nil {
			return Entry{}, false
		}
		return parseSourceBlob(path, body)
	}
	return read, closeBatch
}

func openSourceBatch(ctx context.Context, cwd string) (*sourceBatch, func(), error) {
	run, cancel := context.WithCancel(ctx)
	cmd := exec.CommandContext(run, "git", "-C", cwd, "cat-file", "--batch-command")
	stdin, err := cmd.StdinPipe()
	if err != nil {
		cancel()
		return nil, nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		cancel()
		_ = stdin.Close()
		return nil, nil, err
	}
	if err := cmd.Start(); err != nil {
		cancel()
		return nil, nil, err
	}
	return &sourceBatch{stdin, bufio.NewReader(stdout)}, func() {
		cancel()
		_ = stdin.Close()
		_ = cmd.Wait()
	}, nil
}

func (b *sourceBatch) blob(ref string) ([]byte, bool, error) {
	header, err := b.request("info", ref)
	if err != nil {
		return nil, false, err
	}
	if header == ref+" missing" {
		return nil, false, nil
	}
	fields := strings.Fields(header)
	if len(fields) != 3 || fields[1] != "blob" {
		return nil, true, nil
	}
	size, err := strconv.Atoi(fields[2])
	if err != nil || size < 0 {
		return nil, false, errors.New("invalid Git blob size")
	}
	if size > maxSourceBlobBytes {
		return nil, false, nil
	}
	actual, err := b.request("contents", fields[0])
	if err != nil || actual != header {
		return nil, false, errors.New("inconsistent Git blob header")
	}
	body := make([]byte, size)
	if _, err = io.ReadFull(b.out, body); err != nil {
		return nil, false, err
	}
	if delim, err := b.out.ReadByte(); err != nil || delim != '\n' {
		return nil, false, errors.New("invalid Git blob delimiter")
	}
	return body, false, nil
}

func (b *sourceBatch) request(command, object string) (string, error) {
	if _, err := io.WriteString(b.in, command+" "+object+"\n"); err != nil {
		return "", err
	}
	line, err := b.out.ReadSlice('\n')
	return strings.TrimSuffix(string(line), "\n"), err
}
