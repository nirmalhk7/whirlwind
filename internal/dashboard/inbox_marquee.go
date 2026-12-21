package dashboard

import (
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"
	"github.com/rivo/uniseg"
)

const inboxMarqueeInterval = 175 * time.Millisecond

func (d *Dashboard) drawInboxMarquee(_ tcell.Screen, x, y, width, height int) (int, int, int, int) {
	width, height = max(0, width-2), max(0, height-2)
	now := time.Now()
	if d.inboxMarqueeStart.IsZero() {
		d.inboxMarqueeStart = now
	}
	frame := int(now.Sub(d.inboxMarqueeStart) / inboxMarqueeInterval)
	active := false
	offset, _ := d.inbox.GetOffset()
	current := d.inbox.GetCurrentItem()
	offset = max(0, min(offset, current), current-height+1)
	for i := offset; i < min(offset+height, len(d.inboxRows)); i++ {
		row := d.inboxRows[i]
		title := row.title
		prefix, suffix := row.prefix, ""
		if width < 60 && !row.setup {
			prefix, suffix = row.compactPrefix, row.compactSuffix
		}
		space := width - tview.TaggedStringWidth(prefix)
		if space > 0 && uniseg.StringWidth(title) > space {
			active = true
			title = inboxMarqueeTitle(title, frame)
			suffix = ""
		}
		d.inbox.SetItemText(i, prefix+tview.Escape(title)+suffix, "")
	}
	d.inboxMarqueeActive.Store(active)
	if !active {
		d.inboxMarqueeStart = time.Time{}
	}
	return x + 1, y + 1, width, height
}

func inboxMarqueeTitle(title string, frame int) string {
	const pauseFrames = 5
	offset := frame%(uniseg.GraphemeClusterCount(title)+pauseFrames) - pauseFrames
	if offset <= 0 {
		return title
	}
	suffix := title
	state := -1
	for range offset {
		_, rest, _, next := uniseg.FirstGraphemeClusterInString(suffix, state)
		suffix, state = rest, next
	}
	return suffix + "    " + title
}
