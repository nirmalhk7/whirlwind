package main

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"time"

	"whirlwind/internal/policy"
	"whirlwind/internal/verification"
)

type smokeResult struct {
	CandidateID       string `json:"candidate_id"`
	Status            string `json:"status"`
	Reason            string `json:"reason,omitempty"`
	EvidenceDirectory string `json:"evidence_directory,omitempty"`
	ManifestHash      string `json:"manifest_hash,omitempty"`
	ExitCode          *int   `json:"exit_code,omitempty"`
	PassedTests       int    `json:"passed_tests,omitempty"`
	CleanupVerified   bool   `json:"cleanup_verified"`
}

func runSmoke(ctx context.Context, root string, f policy.RepositoryFingerprint, id, approval, image string) *smokeResult {
	out := &smokeResult{CandidateID: id, Status: "refused"}
	if f.Fingerprint != approval {
		out.Reason = "fingerprint changed or differs from approval; inspect current HEAD again"
		return out
	}
	index := slices.IndexFunc(f.Candidates, func(c policy.CommandCandidate) bool { return c.ID == id })
	if index < 0 || !f.Candidates[index].Smoke {
		out.Reason = "candidate is absent or ineligible for smoke execution"
		return out
	}
	candidate := f.Candidates[index]
	// Keep the verifier's private evidence outside the inspected repository.
	temp, err := filepath.EvalSymlinks(os.TempDir())
	if err != nil {
		out.Status, out.Reason = "error", err.Error()
		return out
	}
	temp, err = filepath.Abs(temp)
	if err != nil {
		out.Status, out.Reason = "error", err.Error()
		return out
	}
	relative, err := filepath.Rel(root, temp)
	if err != nil || filepath.IsLocal(relative) {
		out.Status, out.Reason = "error", "the system temporary directory must be outside the inspected repository"
		return out
	}
	dir, err := os.MkdirTemp(temp, "whirlwind-onboard-")
	if err != nil {
		out.Status, out.Reason = "error", err.Error()
		return out
	}
	out.EvidenceDirectory = dir
	if err := os.Setenv("WHIRLWIND_PROCESS_REGISTRY", filepath.Join(dir, "processes")); err != nil {
		out.Status, out.Reason = "error", err.Error()
		return out
	}
	argv := candidate.Argv
	if candidate.Directory != "." {
		argv = append([]string{"go", "-C", candidate.Directory}, argv[1:]...)
	}
	m := verification.JobManifest{
		Purpose: verification.OnboardingSmokePurpose, Version: 1, JobID: "onboarding-smoke",
		ConfigurationHash: approval, CandidateCommit: f.Commit, CandidateTree: f.Tree, BaseCommit: f.Commit,
		Repository: root, Root: dir, OfflineDockerImage: image,
		Commands: []verification.JobCommand{{
			Name: "go-test", Command: argv, ReportFormat: "go-test-json", TimeoutSeconds: verification.OnboardingSmokeTimeout,
		}},
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	report, err := verification.RunJob(ctx, m, nil)
	if err != nil {
		out.Status, out.Reason = "error", err.Error()
		return out
	}
	r := report.Results[0]
	out.Status, out.Reason, out.ManifestHash, out.ExitCode = r.Status, r.Error, report.ManifestHash, r.ExitCode
	out.CleanupVerified = r.Runtime.CleanupVerified
	if r.Passed {
		out.PassedTests, err = verification.OnboardingPassedTests(dir, r)
		if err != nil {
			out.Status, out.Reason = "inconclusive", err.Error()
		}
	}
	return out
}
