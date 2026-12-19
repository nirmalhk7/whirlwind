package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"github.com/gdamore/tcell/v2"

	"whirlwind/internal/control"
	"whirlwind/internal/dashboard"
	"whirlwind/internal/model"
	"whirlwind/internal/store"
)

func main() {
	if err := run(); err != nil {
		_, _ = os.Stderr.WriteString("Whirlwind dashboard: " + err.Error() + "\n")
		os.Exit(1)
	}
}

func run() error {
	data := os.Getenv("WHIRLWIND_DATA_DIR")
	if data == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return err
		}
		data = filepath.Join(home, ".whirlwind")
	}
	signals, stopSignals := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stopSignals()
	ctx, cancel := context.WithCancel(signals)
	defer cancel()
	app := dashboard.New(data)
	actions, err := openDashboardLog(data)
	var logger *log.Logger
	if err != nil {
		fmt.Fprintln(os.Stderr, "Whirlwind dashboard log:", err)
	} else {
		defer actions.Close()
		logger = log.New(actions, "", log.LstdFlags|log.Lmicroseconds|log.LUTC)
	}
	app.SetActionLogger(logger)
	settingsPath := os.Getenv("WHIRLWIND_SETTINGS_FILE")
	if settingsPath == "" {
		settingsPath = filepath.Join(data, "settings.yaml")
	}
	preferencesDone := watchDashboardPreferences(ctx, settingsPath, app.SetHoverSelect, logger)
	client := control.NewClient(control.SocketPath(data))
	app.SetCommandHandler(func(ctx context.Context, request control.Request) (_ json.RawMessage, err error) {
		trace := control.TraceCommand(logger, request)
		defer func() { trace(err) }()
		response, err := client.Call(ctx, request)
		if err != nil {
			return nil, err
		}
		encoded, err := json.Marshal(response.Result)
		return encoded, err
	})
	// Let the event loop handle shutdown after the screen has initialized.
	// A startup error can leave tview holding a partially initialized screen.
	stopOnSignal := context.AfterFunc(signals, func() {
		app.QueueEvent(tcell.NewEventKey(tcell.KeyCtrlC, 0, tcell.ModNone))
	})
	defer stopOnSignal()
	done := app.Watch(ctx, func(ctx context.Context) (control.Snapshot, error) { return loadSnapshot(ctx, data) })
	err = app.Run()
	cancel()
	<-done
	<-preferencesDone
	return err
}

func openDashboardLog(data string) (*os.File, error) {
	if err := os.MkdirAll(data, 0700); err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(data)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	return root.OpenFile("dashboard.log", os.O_CREATE|os.O_APPEND|os.O_WRONLY|syscall.O_NOFOLLOW, 0600)
}

func loadSnapshot(ctx context.Context, data string) (snapshot control.Snapshot, err error) {
	defer func() {
		if err == nil {
			err = control.CheckProjectCheckouts(ctx, snapshot)
		}
	}()

	controlPath := control.SocketPath(data)
	if _, err := os.Stat(controlPath); err == nil {
		snapshot, connected, err := loadSupervisorSnapshot(ctx, data, control.NewClient(controlPath))
		if err != nil || connected {
			return snapshot, err
		}
	}
	return loadReadOnlySnapshot(ctx, data)
}

func loadSupervisorSnapshot(ctx context.Context, data string, client *control.Client) (control.Snapshot, bool, error) {
	snapshot, _, callErr := loadOnlineSnapshot(ctx, data, client)
	if callErr != nil {
		if err := ctx.Err(); err != nil {
			return nil, false, err
		}
		if !supervisorTransportLost(callErr) && !errors.Is(callErr, control.ErrInspectionRecordTooLarge) {
			return nil, false, callErr
		}
		// Discard partial socket data. Reload all visible records from SQLite.
		return nil, false, nil
	}
	allowProbes, err := loadDispatchHealth(ctx, client, snapshot)
	if err != nil {
		if ctx.Err() == nil && supervisorTransportLost(err) {
			return nil, false, nil
		}
		return nil, false, err
	}
	if allowProbes {
		loadProviderStatuses(ctx, client, snapshot)
	}
	snapshot, err = finishOnlineSnapshot(ctx, data, snapshot)
	return snapshot, true, err
}

