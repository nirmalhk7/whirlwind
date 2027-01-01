package runlog

import (
	"cmp"
	"encoding/json"
	"regexp"
	"strconv"
	"strings"
)

const unavailableDetails = "message=\"Run details unavailable\""

var detailToken = regexp.MustCompile("^[A-Za-z0-9_./-]+$")
var detailFields = regexp.MustCompile(`^(?:(?:status|role|provider|model|idea_crc32|idea_crc32s|plan_id|plan_version|plan_stage|branch|pending_question_sets|next_action|error|message)=(?:[A-Za-z0-9_./-]+|"(?:[^"\\]|\\.)*")(?: |$))+$`)

var detailPairs = regexp.MustCompile(`[^ =]+=(?:"(?:[^"\\]|\\.)*"|[^ ]+)`)

// PublicDetails hides the internal plan ID from compact logs saved by earlier versions.
func PublicDetails(payload string) string {
	if !strings.Contains(payload, "idea_crc32=") || !strings.Contains(payload, "plan_id=") {
		return payload
	}
	fields := detailPairs.FindAllString(payload, -1)
	var tag, plan string
	for _, field := range fields {
		key, value, _ := strings.Cut(field, "=")
		switch key {
		case "idea_crc32":
			tag = value
		case "plan_id":
			plan = value
		}
	}
	if tag == "" || plan == "" {
		return payload
	}
	visible := fields[:0]
	for _, field := range fields {
		key, value, _ := strings.Cut(field, "=")
		switch key {
		case "plan_id":
			continue
		case "branch", "error", "next_action":
			field = key + "=" + redactLegacyPlanID(value, plan)
		}
		visible = append(visible, field)
	}
	return strings.Join(visible, " ")
}

// ValidDetails identifies a complete compact details payload during restart replay.
func ValidDetails(payload []byte) bool { return detailFields.Match(payload) }

// FormatDetails renders the fields an operator needs from a legacy run snapshot.
func FormatDetails(data []byte) string {
	var details struct {
		Tag  string   `json:"idea_crc32"`
		Tags []string `json:"idea_crc32s"`
		Run  struct {
			Status        string `json:"status"`
			Role          string `json:"role"`
			Provider      string `json:"provider"`
			Model         string `json:"model"`
			ResolvedModel string `json:"resolved_model"`
			PlanID        string `json:"plan_id"`
			Error         string `json:"error"`
		} `json:"run"`
		Task struct {
			Version int    `json:"plan_version"`
			Stage   string `json:"stage"`
			Branch  string `json:"branch"`
			Error   string `json:"error"`
			Handoff struct {
				NextAction string `json:"next_action"`
			} `json:"handoff"`
		} `json:"task"`
		Questions []struct{} `json:"questions"`
	}
	if json.Unmarshal(data, &details) != nil {
		return unavailableDetails
	}
	run := details.Run
	task := details.Task
	publicPlanID := run.PlanID
	if details.Tag != "" && run.PlanID != "" {
		publicPlanID = ""
		task.Branch = redactLegacyPlanID(task.Branch, run.PlanID)
		task.Handoff.NextAction = redactLegacyPlanID(task.Handoff.NextAction, run.PlanID)
		run.Error = redactLegacyPlanID(run.Error, run.PlanID)
		task.Error = redactLegacyPlanID(task.Error, run.PlanID)
	}
	var fields []string
	if run.Status != "" {
		fields = append(fields, detailField("status", run.Status))
	}
	for _, field := range []struct{ key, value string }{
		{"role", run.Role},
		{"provider", run.Provider},
		{"model", cmp.Or(run.ResolvedModel, run.Model)},
		{"idea_crc32", details.Tag}, {"idea_crc32s", strings.Join(details.Tags, ",")}, {"plan_id", publicPlanID},
	} {
		if field.value != "" {
			fields = append(fields, detailField(field.key, field.value))
		}
	}
	if task.Version > 0 {
		fields = append(fields, detailField("plan_version", strconv.Itoa(task.Version)))
	}
	if task.Stage != "" {
		fields = append(fields, detailField("plan_stage", task.Stage))
	}
	if task.Branch != "" {
		fields = append(fields, detailField("branch", task.Branch))
	}
	if details.Questions != nil {
		fields = append(fields, detailField("pending_question_sets", strconv.Itoa(len(details.Questions))))
	}
	if task.Handoff.NextAction != "" {
		fields = append(fields, detailField("next_action", detailPreview(task.Handoff.NextAction)))
	}
	if message := cmp.Or(run.Error, task.Error); message != "" {
		fields = append(fields, detailField("error", detailPreview(message)))
	}
	if len(fields) == 0 {
		return unavailableDetails
	}
	return strings.Join(fields, " ")
}

func redactLegacyPlanID(value, id string) string {
	return strings.ReplaceAll(value, id, "<legacy-plan-id>")
}

func detailPreview(value string) string {
	if chars := []rune(value); len(chars) > 160 {
		return string(chars[:160]) + "…"
	}
	return value
}

func detailField(key, value string) string {
	if !detailToken.MatchString(value) {
		value = strconv.Quote(value)
	}
	return key + "=" + value
}
