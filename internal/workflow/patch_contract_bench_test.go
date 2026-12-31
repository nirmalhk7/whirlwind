package workflow

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"whirlwind/internal/model"
)

func BenchmarkPatchContractInventory(b *testing.B) {
	for _, count := range []int{3, 100} {
		b.Run(fmt.Sprint(count), func(b *testing.B) {
			repo := b.TempDir()
			git := func(args ...string) string {
				b.Helper()
				cmd := exec.Command("git", append([]string{"-C", repo, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid"}, args...)...)
				output, err := cmd.CombinedOutput()
				if err != nil {
					b.Fatalf("fixture git %v: %v: %s", args, err, output)
				}
				return strings.TrimSpace(string(output))
			}
			git("init", "-q", "--template=")
			git("commit", "-qm", "base", "--allow-empty", "--no-gpg-sign")
			base := git("rev-parse", "HEAD")
			for i := range count {
				if err := os.WriteFile(filepath.Join(repo, fmt.Sprintf("file-%03d.txt", i)), []byte("fixture\n"), 0600); err != nil {
					b.Fatal(err)
				}
			}
			git("add", ".")
			git("commit", "-qm", "candidate", "--no-gpg-sign")
			p := model.Project{PolicyHash: "policy", Policy: model.Policy{AllowedPaths: []string{"**"}}}
			doc := &model.PlanDocument{PolicyHash: p.PolicyHash, ApprovedHash: "document", Hash: "document"}
			plan := &model.PlanSpecification{PatchContract: &model.PatchContract{}, Where: []string{"**"},
				Units: []model.Unit{{AllowedPaths: []string{"**"}}}, Approval: &model.PlanApproval{DocumentHash: doc.Hash, PlanVersion: 1, PatchBase: base}}
			task := &model.ExecutionPlan{ID: "fixture", PlanVersion: 1, Base: base, Worktree: repo, PlanDocument: doc, Plan: plan, VerificationID: "fixture-verification"}
			run := verificationRun{ctx: b.Context(), task: task, head: git("rev-parse", "HEAD"), id: task.VerificationID}
			unit := plan.Units[0]
			unit.Base, unit.Commit, unit.Worktree = base, run.head, repo
			unitGate := unitRun{ctx: b.Context(), project: p, task: *task}
			b.Run("unit", func(b *testing.B) {
				for b.Loop() {
					if err := unitGate.validateContractUnit(unit); err != nil {
						b.Fatal(err)
					}
				}
			})
			b.Run("legacy", func(b *testing.B) {
				for b.Loop() {
					if _, _, err := checkedDiff(b.Context(), p.Policy, task); err != nil {
						b.Fatal(err)
					}
				}
			})
			b.Run("contract", func(b *testing.B) {
				for b.Loop() {
					if _, _, err := run.inspectPatchContract(p); err != nil {
						b.Fatal(err)
					}
				}
			})
		})
	}
}
