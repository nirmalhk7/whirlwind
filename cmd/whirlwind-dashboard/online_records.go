package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"whirlwind/internal/control"
	"whirlwind/internal/model"
	"whirlwind/internal/store"
)

func completeOnlineRecords(ctx context.Context, data string, client *control.Client, snapshot control.Snapshot, kind string) error {
	var cursor int64
	for {
		request := control.Request{RequestID: fmt.Sprintf("dashboard-records-%s-%d", kind, cursor), Operation: "inspect.records", ResourceID: kind, EventCursor: cursor, Limit: 100}
		var page control.RecordPage
		err := dashboardCall(ctx, client, request, &page)
		if err != nil {
			if legacySettingsUnavailable(kind, cursor, err) {
				return nil
			}
			if errors.Is(err, control.ErrInspectionRecordTooLarge) && (kind == "verification" || kind == "execution_plans" || kind == "inbox") {
				return readOversizedHistory(ctx, data, snapshot, kind)
			}
			return err
		}
		if err := validateOnlineRecordPage(page, kind, cursor); err != nil {
			return err
		}
		snapshot[kind] = append(snapshot[kind], page.Records...)
		if !page.HasMore {
			return nil
		}
		cursor = page.NextCursor
	}
}

// Historical evidence can be too large for a page without making the
// live decision channel unusable. Oversized active plans are not history.
func readOversizedHistory(ctx context.Context, data string, snapshot control.Snapshot, kind string) error {
	reader, err := store.OpenReadOnly(store.StateDatabasePath(data))
	if err != nil {
		return err
	}
	defer func() { _ = reader.Close() }()
	records, err := reader.List(ctx, kind)
	if err != nil {
		return err
	}
	if kind != "verification" {
		for _, record := range records {
			oversized, err := control.ExceedsInspectionPage(record)
			if err != nil {
				return err
			}
			if oversized && !isPassiveHistory(kind, record) {
				return control.ErrInspectionRecordTooLarge
			}
		}
	}
	slices.SortFunc(records, func(a, b model.Record) int { return cmp.Compare(a.CreatedOrder, b.CreatedOrder) })
	snapshot[kind] = records
	return nil
}

// Store-generated task stage notices can keep an old error after the live
// plan is repaired. They carry no decision authority, unlike approval notices.
func isPassiveHistory(kind string, record model.Record) bool {
	switch kind {
	case "execution_plans":
		var plan struct {
			Stage string `json:"stage"`
		}
		return json.Unmarshal(record.Data, &plan) == nil && plan.Stage == "complete"
	case "inbox":
		var notice model.Notification
		return json.Unmarshal(record.Data, &notice) == nil && notice.Role == "" &&
			notice.Current != "" && notice.Kind == "task_"+notice.Current && strings.HasPrefix(record.ID, "notice-")
	default:
		return false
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
