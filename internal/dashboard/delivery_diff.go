package dashboard

import (
	"errors"
	"os"
	"os/exec"
)

func (d *Dashboard) openDeliveryDiff() {
	plan, _, ok := d.selectedPlanRecord()
	if !ok || plan.Delivery == nil || plan.Delivery.Diff == "" {
		d.detail.SetTitle(" Task details · reviewed delivery diff unavailable · Esc to close ")
		return
	}
	file, err := os.CreateTemp("", "whirlwind-reviewed-*.diff")
	if err == nil {
		defer func() { _ = os.Remove(file.Name()) }()
		err = d.runVim(file, plan.Delivery.Diff,
			"-Nu", "NONE", "-i", "NONE", "-n", "-R", "-M",
			"--cmd", "set nomodeline",
			"-c", "set runtimepath=$VIMRUNTIME",
			"-c", "setlocal filetype=diff", "-c", "syntax enable")
	}
	title := " Task details · v open reviewed diff in Vim · Esc to close "
	if errors.Is(err, exec.ErrNotFound) {
		title = " Task details · Vim not found on PATH · Esc to close "
	} else if err != nil {
		title = " Task details · could not open reviewed diff in Vim · Esc to close "
	}
	d.detail.SetTitle(title)
}
