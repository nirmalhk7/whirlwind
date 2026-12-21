package dashboard

import (
	"slices"
	"strings"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"

	"whirlwind/internal/model"
	"whirlwind/internal/store"
)

type inboxRow struct {
	id, projectID, taskID, directionID string
	ideaID                             string
	status, kind, title, message       string
	prefix                             string
	compactPrefix, compactSuffix       string
	at                                 time.Time
	setup                              bool
}

func (d *Dashboard) refreshInbox(ideas map[string]*model.Record, directionNotices []directionInboxNotice) {
	selected := d.inbox.GetCurrentItem()
	var selectedID string
	if selected >= 0 && selected < len(d.inboxRows) {
		selectedID = d.inboxRows[selected].id
	}
	d.inboxRows = nil
	d.inboxPlans = make(map[string]model.ExecutionPlan)
	for _, direction := range d.directionRows {
		d.inboxRows = append(d.inboxRows, d.inboxProposalRow(direction, ideas[direction.ID]))
	}
	d.addInboxPlans()
	d.addProjectSetupNotices()
	d.addInboxNotifications()
	for _, notice := range directionNotices {
		d.inboxRows = append(d.inboxRows, inboxRow{
			id: "direction-notice:" + notice.projectID, projectID: notice.projectID, title: notice.label, message: notice.message,
		})
	}
	d.mergeInboxIdeas()
	d.renderInboxRows(selectedID, selected)
}

func (d *Dashboard) inboxProposalRow(direction model.Direction, record *model.Record) inboxRow {
	row := inboxRow{id: "proposal:" + direction.ID, projectID: direction.ProjectID, directionID: direction.ID,
		status: ideaInboxStatus(direction.Status), title: direction.Title, kind: ideaKind(direction.Category)}
	if record != nil {
		idea, err := store.Decode[model.Idea](*record)
		if err == nil && idea.ProjectID == direction.ProjectID {
			row.at, row.message = firstInboxTime(record.UpdatedAt), ideaDetails(idea)
			return row
		}
	}
	row.at, row.message = d.recordInboxTime("directions", direction.ID), directionRationale(direction)
	return row
}

func (d *Dashboard) renderInboxRows(selectedID string, selected int) {
	slices.SortStableFunc(d.inboxRows, func(a, b inboxRow) int { return b.at.Compare(a.at) })
	d.updating = true
	defer func() { d.updating = false }()
	d.inbox.Clear()
	width := 0
	for _, row := range d.inboxRows {
		width = max(width, tview.TaggedStringWidth(tview.Escape(d.projectName(row.projectID))))
	}
	for i, row := range d.inboxRows {
		var prefix string
		var compactPrefix, compactSuffix string
		project := tview.Escape(d.projectName(row.projectID))
		if row.kind == "" {
			prefix = d.inboxProjectLabel(row.projectID)
			compactPrefix = prefix
		} else {
			timestamp := inboxTimestamp(row.at)
			kind := tview.Escape(row.kind)
			prefix = timestamp + " · "
			compactSuffix = " · " + kind + " · " + timestamp
			if project != "" {
				compactSuffix = " · " + project + compactSuffix
			}
			status := row.status
			if row.taskID != "" && row.taskID == d.verifyingPlan && status == "awaiting_approval" {
				status = "verifying"
			}
			if label := inboxStatusLabel(status); label != "" {
				compactPrefix = label + " · "
				prefix += compactPrefix
			}
			prefix += kind + " · "
			if width > 0 {
				prefix = project + strings.Repeat(" ", width-tview.TaggedStringWidth(project)) + " · " + prefix
			}
		}
		if strings.HasPrefix(row.ideaID, "idea_") {
			tag := model.IdeaCRC32(row.ideaID)
			prefix += tag + " · "
			compactSuffix += " · " + tag
		}
		d.inboxRows[i].prefix = prefix
		d.inboxRows[i].compactPrefix, d.inboxRows[i].compactSuffix = compactPrefix, compactSuffix
		d.inbox.AddItem(prefix+tview.Escape(row.title), "", 0, nil)
		if row.id == selectedID {
			selected = i
		}
	}
	if len(d.inboxRows) == 0 {
		d.inbox.AddItem("No inbox items", "", 0, nil)
		d.inbox.SetSelectedBackgroundColor(tcell.ColorDefault)
	} else {
		d.inbox.SetSelectedBackgroundColor(tcell.NewHexColor(0x1b3046))
	}
	selected = max(0, min(selected, d.inbox.GetItemCount()-1))
	d.inbox.SetCurrentItem(selected)
	if d.modal != d.directions {
		d.syncInboxDirection(selected)
	}
}

