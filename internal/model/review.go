package model

// FindingRegression identifies a named test to verify using committed check data.
type FindingRegression struct {
	CheckID  string `json:"check_id"`
	Package  string `json:"package"`
	Test     string `json:"test"`
	TestFile string `json:"test_file"`
}

type Finding struct {
	RegressionTestSource string             `json:"regression_test_source,omitempty"`
	RegressionOrigin     string             `json:"regression_origin,omitempty"`
	Regression           *FindingRegression `json:"regression,omitempty"`
	ID                   string             `json:"id"`
	File                 string             `json:"file"`
	Line                 int                `json:"line"`
	Message              string             `json:"message"`
	Blocking             bool               `json:"blocking"`
	Resolved             bool               `json:"resolved"`
}

type AdditionalFileReview struct {
	Path   string `json:"path"`
	Status string `json:"status"`
	Reason string `json:"reason"`
}

// ReviewInspection records one delegated lookup and its conditional Coder handoff.
type ReviewInspection struct {
	State     string            `json:"state"`
	Finding   Finding           `json:"finding"`
	PlanHash  string            `json:"plan_hash"`
	Source    Provenance        `json:"source"`
	AttemptID string            `json:"attempt_id,omitempty"`
	Result    *InspectionResult `json:"result,omitempty"`
}

type InspectionResult struct {
	Disposition string `json:"disposition"`
	Line        int    `json:"line"`
	Text        string `json:"text"`
	Summary     string `json:"summary"`
}

func (inspection *ReviewInspection) Open() bool {
	if inspection == nil {
		return false
	}
	switch inspection.State {
	case "confirmed", "dismissed", "unavailable":
		return false
	default:
		return true
	}
}

type Review struct {
	InspectFinding  string                 `json:"inspect_finding,omitempty"`
	AdditionalFiles []AdditionalFileReview `json:"additional_files,omitempty"`
	Adherence       *Adherence             `json:"adherence,omitempty"`
	Requirements    []RequirementResult    `json:"requirements,omitempty"`
	Provenance      *Provenance            `json:"provenance,omitempty"`
	Perspective     string                 `json:"perspective,omitempty"`
	Score           float64                `json:"score"`
	Findings        []Finding              `json:"findings"`
	Summary         string                 `json:"summary"`
}
