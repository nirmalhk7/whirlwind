package main

import (
	"context"
	"fmt"
	"io"
	"log"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"whirlwind/internal/control"
	"whirlwind/internal/github"
	"whirlwind/internal/httpapi"
	"whirlwind/internal/minilm"
	"whirlwind/internal/process"
	"whirlwind/internal/store"
	"whirlwind/internal/workflow"
)

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}

// run owns the state directory and delegates setup and listener lifecycle to focused helpers.
func run() error {
	if len(os.Args) > 1 && os.Args[1] == "deps" {
		ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer cancel()
		return runDeps(ctx, os.Args[2:])
	}
	if len(os.Args) > 1 && os.Args[1] == "setup" {
		if len(os.Args) != 2 {
			return fmt.Errorf("usage: whirlwind setup")
		}
		ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer cancel()
		return executeSetupCommand(ctx, minilm.Setup, os.Stdout)
	}
	if len(os.Args) > 1 && os.Args[1] == "state" {
		ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer cancel()
		return runStateCommand(ctx, os.Args[2:])
	}
	config, err := readConfig()
	if err != nil {
		return err
	}
	if config.preflight {
		return config.checkPrerequisites()
	}
	s, lock, err := config.openState()
	if err != nil {
		return err
	}
	defer func() { _ = lock.Close() }()
	defer func() { _ = s.Close() }()
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if err = config.initialize(ctx, s); err != nil {
		return err
	}
	engine := workflow.New(s, github.CLI{}, config.data)
	api := httpapi.New(s, engine, os.Getenv("WHIRLWIND_WEBHOOK_SECRET"))
	api.Context = ctx
	return serveSupervisor(ctx, engine, control.SupervisorDispatcher{DB: s.DB, DispatchHealth: engine.DispatchHealth, Commands: localCommandExecutor{api: api, shutdown: cancel}}, control.SocketPath(config.data))
}

func executeSetupCommand(ctx context.Context, install func(context.Context) error, output io.Writer) error {
	if err := install(ctx); err != nil {
		return fmt.Errorf("install local MiniLM model: %w", err)
	}
	_, err := fmt.Fprintf(output, "OK Local MiniLM model %s ready.\n", minilm.ModelID)
	return err
}

func serveSupervisor(ctx context.Context, engine *workflow.Engine, dispatcher control.Dispatcher, socket string) error {
	server, err := control.Listen(socket, dispatcher)
	if err != nil {
		return err
	}
	defer func() { _ = server.Close() }()
	closeQueues, err := control.ListenRoleQueue(ctx, strings.TrimSuffix(socket, ".sock")+"-queues.sock", func(ctx context.Context, queue, action string, request control.RoleQueueRequest) (control.RoleQueueAdmission, error) {
		work := workflow.RoleWork{ProjectID: request.ProjectID, PlanID: request.PlanID, IdeaID: request.IdeaID, Version: request.Version, Queue: queue}
		result, err := engine.RequestRoleQueue(ctx, action, work)
		return control.RoleQueueAdmission{IdeaCRC32: store.LinkedIdeaTag(ctx, engine.Store.DB, result.IdeaID, result.PlanID), ProjectID: result.ProjectID, PlanID: result.PlanID, Version: result.Version, Status: result.Status}, err
	})
	if err != nil {
		return err
	}
	defer closeQueues()
	engineDone := make(chan struct{})
	go func() { defer close(engineDone); engine.Run(ctx) }()
	cleanupDone := make(chan struct{})
	go func() {
		defer close(cleanupDone)
		process.RunTemporaryCleanup(ctx, os.Getenv("WHIRLWIND_PROCESS_REGISTRY"))
	}()
	<-ctx.Done()
	<-engineDone
	<-cleanupDone
	return nil
}