func ideaInboxStatus(status string) string {
	switch status {
	case "approved", "in_process":
		return "preapproved"
	case "proposed", "":
		return "draft"
	case "failed":
		return "error"
	default:
		return status
	}
}

var inboxStyles = map[string]string{
	"draft": "::b", "preapproved": "#5eead4", "awaiting_approval": "#fbbf24::b",
	"verifying": "#a8b8cc", "approved": "#5eead4", "pre_coding": "#a8b8cc", "coding": "#a8b8cc",
	"post_coding": "#a8b8cc", "reviewing": "#a78bfa::b", "finalizing": "#38bdf8::b",
	"delivered": "#5eead4::b", "paused": "#fda4af", "waiting": "#a8b8cc", "error": "#fda4af::b",
}

func inboxStatusLabel(status string) string {
	style := inboxStyles[status]
	if style == "" {
		return ""
	}
	return "[" + style + "]" + status + "[-::-]"
}

// Keep plan controls on the surviving row and retain notices for the message viewer.
func (d *Dashboard) mergeInboxIdeas() {
	rows := make([]inboxRow, 0, len(d.inboxRows))
	positions := make(map[string]int)
	for _, row := range d.inboxRows {
		id := row.ideaID
		if id == "" {
			id = row.directionID
		}
		if id == "" {
			id = d.inboxPlans[row.taskID].IdeaID
		}
		if id == "" {
			rows = append(rows, row)
			continue
		}
		row.ideaID = id
		index, exists := positions[id]
		if !exists {
			positions[id] = len(rows)
			rows = append(rows, row)
			continue
		}
		current := &rows[index]
		if strings.HasPrefix(row.id, "plan:") {
			// The idea editor owns cancellation while the planner is running.
			if current.directionID != "" && row.status == "preapproved" {
				continue
			}
			if !strings.HasPrefix(current.id, "plan:") || d.recordInboxTime("execution_plans", row.taskID).After(d.recordInboxTime("execution_plans", current.taskID)) {
				if row.title == row.taskID && current.directionID != "" {
					row.title = current.title
				}
				*current = row
			}
		} else if row.message != "" {
			current.message = strings.TrimSpace(current.message + "\n\n" + row.message)
			current.title += " · " + row.title
		}
	}
	d.inboxRows = rows
}

func (d *Dashboard) addInboxNotifications() {
	notices, err := decodeRecords[model.Notification](d.snapshot["inbox"])
	if err != nil {
		d.addInboxReadError("inbox", err)
		return
	}
	questions, err := decodeRecords[model.QuestionSet](d.snapshot["questions"])
	if err != nil {
		d.addInboxReadError("questions", err)
		return
	}
	permissions, err := decodeRecords[inboxPermission](d.snapshot["permissions"])
	if err != nil {
		d.addInboxReadError("permissions", err)
		return
	}
	d.addNotices(notices, questions, permissions)
}

func (d *Dashboard) addInboxPlans() {
	for _, record := range d.snapshot["execution_plans"] {
		plan, err := store.Decode[model.ExecutionPlan](record)
		if err != nil || (d.projectIndex(plan.ProjectID) < 0 && (len(d.projectRows) != 0 || plan.ProjectID != "")) {
			continue
		}
		d.inboxPlans[plan.ID] = plan
		display := plan
		if plan.Stage == "coding" || plan.Stage == "repair" {
			for _, operation := range d.snapshot["operations"] {
				if operation.ID != "coding-phase:"+plan.ID || operation.UpdatedAt < record.UpdatedAt {
					continue
				}
				phase, err := store.Decode[model.Operation](operation)
				if version, ok := phase.Input.(float64); err == nil && ok && int(version) == plan.PlanVersion {
					switch phase.Stage {
					case "verifying", "pre_coding":
						display.Stage = "pre_coding"
					case "coding":
						display.Stage = "active_coding"
					case "post_coding":
						display.Stage = "post_coding"
					}
				}
				break
			}
		}
		status := inboxPlanStatus(display)
		if status == "" {
			continue
		}
		at := firstInboxTime(record.UpdatedAt)
		if plan.PlanDocument != nil {
			at = firstInboxTime(plan.PlanDocument.CreatedAt, record.UpdatedAt)
		}
		if hasCompletedDelivery(plan) {
			at = firstInboxTime(plan.Delivery.FinishedAt, record.UpdatedAt)
		}
		d.inboxRows = append(d.inboxRows, inboxRow{
			id: "plan:" + plan.ID, projectID: plan.ProjectID, taskID: plan.ID, kind: agentRoleLabel("plan"), status: status,
			title: planTitle(plan), at: at,
		})
	}
}

