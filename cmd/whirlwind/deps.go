package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"whirlwind/internal/model"
	"whirlwind/internal/settingsfile"
	"whirlwind/internal/verification"
	"whirlwind/internal/workflow"
)

func runDeps(ctx context.Context, args []string) error {
	if len(args) != 4 || args[0] != "prepare" || args[2] != "--commit" {
		return errors.New("usage: whirlwind deps prepare PROJECT --commit SHA")
	}
	path := os.Getenv("WHIRLWIND_SETTINGS_FILE")
	if path == "" {
		path = filepath.Join(defaultData(), settingsFileName)
	}
	doc, err := settingsfile.ReadDocument(path)
	if err != nil {
		return err
	}
	for _, p := range doc.Projects {
		id := p.ID
		if id == "" {
			id = model.ProjectID(p.Path)
		}
		if id != args[1] {
			continue
		}
		root := doc.Workers.NpmDependencies[p.Path]
		if root == "" {
			return fmt.Errorf("configure workers.npm_dependencies for %s", p.Path)
		}
		low, err := workflow.DiskHeld(defaultData())
		if err != nil {
			return err
		}
		if _, err = doc.Workers.DiskHealth(low, defaultData(), root, filepath.Join(defaultData(), "worktrees"), filepath.Join(defaultData(), "verification")); err != nil {
			return err
		}
		dest, err := verification.PrepareNpm(ctx, root, p.Path, args[3])
		if err != nil {
			return err
		}
		fmt.Println(dest)
		return nil
	}
	return fmt.Errorf("unknown project %q", args[1])
}
