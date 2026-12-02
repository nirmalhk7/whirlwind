package main

import (
	"context"
	"fmt"

	"whirlwind/internal/control"
)

func completeOnlineRecords(ctx context.Context, client *control.Client, snapshot control.Snapshot, kind string) (bool, error) {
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
