package workflow

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"whirlwind/internal/github"
	"whirlwind/internal/model"
	"whirlwind/internal/provider"
	"whirlwind/internal/store"
)

type Engine struct {
	guard             dispatchGuard
	candidatePilot    candidatePilotVerifier
	codingCheckRunner codingCheckRunner
	codingHookRunner  codingHookRunner
	dispatchHealth    atomic.Pointer[model.DispatchHealth]
	settingsBlock     atomic.Pointer[string]
	Store             *store.Store
	GitHub            github.Client
	Root              string
	PlansRoot         string
	Adapter           func(model.Provider) provider.Adapter
	// IdeaEmbedder is an injectable local-only embedding dependency. Nil uses MiniLM.
	IdeaEmbedder             func(context.Context, []string) ([][]float64, error)
	owner                    string
	mu                       sync.Mutex
	runners                  map[string]context.CancelFunc
	projectRunners           map[string]projectRunner
	running                  map[string]context.CancelFunc
	active                   map[string]int
	ideationDispatch         map[string]int
	gitMu                    sync.Mutex
	background               sync.WaitGroup
	runnerWait               sync.WaitGroup
	closing                  bool
	wake                     chan struct{}
	rolePops                 chan rolePop
	providerStatuses         providerStatusCache
	retryWait                func(context.Context, time.Duration) error
	attemptTimeout           time.Duration
	integrationBrokerFactory func(context.Context, model.Project, []model.IntegrationSource) (*integrationMCPBroker, error)
	integrationPromptSource  func(string) (string, error)
}
