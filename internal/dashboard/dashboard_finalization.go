package dashboard

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"time"

	"whirlwind/internal/control"
	"whirlwind/internal/model"
	"whirlwind/internal/store"

	"github.com/rivo/tview"
)

type finalizationOrigin struct {
	modal          tview.Primitive
	requestID      string
	plan           model.ExecutionPlan
	version        int
	visitedOffsets []int64
}

func (d *Dashboard) loadFinalizationReport(plan model.ExecutionPlan, version int, diffOffset int64, visitedOffsets []int64) {
	origin := finalizationOrigin{modal: d.modal, requestID: store.ID(), plan: plan, version: version, visitedOffsets: visitedOffsets}
	requestID := origin.requestID
	d.finalizationRequest = requestID
	d.status.SetText("Whirlwind | loading accepted review, exact candidate diff, and adherence report…")
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		response, err := d.commands(ctx, control.Request{RequestID: requestID, Operation: "finalization.inspect", PlanID: plan.ID, ExpectedVersion: version, DiffOffset: diffOffset})
		d.QueueUpdateDraw(func() {
			d.renderFinalizationReport(origin, response, err)
		})
	}()
}

func (d *Dashboard) renderFinalizationReport(origin finalizationOrigin, response json.RawMessage, err error) {
	plan, version, visitedOffsets := origin.plan, origin.version, origin.visitedOffsets
	if d.finalizationRequest != origin.requestID {
		return
	}
	d.finalizationRequest = ""
	if d.modal != origin.modal || !d.planStillCurrent(plan.ID, version, "") {
		return
	}
	if err != nil {
		d.status.SetText("Whirlwind | finalization report unavailable")
		d.showFinalizationText("Finalization report unavailable", err.Error())
		return
	}
	var report control.FinalizationReport
	if json.Unmarshal(response, &report) != nil {
		d.status.SetText("Whirlwind | finalization report invalid")
		return
	}
	if plan.Stage == "approval" {
		d.showFinalizationApproval(plan, version, report, visitedOffsets)
		return
	}
	diff := report.Diff.Content
	report.Diff.Content = ""
	pretty, _ := json.MarshalIndent(report, "", "  ")
	body := string(pretty)
	if diff != "" {
		body = "Exact reviewed candidate diff\n" + diff + "\n\n" + body
	}
	d.status.SetText("Whirlwind | finalization report loaded")
	d.showFinalizationText("Finalization report", body)
}

func (d *Dashboard) showFinalizationText(title, body string) {
	view := tview.NewTextView().SetScrollable(true).SetWrap(true).SetText(body)
	view.SetBorder(true).SetTitle(" " + title + " · Esc to close ")
	d.modal = view
	d.SetRoot(view, true).SetFocus(view)
}

func (d *Dashboard) showFinalizationApproval(plan model.ExecutionPlan, version int, report control.FinalizationReport, visitedOffsets []int64) {
	policyHash, ok := d.projectPolicyHash(plan.ProjectID)
	request, err := prepareFinalizationPage(plan, version, policyHash, report)
	if !ok || err != nil || !d.approvalPlanStillCurrent(plan, version, policyHash) {
		d.status.SetText("Whirlwind | critical candidate changed; reload the plan and report before local finalization")
		return
	}
	form := tview.NewForm()
	form.AddTextView("Exact accepted review report", finalizationReportText(report), 0, 12, false, true)
	pageLabel := fmt.Sprintf("Exact reviewed candidate diff · byte %d onward · page %d", report.Diff.Offset, len(visitedOffsets))
	form.AddTextView(pageLabel, report.Diff.Content, 0, 18, false, true)
	if len(visitedOffsets) > 1 {
		previous := append([]int64(nil), visitedOffsets[:len(visitedOffsets)-1]...)
		previousOffset := previous[len(previous)-1]
		form.AddButton("Previous diff page", func() { d.loadFinalizationReport(plan, version, previousOffset, previous) })
	}
	if report.Diff.HasMore {
		next := append(append([]int64(nil), visitedOffsets...), report.Diff.NextOffset)
		form.AddButton("Next diff page", func() { d.loadFinalizationReport(plan, version, report.Diff.NextOffset, next) })
	} else {
		form.AddButton("Approve local finalization", func() {
			if !d.approvalPlanStillCurrent(plan, version, policyHash) {
				d.closeModal()
				d.status.SetText("Whirlwind | critical candidate changed; approval was not sent")
				return
			}
			d.closeModal()
			d.submit(request)
		})
	}
	d.showForm(form)
}

