package control

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"whirlwind/internal/model"
	"whirlwind/internal/store"
)

const (
	inspectOperationPrefix    = "inspect."
	stateDatabaseUnavailable  = "supervisor state database unavailable"
	maxInspectionPageBytes    = 512 << 10
	inspectionPageHeadroom    = 1024
	initialInspectionPageSize = 128
)

// ErrInspectionRecordTooLarge means one inspection record cannot fit in an IPC page.
var ErrInspectionRecordTooLarge = errors.New("inspection record exceeds safe local page size")

var inspectableKinds = map[string]bool{
	"projects": true, "execution_plans": true, "ideas": true, "operations": true, "directions": true, "sessions": true,
	"questions": true, "permissions": true, "verification": true,
	"reviews": true, "inbox": true, "plan_versions": true, "artifacts": true, "agents": true, "providers": true, "project_status": true, "settings": true,
}

type RecordPage struct {
	Kind       string         `json:"kind"`
	ProjectID  string         `json:"project_id,omitempty"`
	Cursor     int64          `json:"cursor"`
	NextCursor int64          `json:"next_cursor"`
	HasMore    bool           `json:"has_more"`
	Records    []model.Record `json:"records"`
}

// SQLite's driver copies TEXT through an intermediate string. Read UTF-8
// payloads as bytes, but let SQLite transcode UTF-16 and preserve empty text.
const inspectionDataSQL = `CASE WHEN length(CAST('x' AS BLOB))=1 AND octet_length(data)>0 THEN CAST(data AS BLOB) ELSE data END`

// Most kinds fit in one page. Avoid preparing the partial-index predicate
// for those reads, then seek by rowid for subsequent pages of deep history.
func inspectionPageSQL(cursor int64) string {
	const page = `,updated_at FROM resources WHERE rowid IN (
		SELECT rowid FROM resources WHERE kind=? AND rowid>? `
	const end = ` ORDER BY rowid LIMIT ?
	) ORDER BY rowid`
	if cursor == 0 {
		return "SELECT rowid,id,version,data" + page + end
	}
	// Keep this predicate in sync with resources_kind_rowid in schema.sql.
	return "SELECT rowid,id,version," + inspectionDataSQL + page + `AND kind IN ('projects','execution_plans','ideas','operations','directions','sessions','questions','permissions','verification','reviews','inbox','plan_versions','artifacts','agents','providers','project_status','settings')` + end
}

func (d SupervisorDispatcher) records(ctx context.Context, request Request) (RecordPage, error) {
	return d.readRecords(ctx, request, maxInspectionPageBytes)
}

func (d SupervisorDispatcher) readRecords(ctx context.Context, request Request, maxBytes int) (page RecordPage, resultErr error) {
	if d.DB == nil {
		return RecordPage{}, errors.New(stateDatabaseUnavailable)
	}
	kind := request.ResourceID
	if !inspectableKinds[kind] {
		return RecordPage{}, fmt.Errorf("resource kind %q is not available through local inspection", kind)
	}
	limit := request.Limit
	if limit == 0 {
		limit = 100
	}
	if limit < 1 || limit > 100 {
		return RecordPage{}, errors.New("inspection page limit must be between 1 and 100")
	}
	page = RecordPage{Kind: kind, ProjectID: request.ProjectID, Cursor: request.EventCursor, Records: make([]model.Record, 0, limit)}
	query := "SELECT rowid,id,version,data,updated_at FROM resources WHERE kind=? AND rowid>? AND (?='' OR CASE WHEN kind='operations' THEN json_extract(data,'$.subject') ELSE json_extract(data,'$.project_id') END=?) ORDER BY rowid LIMIT ?"
	args := []any{kind, request.EventCursor, request.ProjectID, request.ProjectID, limit + 1}
	if request.ProjectID == "" {
		query = inspectionPageSQL(request.EventCursor)
		args = []any{kind, request.EventCursor, limit + 1}
	}
	rows, err := d.DB.QueryContext(ctx, query, args...)
	if err != nil {
		return page, err
	}
	defer func() {
		if closeErr := rows.Close(); resultErr == nil {
			resultErr = closeErr
		}
	}()
	if err := readInspectionPage(rows, &page, limit, maxBytes); err != nil {
		return page, err
	}
	if err := rows.Close(); err != nil {
		return page, err
	}
	if kind == "operations" {
		if err := d.enrichInspectionPage(ctx, &page); err != nil {
			return page, err
		}
		if maxBytes > 0 {
			// Progress can increase the encoded size after the page is read.
			resultErr = trimEnrichedInspectionPage(&page)
		}
	}
	return page, resultErr
}

func readInspectionPage(rows *sql.Rows, page *RecordPage, limit, maxBytes int) error {
	pageBytes := initialInspectionPageSize
	for rows.Next() {
		record, err := scanInspectionRecord(rows)
		if err != nil {
			return err
		}
		if len(page.Records) == limit {
			page.HasMore = true
			break
		}
		if maxBytes > 0 {
			rowBytes, err := inspectionRecordSize(record)
			if err != nil {
				return err
			}
			if len(page.Records) == 0 && pageBytes+rowBytes+inspectionPageHeadroom > maxBytes {
				return ErrInspectionRecordTooLarge
			}
			if pageBytes+rowBytes > maxBytes-inspectionPageHeadroom {
				page.HasMore = true
				break
			}
			pageBytes += rowBytes
		}
		page.Records = append(page.Records, record)
		page.NextCursor = record.CreatedOrder
	}
	return rows.Err()
}

func scanInspectionRecord(rows *sql.Rows) (model.Record, error) {
	var record model.Record
	var data []byte
	err := rows.Scan(&record.CreatedOrder, &record.ID, &record.Version, &data, &record.UpdatedAt)
	record.Data = data
	return record, err
}

// ExceedsInspectionPage reports whether a single unscoped row cannot be served over IPC.
func ExceedsInspectionPage(record model.Record) (bool, error) {
	size, err := inspectionRecordSize(record)
	return size+initialInspectionPageSize+inspectionPageHeadroom > maxInspectionPageBytes, err
}

func inspectionRecordSize(record model.Record) (int, error) {
	encoded, err := json.Marshal(record)
	return len(encoded) + 1, err
}

func (d SupervisorDispatcher) enrichInspectionPage(ctx context.Context, page *RecordPage) error {
	return enrichIdeationProgress(ctx, page.Records, func(ctx context.Context, run string) ([]model.IdeationDirectionProgress, error) {
		return store.ReadIdeationProgress(ctx, d.DB, run)
	})
}

func trimEnrichedInspectionPage(page *RecordPage) error {
	pageBytes := initialInspectionPageSize
	for index, record := range page.Records {
		rowBytes, err := inspectionRecordSize(record)
		if err != nil {
			return err
		}
		if pageBytes+rowBytes > maxInspectionPageBytes-inspectionPageHeadroom {
			if index == 0 {
				return ErrInspectionRecordTooLarge
			}
			page.Records = page.Records[:index]
			page.NextCursor = page.Records[index-1].CreatedOrder
			page.HasMore = true
			break
		}
		pageBytes += rowBytes
	}
	return nil
}
