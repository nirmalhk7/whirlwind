package dashboard

import (
	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"
)

const (
	dialogCloseLabel = "[Close]"
	mouseMenuLabel   = "[Menu]"
)

type mouseControl struct {
	x, y     int
	label    string
	activate func()
}

func (d *Dashboard) SetHoverSelect(enabled bool) {
	d.hoverSelect.Store(enabled)
}

func (d *Dashboard) drawMouseControls(screen tcell.Screen) {
	d.mouseControlModal = d.modal
	d.mouseControls = d.mouseControls[:0]
	if d.modal == nil {
		x, y, width, _ := d.mouseMenuButton.GetRect()
		if width >= len(mouseMenuLabel) {
			d.mouseControls = append(d.mouseControls, mouseControl{x, y, mouseMenuLabel, d.showMouseMenu})
		}
	} else {
		width, _ := screen.Size()
		add := func(label string, activate func()) {
			width -= len(label) + 1
			if width >= 1 {
				d.mouseControls = append(d.mouseControls, mouseControl{width, 0, label, activate})
			}
		}
		add(dialogCloseLabel, d.closeModal)
		switch {
		case d.planReviewVim != nil:
			add("[Edit plan (Vim)]", func() { d.activateModalShortcut('v') })
		case d.directionChoiceFromRationale:
			add("[Choose idea]", func() { d.activateModalShortcut('a') })
		}
	}
	hot := d.mouseControlAt(d.mouseX, d.mouseY)
	for _, control := range d.mouseControls {
		style := tcell.StyleDefault.Foreground(tcell.ColorAqua)
		if hot.label == control.label {
			style = style.Reverse(true)
		}
		for i, char := range control.label {
			screen.SetContent(control.x+i, control.y, char, nil, style)
		}
	}
}

func (d *Dashboard) activateModalShortcut(key rune) {
	d.input(tcell.NewEventKey(tcell.KeyRune, key, tcell.ModNone))
}

func (d *Dashboard) mouseControlAt(x, y int) mouseControl {
	if d.modal == d.mouseControlModal {
		for _, control := range d.mouseControls {
			if y == control.y && x >= control.x && x-control.x < len(control.label) {
				return control
			}
		}
	}
	return mouseControl{}
}

func (d *Dashboard) trackMouseControl(x, y int) bool {
	before := d.mouseControlAt(d.mouseX, d.mouseY)
	d.mouseX, d.mouseY = x, y
	return before.label != d.mouseControlAt(x, y).label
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

	if action == tview.MouseLeftClick {
		if control := d.mouseControlAt(x, y); control.activate != nil {
			control.activate()
			return nil, action
		}
	}
	hover := action == tview.MouseMove && event.Buttons() == tcell.ButtonNone
	controlChanged := hover && d.trackMouseControl(x, y)
	if d.modal != nil {
		if d.runHistory != nil && d.modal == d.runHistory && d.runs.InInnerRect(x, y) {
			if scrollSelection(d.runs, action) || d.hoverModalRow(d.runs, y, 2, hover) {
				return nil, action
			}
		}
		if list, ok := d.modal.(*tview.List); ok && list.InInnerRect(x, y) {
			if scrollSelection(list, action) || d.hoverModalRow(list, y, 1, hover) {
				return nil, action
			}
		}
		if controlChanged {
			return nil, action
		}
		return event, action
	}
	if d.agents.InRect(x, y) {
		switch {
		case hover && d.hoverSelect.Load() && !d.agents.HasFocus():
			d.SetFocus(d.agents)
			return nil, action
		case action == tview.MouseLeftClick || action == tview.MouseRightClick:
			d.SetFocus(d.agents)
			if action == tview.MouseLeftClick {
				d.showAgentInspection()
			} else {
				d.showMouseMenu()
			}
			return nil, action
		}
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
		case hover && d.hoverSelect.Load() && row:
			if !target.HasFocus() {
				d.SetFocus(target.List)
			} else if index == target.GetCurrentItem() && !controlChanged {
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
			if !controlChanged {
				return event, action
			}
		}
		return nil, action
	}
	if controlChanged {
		// tview redraws only for consumed mouse actions.
		return nil, action
	}
	return event, action
}

func (d *Dashboard) hoverModalRow(list *tview.List, y, lines int, hover bool) bool {
	if !hover || !d.hoverSelect.Load() {
		return false
	}
	_, top, _, _ := list.GetInnerRect()
	offset, _ := list.GetOffset()
	index := offset + (y-top)/lines
	if index >= list.GetItemCount() || index == list.GetCurrentItem() {
		return false
	}
	d.SetFocus(list)
	list.SetCurrentItem(index)
	return true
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
	if d.stateReadError != nil {
		key("Live refresh error", '!')
	} else {
		key("Dispatch block details", '!')
	}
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
