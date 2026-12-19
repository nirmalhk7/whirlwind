package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"

	"whirlwind/internal/model"
)

// Resolve links within the writer's transaction, including plans created earlier
// in the same batch. Keep raw JSON values intact (especially large numbers).
func tagResource(ctx context.Context, tx *sql.Tx, kind, id string, data []byte) ([]byte, error) {
	if len(data) < 2 || data[0] != '{' || ConfigurationKind(kind) {
		return data, nil
	}
	var link struct {
		Idea       string `json:"idea_id"`
		Plan       string `json:"plan_id"`
		Attempt    string `json:"attempt_id"`
		Target     string `json:"target"`
		Provenance struct {
			Plan string `json:"plan_id"`
		} `json:"provenance"`
	}
	if err := json.Unmarshal(data, &link); err != nil {
		return data, nil
	}
	switch kind {
	case "ideas":
		link.Idea = id
	case "directions":
		if strings.HasPrefix(id, "idea_") {
			link.Idea = id
		}
	case "operations":
		if strings.HasPrefix(id, "coding-phase:") {
			link.Plan = strings.TrimPrefix(id, "coding-phase:")
		} else {
			return tagIdeationOperation(ctx, tx, id, data)
		}
	case "audit":
		if strings.HasPrefix(link.Target, "idea_") {
			link.Idea = link.Target
		} else {
			link.Plan = link.Target
		}
	case "units", "findings", "plan_versions", "finalizations", "finalization_intents":
		if link.Plan == "" {
			link.Plan, _, _ = strings.Cut(id, ":")
		}
	case "review_parts", "metrics":
		link.Attempt = id
	}
	if link.Plan == "" {
		link.Plan = link.Provenance.Plan
	}
	if link.Idea == "" && link.Plan == "" && link.Attempt != "" && kind != "sessions" {
		err := tx.QueryRowContext(ctx, "SELECT coalesce(json_extract(data,'$.plan_id'),'') FROM resources WHERE kind='sessions' AND id=?", link.Attempt).Scan(&link.Plan)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
	}
	if link.Idea == "" && link.Plan != "" {
		err := tx.QueryRowContext(ctx, "SELECT coalesce(json_extract(data,'$.idea_id'),'') FROM resources WHERE kind='execution_plans' AND id=?", link.Plan).Scan(&link.Idea)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
	}
	if link.Idea == "" {
		return data, nil
	}
	return withIdeaTag(data, link.Idea)
}

func withIdeaTag(data []byte, idea string) ([]byte, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return nil, err
	}
	fields["idea_crc32"], _ = json.Marshal(model.IdeaCRC32(idea))
	return json.Marshal(fields)
}

func artifactIdeaTag(ctx context.Context, db interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, a model.Artifact) (string, error) {
	var idea string
	err := db.QueryRowContext(ctx, `SELECT coalesce(json_extract(owner.data,'$.idea_id'),json_extract(plan.data,'$.idea_id'),'')
 FROM resources owner LEFT JOIN resources plan ON plan.kind='execution_plans' AND plan.id=json_extract(owner.data,'$.plan_id')
 WHERE owner.kind=? AND owner.id=?`, a.OwnerKind, a.AttemptID).Scan(&idea)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return model.IdeaCRC32(idea), err
}

// LinkedIdeaTag supplies optional display metadata for command logs and queues.
func LinkedIdeaTag(ctx context.Context, db *sql.DB, resource, plan string) string {
	if plan == "" {
		if strings.HasPrefix(resource, "idea_") {
			return model.IdeaCRC32(resource)
		}
		return ""
	}
	var idea string
	if err := db.QueryRowContext(ctx, "SELECT coalesce(json_extract(data,'$.idea_id'),'') FROM resources WHERE kind='execution_plans' AND id=?", plan).Scan(&idea); err != nil {
		return ""
	}
	return model.IdeaCRC32(idea)
}

func tagIdeationOperation(ctx context.Context, tx *sql.Tx, id string, data []byte) ([]byte, error) {
	var op struct {
		Kind string `json:"kind"`
	}
	if json.Unmarshal(data, &op) != nil || op.Kind != "ideation" {
		return data, nil
	}
	rows, err := tx.QueryContext(ctx, "SELECT candidate_id FROM idea_candidates WHERE run_id=? ORDER BY direction,ordinal", id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var tags []string
	for rows.Next() {
		var candidate string
		if err := rows.Scan(&candidate); err != nil {
			return nil, err
		}
		tags = append(tags, model.IdeaCRC32(candidate))
	}
	if err := rows.Err(); err != nil || len(tags) == 0 {
		return data, err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return nil, err
	}
	fields["idea_crc32s"], _ = json.Marshal(tags)
	return json.Marshal(fields)
}
