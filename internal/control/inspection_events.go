package control

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"whirlwind/internal/model"
)

func (d SupervisorDispatcher) events(ctx context.Context, request Request) ([]model.Event, error) {
	return d.readEvents(ctx, request, maxInspectionPageBytes)
}

func (d SupervisorDispatcher) readEvents(ctx context.Context, request Request, maxBytes int) (events []model.Event, resultErr error) {
	if d.DB == nil {
		return nil, errors.New(stateDatabaseUnavailable)
	}
	limit := request.Limit
	if limit == 0 {
		limit = 100
	}
	if limit < 1 || limit > 500 {
		return nil, errors.New("event page limit must be between 1 and 500")
	}
	rows, err := d.DB.QueryContext(ctx, "SELECT id,kind,resource_id,data,created_at FROM events WHERE id>? ORDER BY id LIMIT ?", request.EventCursor, limit+1)
	if err != nil {
		return nil, err
	}
	defer func() {
		if closeErr := rows.Close(); resultErr == nil {
			resultErr = closeErr
		}
	}()
	return readInspectionEvents(rows, limit, maxBytes)
}

func readInspectionEvents(rows *sql.Rows, limit, maxBytes int) ([]model.Event, error) {
	var events []model.Event
	pageBytes := initialInspectionPageSize
	for rows.Next() {
		event, err := scanInspectionEvent(rows)
		if err != nil {
			return nil, err
		}
		if len(events) == limit {
			break
		}
		if maxBytes > 0 {
			encoded, err := json.Marshal(event)
			if err != nil {
				return nil, err
			}
			rowBytes := len(encoded) + 1
			if len(events) == 0 && rowBytes+inspectionPageHeadroom > maxBytes {
				return nil, errors.New("inspection event exceeds safe local page size")
			}
			if pageBytes+rowBytes > maxBytes-inspectionPageHeadroom {
				break
			}
			pageBytes += rowBytes
		}
		events = append(events, event)
	}
	return events, rows.Err()
}

func scanInspectionEvent(rows *sql.Rows) (model.Event, error) {
	var event model.Event
	var data []byte
	err := rows.Scan(&event.ID, &event.Kind, &event.ResourceID, &data, &event.CreatedAt)
	event.Data = data
	return event, err
}
