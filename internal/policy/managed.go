package policy

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"

	"whirlwind/internal/model"
)

const ManagedPolicyResource = model.ProjectPolicyResource
const MaxManagedPolicyBytes = 64 << 10

// ParseManagedPolicy validates the exact text shown to the operator. Its
// approval fingerprint is scoped to the registered project.
func ParseManagedPolicy(projectID, content string) (model.Policy, string, error) {
	var rules model.Policy
	if len(content) > MaxManagedPolicyBytes {
		return rules, "", errors.New("managed policy exceeds 64 KiB")
	}
	if projectID == "" || !utf8.ValidString(content) {
		return rules, "", errors.New("managed policy requires a project and UTF-8 YAML")
	}
	decoder := yaml.NewDecoder(strings.NewReader(content))
	decoder.KnownFields(true)
	if err := decoder.Decode(&rules); err != nil {
		return rules, "", err
	}
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		return rules, "", errors.New("managed policy must contain exactly one YAML document")
	}
	if err := Validate(rules); err != nil {
		return rules, "", err
	}
	if rules.OfflineDockerImage != "" {
		if err := validateManagedOfflinePolicy(rules); err != nil {
			return rules, "", err
		}
	}
	hash := sha256.Sum256([]byte("whirlwind:project-policy:v1\x00" + projectID + "\x00" + content))
	return rules, hex.EncodeToString(hash[:]), nil
}

func validateManagedOfflinePolicy(rules model.Policy) error {
	if !model.IsOfflineDockerImage(rules.OfflineDockerImage) || rules.Quality != nil || rules.Sandbox != nil {
		return errors.New("offline Docker requires a digest-pinned image and an external check policy without native scanner or sandbox settings")
	}
	checks := append([]model.Check(nil), rules.Checks...)
	for _, risk := range rules.RiskRules {
		checks = append(checks, risk.Checks...)
	}
	for _, check := range checks {
		if check.Reusable {
			return errors.New("managed offline checks require fresh execution evidence")
		}
		if err := model.ValidateOfflineDockerCheck(check); err != nil {
			return err
		}
	}
	return nil
}

// CheckManagedNativeQualityRoot validates the operator's requested layout
// before approval. Native setup checks the actual filesystem before writing.
func CheckManagedNativeQualityRoot(rules model.Policy, checkout string) error {
	if rules.OfflineDockerImage != "" {
		return nil
	}
	const guidance = "set quality.root to an absolute, dedicated directory outside the project checkout, then preview the policy again"
	if rules.Quality == nil || !filepath.IsAbs(rules.Quality.Root) {
		return errors.New("native Qlty qualification requires an explicit external location. To continue, " + guidance)
	}
	source, err := filepath.EvalSymlinks(checkout)
	if err != nil {
		return err
	}
	root, err := CanonicalQualityRoot(rules.Quality.Root)
	if err != nil {
		return fmt.Errorf("invalid quality.root (%w). To continue, %s", err, guidance)
	}
	for _, paths := range [][2]string{{source, root}, {root, source}} {
		if relative, err := filepath.Rel(paths[0], paths[1]); err != nil || filepath.IsLocal(relative) {
			return errors.New("quality.root and the project checkout must not overlap. To continue, " + guidance)
		}
	}
	return nil
}

// CanonicalQualityRoot resolves existing parent directories and allows a new leaf.
// A pre-existing symbolic link at the leaf is rejected.
func CanonicalQualityRoot(path string) (string, error) {
	path = filepath.Clean(path)
	cursor := path
	var suffix []string
	for {
		info, err := os.Lstat(cursor)
		if os.IsNotExist(err) {
			suffix = append([]string{filepath.Base(cursor)}, suffix...)
			cursor = filepath.Dir(cursor)
			continue
		}
		if err != nil {
			return "", err
		}
		if cursor == path && info.Mode()&os.ModeSymlink != 0 {
			return "", errors.New("external quality directory cannot be a link")
		}
		canonical, err := filepath.EvalSymlinks(cursor)
		if err != nil {
			return "", err
		}
		resolved, err := os.Stat(canonical)
		if err != nil {
			return "", err
		}
		if !resolved.IsDir() {
			return "", errors.New("external quality path must resolve through directories")
		}
		return filepath.Join(append([]string{canonical}, suffix...)...), nil
	}
}

func CheckManagedPolicyLocation(state, checkout string) error {
	root, err := filepath.EvalSymlinks(state)
	if err != nil {
		return err
	}
	repository, err := filepath.EvalSymlinks(checkout)
	if err != nil {
		return err
	}
	relative, err := filepath.Rel(repository, root)
	if err != nil || filepath.IsLocal(relative) {
		return errors.New("supervisor state must be outside the project checkout")
	}
	return nil
}
