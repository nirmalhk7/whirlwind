// Package dashboard presents local supervisor state in the terminal.
package dashboard

import (
	"context"
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"whirlwind/internal/control"
	"whirlwind/internal/model"
	"whirlwind/internal/store"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"
)

const inboxTitle = " Inbox "

type Dashboard struct {
	*tview.Application
	actionLogger                 *log.Logger
	projects                     *tview.List
	directions                   *tview.List
	inbox                        *tview.List
	inboxRows                    []inboxRow
	inboxMarqueeStart            time.Time
	inboxMarqueeActive           atomic.Bool
	inboxPlans                   map[string]model.ExecutionPlan
	plans                        *tview.List
	runs                         *tview.List
	runRows                      []runRow
	runHistory                   *runHistoryView
	runID                        string
	taskView                     bool
	stateUnavailable             bool
	stateReadError               error
	taskRecovery                 *taskRecoveryRead
	detail                       *tview.TextView
	status                       *dashboardStatus
	runnerStatus                 *tview.TextView
	mouseMenuButton              *tview.TextView
	hoverSelect                  atomic.Bool
	mouseControls                []mouseControl
	mouseControlModal            tview.Primitive
	mouseX, mouseY               int
	lastMouseClickX              int
	lastMouseClickY              int
	lastMouseClickAction         tview.MouseAction
	agents                       *tview.TextView
	agentInspection              *tview.TextView
	focus                        int
	snapshot                     control.Snapshot
	root                         tview.Primitive
	modal                        tview.Primitive
	ideaDetailView               *tview.TextView
	planReviewView               *tview.TextView
	verifyingPlan                string
	planReviewForm               *tview.Form
	planReviewRequest            string
	planReviewVim                func()
	directionChoiceFromRationale bool
	commands                     func(context.Context, control.Request) (json.RawMessage, error)
	projectRows                  []model.Project
	projectHealth                map[string]model.ProjectStatus
	directionRows                []model.Direction
	planRows                     []model.ExecutionPlan
	projectID                    string
	projectAliases               map[string]string
	directionID                  string
	planID                       string
	updating                     bool
	dataDirectory                string
}

func New(dataDirectories ...string) *Dashboard {
	d := &Dashboard{Application: tview.NewApplication(), projects: tview.NewList().ShowSecondaryText(false), directions: tview.NewList().ShowSecondaryText(false), plans: tview.NewList().ShowSecondaryText(false), detail: tview.NewTextView().SetScrollable(true)}
	d.dataDirectory = os.Getenv("WHIRLWIND_DATA_DIR")
	if len(dataDirectories) > 0 {
		d.dataDirectory = dataDirectories[0]
	}
	if d.dataDirectory == "" {
		home, _ := os.UserHomeDir()
		d.dataDirectory = filepath.Join(home, ".local", "share", "whirlwind", "parity-v1")
	}
	d.EnableMouse(true)
	d.initializeInbox()
	d.projects.SetSelectedBackgroundColor(tcell.ColorDefault).SetSelectedTextColor(tcell.ColorWhite)
	d.runs = tview.NewList().ShowSecondaryText(true).SetSecondaryTextColor(tcell.ColorWhite)
	d.runs.SetBorder(true).SetTitle(runsTitle)
	d.runs.AddItem("No runs", "", 0, nil)
	d.runs.SetChangedFunc(d.selectRun)
	d.runs.SetHighlightFullLine(true).SetSelectedBackgroundColor(tcell.ColorDefault).SetSelectedTextColor(tcell.ColorWhite)
	d.runs.SetSelectedFunc(func(index int, _, _ string, _ rune) { d.showRunLogs(index) })
	d.projects.SetBorder(true).SetTitle(" Projects ")
	d.directions.SetBorder(true).SetTitle(inboxTitle)
	d.plans.SetBorder(true).SetTitle(" Plans ")
	d.agents = tview.NewTextView().SetDynamicColors(true).SetScrollable(true)
	d.agents.SetBorder(true).SetTitle(" Agents · Enter ")
	d.agents.SetText("No configured agents")
	d.projects.AddItem("No projects", "", 0, nil)
	d.directions.AddItem("No inbox items", "", 0, nil)
	d.plans.AddItem("No plans", "", 0, nil)
	d.detail.SetText("Select a project, then a run to inspect agent history.")
	d.status = &dashboardStatus{TextView: tview.NewTextView().SetText("Whirlwind | waiting for local supervisor state")}
	d.runnerStatus = tview.NewTextView().SetTextAlign(tview.AlignCenter)
	d.setRunnerStatus("[ WAIT ]", tcell.ColorBlack, tcell.ColorYellow)
	navigation := tview.NewFlex().SetDirection(tview.FlexRow).AddItem(d.projects, 0, 1, true).AddItem(d.agents, 0, 1, false).AddItem(&runListView{List: d.runs, open: d.showRunLogs}, 0, 1, false)
	d.detail.SetBorder(true).SetTitle(inboxTitle)
	panels := tview.NewFlex().AddItem(navigation, 0, 3, true).AddItem(d.inbox, 0, 10, false)
	panels.SetDrawFunc(func(_ tcell.Screen, x, y, width, height int) (int, int, int, int) {
		// Keep the Inbox wide while giving run and provider state room on compact screens.
		panels.ResizeItem(navigation, max(width*3/13, min(30, width*3/10)), 0)
		return x, y, width, height
	})
	d.mouseMenuButton = tview.NewTextView().SetText(mouseMenuLabel).SetTextColor(tcell.ColorAqua)
	statusRow := tview.NewFlex().AddItem(d.status, 0, 1, false).AddItem(d.mouseMenuButton, 7, 0, false).AddItem(d.runnerStatus, 8, 0, false)
	d.SetMouseCapture(d.captureDashboardMouse).SetAfterDrawFunc(d.drawMouseControls)
	d.root = tview.NewFlex().SetDirection(tview.FlexRow).AddItem(panels, 0, 1, true).AddItem(statusRow, 1, 0, false)

	for _, panel := range []struct {
		box   *tview.Box
		index int
	}{
		{d.projects.Box, 0}, {d.agents.Box, 4}, {d.runs.Box, 2}, {d.inbox.Box, 3},
	} {
		panel.box.SetBorderColor(tcell.ColorWhite)
		panel.box.SetFocusFunc(func() {
			d.focus = panel.index
			panel.box.SetBorderColor(tcell.ColorAqua).SetTitleColor(tcell.ColorAqua)
		})
		panel.box.SetBlurFunc(func() { panel.box.SetBorderColor(tcell.ColorWhite).SetTitleColor(tcell.ColorWhite) })
	}

	d.SetRoot(d.root, true).SetFocus(d.projects).SetInputCapture(d.input)
	d.projects.SetChangedFunc(d.selectProject)
	d.directions.SetChangedFunc(d.selectDirection)
	d.directions.SetSelectedFunc(func(_ int, _, _ string, _ rune) { d.confirmDirection() })
	d.plans.SetChangedFunc(d.selectPlan)
	return d
}

