package dashboard

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"

	"whirlwind/internal/model"
)

func (d *Dashboard) taskDetailsTitle(plan model.ExecutionPlan) string {
	switch {
	case plan.Delivery != nil:
		return " Task details · v open reviewed diff in Vim · Esc to close "
	case plan.Stage == "repair" && plan.Error != "":
		return " Task details · v open correction in Vim · Esc to close "
	case (plan.Stage == "review" || plan.Stage == "repair") && plan.ReviewID != "":
		return " Task details · v open saved review in Vim · Esc to close "
	case frozenPlanMarkdown(plan) != "":
		return " Task details · v open approved plan in Vim · Esc to close "
	default:
		return " Task details · Esc to close "
	}
}

func (d *Dashboard) openTaskContent() bool {
	plan, _, ok := d.selectedPlanRecord()
	if !ok {
		return false
	}
	title := d.taskDetailsTitle(plan)
	var err error
	switch {
	case plan.Delivery != nil:
		d.openDeliveryDiff()
		return true
	case plan.Stage == "repair" && plan.Error != "":
		err = d.viewVim("# Saved correction instruction\n\n"+plan.Error+"\n", "whirlwind-correction-*.md", "markdown")
	case (plan.Stage == "review" || plan.Stage == "repair") && plan.ReviewID != "":
		content := d.savedReviewJSON(plan)
		if content == "" {
			d.detail.SetTitle(" Task details · saved review unavailable · Esc to close ")
			return true
		}
		err = d.viewVim(content, "whirlwind-review-*.json", "json")
	default:
		content := frozenPlanMarkdown(plan)
		if content == "" {
			return false
		}
		err = d.viewVim(content, "whirlwind-approved-plan-*.md", "markdown")
	}
	if err != nil {
		title = " Task details · could not open saved content in Vim · Esc to close "
	}
	d.detail.SetTitle(title)
	return true
}

func (d *Dashboard) savedReviewJSON(plan model.ExecutionPlan) string {
	if _, ok := d.currentReview(plan); !ok {
		return ""
	}
	for _, record := range d.snapshot["reviews"] {
		if record.ID == plan.ReviewID {
			var formatted bytes.Buffer
			if json.Indent(&formatted, record.Data, "", "  ") == nil {
				return formatted.String()
			}
		}
	}
	return ""
}

func frozenPlanMarkdown(plan model.ExecutionPlan) string {
	if plan.Plan == nil || plan.PlanDocument == nil || plan.PlanDocument.ApprovedHash == "" {
		return ""
	}
	content := plan.Plan.Specification
	if fmt.Sprintf("%x", sha256.Sum256([]byte(content))) != plan.PlanDocument.ApprovedHash {
		return ""
	}
	return content
}
