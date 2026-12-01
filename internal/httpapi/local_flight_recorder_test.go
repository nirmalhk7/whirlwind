package httpapi

import (
	"testing"

	"whirlwind/internal/model"
	"whirlwind/internal/redaction"
)

func TestFlightTraceRedactsCredentialMetadata(t *testing.T) {
	secret := "fixture-credential-value"
	release, err := redaction.RegisterSecret(secret, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(release)
	trace := model.FlightTrace{PlanID: secret, Path: "password=fixture-path",
		Associations: []model.FlightAssociation{{RequirementID: secret, Checks: []model.FlightCheck{{Name: "Bearer fixture-token", FinishedAt: secret}}}}}
	redactFlightTrace(&trace)
	link := trace.Associations[0]
	if trace.PlanID != "[redacted]" || trace.Path != "password=[redacted]" || link.RequirementID != "[redacted]" ||
		link.Checks[0].Name != "Bearer [redacted]" || link.Checks[0].FinishedAt != "" {
		t.Fatalf("credential metadata was exposed: %+v", trace)
	}
}

func TestPatchScopeRedactsCredentialMetadata(t *testing.T) {
	secret := "fixture-scope-credential-value"
	release, err := redaction.RegisterSecret(secret, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(release)
	report := model.PatchScopeReport{VerificationID: secret, ReviewID: secret,
		Paths: []model.PatchScopePath{{Path: "password=fixture-path", Criteria: []model.PatchScopeCriterion{{ID: secret}}}}}
	redactPatchScope(&report)
	if report.VerificationID != "[redacted]" || report.ReviewID != "[redacted]" ||
		report.Paths[0].Path != "password=[redacted]" || report.Paths[0].Criteria[0].ID != "[redacted]" {
		t.Fatalf("credential metadata was exposed: %+v", report)
	}
}
