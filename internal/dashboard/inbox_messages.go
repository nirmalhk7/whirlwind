package dashboard

import (
	"strings"

	"github.com/rivo/tview"

	"whirlwind/internal/model"
	"whirlwind/internal/store"
)

func (d *Dashboard) refreshInbox(ideas map[string]*model.Record) {
	selected := d.inbox.GetCurrentItem()
	ideaSelected := selected < d.inboxIdeaCount
	d.inboxIdeaCount = len(d.directionRows)
	if ideaSelected && d.directionID != "" {
		selected = d.directions.GetCurrentItem()
	}
	d.updating = true
	defer func() {
		if selected < d.inbox.GetItemCount() {
			d.inbox.SetCurrentItem(selected)
		}
		d.updating = false
	}()
	d.inbox.Clear()
	d.inboxTaskIDs = nil
	d.inboxMessages = nil
	d.setupNotice = nil
	for i, direction := range d.directionRows {
		label, _ := d.directions.GetItemText(i)
		var timestamp, message string
		if record := ideas[direction.ID]; record != nil {
			idea, err := store.Decode[model.Idea](*record)
			if err == nil && idea.ProjectID == d.projectID {
				timestamp, message = savedInboxTimestamp(record.UpdatedAt), ideaDetails(idea)
			}
		}
		if timestamp == "" {
			timestamp, message = d.recordTimestamp("directions", direction.ID), directionRationale(direction)
		}
		d.inbox.AddItem(timestamp+" · "+label, "", 0, nil)
		d.inboxTaskIDs = append(d.inboxTaskIDs, "")
		d.inboxMessages = append(d.inboxMessages, message)
	}
	d.addProjectSetupNotice()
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
	if d.inbox.GetItemCount() == 0 {
		d.inbox.AddItem("No inbox items", "", 0, nil)
	}
}

func (d *Dashboard) addInboxReadError(kind string, err error) {
	d.inbox.AddItem("Cannot read "+kind+": "+tview.Escape(err.Error()), "", 0, nil)
	d.inboxTaskIDs = append(d.inboxTaskIDs, "")
	d.inboxMessages = append(d.inboxMessages, "")
}

func agentRoleLabel(role string) string {
	return map[string]string{"ideate": "Ideation", "plan": "Planner", "code": "Coding", "review": "Reviewer", "finalizer": "Finalizer"}[role]
}

func (d *Dashboard) addAttemptNotice(attemptID, taskID, message, fullMessage, timestamp string) {
	if attemptID == "" {
		return
	}
	for _, row := range d.runRows {
		if row.attempt.AttemptID == attemptID {
			if role := agentRoleLabel(row.attempt.Role); role != "" {
				d.inbox.AddItem(tview.Escape(timestamp+" · "+role+" - "+message), "", 0, nil)
				d.inboxTaskIDs = append(d.inboxTaskIDs, taskID)
				d.inboxMessages = append(d.inboxMessages, fullMessage)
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
		timestamp := savedInboxTimestamp(notice.FirstAt, notice.LastAt, d.snapshot["inbox"][i].UpdatedAt)
		if notice.Resolved {
			continue
		}
		if role := agentRoleLabel(notice.Role); role != "" && d.hasInboxTask(notice.TaskID) {
			d.inbox.AddItem(tview.Escape(timestamp+" · "+role+" - "+notice.Message), "", 0, nil)
			d.inboxTaskIDs = append(d.inboxTaskIDs, notice.TaskID)
			d.inboxMessages = append(d.inboxMessages, messageText(notice))
			continue
		}
		d.addLegacyNotice(notice, questions, permissions, timestamp)
	}
}

func (d *Dashboard) openInboxTask(taskID string) {
	for index, task := range d.planRows {
		if task.ID == taskID {
			d.openTaskDetails(index)
			return
		}
	}
}

func (d *Dashboard) hasInboxTask(id string) bool {
	for _, task := range d.planRows {
		if id != "" && task.ID == id {
			return true
		}
	}
	return false
}

func (d *Dashboard) addLegacyNotice(notice model.Notification, questions []model.QuestionSet, permissions []inboxPermission, timestamp string) {
	for _, permission := range permissions {
		if notice.Kind == "permission" && notice.TaskID == permission.Task && strings.HasSuffix(notice.Message, ": "+permission.ID) {
			d.addAttemptNotice(permission.AttemptID, notice.TaskID, notice.Message, messageText(notice), timestamp)
		}
	}
	for _, question := range questions {
		if notice.Kind == "question" && notice.TaskID == question.TaskID && strings.HasSuffix(notice.Message, ": "+question.ID) {
			d.addAttemptNotice(question.AttemptID, notice.TaskID, notice.Message, messageText(notice), timestamp)
		}
	}
}

func (d *Dashboard) openInboxSelection(index int) {
	if d.openProjectSetupNotice(index) {
		return
	}
	if index < 0 || index >= len(d.inboxTaskIDs) {
		return
	}
	for i, task := range d.planRows {
		if task.ID == d.inboxTaskIDs[index] && task.Stage == "plan_approval" && task.PlanDocument != nil {
			d.plans.SetCurrentItem(i)
			d.selectPlan(i, "", "", 0)
			d.reviewPlanForm()
			return
		}
	}
	d.openInboxTask(d.inboxTaskIDs[index])
}
