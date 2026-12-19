package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"whirlwind/internal/model"
	"whirlwind/internal/store"
)

type snapshotMember struct {
	Kind        string `json:"kind"`
	PlanID      string `json:"plan_id"`
	PlanVersion int    `json:"plan_version"`
	Path        string `json:"path"`
	SHA256      string `json:"sha256"`
}

type snapshotMembersManifest struct {
	Version string           `json:"version"`
	Members []snapshotMember `json:"members"`
}

const snapshotMembersVersion = "whirlwind-state-members-v1"

var errInvalidStateMemberEntry = errors.New("invalid state members manifest entry")

func writeApprovedPlanMembers(ctx context.Context, database, stage string) (err error) {
	state, err := store.OpenReadOnly(database)
	if err != nil {
		return fmt.Errorf("open SQLite snapshot for approved documents: %w", err)
	}
	defer func() { err = errors.Join(err, state.Close()) }()
	if err := state.CheckSQLiteSnapshot(ctx); err != nil {
		return err
	}
	records, err := state.List(ctx, "execution_plans")
	if err != nil {
		return err
	}
	manifest := snapshotMembersManifest{Version: snapshotMembersVersion, Members: []snapshotMember{}}
	for _, record := range records {
		plan, err := store.Decode[model.ExecutionPlan](record)
		if err != nil {
			return err
		}
		member, body, eligible, err := approvedPlanMember(record.ID, plan)
		if err != nil {
			return err
		}
		if !eligible {
			continue
		}
		if len(manifest.Members) == 4096 {
			return errors.New("state members manifest entry limit exceeded")
		}
		if err := writeSnapshotBytes(stage, member.Path, body); err != nil {
			return err
		}
		manifest.Members = append(manifest.Members, member)
	}
	return writeSnapshotMembersManifest(stage, manifest)
}

func writeSnapshotMembersManifest(stage string, manifest snapshotMembersManifest) error {
	if len(manifest.Members) == 0 {
		return nil
	}
	body, err := json.Marshal(manifest)
	if err != nil {
		return err
	}
	if len(body)+1 > 1<<20 {
		return errors.New("state members manifest is too large")
	}
	return writeSnapshotBytes(stage, snapshotMembers, append(body, '\n'))
}

func approvedPlanMember(recordID string, plan model.ExecutionPlan) (snapshotMember, []byte, bool, error) {
	if plan.ID != recordID {
		return snapshotMember{}, nil, false, errors.New("SQLite execution plan identity does not match its key")
	}
	document := plan.PlanDocument
	if document == nil || plan.Plan == nil || plan.Plan.Approval == nil || plan.PlanVersion <= 0 {
		return snapshotMember{}, nil, false, nil
	}
	if document.PlanVersion != plan.PlanVersion || document.Hash == "" || document.Hash != document.ApprovedHash {
		return snapshotMember{}, nil, false, nil
	}
	if plan.Plan.Approval.PlanVersion != plan.PlanVersion || plan.Plan.Approval.DocumentHash != document.Hash {
		return snapshotMember{}, nil, false, nil
	}
	if plan.Plan.Specification == "" {
		return snapshotMember{}, nil, false, nil
	}
	body := []byte(plan.Plan.Specification)
	actual := sha256.Sum256(body)
	if hex.EncodeToString(actual[:]) != document.Hash {
		return snapshotMember{}, nil, false, nil
	}
	return snapshotMember{
		Kind: "approved_plan_document", PlanID: plan.ID, PlanVersion: plan.PlanVersion,
		Path: approvedPlanMemberPath(plan.ID, plan.PlanVersion), SHA256: document.Hash,
	}, body, true, nil
}

func readSnapshotMembersManifest(backup string) (snapshotMembersManifest, bool, error) {
	path := filepath.Join(backup, snapshotMembers)
	if _, err := os.Lstat(path); os.IsNotExist(err) {
		return snapshotMembersManifest{}, false, nil
	} else if err != nil {
		return snapshotMembersManifest{}, false, err
	}
	body, err := readSnapshotMetadata(path, 1<<20)
	if err != nil {
		return snapshotMembersManifest{}, false, err
	}
	var manifest snapshotMembersManifest
	if err := json.Unmarshal([]byte(body), &manifest); err != nil || manifest.Version != snapshotMembersVersion ||
		len(manifest.Members) == 0 || len(manifest.Members) > 4096 {
		return snapshotMembersManifest{}, false, errors.New("invalid state members manifest")
	}
	return manifest, true, nil
}

func restoreSnapshotMembers(ctx context.Context, backup, stage, database string) (captured map[string]bool, err error) {
	manifest, present, err := readSnapshotMembersManifest(backup)
	if err != nil {
		return nil, err
	}
	if !present {
		return map[string]bool{}, nil // v1 bundles have no member manifest.
	}
	captured = make(map[string]bool, len(manifest.Members))
	seen := make(map[string]bool, len(manifest.Members))
	state, err := store.OpenReadOnly(database)
	if err != nil {
		return nil, fmt.Errorf("open SQLite snapshot for member validation: %w", err)
	}
	defer func() { err = errors.Join(err, state.Close()) }()
	for _, member := range manifest.Members {
		if err := validateSnapshotMemberEntry(member, seen); err != nil {
			return nil, err
		}
		seen[member.Path] = true
		if err := validateSnapshotMemberRecord(ctx, state, member); err != nil {
			return nil, errors.New("state member does not match SQLite snapshot")
		}
		if err := ensureMemberParents(backup, member.Path); err != nil {
			return nil, err
		}
		if err := copyVerifiedMember(ctx, filepath.Join(backup, member.Path), filepath.Join(stage, member.Path), member.SHA256); err != nil {
			return nil, err
		}
		captured[member.PlanID] = true
	}
	return captured, nil
}

func validateSnapshotMemberEntry(member snapshotMember, seen map[string]bool) error {
	if member.Kind != "approved_plan_document" {
		return errInvalidStateMemberEntry
	}
	if member.PlanID == "" || member.PlanVersion <= 0 {
		return errInvalidStateMemberEntry
	}
	if member.Path != approvedPlanMemberPath(member.PlanID, member.PlanVersion) || seen[member.Path] {
		return errInvalidStateMemberEntry
	}
	if len(member.SHA256) != sha256.Size*2 {
		return errInvalidStateMemberEntry
	}
	return nil
}

func validateSnapshotMemberRecord(ctx context.Context, state *store.Store, member snapshotMember) error {
	record, err := state.Get(ctx, "execution_plans", member.PlanID)
	if err != nil {
		return err
	}
	plan, err := store.Decode[model.ExecutionPlan](record)
	if err != nil {
		return err
	}
	if !matchesApprovedPlanMember(member, plan) {
		return errors.New("state member does not match SQLite snapshot")
	}
	return nil
}

func matchesApprovedPlanMember(member snapshotMember, plan model.ExecutionPlan) bool {
	document := plan.PlanDocument
	if plan.ID != member.PlanID || document == nil || plan.Plan == nil || plan.Plan.Approval == nil {
		return false
	}
	if plan.PlanVersion != member.PlanVersion || document.PlanVersion != member.PlanVersion {
		return false
	}
	if document.Hash != member.SHA256 || document.ApprovedHash != member.SHA256 {
		return false
	}
	if plan.Plan.Approval.PlanVersion != member.PlanVersion || plan.Plan.Approval.DocumentHash != member.SHA256 {
		return false
	}
	if plan.Plan.Specification == "" {
		return false
	}
	return fmt.Sprintf("%x", sha256.Sum256([]byte(plan.Plan.Specification))) == member.SHA256
}
