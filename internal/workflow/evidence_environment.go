package workflow

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"whirlwind/internal/execution"
	"whirlwind/internal/model"
)

func hostToolchainEvidenceAvailable() bool {
	launcher := os.Getenv("WHIRLWIND_EXECUTION_LAUNCHER")
	if launcher == "" {
		return true // The built-in launcher is native nono.
	}
	// OpenShell resolves the target inside its image. Host bytes cannot
	// establish that toolchain. Resolve aliases just as the launcher does.
	resolved, err := filepath.EvalSymlinks(launcher)
	return err == nil && !execution.IsOpenShellLauncher(launcher) && execution.IsNonoLauncher(resolved)
}

func reuseEnvironmentEvidence(sandbox *model.SandboxPolicy) (string, bool) {
	env := os.Environ()
	if sandbox != nil {
		for _, name := range sandbox.Environment {
			if !slices.ContainsFunc(env, func(entry string) bool {
				key, _, _ := strings.Cut(entry, "=")
				return key == name
			}) {
				return "", false
			}
		}
	}

	// Environment values can contain secrets or non-UTF-8 bytes. Fingerprint
	// the original bytes with a process-local key and unambiguous separators.
	slices.Sort(env)
	key := reuseEvidenceKey()
	digest := hmac.New(sha256.New, key[:])
	for _, value := range append([]string{"environment", runtime.GOOS, runtime.GOARCH, runtime.Version()}, env...) {
		_, _ = digest.Write([]byte(value))
		_, _ = digest.Write([]byte{0})
	}
	return hex.EncodeToString(digest.Sum(nil)), true
}
