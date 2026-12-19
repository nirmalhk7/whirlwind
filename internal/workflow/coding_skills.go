package workflow

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"whirlwind/internal/model"
)

func codingSkills(global, project map[string]string, cwd string) ([]string, string, error) {
	configured, err := mergeCodingSkills(global, project)
	if err != nil {
		return nil, "", err
	}
	if len(configured) == 0 {
		return nil, "", nil
	}
	roots := make([]string, 0, len(configured))
	var prompt strings.Builder
	prompt.WriteString("\n\nAvailable Coding skills. Read the SKILL.md for a relevant skill before using it.\n")
	for _, name := range slices.Sorted(maps.Keys(configured)) {
		directory, file, err := codingSkillDirectory(name, configured[name], cwd)
		if err != nil {
			return nil, "", err
		}
		roots = append(roots, directory)
		fmt.Fprintf(&prompt, "- %s %q\n", name, file)
	}
	return roots, prompt.String(), nil
}

func mergeCodingSkills(global, project map[string]string) (map[string]string, error) {
	configured := maps.Clone(global)
	if configured == nil {
		configured = make(map[string]string, len(project))
	}
	for name, path := range project {
		if previous, exists := configured[name]; exists && previous != path {
			return nil, fmt.Errorf("conflicting Coding skill %q has different global and project directories", name)
		}
		configured[name] = path
	}
	return configured, nil
}

func codingSkillDirectory(name, path, cwd string) (string, string, error) {
	if !model.ValidProjectID(name) || !filepath.IsAbs(path) {
		return "", "", fmt.Errorf("skill %q needs a valid name and an absolute directory", name)
	}
	directory, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", "", fmt.Errorf("resolve skill %q: %w", name, err)
	}
	before, beforeErr := filepath.Rel(directory, cwd)
	after, afterErr := filepath.Rel(cwd, directory)
	if beforeErr != nil || afterErr != nil || filepath.IsLocal(before) || filepath.IsLocal(after) {
		return "", "", fmt.Errorf("skill %q must be outside the Coding worktree", name)
	}
	file := filepath.Join(directory, "SKILL.md")
	info, err := os.Lstat(file)
	if err != nil {
		return "", "", fmt.Errorf("read skill %q: %w", name, err)
	}
	if !info.Mode().IsRegular() {
		return "", "", fmt.Errorf("skill %q requires a regular SKILL.md in its directory", name)
	}
	return directory, file, nil
}
