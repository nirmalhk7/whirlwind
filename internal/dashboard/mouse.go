package dashboard

import (
	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"
)

const dialogCloseLabel = "[Close]"

func (d *Dashboard) SetHoverSelect(enabled bool) {
	d.hoverSelect.Store(enabled)
}

func (d *Dashboard) drawDialogClose(screen tcell.Screen) {
	if d.modal == nil {
		return
	}
	width, _ := screen.Size()
	d.dialogCloseX = width - len(dialogCloseLabel) - 1
	if d.dialogCloseX >= 0 {
		tview.Print(screen, tview.Escape(dialogCloseLabel), d.dialogCloseX, 0, len(dialogCloseLabel), tview.AlignLeft, tcell.ColorAqua)
	}
}

func (d *Dashboard) captureDashboardMouse(event *tcell.EventMouse, action tview.MouseAction) (*tcell.EventMouse, tview.MouseAction) {
	x, y := event.Position()
	// tview can report fast clicks on two different controls as a double click.
	switch action {
	case tview.MouseLeftDoubleClick, tview.MouseRightDoubleClick:
		click := tview.MouseLeftClick
		if action == tview.MouseRightDoubleClick {
			click = tview.MouseRightClick
		}
		if x != d.lastMouseClickX || y != d.lastMouseClickY || click != d.lastMouseClickAction {
			action = click
		}
	}
	if action == tview.MouseLeftClick || action == tview.MouseRightClick {
		d.lastMouseClickX, d.lastMouseClickY, d.lastMouseClickAction = x, y, action
	}

	if d.modal != nil {
		if action == tview.MouseLeftClick && d.dialogCloseX >= 0 && y == 0 && x >= d.dialogCloseX && x < d.dialogCloseX+len(dialogCloseLabel) {
			d.closeModal()
			return nil, action
		}
		list, _ := d.modal.(*tview.List)
		if d.runHistory != nil && d.modal == d.runHistory {
			list = d.runs
		}
		if list != nil && list.InInnerRect(x, y) && scrollSelection(list, action) {
			return nil, action
		}
		return event, action
	}
	if action == tview.MouseLeftClick && d.mouseMenuButton.InRect(x, y) {
		d.showMouseMenu()
		return nil, action
	}
	if d.agents.InRect(x, y) && (action == tview.MouseLeftClick || action == tview.MouseRightClick) {
		d.SetFocus(d.agents)
		if action == tview.MouseLeftClick {
			d.showAgentInspection()
		} else {
			d.showMouseMenu()
		}
		return nil, action
	}

	for _, target := range []struct {
		*tview.List
		lines int
		count int
	}{
		{d.projects, 1, len(d.projectRows)},
		{d.runs, 2, len(d.runRows)},
		{d.inbox, 1, len(d.inboxRows)},
	} {
		inside := target.InInnerRect(x, y)
		if !inside && (action != tview.MouseRightClick || !target.InRect(x, y)) {
			continue
		}
		if inside && scrollSelection(target.List, action) {
			d.SetFocus(target.List)
			return nil, action
		}
		_, top, _, _ := target.GetInnerRect()
		offset, _ := target.GetOffset()
		index := offset + (y-top)/target.lines
		row := inside && index < target.count
		switch {
		case action == tview.MouseMove && d.hoverSelect.Load() && row && event.Buttons() == tcell.ButtonNone:
			if !target.HasFocus() {
				d.SetFocus(target.List)
			} else if index == target.GetCurrentItem() {
				return event, action
			}
			target.SetCurrentItem(index)
		case action == tview.MouseRightClick:
			d.SetFocus(target.List)
			if row {
				target.SetCurrentItem(index)
			}
			d.showMouseMenu()
		case action == tview.MouseLeftClick && target.List == d.projects && row:
			d.SetFocus(d.projects)
			d.projects.SetCurrentItem(index)
			d.openSelectedProjectSetup()
		default:
			return event, action
		}
		return nil, action
	}
	return event, action
}

// Keep the selection inside the scrolled list. tview's default wheel
// handler changes only the offset, which can snap back on the next draw.
func scrollSelection(list *tview.List, action tview.MouseAction) bool {
	if list.GetItemCount() == 0 {
		return false
	}
	index := list.GetCurrentItem()
	switch action {
	case tview.MouseScrollUp:
		list.SetCurrentItem(max(0, index-1))
	case tview.MouseScrollDown:
		list.SetCurrentItem(index + 1)
	default:
		return false
	}
	return true
}

func (d *Dashboard) showMouseMenu() {
	menu := tview.NewList().ShowSecondaryText(false).SetHighlightFullLine(true)
	panel := d.focus
	targetID := d.mouseMenuTarget(panel)
	add := func(label string, action func()) {
		menu.AddItem(label, "", 0, func() {
			d.closeModal()
			if d.mouseMenuTarget(panel) != targetID {
				d.status.SetText("Whirlwind | selection changed; open the menu again")
				return
			}
			action()
		})
	}
	key := func(label string, shortcut rune) {
		add(label, func() {
			d.input(tcell.NewEventKey(tcell.KeyRune, shortcut, tcell.ModNone))
		})
	}

	var title string
	switch panel {
	case 0:
		title = "Projects"
		add("Open project setup", func() { d.openSelectedProjectSetup() })
		key("Retry or recheck project setup", 'r')
	case 2:
		title = "Runs"
		add("Open selected run", func() { d.showRunLogs(d.runs.GetCurrentItem()) })
	case 3:
		title = "Inbox"
		key("Open selected Inbox item", 'v')
		key("Choose an idea for planning", 'a')
		key("Archive selected idea", 'd')
		key("Earlier directions", 'o')
		key("Rejected direction history", 'h')
		key("Browse plans", 't')
		key("Review selected plan", 'r')
		key("Answer questions", 'c')
		key("Review permission request", 'p')
		key("View finalization", 'f')
	case 4:
		title = "Agents"
		add("Open agent queues", d.showAgentInspection)
	}
	key("All runs (Shift+R)", 'R')
	key("Stop or resume runners", 'x')
	key("Dispatch block details", '!')
	key("Keyboard and mouse help", '?')
	key("Quit dashboard", 'q')
	menu.SetBorder(true).SetTitle(" " + title + " actions ")
	d.modal = menu
	d.SetRoot(menu, true).SetFocus(menu)
}

func (d *Dashboard) mouseMenuTarget(panel int) string {
	switch panel {
	case 0:
		return d.projectID
	case 2:
		if index := d.runs.GetCurrentItem(); index >= 0 && index < len(d.runRows) {
			return d.runRows[index].id
		}
	case 3:
		if index := d.inbox.GetCurrentItem(); index >= 0 && index < len(d.inboxRows) {
			return d.inboxRows[index].id
		}
	}
	return ""
}