// prepareFinalizationPage validates every page and creates an approval request only for the last page.
func prepareFinalizationPage(plan model.ExecutionPlan, version int, policyHash string, report control.FinalizationReport) (control.Request, error) {
	if !report.Accepted || !report.Adherence.Accepted || !reflect.DeepEqual(report.Review.Adherence, &report.Adherence) || !reviewAdherenceMatchesTask(report.Review, plan, policyHash) || !reviewAdherenceMatchesTask(report.Review, report.Task, report.PolicyHash) {
		return control.Request{}, fmt.Errorf("current accepted review report does not match the selected candidate")
	}
	if report.Task.ID != plan.ID || report.Task.Stage != "approval" || report.Task.Risk != "critical" || report.Task.PlanVersion != plan.PlanVersion || report.Task.ReviewedCommit != plan.ReviewedCommit || report.Task.ReviewID != plan.ReviewID || report.Task.VerificationID != plan.VerificationID || report.Task.PlanDocument == nil {
		return control.Request{}, fmt.Errorf("critical approval report changed since it was selected")
	}
	approvedHash := report.Task.PlanDocument.ApprovedHash
	if approvedHash == "" || report.ApprovedPlanHash != approvedHash || report.PolicyHash != policyHash || report.Diff.Content == "" {
		return control.Request{}, fmt.Errorf("critical approval report is missing the approved plan, policy, or exact diff")
	}
	if report.Diff.HasMore {
		return control.Request{}, nil
	}
	payload := model.LocalFinalizationApproval{PlanVersion: report.Task.PlanVersion, ApprovedPlanHash: approvedHash, ReviewedCommit: report.Task.ReviewedCommit, ReviewID: report.Task.ReviewID, VerificationID: report.Task.VerificationID, PolicyHash: report.PolicyHash}
	body, err := json.Marshal(payload)
	if err != nil {
		return control.Request{}, err
	}
	return control.Request{Operation: "finalization.approve", PlanID: report.Task.ID, ExpectedVersion: version, IdempotencyKey: store.ID(), Payload: body}, nil
}

func (d *Dashboard) approvalPlanStillCurrent(plan model.ExecutionPlan, version int, policyHash string) bool {
	if !d.planStillCurrent(plan.ID, version, "") || d.projectPolicyHashOrEmpty(plan.ProjectID) != policyHash {
		return false
	}
	_, current, ok := d.planRecord(plan.ID)
	return ok && current.Stage == "approval" && current.PlanVersion == plan.PlanVersion && current.ReviewedCommit == plan.ReviewedCommit && current.ReviewID == plan.ReviewID && current.VerificationID == plan.VerificationID && current.ApprovedPlanHash() == plan.ApprovedPlanHash()
}

func (d *Dashboard) projectPolicyHashOrEmpty(projectID string) string {
	value, _ := d.projectPolicyHash(projectID)
	return value
}

func finalizationReportText(report control.FinalizationReport) string {
	text, _ := json.MarshalIndent(struct {
		Approval model.LocalFinalizationApproval `json:"approval_candidate"`
		Review   model.Review                    `json:"review"`
		Report   model.Adherence                 `json:"computed_adherence"`
	}{Approval: model.LocalFinalizationApproval{PlanVersion: report.Task.PlanVersion, ApprovedPlanHash: report.ApprovedPlanHash, ReviewedCommit: report.Task.ReviewedCommit, ReviewID: report.Task.ReviewID, VerificationID: report.Task.VerificationID, PolicyHash: report.PolicyHash}, Review: report.Review, Report: report.Adherence}, "", "  ")
	var view strings.Builder
	tag := model.PlanCRC32(report.Task.IdeaID, report.Task.ID)
	if tag != "" {
		fmt.Fprintf(&view, "Plan CRC32: %s\n", tag)
	}
	fmt.Fprintf(&view, "Approve local finalization only. No pull request or branch push.\nComputed adherence: %g%%\nUnmet requirement IDs:\n", report.Adherence.Score)
	unmet := 0
	for _, result := range report.Adherence.Results {
		if result.Status == "pass" {
			continue
		}
		fmt.Fprintf(&view, "- %s\n", result.ID)
		unmet++
	}
	if unmet == 0 {
		view.WriteString("- none\n")
	}
	view.WriteByte('\n')
	details := string(text)
	if tag != "" && report.Task.ID != "" {
		details = strings.ReplaceAll(details, `"`+report.Task.ID+`"`, `"`+tag+`"`)
	}
	view.WriteString(details)
	return view.String()
}
