package dashboard

import (
	"slices"

	"github.com/rivo/tview"

	"whirlwind/internal/control"
	"whirlwind/internal/model"
	"whirlwind/internal/store"
)

// Present updates widgets on the terminal event loop, keeping durable identities
// selected even when polling changes the order of repository records.
func (d *Dashboard) Present(snapshot control.Snapshot) {
	d.updateRunnerStatus(snapshot)
	projects, err := decodeRecords[model.Project](snapshot["projects"])
	if err != nil {
		d.detail.SetText("Cannot read project state: " + err.Error())
		return
	}
	projects, err = d.configuredProjects(projects, snapshot)
	if err != nil {
		d.detail.SetText("Cannot read project health: " + err.Error())
		return
	}
	d.snapshot, d.projectRows, d.updating = snapshot, projects, true
	d.refreshAgents()
	d.projects.Clear()
	d.projectAliases = make(map[string]string)
	for _, project := range projects {
		for _, alias := range project.CheckoutAliases {
			d.projectAliases[alias] = project.ID
		}
	}
	selectedProject := d.checkoutProjectID(d.projectID)
	selected := 0
	for i, project := range projects {
		d.projects.AddItem(d.projectLabel(project), "", 0, nil)
		if project.ID == selectedProject {
			selected = i
		}
	}
	if len(projects) == 0 {
		d.projects.AddItem("No projects", "", 0, nil)
		d.projectID = ""
	} else {
		d.projectID = projects[selected].ID
		d.projects.SetCurrentItem(selected)
	}
	d.updating = false
	ideas, directionNotices := d.refreshDirections()
	d.refreshPlans()
	d.refreshRuns(true)
	d.refreshAgentInspection()
	d.refreshInbox(ideas, directionNotices)
	d.showProjectHealth()
}

func decodeRecords[T any](records []model.Record) ([]T, error) {
	values := make([]T, 0, len(records))
	for _, record := range records {
		value, err := store.Decode[T](record)
		if err != nil {
			return nil, err
		}
		values = append(values, value)
	}
	return values, nil
}

func (d *Dashboard) selectProject(index int, _, _ string, _ rune) {
	if d.updating || index < 0 || index >= len(d.projectRows) {
		return
	}
	d.taskView = false
	d.projectID, d.planID = d.projectRows[index].ID, ""
	d.refreshPlans()
	d.showProjectHealth()
}

type directionInboxNotice struct {
	projectID string
	label     string
	message   string
}

func (d *Dashboard) refreshDirections() (map[string]*model.Record, []directionInboxNotice) {
	records := d.snapshot["ideas"]
	ideas := make(map[string]*model.Record, len(records))
	for i := range records {
		if ideas[records[i].ID] == nil {
			ideas[records[i].ID] = &records[i]
		}
	}
	d.updating = true
	d.directions.Clear()
	d.directionRows = nil
	var notices []directionInboxNotice
	projects := d.projectRows
	if len(projects) == 0 {
		// Older snapshots can have proposals without a project record.
		projects = []model.Project{{}}
	}
	for _, project := range projects {
		if d.appendInboxIdeas(project.ID, ideas) {
			continue
		}
		state, err := directionGenerationState(d.snapshot["directions"], d.snapshot["inbox"], d.projectRows, project.ID)
		if err != nil {
			d.detail.SetText("Cannot read direction state: " + err.Error())
			continue
		}
		d.appendDirectionRows(state)
		if state.marker != "" {
			message := state.marker
			if state.paused != nil {
				message = state.paused.Message
			}
			notices = append(notices, directionInboxNotice{projectID: project.ID, label: state.marker, message: message})
		}
	}
	selected := slices.IndexFunc(d.directionRows, func(direction model.Direction) bool { return direction.ID == d.directionID })
	d.selectRefreshedDirection(max(0, selected), "No current directions")
	d.updating = false
	return ideas, notices
}

func (d *Dashboard) selectRefreshedDirection(selected int, emptyLabel string) {
	if len(d.directionRows) == 0 {
		d.directions.AddItem(emptyLabel, "", 0, nil)
		d.directionID = ""
		return
	}
	d.directionID = d.directionRows[selected].ID
	d.directions.SetCurrentItem(selected)
}

func (d *Dashboard) appendDirectionRows(state directionGenerationView) {
	if state.current == nil {
		return
	}
	for _, entry := range state.current.entries {
		direction := entry.direction
		if !isCurrentProposal(direction) {
			continue
		}
		d.directionRows = append(d.directionRows, direction)
		d.directions.AddItem(d.inboxProjectLabel(direction.ProjectID)+tview.Escape(directionLabel(direction, state.current.legacy)), "", 0, nil)
	}
}

func isCurrentProposal(direction model.Direction) bool {
	return direction.Status == "" || direction.Status == "proposed" || direction.Status == "selected"
}

func directionLabel(direction model.Direction, legacy bool) string {
	label := ideaKind(direction.Category)
	if legacy {
		label = "Legacy · generation unknown · " + label
	}
	label += " - " + direction.Title
	if direction.Status == "selected" {
		label += " · selected"
	}
	return label
}

func (d *Dashboard) selectDirection(index int, _, _ string, _ rune) {
	if d.updating || index < 0 || index >= len(d.directionRows) {
		return
	}
	d.directionID = d.directionRows[index].ID
}

func (d *Dashboard) refreshPlans() {
	plans, err := decodeRecords[model.ExecutionPlan](d.snapshot["execution_plans"])
	if err != nil {
		d.detail.SetText("Cannot read plan state: " + err.Error())
		return
	}
	d.updating = true
	d.plans.Clear()
	d.planRows = nil
	selected := -1
	for _, plan := range plans {
		if d.checkoutProjectID(plan.ProjectID) != d.projectID {
			continue
		}
		if plan.ID == d.planID {
			selected = len(d.planRows)
		}
		d.planRows = append(d.planRows, plan)
		d.plans.AddItem(tview.Escape(taggedPlanTitle(plan)), "", 0, nil)
	}
	if selected < 0 && d.taskView && d.modal == d.detail {
		// A removed plan must not silently turn an open detail view into
		// an action surface for an unrelated plan.
		d.updating = false
		d.detail.SetTitle(" Task details ")
		d.detail.SetText("This plan is no longer in the saved project state. Close this view to select another.")
		return
	}
	if selected < 0 {
		d.taskView = false
	}
	selected = max(selected, 0)
	if len(d.planRows) == 0 {
		d.plans.AddItem("No plans", "", 0, nil)
		d.detail.SetText("No runs for this project.")
	} else {
		d.plans.SetCurrentItem(selected)
	}
	d.updating = false
	d.selectPlan(selected, "", "", 0)
}

func taggedPlanTitle(plan model.ExecutionPlan) string {
	if tag := model.PlanCRC32(plan.IdeaID, plan.ID); tag != "" {
		return tag + " · " + planTitle(plan)
	}
	return planTitle(plan)
}

func planTitle(plan model.ExecutionPlan) string {
	if plan.Plan != nil && plan.Plan.Objective != "" {
		return plan.Plan.Objective
	}
	if plan.Issue.Title != "" {
		return plan.Issue.Title
	}
	return "Untitled plan"
}
