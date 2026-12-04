package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"time"

	"whirlwind/internal/model"
	"whirlwind/internal/store"
)

func (s *Server) inspectFlightTrace(ctx context.Context, command LocalCommand) (json.RawMessage, error) {
	var query model.FlightQuery
	decoder := json.NewDecoder(bytes.NewReader(command.Payload))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&query); err != nil || !errors.Is(decoder.Decode(new(any)), io.EOF) {
		return nil, errors.New("expected a single flight trace request")
	}
	ctx, cancel := context.WithTimeout(ctx, 2500*time.Millisecond)
	defer cancel()
	trace, err := s.Engine.TraceDelivery(ctx, command.PlanID, command.ExpectedVersion, query)
	if err != nil {
		return nil, errors.New("could not read the saved flight recorder evidence")
	}
	redactFlightTrace(&trace)
	return json.Marshal(trace)
}

func redactFlightTrace(trace *model.FlightTrace) {
	trace.Path = store.RedactText(trace.Path)
	for _, value := range []*string{&trace.PlanID, &trace.ReviewID, &trace.VerificationID, &trace.PolicyHash} {
		*value = flightLabel(*value)
	}
	for index := range trace.Associations {
		association := &trace.Associations[index]
		association.RequirementID = flightLabel(association.RequirementID)
		for i := range association.Checks {
			check := &association.Checks[i]
			check.Name = flightLabel(check.Name)
			check.ArtifactID = flightLabel(check.ArtifactID)
			check.ArtifactHash = flightLabel(check.ArtifactHash)
			if _, err := time.Parse(time.RFC3339Nano, check.FinishedAt); err != nil {
				check.FinishedAt = ""
			}
		}
	}
}

func flightLabel(value string) string {
	if len(value) > 128 {
		return "[redacted]"
	}
	return store.RedactText(value)
}

func (s *Server) inspectDeliveryEvidence(ctx context.Context, command LocalCommand) (json.RawMessage, error) {
	var query struct {
		Commit string `json:"commit"`
	}
	decoder := json.NewDecoder(bytes.NewReader(command.Payload))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&query); err != nil || !errors.Is(decoder.Decode(new(any)), io.EOF) {
		return nil, errors.New("expected a single evidence export request")
	}
	ctx, cancel := context.WithTimeout(ctx, 2500*time.Millisecond)
	defer cancel()
	bundle, err := s.Engine.ExportDeliveryEvidence(ctx, command.PlanID, command.ExpectedVersion, query.Commit)
	if err != nil {
		return nil, errors.New("could not read saved delivery evidence")
	}
	return json.Marshal(bundle)
}

func (s *Server) inspectPatchScope(ctx context.Context, command LocalCommand) (json.RawMessage, error) {
	var query struct {
		Commit string `json:"commit"`
	}
	decoder := json.NewDecoder(bytes.NewReader(command.Payload))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&query); err != nil || !errors.Is(decoder.Decode(new(any)), io.EOF) {
		return nil, errors.New("expected a single patch scope request with a full commit")
	}
	ctx, cancel := context.WithTimeout(ctx, 2500*time.Millisecond)
	defer cancel()
	report, err := s.Engine.InspectPatchScope(ctx, command.PlanID, command.ExpectedVersion, query.Commit)
	if err != nil {
		return nil, errors.New("could not inspect the saved patch scope evidence")
	}
	redactPatchScope(&report)
	body, err := json.Marshal(report)
	if len(body) > 512<<10 {
		report.Status, report.Reason = "unavailable", "scope_output_limit"
		report.Paths = []model.PatchScopePath{}
		return json.Marshal(report)
	}
	return body, err
}

func redactPatchScope(report *model.PatchScopeReport) {
	report.ApprovedHash = flightLabel(report.ApprovedHash)
	report.ReviewID = flightLabel(report.ReviewID)
	report.VerificationID = flightLabel(report.VerificationID)
	for i := range report.Paths {
		row := &report.Paths[i]
		row.Path = store.RedactText(row.Path)
		for j := range row.Criteria {
			row.Criteria[j].ID = flightLabel(row.Criteria[j].ID)
		}
	}
}