func inboxPlanStatus(plan model.ExecutionPlan) string {
	if plan.Cancelled() {
		return ""
	}
	if hasCompletedDelivery(plan) {
		return "delivered"
	}
	document := plan.PlanDocument
	if plan.Stage == "plan_approval" {
		if document != nil && document.Hash != "" {
			return "awaiting_approval"
		}
		return ""
	}
	if plan.IdeaID == "" && (document == nil || document.Hash == "" || document.ApprovedHash != document.Hash) {
		return ""
	}
	switch plan.Stage {
	case "planning", "plan_ready":
		return "preapproved"
	case "coding":
		return "approved"
	case "active_coding", "repair":
		return "coding"
	case "verifying", "pre_coding", "post_coding", "paused", "error":
		return plan.Stage
	case "review":
		return "reviewing"
	case "publishing", "submitting", "complete":
		return "finalizing"
	case "approval":
		return "awaiting_approval"
	case "waiting_quota", "queued":
		return "waiting"
	case "failed":
		return "error"
	}
	return ""
}

func hasCompletedDelivery(plan model.ExecutionPlan) bool {
	return plan.Stage == "complete" && plan.Delivery != nil && plan.Delivery.Stage == "complete"
}

func (d *Dashboard) projectIndex(projectID string) int {
	projectID = d.checkoutProjectID(projectID)
	return slices.IndexFunc(d.projectRows, func(project model.Project) bool { return project.ID == projectID })
}

func (d *Dashboard) projectName(projectID string) string {
	if index := d.projectIndex(projectID); index >= 0 {
		return d.projectRows[index].Name
	}
	return ""
}

func (d *Dashboard) inboxProjectLabel(projectID string) string {
	if name := d.projectName(projectID); name != "" && len(d.projectRows) > 1 {
		return tview.Escape(name) + " · "
	}
	return ""
}

func (d *Dashboard) addInboxReadError(kind string, err error) {
	d.inboxRows = append(d.inboxRows, inboxRow{id: "diagnostic:" + kind, title: "Cannot read " + kind + ": " + err.Error()})
}

func (d *Dashboard) inboxDirectionIndex(index int) int {
	if index < 0 || index >= len(d.inboxRows) || d.inboxRows[index].directionID == "" {
		return -1
	}
	row := d.inboxRows[index]
	return slices.IndexFunc(d.directionRows, func(direction model.Direction) bool {
		return direction.ID == row.directionID && direction.ProjectID == row.projectID
	})
}

func (d *Dashboard) syncInboxDirection(index int) {
	if direction := d.inboxDirectionIndex(index); direction >= 0 {
		d.directions.SetCurrentItem(direction)
		d.directionID = d.directionRows[direction].ID
	}
}

func agentRoleLabel(role string) string {
	return map[string]string{"ideate": "ID", "plan": "PL", "code": "CD", "review": "RE", "finalizer": "FZ"}[role]
}

func ideaKind(category string) string {
	label := agentRoleLabel("ideate")
	if category != "" {
		label += " (" + strings.ToLower(category) + ")"
	}
	return label
}

