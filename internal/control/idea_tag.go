package control

import (
	"context"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"whirlwind/internal/model"
)

type ideaMatch struct {
	idea, plan, project, title, status string
}

func (d SupervisorDispatcher) resolveIdeaTag(ctx context.Context, tag string) (string, error) {
	if len(tag) != 8 {
		return tag, nil
	}
	if _, err := hex.DecodeString(tag); err != nil {
		return tag, nil
	}
	// Include plans in progress before the idea has its publication back-reference.
	rows, err := d.DB.QueryContext(ctx, `WITH plans AS (
 SELECT id, json_extract(data,'$.idea_id') idea,data FROM resources WHERE kind='execution_plans')
 SELECT coalesce(i.id,p.idea,''),coalesce(p.id,''),coalesce(json_extract(i.data,'$.project_name'),json_extract(i.data,'$.project_id'),json_extract(p.data,'$.project_id'),''),
 coalesce(json_extract(i.data,'$.idea_title'),json_extract(p.data,'$.issue.title'),''),
 coalesce(json_extract(i.data,'$.decision_status'),'unknown')
 FROM (SELECT id,data FROM resources WHERE kind='ideas') i FULL OUTER JOIN plans p ON p.idea=i.id ORDER BY 1,2`)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	var matches []ideaMatch
	for rows.Next() {
		var m ideaMatch
		if err := rows.Scan(&m.idea, &m.plan, &m.project, &m.title, &m.status); err != nil {
			return "", err
		}
		if m.plan == tag {
			return tag, nil
		}
		if strings.EqualFold(model.IdeaCRC32(m.idea), tag) {
			matches = append(matches, m)
		}
	}
	if err := rows.Err(); err != nil {
		return "", err
	}
	switch len(matches) {
	case 0:
		return "", fmt.Errorf("unknown idea CRC32 %s", tag)
	case 1:
		m := matches[0]
		if m.plan == "" {
			return "", fmt.Errorf("idea %s (%s) has no plan yet", m.idea, m.status)
		}
		return m.plan, nil
	}
	var options []string
	for _, m := range matches {
		options = append(options, fmt.Sprintf("%s %q %s %s", m.project, m.title, m.idea, m.plan))
	}
	return "", fmt.Errorf("ambiguous idea CRC32 %s, use a full plan ID from %s", tag, strings.Join(options, ", "))
}

func (d SupervisorDispatcher) inspectTagged(ctx context.Context, request Request) (any, error) {
	id, err := d.resolveIdeaTag(ctx, request.PlanID)
	if err != nil {
		return nil, err
	}
	request.PlanID = id
	result, err := d.Commands.Execute(ctx, request)
	if err != nil {
		return nil, err
	}
	var idea string
	err = d.DB.QueryRowContext(ctx, "SELECT coalesce(json_extract(data,'$.idea_id'),'') FROM resources WHERE kind='execution_plans' AND id=?", id).Scan(&idea)
	if errors.Is(err, sql.ErrNoRows) || err == nil && idea == "" {
		return result, nil
	}
	if err != nil {
		return nil, err
	}
	raw, err := json.Marshal(result)
	if err != nil {
		return nil, err
	}
	var fields map[string]json.RawMessage
	if err = json.Unmarshal(raw, &fields); err != nil || fields == nil {
		return result, err
	}
	fields["idea_crc32"], _ = json.Marshal(model.IdeaCRC32(idea))
	return fields, nil
}
