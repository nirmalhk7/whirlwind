package evaluation

import (
	"testing"

	"whirlwind/internal/model"
)

func TestReportCountsFailuresAndUnknownsWithoutClaimingAcceptance(t *testing.T) {
	tokens := int64(30)
	failure := false
	success := true
	task := model.ExecutionPlan{ID: "task", Stage: "pr_created", PR: "https://example.test/pr/1", ChecksPassed: true, Score: 10}
	sample := Sample{Task: task, Verified: true, Usage: model.UsageReport{Attempts: 2, TotalTokens: 30, UnknownTokenAttempts: 1}, Attempts: []model.Attempt{{AttemptID: "failed", Provider: "a", Model: "m", Role: "code", Success: &failure}, {AttemptID: "ok", Provider: "b", Model: "m", Role: "review", Success: &success}}, Entries: []model.UsageEntry{{AttemptID: "failed", Delta: &model.Usage{TotalTokens: &tokens}}, {AttemptID: "ok"}}}
	report := Build([]Sample{sample})
	if report.Attempts != 2 || report.ReportedTokens != 30 || report.UnknownTokenAttempts != 1 || report.VerifiedTasks != 1 || report.CreatedPRs != 1 || report.MergedPRs != 0 {
		t.Fatalf("incorrect totals: %+v", report)
	}
	if report.UserAcceptedTasks != 0 || report.UnknownAcceptanceTasks != 1 || report.Groups[0].FailedAttempts != 1 {
		t.Fatalf("failed attempts/unknown acceptance hidden: %+v", report)
	}
	sample.Decision = "merged"
	report = Build([]Sample{sample})
	if report.MergedPRs != 1 || report.UserAcceptedTasks != 0 {
		t.Fatal("merge incorrectly treated as demonstrated correctness or acceptance")
	}
	sample.Task.Stage = "complete"
	sample.Verified = false
	report = Build([]Sample{sample})
	if report.VerifiedTasks != 0 {
		t.Fatal("stage falsely established verification")
	}
}

func TestComparisonRequiresEquivalentQualityAndCompleteTelemetry(t *testing.T) {
	baseline := comparisonFixture(false)
	candidate := comparisonFixture(true)
	if !Compare(baseline, candidate).Eligible {
		t.Fatal("complete comparable run not eligible")
	}
	candidate.UnknownTokenAttempts = 1
	if Compare(baseline, candidate).Eligible {
		t.Fatal("incomplete telemetry supports savings claim")
	}
	candidate.UnknownTokenAttempts = 0
	candidate.VerifiedTasks = 1
	if Compare(baseline, candidate).Eligible {
		t.Fatal("lower quality supports savings claim")
	}
}

func comparisonFixture(candidate bool) Report {
	inputs := CaseInputs{ID: "case-a", Revision: "rev-a", AcceptanceCriteria: "rubric-a", Budget: "cap", ModelConfig: "provider/model/thinking", Environment: "env"}
	other := inputs
	other.ID, other.Revision = "case-b", "rev-b"
	first := Sample{Task: model.ExecutionPlan{ID: "run-a"}, Inputs: &inputs, Verified: true, Usage: model.UsageReport{Attempts: 1, TotalTokens: 60}}
	second := Sample{Task: model.ExecutionPlan{ID: "run-b"}, Inputs: &other, Verified: true, Usage: model.UsageReport{Attempts: 1, TotalTokens: 40}}
	samples := []Sample{first, second}
	if candidate {
		first.Task.ID, second.Task.ID = "candidate-a", "candidate-b"
		first.Usage.TotalTokens = 40
		samples = []Sample{second, first}
	}
	report := Build(samples)
	report.CorpusID = "fixture-v1"
	return report
}

func TestComparisonRequiresAllCaseInputsToMatch(t *testing.T) {
	for _, test := range []struct {
		name   string
		change func(*Report)
	}{
		{"case", func(r *Report) { r.Results[0].Inputs.ID = "substituted" }},
		{"revision", func(r *Report) { r.Results[0].Inputs.Revision = "different" }},
		{"acceptance", func(r *Report) { r.Results[0].Inputs.AcceptanceCriteria = "different" }},
		{"budget", func(r *Report) { r.Results[0].Inputs.Budget = "different" }},
		{"model", func(r *Report) { r.Results[0].Inputs.ModelConfig = "different" }},
		{"environment", func(r *Report) { r.Results[0].Inputs.Environment = "different" }},
		{"missing inputs", func(r *Report) { r.Results[0].Inputs = nil }},
		{"missing result", func(r *Report) { r.Results = r.Results[1:] }},
		{"duplicate case", func(r *Report) { r.Results[0].Inputs.ID = r.Results[1].Inputs.ID }},
	} {
		t.Run(test.name, func(t *testing.T) {
			baseline, candidate := comparisonFixture(false), comparisonFixture(true)
			test.change(&candidate)
			if Compare(baseline, candidate).Eligible {
				t.Fatal("mismatched cases support a savings claim")
			}
		})
	}
	t.Run("blank in both arms", func(t *testing.T) {
		baseline, candidate := comparisonFixture(false), comparisonFixture(true)
		baseline.Results[0].Inputs.Environment = " "
		candidate.Results[1].Inputs.Environment = " "
		if Compare(baseline, candidate).Eligible {
			t.Fatal("missing environment supports a savings claim")
		}
	})
}