func (d *Dashboard) initializeInbox() {
	d.inbox = tview.NewList().ShowSecondaryText(false).SetHighlightFullLine(true)
	d.inbox.SetSelectedTextColor(tcell.ColorWhite).SetSelectedBackgroundColor(tcell.ColorDefault)
	d.inbox.AddItem("Waiting for local state", "", 0, nil)
	d.inbox.SetMouseCapture(d.captureInboxClick)
	d.inbox.SetBorder(true).SetTitle(inboxTitle)
	d.inbox.SetDrawFunc(d.drawInboxMarquee)
	d.inbox.SetSelectedFunc(func(index int, _, _ string, _ rune) {
		if d.inboxDirectionIndex(index) >= 0 {
			d.syncInboxDirection(index)
			d.confirmDirection()
		} else if index >= 0 && index < len(d.inboxRows) {
			d.openInboxSelection(index)
		}
	})
	d.inbox.SetChangedFunc(func(index int, _, _ string, _ rune) {
		if d.updating {
			return
		}
		d.taskView = false
		d.syncInboxDirection(index)
	})
}

func (d *Dashboard) captureInboxClick(action tview.MouseAction, event *tcell.EventMouse) (tview.MouseAction, *tcell.EventMouse) {
	if action != tview.MouseLeftClick {
		return action, event
	}
	x, y := event.Position()
	left, top, width, height := d.inbox.GetInnerRect()
	offset, _ := d.inbox.GetOffset()
	if x < left || x >= left+width || y < top || y >= top+height {
		return action, event
	}
	index := offset + y - top
	if index >= len(d.inboxRows) {
		return action, event
	}
	d.inbox.SetCurrentItem(index)
	d.focus = 3
	d.SetFocus(d.inbox)
	d.viewMessage(index)
	return action, nil
}

func (d *Dashboard) SetCommandHandler(handler func(context.Context, control.Request) (json.RawMessage, error)) {
	d.commands = handler
}

func (d *Dashboard) SetActionLogger(logger *log.Logger) {
	d.actionLogger = logger
	d.status.logger = logger
}

type dashboardStatus struct {
	*tview.TextView
	logger    *log.Logger
	stateText string
	actionAt  time.Time
}

func (s *dashboardStatus) SetText(text string) *tview.TextView {
	s.actionAt = time.Now()
	return s.display(text)
}

func (s *dashboardStatus) showState(text string) {
	if s.stateText != text || time.Since(s.actionAt) >= 5*time.Second {
		s.display(text)
	}
	s.stateText = text
}

func (s *dashboardStatus) display(text string) *tview.TextView {
	if s.logger != nil && s.GetText(false) != text {
		s.logger.Printf("status %q", store.RedactText(text))
	}
	return s.TextView.SetText(text)
}

func (d *Dashboard) submit(request control.Request) {
	d.submitWithResult(request, nil)
}

func (d *Dashboard) submitWithResult(request control.Request, onResult func(error)) {
	if !d.hasCommandHandler("Whirlwind | read-only; no decision was sent to the supervisor") {
		return
	}
	if strings.HasPrefix(request.ResourceID, "idea_") {
		request.IdeaCRC32 = model.IdeaCRC32(request.ResourceID)
	} else if request.PlanID != "" {
		_, plan, _ := d.planRecord(request.PlanID)
		request.IdeaCRC32 = model.IdeaCRC32(plan.IdeaID)
	}
	request.RequestID = store.ID()
	if request.IdempotencyKey == "" {
		request.IdempotencyKey = store.ID()
	}
	d.status.SetText("Whirlwind | sending decision to local supervisor…")
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		_, err := d.commands(ctx, request)
		d.QueueUpdateDraw(func() {
			if err != nil {
				d.status.SetText("Whirlwind | command failed: " + tview.Escape(err.Error()))
			} else {
				d.status.SetText("Whirlwind | decision saved by supervisor")
			}
			if onResult != nil {
				onResult(err)
			}
		})
	}()
}

func (d *Dashboard) showForm(form *tview.Form) {
	form.SetBorder(true).SetTitle(" Local supervisor decision ")
	form.AddButton("Cancel", d.closeModal)
	d.modal = form
	d.SetRoot(form, true).SetFocus(form)
}
