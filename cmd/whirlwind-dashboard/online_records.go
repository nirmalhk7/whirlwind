package main

import (
	"cmp"
	"context"
	"fmt"
	"slices"

	"whirlwind/internal/control"
	"whirlwind/internal/model"
	"whirlwind/internal/store"
)

func completeOnlineRecords(ctx context.Context, data string, client *control.Client, snapshot control.Snapshot, kind string) (bool, error) {
	started := false
	var cursor int64
	for {
		request := control.Request{RequestID: fmt.Sprintf("dashboard-records-%s-%d", kind, cursor), Operation: "inspect.records", ResourceID: kind, EventCursor: cursor, Limit: 100}
		var page control.RecordPage
		err := dashboardCall(ctx, client, request, &page)
		if err != nil {
			if legacySettingsUnavailable(kind, cursor, err) {
				return started, nil
			}
			if (kind == "verification" || kind == "execution_plans") && err.Error() == "inspection record exceeds safe local page size" {
				return true, readLocalDashboardRecords(ctx, data, snapshot, kind)
			}
			return started, err
		}
		started = true
		if err := validateOnlineRecordPage(page, kind, cursor); err != nil {
			return started, err
		}
		snapshot[kind] = append(snapshot[kind], page.Records...)
		if !page.HasMore {
			return started, nil
		}
		cursor = page.NextCursor
	}
}

// Large output or delivery diffs can exceed a socket page. Read those records
// from the same SQLite index and keep the rest of the snapshot online.
func readLocalDashboardRecords(ctx context.Context, data string, snapshot control.Snapshot, kind string) error {
	reader, err := store.OpenReadOnly(store.StateDatabasePath(data))
	if err != nil {
		return err
	}
	defer func() { _ = reader.Close() }()
	records, err := reader.List(ctx, kind)
	if err != nil {
		return err
	}
	slices.SortFunc(records, func(a, b model.Record) int { return cmp.Compare(a.CreatedOrder, b.CreatedOrder) })
	snapshot[kind] = records
	return nil
}

func validateOnlineRecordPage(page control.RecordPage, kind string, cursor int64) error {
	if page.Kind != kind || page.Cursor != cursor {
		return fmt.Errorf("inspection page authority changed for %s", kind)
	}
	if len(page.Records) == 0 {
		if page.HasMore {
			return fmt.Errorf("inspection cursor did not advance for %s", kind)
		}
	} else if page.NextCursor <= cursor || page.Records[len(page.Records)-1].CreatedOrder != page.NextCursor {
		return fmt.Errorf("inspection cursor did not advance for %s", kind)
	}
	return nil
}
