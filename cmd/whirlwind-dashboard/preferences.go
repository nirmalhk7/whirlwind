package main

import (
	"context"
	"errors"
	"log"
	"os"
	"time"

	"whirlwind/internal/settingsyaml"
)

func watchDashboardPreferences(ctx context.Context, path string, setHoverSelect func(bool), logger *log.Logger) <-chan struct{} {
	lastError := ""
	refresh := func() {
		preferences, err := settingsyaml.ReadDashboardPreferences(path)
		if err == nil {
			lastError = ""
			setHoverSelect(preferences.HoverSelect)
			return
		}
		if errors.Is(err, os.ErrNotExist) {
			lastError = ""
			setHoverSelect(false)
			return
		}
		if message := err.Error(); message != lastError {
			lastError = message
			if logger != nil {
				logger.Printf("load dashboard preferences: %v", err)
			}
		}
	}
	refresh()

	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				refresh()
			}
		}
	}()
	return done
}
