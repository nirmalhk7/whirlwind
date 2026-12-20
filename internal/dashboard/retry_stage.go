package dashboard

import (
	"fmt"

	"github.com/rivo/tview"

	"whirlwind/internal/control"
)

func (d *Dashboard) retryFailedStage() bool {
	plan, version, ok := d.selectedPlanRecord()
	if !ok || !plan.CanRetryFailedStage() {
		return false
	}
	if !d.hasCommandHandler("Whirlwind | local supervisor unavailable; failed stage was not retried") {
		return true
	}
	stage := plan.ResumeStage
	if stage == "submitting" {
		stage = "finalization"
	}
	modal := tview.NewModal().
		SetText(tview.Escape(fmt.Sprintf("Retry %s for %s? Whirlwind keeps the approved plan and saved checkpoints.", stage, taggedPlanTitle(plan)))).
		AddButtons([]string{"Retry", "Cancel"})
	modal.SetDoneFunc(func(button int, _ string) {
		d.closeModal()
		if button == 0 {
			d.submit(control.Request{
				Operation: control.PlanRetryOperation, ProjectID: plan.ProjectID, PlanID: plan.ID, ExpectedVersion: version,
			})
		}
	})
	d.modal = modal
	d.SetRoot(modal, true).SetFocus(modal)
	return true
}
