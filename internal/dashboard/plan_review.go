package dashboard

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/rivo/tview"

	"whirlwind/internal/control"
	"whirlwind/internal/model"
	"whirlwind/internal/store"
)

const (
	planChangedSinceInspectionMessage = "Whirlwind | plan changed since inspection; refresh before approval"
	planReviewUnavailableMessage      = "Whirlwind | local supervisor unavailable; plan remains unchanged"
)

func (d *Dashboard) reviewPlanForm() {
	plan, version, ok := d.selectedPlanRecord()
	if !ok {
		return
	}
	_, currentPlan, ok := d.planRecord(plan.ID)
	if !ok || currentPlan.PlanDocument == nil {
		d.status.SetText(planChangedSinceInspectionMessage)
		return
	}
	if !d.hasCommandHandler(planReviewUnavailableMessage) {
		return
	}
	d.openPlanContentReview(currentPlan, version, currentPlan.PlanDocument.Hash)
}

func (d *Dashboard) openPlanContentReview(plan model.ExecutionPlan, version int, hash string) {
	requestID := store.ID()
	d.planReviewRequest = requestID
	d.status.SetText("Whirlwind | loading exact plan for review…")
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		response, err := d.commands(ctx, control.Request{RequestID: requestID, Operation: "inspect.plan", PlanID: plan.ID})
		var view struct {
			Path    string `json:"path"`
			Hash    string `json:"hash"`
			Content string `json:"content"`
		}
		if err == nil {
			err = json.Unmarshal(response, &view)
		}
		d.QueueUpdateDraw(func() {
			if d.planReviewRequest != requestID {
				return
			}
			d.planReviewRequest = ""
			if !d.planStillCurrent(plan.ID, version, hash) {
				return
			}
			if err != nil {
				d.status.SetText("Whirlwind | could not load plan: " + tview.Escape(err.Error()))
				return
			}
			if view.Hash == "" || view.Hash != hash {
				d.status.SetText(planChangedSinceInspectionMessage)
				return
			}
			d.showPlanReview(plan, view.Content, view.Hash, version)
		})
	}()
}

func (d *Dashboard) showPlanReview(plan model.ExecutionPlan, content, hash string, expectedVersion int) {
	d.showPlanReviewControls(plan, content, hash, expectedVersion)
}

func (d *Dashboard) showPlanReviewControls(plan model.ExecutionPlan, content, hash string, expectedVersion int) {
	view := tview.NewTextView().SetDynamicColors(false).SetScrollable(true).SetWrap(true)
	prefix := ""
	if plan.IdeaID != "" {
		prefix = "Idea CRC32: " + model.IdeaCRC32(plan.IdeaID) + "\n"
	}
	view.SetText(prefix + "Plan: " + plan.PlanDocument.Path + "\nHash: " + hash + "\nVersion: " + strconv.Itoa(expectedVersion) + "\n\n" + content)
	form := tview.NewForm().SetHorizontal(true)
	result := tview.NewTextView().SetText("Tab / Shift-Tab to select · Enter to activate")
	feedback := ""
	pending := false
	review := func(action string) {
		if pending {
			return
		}
		pending = true
		result.SetText("Sending decision to local supervisor…")
		d.submitPlanReview(plan, action, feedback, hash, expectedVersion, func(err error) {
			pending = false
			if d.planReviewForm != form {
				return
			}
			if err != nil {
				result.SetText("Decision failed: " + err.Error())
				return
			}
			d.closeModal()
		})
	}
	form.AddButton("Feedback (Vim)", func() {
		if pending {
			return
		}
		if edited, ok := d.editMarkdown(feedback, "whirlwind-feedback-*.md"); ok {
			feedback = edited
			result.SetText("Feedback updated. Choose Request changes to submit.")
		} else {
			result.SetText(strings.TrimPrefix(d.status.GetText(false), "Whirlwind | "))
		}
	})
	form.AddButton("Approve", func() { review("approve") })
	form.AddButton("Request changes", func() { review("revise") })
	form.AddButton("Reject", func() { review("reject") })
	form.AddButton("Cancel", d.closeModal)
	modal := tview.NewFlex().SetDirection(tview.FlexRow).
		AddItem(view, 0, 1, false).
		AddItem(result, 2, 0, false).
		AddItem(form, 5, 0, true)
	modal.SetBorder(true).SetTitleAlign(tview.AlignLeft).SetTitle(" Plan review · v edit · F6 focus · Esc cancel ")
	d.modal = form
	d.planReviewView = view
	d.planReviewForm = form
	d.planReviewVim = func() {
		if pending {
			return
		}
		if !d.planStillCurrent(plan.ID, expectedVersion, hash) {
			d.closeModal()
			d.status.SetText(planChangedSinceInspectionMessage)
			return
		}
		if !d.hasCommandHandler("Whirlwind | local supervisor unavailable; plan remains unchanged") {
			return
		}
		edited, ok := d.editMarkdown(content, "whirlwind-plan-*.md")
		if ok {
			payload, _ := json.Marshal(map[string]string{"content": edited})
			d.closeModal()
			d.submit(control.Request{Operation: "plan.document.save", PlanID: plan.ID, ProjectID: plan.ProjectID, ExpectedVersion: expectedVersion, ContentHash: hash, Payload: payload})
		} else {
			result.SetText(strings.TrimPrefix(d.status.GetText(false), "Whirlwind | "))
		}
	}
	d.SetRoot(modal, true).SetFocus(form)
}

func (d *Dashboard) submitPlanReview(plan model.ExecutionPlan, action, feedback, hash string, expectedVersion int, onResult func(error)) {
	payload, _ := json.Marshal(map[string]string{"action": action, "hash": hash, "feedback": feedback})
	request := planReviewRequest(plan, expectedVersion, hash, payload)
	control.LogCommandEvent(d.actionLogger, "selected in dashboard", request, nil)
	if !d.planStillCurrent(plan.ID, expectedVersion, hash) {
		control.LogCommandEvent(d.actionLogger, "blocked in dashboard", request, errors.New(planChangedSinceInspectionMessage))
		d.closeModal()
		d.status.SetText("Whirlwind | plan changed since inspection; refresh before approval")
		return
	}
	if !d.hasCommandHandler(planReviewUnavailableMessage) {
		err := errors.New(planReviewUnavailableMessage)
		control.LogCommandEvent(d.actionLogger, "blocked in dashboard", request, err)
		onResult(err)
		return
	}
	if action != "approve" {
		d.submitWithResult(request, onResult)
		return
	}
	d.verifyingPlan = plan.ID
	d.renderInboxRows("", d.inbox.GetCurrentItem())
	d.submitWithResult(request, func(err error) {
		d.verifyingPlan = ""
		d.renderInboxRows("", d.inbox.GetCurrentItem())
		onResult(err)
	})
}
