package main

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"whirlwind/internal/control"
	"whirlwind/internal/store"
)

func dashboardHistoryBenchmarkFixture(b *testing.B, count int) (string, *store.Store) {
	b.Helper()
	data := b.TempDir()
	db, err := store.Open(filepath.Join(data, "whirlwind.db"))
	if err != nil {
		b.Fatal(err)
	}
	tx, err := db.DB.Begin()
	if err != nil {
		b.Fatal(err)
	}
	body := strings.Repeat("Synthetic history. ", 100)
	for i := range count {
		kind := []string{"execution_plans", "sessions", "reviews", "verification"}[i%4]
		content := fmt.Sprintf(`{"project_id":"fixture","stage":"complete","issue":{"body":%q}}`, body)
		_, err = tx.Exec("INSERT INTO resources VALUES(?,?,1,?,'same')", kind, fmt.Sprintf("%08d", count-i), content)
		if err != nil {
			b.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		b.Fatal(err)
	}
	return data, db
}

func BenchmarkDashboardOfflineHistory(b *testing.B) {
	for _, count := range []int{50, 10000} {
		b.Run(fmt.Sprint(count), func(b *testing.B) {
			data, db := dashboardHistoryBenchmarkFixture(b, count)
			if err := db.Close(); err != nil {
				b.Fatal(err)
			}
			b.ResetTimer()
			for b.Loop() {
				snapshot, err := loadReadOnlySnapshot(context.Background(), data)
				if err != nil || len(snapshot["execution_plans"]) != (count+3)/4 {
					b.Fatalf("incomplete dashboard snapshot: %v", err)
				}
			}
		})
	}
}

func BenchmarkDashboardOnlineHistory(b *testing.B) {
	for _, count := range []int{50, 10000} {
		b.Run(fmt.Sprint(count), func(b *testing.B) {
			data, db := dashboardHistoryBenchmarkFixture(b, count)
			defer db.Close()
			server, err := control.Listen(control.SocketPath(data), control.SupervisorDispatcher{DB: db.DB})
			if err != nil {
				b.Fatal(err)
			}
			defer server.Close()
			client := control.NewClient(control.SocketPath(data))
			b.ResetTimer()
			for b.Loop() {
				snapshot, err := loadOnlineSnapshot(context.Background(), data, client)
				if err != nil || len(snapshot["execution_plans"]) != (count+3)/4 {
					b.Fatalf("incomplete dashboard snapshot: %v", err)
				}
			}
		})
	}
}