func (d *Dashboard) addAttemptNotice(attemptID, noticeID, taskID, status, message, fullMessage string, timestamp time.Time) {
	if attemptID == "" {
		return
	}
	for _, record := range d.snapshot["sessions"] {
		attempt, err := store.Decode[model.Attempt](record)
		if err == nil && attempt.AttemptID == attemptID {
			projectID := attempt.ProjectID
			if task, ok := d.inboxPlans[taskID]; ok {
				projectID = task.ProjectID
			}
			if role := agentRoleLabel(attempt.Role); role != "" && (d.projectIndex(projectID) >= 0 || projectID == "" && len(d.projectRows) == 1) {
				d.inboxRows = append(d.inboxRows, inboxRow{id: noticeID, projectID: projectID, taskID: taskID, ideaID: attempt.IdeaID,
					at: timestamp, status: status, kind: role, title: message, message: fullMessage})
			}
		}
	}
}

type inboxPermission struct {
	ID        string `json:"id"`
	Task      string `json:"plan_id"`
	AttemptID string `json:"attempt_id"`
}

func (d *Dashboard) addNotices(notices []model.Notification, questions []model.QuestionSet, permissions []inboxPermission) {
	for i, notice := range notices {
		record := d.snapshot["inbox"][i]
		timestamp := firstInboxTime(notice.FirstAt, notice.LastAt, record.UpdatedAt)
		id := "notice:" + record.ID
		if notice.Resolved || (notice.Role == "review" && (notice.Kind == "Accepted" || notice.Kind == "Changes requested")) {
			continue
		}
		task, hasTask := d.inboxPlans[notice.TaskID]
		if notice.Kind == "delivery" && (hasCompletedDelivery(task) || task.IdeaID != "" && inboxPlanStatus(task) != "") {
			continue
		}
		role := agentRoleLabel(notice.Role)
		status := notice.Kind
		if notice.Kind == "critical_approval" {
			if !hasTask || task.Stage != "approval" {
				continue
			}
			role, status = agentRoleLabel("finalizer"), "awaiting_approval"
		}
		if role == "" && notice.Kind == "delivery" {
			role = agentRoleLabel("finalizer")
		}
		if role != "" && hasTask {
			d.inboxRows = append(d.inboxRows, inboxRow{id: id, projectID: task.ProjectID, taskID: notice.TaskID,
				at: timestamp, status: status, kind: role, title: notice.Message, message: messageText(notice)})
			continue
		}
		d.addLegacyNotice(notice, id, questions, permissions, timestamp)
	}
}

func (d *Dashboard) selectInboxPlan(index int) int {
	if index < 0 || index >= len(d.inboxRows) {
		return -1
	}
	plan, ok := d.inboxPlans[d.inboxRows[index].taskID]
	if !ok {
		return -1
	}
	d.selectInboxProject(plan.ProjectID)
	index = slices.IndexFunc(d.planRows, func(task model.ExecutionPlan) bool { return task.ID == plan.ID })
	if index >= 0 {
		d.plans.SetCurrentItem(index)
		d.selectPlan(index, "", "", 0)
	}
	return index
}

func (d *Dashboard) selectInboxProject(projectID string) {
	if index := d.projectIndex(projectID); index >= 0 && d.projectRows[index].ID != d.projectID {
		d.projects.SetCurrentItem(index)
	}
}

func (d *Dashboard) addLegacyNotice(notice model.Notification, id string, questions []model.QuestionSet, permissions []inboxPermission, timestamp time.Time) {
	for _, permission := range permissions {
		if notice.Kind == "permission" && notice.TaskID == permission.Task && strings.HasSuffix(notice.Message, ": "+permission.ID) {
			d.addAttemptNotice(permission.AttemptID, id, notice.TaskID, notice.Kind, notice.Message, messageText(notice), timestamp)
		}
	}
	for _, question := range questions {
		if notice.Kind == "question" && notice.TaskID == question.TaskID && strings.HasSuffix(notice.Message, ": "+question.ID) {
			d.addAttemptNotice(question.AttemptID, id, notice.TaskID, notice.Kind, notice.Message, messageText(notice), timestamp)
		}
	}
}

func (d *Dashboard) openInboxSelection(index int) {
	if d.openProjectSetupNotice(index) {
		return
	}
	if planIndex := d.selectInboxPlan(index); planIndex >= 0 {
		if task := d.planRows[planIndex]; task.Stage == "plan_approval" && task.PlanDocument != nil {
			d.reviewPlanForm()
		} else {
			d.openTaskDetails(planIndex)
		}
	}
}
