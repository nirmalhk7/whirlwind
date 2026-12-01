package evaluation

import (
	"maps"
	"strings"
)

// CaseInputs identifies the inputs recorded by the evaluator for one corpus case.
// ID is stable across arms. The remaining fields identify pinned inputs before either arm runs.
type CaseInputs struct {
	ID                 string `json:"id"`
	Revision           string `json:"revision"`
	AcceptanceCriteria string `json:"acceptance_criteria"`
	Budget             string `json:"budget"`
	ModelConfig        string `json:"model_config"`
	Environment        string `json:"environment"`
}

func matchedCases(baseline, candidate Report) bool {
	baselineCases, baselineComplete := comparisonCases(baseline)
	candidateCases, candidateComplete := comparisonCases(candidate)
	return baselineComplete && candidateComplete && maps.Equal(baselineCases, candidateCases)
}

func comparisonCases(report Report) (map[string]CaseInputs, bool) {
	cases := make(map[string]CaseInputs)
	for _, result := range report.Results {
		if result.Operation {
			continue
		}
		inputs := result.Inputs
		if inputs == nil || !inputs.complete() {
			return nil, false
		}
		if _, exists := cases[inputs.ID]; exists {
			return nil, false
		}
		cases[inputs.ID] = *inputs
	}
	return cases, len(cases) == report.Tasks
}

func (inputs CaseInputs) complete() bool {
	for _, value := range []string{inputs.ID, inputs.Revision, inputs.AcceptanceCriteria, inputs.Budget, inputs.ModelConfig, inputs.Environment} {
		if strings.TrimSpace(value) == "" {
			return false
		}
	}
	return true
}
