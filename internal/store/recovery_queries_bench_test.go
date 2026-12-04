package store

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"

	"whirlwind/internal/model"
)

func BenchmarkRecoveryActionHistory(b *testing.B) {
	for _, chunks := range []int{100, 10000, 100000} {
		b.Run(fmt.Sprint(chunks), func(b *testing.B) {
			benchmarkRecoveryActionHistory(b, chunks)
		})
	}
}

func benchmarkRecoveryActionHistory(b *testing.B, chunks int) {
	ctx := context.Background()
	path := filepath.Join(b.TempDir(), "state.db")
	database, err := Open(path)
	if err != nil {
		b.Fatal(err)
	}
	if err := database.Put(ctx, "sessions", "run", model.Attempt{AttemptID: "run"}, 0); err != nil {
		b.Fatal(err)
	}
	seedRecoveryEvents(b, database, chunks)
	if err := database.Close(); err != nil {
		b.Fatal(err)
	}
	database, err = Open(path)
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { _ = database.Close() })
	for b.Loop() {
		boundaries, err := database.AttemptActionEvents(ctx, "run")
		if err != nil || len(boundaries) != 3 || boundaries[0].Kind != "whirlwind/action_started" ||
			boundaries[1].Kind != "whirlwind/action_result" || boundaries[2].Kind != "whirlwind/terminal/exit" {
			b.Fatalf("unexpected durable action history: %+v, %v", boundaries, err)
		}
	}
}

func seedRecoveryEvents(b *testing.B, database *Store, chunks int) {
	b.Helper()
	const sequence = `WITH RECURSIVE chunks(i) AS (
		VALUES(1) UNION ALL SELECT i + 1 FROM chunks WHERE i < ?
	) `
	if _, err := database.DB.Exec(sequence+`
		INSERT INTO artifacts(id,attempt_id,kind,content_type,bytes,stored_bytes,sha256,truncated,created_at,content)
		SELECT 'artifact-' || i, 'run', 'output', 'text/plain', 32, 32, '', 0, '', zeroblob(32) FROM chunks
	`, chunks); err != nil {
		b.Fatal(err)
	}
	if _, err := database.DB.Exec(sequence+`
		INSERT INTO attempt_events(attempt_id,kind,artifact_id,created_at)
		SELECT 'run', CASE i WHEN 1 THEN 'whirlwind/action_started'
			WHEN 2 THEN 'whirlwind/action_result' WHEN ? THEN 'whirlwind/terminal/exit'
			ELSE 'whirlwind/terminal/output' END, 'artifact-' || i, '' FROM chunks
	`, chunks, chunks); err != nil {
		b.Fatal(err)
	}
}
