package verification

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestNativeVerificationUsesLockedNpmDependencies(t *testing.T) {
	binary, manifest := parityRunnerFixture(t)
	bundle, err := filepath.EvalSymlinks(t.TempDir())
	requireVerificationSuccess(t, err)
	module := filepath.Join(bundle, "node_modules", "fixture-dependency")
	requireVerificationSuccess(t, os.MkdirAll(module, 0700))
	write := func(root, path, content string) {
		t.Helper()
		requireVerificationSuccess(t, os.WriteFile(filepath.Join(root, path), []byte(content), 0600))
	}
	for path, content := range map[string]string{
		"package.json":      `{"scripts":{"verify":"node verify.cjs","build":"node -e \"require('fixture-dependency')\""}}`,
		"package-lock.json": `{"lockfileVersion":3}`,
	} {
		write(bundle, path, content)
		write(manifest.Repository, path, content)
	}
	write(module, "index.js", `module.exports = 'dependency ready';`)
	write(manifest.Repository, ".gitignore", "/node_modules\n")
	write(manifest.Repository, "verify.cjs", `
const fs = require('node:fs');
const path = require('node:path');
const dependency = require.resolve('fixture-dependency');
if (path.relative(process.cwd(), dependency).split(path.sep)[0] !== 'node_modules') process.exit(2);
fs.appendFileSync(dependency, "\n// Modified only in the disposable checkout.\n");
process.stdout.write(require('fixture-dependency'));
`)
	nativeDefaultGit(t, manifest.Repository, "add", ".")
	nativeDefaultGit(t, manifest.Repository, "-c", "commit.gpgsign=false", "commit", "-m", "npm check fixture")
	manifest.CandidateCommit = nativeDefaultGit(t, manifest.Repository, "rev-parse", "HEAD")
	manifest.CandidateTree = nativeDefaultGit(t, manifest.Repository, "rev-parse", "HEAD^{tree}")
	manifest.Commands = []JobCommand{
		{Name: "npm-check", Command: []string{"npm", "run", "verify"}, TimeoutSeconds: 30},
		{Name: "npm-build", Mode: "autofix", Command: []string{"npm", "run", "build"}, TimeoutSeconds: 30},
	}
	manifest.NpmDependencies, err = FreezeNpmDependencies(bundle)
	requireVerificationSuccess(t, err)
	report, err := RunLocalJob(context.Background(), binary, manifest, nil)
	requireVerificationSuccess(t, err)
	if !report.Passed {
		t.Fatalf("locked npm dependency check failed: %+v", report.Results)
	}
	if _, err := os.Lstat(filepath.Join(manifest.Repository, "node_modules")); !os.IsNotExist(err) {
		t.Fatalf("verification changed original checkout: %v", err)
	}
	source, err := os.ReadFile(filepath.Join(module, "index.js"))
	requireVerificationSuccess(t, err)
	if string(source) != "module.exports = 'dependency ready';" {
		t.Fatal("verification changed the dependency bundle")
	}
	write(bundle, "package-lock.json", `{"lockfileVersion":3,"name":"unexpected"}`)
	manifest.Root, manifest.JobID = filepath.Join(t.TempDir(), "job"), "changed-lock"
	report, err = RunLocalJob(context.Background(), binary, manifest, nil)
	requireVerificationSuccess(t, err)
	if report.Passed || report.Results[0].Error != "configured npm dependency bundle changed after the job was prepared" {
		t.Fatalf("verification accepted changed dependency inputs: %+v", report.Results)
	}
}

func TestNpmCacheRejectsMissingAndWrongInstalledVersions(t *testing.T) {
	root := t.TempDir()
	inputs := npmInputs{[]byte(`{"dependencies":{"required":"1.0.0"}}`), []byte(`{"lockfileVersion":3,"packages":{"node_modules/required":{"version":"1.0.0"},"node_modules/optional":{"optional":true,"version":"1.2.3"}}}`)}
	requireVerificationSuccess(t, os.WriteFile(filepath.Join(root, "package.json"), inputs.pkg, 0600))
	requireVerificationSuccess(t, os.WriteFile(filepath.Join(root, "package-lock.json"), inputs.lock, 0600))
	module := filepath.Join(root, "node_modules", "required")
	requireVerificationSuccess(t, os.MkdirAll(module, 0700))
	if _, err := inputs.match(root); err == nil {
		t.Error("accepted missing installed package")
	}
	requireVerificationSuccess(t, os.WriteFile(filepath.Join(module, "package.json"), []byte(`{"version":"2.0.0"}`), 0600))
	if _, err := inputs.match(root); err == nil {
		t.Error("accepted wrong installed version")
	}
	requireVerificationSuccess(t, os.WriteFile(filepath.Join(module, "package.json"), []byte(`{"version":"1.0.0"}`), 0600))
	_, err := inputs.match(root)
	requireVerificationSuccess(t, err)
}
