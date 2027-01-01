package dashboard

import (
	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"
)

func (d *Dashboard) input(event *tcell.EventKey) *tcell.EventKey {
	if event.Key() == tcell.KeyCtrlC {
		d.Stop()
		return nil
	}
	if d.modal != nil {
		return d.modalInput(event)
	}
	if event.Rune() == 'q' {
		d.Stop()
		return nil
	}
	if d.focus == 3 && (event.Key() == tcell.KeyLeft || event.Key() == tcell.KeyRight) {
		return nil
	}
	if d.focusPanel(event) || d.handlePanelAction(event) {
		return nil
	}
	return event
}

func (d *Dashboard) modalInput(event *tcell.EventKey) *tcell.EventKey {
	if event.Rune() == 'r' && d.modal == d.detail && d.taskView && d.retryFailedStage() {
		return nil
	}
	if event.Rune() == 'v' && d.modal == d.detail && d.taskView && d.openTaskContent() {
		return nil
	}
	if event.Rune() == 'v' && d.planReviewVim != nil {
		d.planReviewVim()
		return nil
	}
	if event.Rune() == 'a' && d.directionChoiceFromRationale {
		d.closeModal()
		d.chooseDirection()
		return nil
	}
	if event.Key() == tcell.KeyEscape {
		d.closeModal()
		return nil
	}
	if d.togglePlanReviewFocus(event) {
		return nil
	}
	return event
}

func (d *Dashboard) togglePlanReviewFocus(event *tcell.EventKey) bool {
	if d.planReviewView == nil || event.Key() != tcell.KeyF6 {
		return false
	}
	if d.planReviewForm.HasFocus() {
		d.SetFocus(d.planReviewView)
	} else {
		d.SetFocus(d.planReviewForm)
	}
	return true
}

func (d *Dashboard) focusPanel(event *tcell.EventKey) bool {
	if event.Key() != tcell.KeyTab && event.Key() != tcell.KeyBacktab {
		return false
	}
	order := []int{0, 4, 2, 3}
	position := 0
	for i, panel := range order {
		if panel == d.focus {
			position = i
		}
	}
	step := 1
	if event.Key() == tcell.KeyBacktab {
		step = len(order) - 1
	}
	d.focus = order[(position+step)%len(order)]
	d.SetFocus(d.focusedPanel())
	return true
}

func (d *Dashboard) focusedPanel() tview.Primitive {
	return []tview.Primitive{d.projects, d.directions, d.runs, d.inbox, d.agents}[d.focus]
}

func (d *Dashboard) handlePanelAction(event *tcell.EventKey) bool {
	if d.openRunDetails(event) || d.handleGlobalPanelAction(event) {
		return true
	}
	switch d.focus {
	case 0:
		return d.handleProjectPanelAction(event)
	case 1:
		return d.handleDirectionPanelAction(event)
	case 2, 3:
		if d.focus == 2 && event.Rune() == 'r' {
			return false
		}
		return d.handlePlanPanelAction(event)
	case 4:
		if event.Key() == tcell.KeyEnter {
			d.showAgentInspection()
			return true
		}
		return false
	default:
		return false
	}
}

func (d *Dashboard) handleGlobalPanelAction(event *tcell.EventKey) bool {
	switch event.Rune() {
	case '?':
		d.showKeyboardHelp()
	case 'R':
		d.showRunHistory()
	case 'x':
		d.toggleRunners()
	case '!':
		return d.showDispatchBlock()
	default:
		return false
	}
	return true
}

func (d *Dashboard) handleProjectPanelAction(event *tcell.EventKey) bool {
	if event.Key() == tcell.KeyEnter {
		return d.openSelectedProjectSetup()
	}
	return event.Rune() == 'r' && d.recheckSelectedProjectSetup()
}

func (d *Dashboard) handleDirectionPanelAction(event *tcell.EventKey) bool {
	switch event.Rune() {
	case 'a':
		d.confirmDirection()
	case 'h':
		d.reconsiderDirectionHistory()
	default:
		return false
	}
	return true
}

func (d *Dashboard) handlePlanPanelAction(event *tcell.EventKey) bool {
	if d.focus == 3 && d.handleInboxPanelAction(event) {
		return true
	}
	switch event.Rune() {
	case 'r':
		d.reviewPlanForm()
	case 'c':
		d.answerQuestionsForm()
	case 'p':
		d.permissionForm()
	case 'f':
		d.finalizationView()
	default:
		return false
	}
	return true
}

func (d *Dashboard) handleInboxPanelAction(event *tcell.EventKey) bool {
	switch event.Rune() {
	case 'r', 'c', 'p', 'f':
		index := d.plans.GetCurrentItem()
		if d.taskView && index >= 0 && index < len(d.planRows) && d.planRows[index].ID == d.planID {
			return false
		}
		d.taskView = false
		if d.selectInboxPlan(d.inbox.GetCurrentItem()) < 0 {
			d.status.SetText("Whirlwind | highlight a plan in Inbox or choose one with t")
			return true
		}
		return false
	case 'v':
		d.viewMessage(d.inbox.GetCurrentItem())
	case 'd':
		d.deleteInboxProposal()
	case 'o':
		d.showEarlierDirections()
	case 'a':
		d.chooseDirection()
	case 'h':
		d.reconsiderDirectionHistory()
	case 't':
		d.chooseTask()
	default:
		return false
	}
	return true
}

func (d *Dashboard) closeModal() {
	d.finalizationRequest = ""
	if d.runHistory != nil {
		if d.modal != d.runHistory {
			d.modal = d.runHistory
			d.SetRoot(d.runHistory, true).SetFocus(d.runs)
			return
		}
		d.focus, d.runID = d.runHistory.returnFocus, d.runHistory.returnRunID
		d.runHistory = nil
		d.refreshRuns(false)
	}
	focused := d.focusedPanel()
	if d.modal == d.plans {
		d.restoreTaskChooserSelection()
	}
	if d.modal == d.directions {
		d.directions.SetTitle(inboxTitle)
	}
	d.modal = nil
	d.ideaDetailView = nil
	d.planReviewView = nil
	d.planReviewForm = nil
	d.planReviewRequest = ""
	d.planReviewVim = nil
	d.agentInspection = nil
	d.directionChoiceFromRationale = false
	d.SetRoot(d.root, true)
	d.SetFocus(focused)
}

func (d *Dashboard) openRunDetails(event *tcell.EventKey) bool {
	if event.Key() != tcell.KeyEnter || d.focus != 2 || len(d.runRows) == 0 {
		return false
	}
	d.showRunLogs(d.runs.GetCurrentItem())
	return true
}