func TestCaseMatchingRetainsFailedAndUnfinishedResults(t *testing.T) {
	baseline := comparisonFixture(false)
	failed := false
	failedSample := Sample{
		Task: model.ExecutionPlan{ID: "failed", Stage: "failed"}, Inputs: baseline.Results[0].Inputs,
		Usage:    model.UsageReport{Attempts: 1, Cost: 0},
		Attempts: []model.Attempt{{AttemptID: "finished-failure", Finished: true, Success: &failed}},
	}
	unfinishedSample := Sample{
		Task: model.ExecutionPlan{ID: "unfinished", Stage: "coding"}, Inputs: baseline.Results[1].Inputs,
		Usage:    model.UsageReport{Attempts: 1, UnknownCostAttempts: 1, ActiveAttempts: 1},
		Attempts: []model.Attempt{{AttemptID: "unfinished"}},
	}
	background := Sample{Operation: true, Usage: model.UsageReport{Attempts: 1, Cost: 2}}
	candidate := Build([]Sample{failedSample, unfinishedSample, background})
	candidate.CorpusID = baseline.CorpusID
	if !matchedCases(baseline, candidate) {
		t.Fatal("failed or unfinished case was excluded from matching")
	}
	if Compare(baseline, candidate).Eligible || candidate.Groups[0].FailedAttempts != 1 || candidate.Groups[0].UnfinishedAttempts != 1 {
		t.Fatalf("lost failure coverage: %+v", candidate)
	}
	if candidate.Results[0].Usage.UnknownCostAttempts != 0 || candidate.Results[1].Usage.UnknownCostAttempts != 1 || candidate.ReportedCost != 2 || candidate.UnknownCostAttempts != 1 {
		t.Fatalf("lost known-zero, unknown, or background costs: %+v", candidate)
	}
}

func TestOutcomeHistoryKeepsMergeAcceptanceAndRegressionDistinct(t *testing.T) {
	report := Build([]Sample{{Task: model.ExecutionPlan{ID: "task", PR: "pr"}, Decisions: []string{"merged", "accepted", "regression", "regression"}}})
	if report.MergedPRs != 1 || report.UserAcceptedTasks != 1 || report.Regressions != 1 || report.UnknownAcceptanceTasks != 0 {
		t.Fatalf("outcome history collapsed: %+v", report)
	}
}

func TestComparisonMeasuresVerifiedYieldIncludingFailedAndBackgroundUsage(t *testing.T) {
	baseline := comparisonFixture(false)
	first, second := baseline.Results[0].Inputs, baseline.Results[1].Inputs
	candidate := Build([]Sample{
		{Task: model.ExecutionPlan{ID: "good"}, Inputs: first, Verified: true, Usage: model.UsageReport{Attempts: 1, TotalTokens: 25000}},
		{Task: model.ExecutionPlan{ID: "failed", Stage: "error"}, Inputs: second, Usage: model.UsageReport{Attempts: 1, TotalTokens: 15000}},
		{Operation: true, Usage: model.UsageReport{Attempts: 1, TotalTokens: 10000}},
	})
	candidate.CorpusID = baseline.CorpusID
	got := Compare(baseline, candidate)
	if got.Eligible || got.Efficiency == nil || got.Efficiency.Candidate.VerifiedPer100kTokens != 2 ||
		got.Efficiency.Candidate.VerifiedTasks != 1 || got.Efficiency.Candidate.ReportedTokens != 50000 {
		t.Fatalf("regressed candidate should have descriptive yield, including failed and operation usage: %+v", got)
	}
}

func TestComparisonOmitsVerifiedYieldWithoutUsableMetering(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(*Report, *Report)
	}{
		{"unmatched", func(_ *Report, candidate *Report) { candidate.Results[0].Inputs.ModelConfig = "other" }},
		{"unknown", func(_ *Report, candidate *Report) { candidate.UnknownTokenAttempts = 1 }},
		{"zero", func(_ *Report, candidate *Report) { candidate.ReportedTokens = 0 }},
		{"in flight", func(_ *Report, candidate *Report) { candidate.Results[0].Usage.ActiveAttempts = 1 }},
		{"baseline verification in flight", func(baseline, _ *Report) { baseline.Results[0].Usage.ActiveVerificationRuns = 1 }},
		{"candidate verification in flight", func(_, candidate *Report) { candidate.Results[0].Usage.ActiveVerificationRuns = 1 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			baseline, candidate := comparisonFixture(false), comparisonFixture(true)
			tc.edit(&baseline, &candidate)
			got := Compare(baseline, candidate)
			if got.Eligible || got.Efficiency != nil {
				t.Fatalf("unusable metering supports claim: %+v", got)
			}
		})
	}
}
