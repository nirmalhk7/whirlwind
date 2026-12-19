package main

import (
	"errors"
	"flag"
	"fmt"
	"net"
	"os"
	"path/filepath"
)

type config struct {
	data, bridge, settings string
	supervisor, preflight  bool
}

const (
	settingsFileName        = "settings.yaml"
	legacyListenHelp        = "legacy compatibility flag (loopback host:port required); starts no TCP REST listener"
	legacyWebhookListenHelp = "legacy compatibility flag (value ignored); starts no GitHub webhook listener"
)

func readConfig() (config, error) {
	data := flag.String("data", defaultData(), "private data directory")
	listen := flag.String("listen", "127.0.0.1:9877", legacyListenHelp)
	flag.String("webhook-listen", "", legacyWebhookListenHelp)
	bridge := flag.String("claude-bridge", "bridges/claude/bridge.mjs", "Claude SDK bridge path")
	settings := flag.String("settings", os.Getenv("WHIRLWIND_SETTINGS_FILE"), "authoritative settings.yaml path")
	supervisor := flag.Bool("supervisor", true, "compatibility flag; Whirlwind always runs the durable local supervisor")
	preflight := flag.Bool("check-prerequisites", false, "check local state paths and settings without starting the supervisor")
	flag.Parse()
	absolute, err := filepath.Abs(*data)
	if err != nil {
		return config{}, err
	}
	*data = absolute
	host, _, err := net.SplitHostPort(*listen)
	if err != nil || (host != "127.0.0.1" && host != "::1" && host != "localhost") {
		return config{}, errors.New("--listen is a legacy flag and requires a loopback host:port; no TCP REST listener is started")
	}
	if *settings == "" {
		*settings = filepath.Join(*data, settingsFileName)
	}
	settingsPath, err := filepath.Abs(*settings)
	if err != nil {
		return config{}, err
	}
	flag.Visit(func(option *flag.Flag) {
		switch option.Name {
		case "listen", "webhook-listen":
			_, _ = fmt.Fprintf(flag.CommandLine.Output(), "warning: --%s: %s\n", option.Name, option.Usage)
		}
	})
	return config{data: *data, bridge: *bridge, settings: settingsPath, supervisor: *supervisor, preflight: *preflight}, nil
}
func defaultData() string {
	if value := os.Getenv("WHIRLWIND_DATA_DIR"); value != "" {
		return value
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ".whirlwind-state"
	}
	return filepath.Join(home, ".whirlwind")
}