func supervisorTransportLost(err error) bool {
	var transport *net.OpError
	return errors.As(err, &transport) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF)
}

func loadReadOnlySnapshot(ctx context.Context, data string) (control.Snapshot, error) {
	path := store.StateDatabasePath(data)
	if _, err := os.Stat(path); os.IsNotExist(err) {
		return markSupervisor(control.Snapshot{}, false), nil
	} else if err != nil {
		return nil, err
	}
	reader, err := store.OpenReadOnly(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = reader.Close() }()
	snapshot, err := (control.SupervisorDispatcher{DB: reader.DB}).Snapshot(ctx, 100)
	if err != nil {
		return nil, err
	}
	return markSupervisor(snapshot, false), nil
}

func loadOnlineSnapshot(ctx context.Context, data string, client *control.Client) (control.Snapshot, bool, error) {
	snapshot := control.Snapshot{}
	started := false
	for _, kind := range []string{"projects", "execution_plans", "ideas", "operations", "directions", "sessions", "questions", "permissions", "verification", "reviews", "inbox", "plan_versions", "agents", "providers", "project_status", "settings"} {
		read, err := completeOnlineRecords(ctx, data, client, snapshot, kind)
		started = started || read
		if err != nil {
			return snapshot, started, fmt.Errorf("inspect %s: %w", kind, err)
		}
	}
	return snapshot, started, completeOnlineEvents(ctx, client, snapshot)
}

func completeOnlineEvents(ctx context.Context, client *control.Client, snapshot control.Snapshot) error {
	var cursor int64
	for {
		page, err := inspectOnlineEvents(ctx, client, cursor)
		if err != nil {
			// Historical event payloads are not used by the dashboard. A single
			// oversized event must not hide the current supervisor state.
			if err.Error() == "inspect events: inspection event exceeds safe local page size" {
				return nil
			}
			return err
		}
		if len(page) == 0 {
			return nil
		}
		cursor, err = appendOnlineEvents(snapshot, cursor, page)
		if err != nil {
			return err
		}
	}
}

func inspectOnlineEvents(ctx context.Context, client *control.Client, cursor int64) ([]model.Event, error) {
	request := control.Request{RequestID: fmt.Sprintf("dashboard-events-%d", cursor), Operation: "inspect.events", EventCursor: cursor, Limit: 100}
	var page []model.Event
	if err := dashboardCall(ctx, client, request, &page); err != nil {
		return nil, fmt.Errorf("inspect events: %w", err)
	}
	return page, nil
}

func appendOnlineEvents(snapshot control.Snapshot, cursor int64, page []model.Event) (int64, error) {
	const invalidCursor = "event inspection cursor did not advance"
	if page[len(page)-1].ID <= cursor {
		return cursor, errors.New(invalidCursor)
	}
	for _, event := range page {
		if event.ID <= cursor {
			return cursor, errors.New(invalidCursor)
		}
		data, err := json.Marshal(event)
		if err != nil {
			return cursor, err
		}
		snapshot["events"] = append(snapshot["events"], model.Record{ID: strconv.FormatInt(event.ID, 10), Data: data, UpdatedAt: event.CreatedAt})
		cursor = event.ID
	}
	return cursor, nil
}

func dashboardCall(ctx context.Context, client *control.Client, request control.Request, result any) error {
	callCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	return client.CallInto(callCtx, request, result)
}

func markSupervisor(snapshot control.Snapshot, online bool) control.Snapshot {
	data, _ := json.Marshal(map[string]bool{"online": online})
	snapshot["supervisor"] = []model.Record{{ID: "local", Data: data}}
	return snapshot
}
