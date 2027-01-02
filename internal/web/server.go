// Package web implements the jcode web server and API.
package web

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/cloudwego/eino/adk"

	"github.com/cnjack/jcode/internal/artifact"
	"github.com/cnjack/jcode/internal/automation"
	"github.com/cnjack/jcode/internal/browser"
	"github.com/cnjack/jcode/internal/channel"
	"github.com/cnjack/jcode/internal/cloud"
	"github.com/cnjack/jcode/internal/computer"
	"github.com/cnjack/jcode/internal/config"
	"github.com/cnjack/jcode/internal/feature"
	"github.com/cnjack/jcode/internal/flow"
	"github.com/cnjack/jcode/internal/handler"
	"github.com/cnjack/jcode/internal/mode"
	"github.com/cnjack/jcode/internal/model"
	"github.com/cnjack/jcode/internal/providerauth"
	"github.com/cnjack/jcode/internal/release"
	"github.com/cnjack/jcode/internal/runner"
	"github.com/cnjack/jcode/internal/session"
	"github.com/cnjack/jcode/internal/skills"
	"github.com/cnjack/jcode/internal/telemetry"
	"github.com/cnjack/jcode/internal/tools"
	"github.com/cnjack/jcode/internal/usage"
	utils "github.com/cnjack/jcode/internal/util"
)

// Server is the jcode web server.
type Server struct {
	// Engine is the bootstrap/active task's run state. Its fields (agent, history,
	// recorder, pwd, env, tokenUsage, approvalState, handler, …) are PROMOTED onto
	// Server, so existing s.<field> accesses resolve to s.Engine.<field> while
	// there is a single active task. Per-task routing (Server.tasks) supersedes
	// this promotion in a later increment. Always non-nil after NewServer.
	*Engine

	// tasks holds every live task engine keyed by task id (session UUID). Wired in
	// the routing increment; the bootstrap Engine above is the current de-facto
	// entry until then.
	tasks    map[string]*Engine
	tasksMu  sync.RWMutex
	controls controlBook
	// taskCreateMu serializes the resolve-or-create path for explicit task IDs.
	// Engine construction is intentionally outside tasksMu because factories can
	// perform I/O; this mutex prevents two first requests for the same unknown ID
	// from creating independent run gates, recorders, and billing ledgers.
	taskCreateMu sync.Mutex
	// Guarded by taskCreateMu. A restored scratch folder can outlive a failed
	// engine build. Remember the notice until this session activates successfully.
	pendingScratchRestores map[string]string // session ID -> original managed path

	port        int
	host        string
	openBrowser bool
	wsBroker    *WSBroker

	// authToken, when requireAuth is set, must be presented as a bearer token on
	// every non-exempt request (see authMiddleware in auth.go). requireAuth is
	// enabled when the server binds to a non-loopback host.
	deliveryMu  sync.Mutex
	authToken   string
	requireAuth bool

	// mu guards the shared-server maps and, during the single-active transition,
	// the bootstrap Engine's run state (the role that moves to a per-Engine lock
	// once tasks truly run in parallel).
	mu sync.RWMutex

	// ctxPtr holds the server-level context (set in Start), used for background
	// agent work. Stored atomically because the automation scheduler/manual-run
	// goroutines (launched by command.runWebServer before Start) may read it
	// concurrently with Start's write. Read via rootCtx.
	ctxPtr atomic.Pointer[context.Context]

	// Dependencies set during initialization.
	providerAuthMu  sync.Mutex
	providerAuth    ProviderAuthService
	providerAuthErr error
	tracer          *telemetry.LangfuseTracer
	cfg             *config.Config
	cfgMu           sync.Mutex // serializes read-modify-write SaveConfig from concurrent handlers
	registry        *model.ModelRegistry
	// newEngine builds a fresh, fully-isolated task engine (its own env, agent,
	// recorder, handler, approval state) at the given pwd/mode. This is how a new
	// concurrent task — or a "switch project" — gets its run state without
	// mutating any other task's. taskID is non-empty when resuming an existing
	// session. nil in setup mode.
	newEngine func(taskID, pwd, mode string) (*EngineConfig, error)
	// newScratchEngine builds local tasks without project overlays, project
	// skills/workflows, or project-memory writers.
	newScratchEngine func(taskID, pwd, mode string) (*EngineConfig, error)

	// newRemoteEngine is newEngine's remote sibling: it builds a task engine bound
	// to a remote executor (SSH or Docker) instead of a local pwd.
	newRemoteEngine func(taskID string, executor tools.RemoteExecutor, remotePwd, mode string) (*EngineConfig, error)
	// dialSSH/dialDocker are the cold-activation seams for persisted remote
	// conversations. Production falls back to internal/remote; focused tests can
	// inject bounded fakes without dialing a host or Docker daemon.
	dialSSH    func(context.Context, string, string) (tools.RemoteExecutor, error)
	dialDocker func(context.Context, string) (tools.RemoteExecutor, error)

	// newAutomationEngine builds a headless task engine for automation runs: like
	// newEngine but drops interactive tools (ask_user) so an unattended run can't
	// stall waiting on a human. Falls back to newEngine when unset (back-compat).
	newAutomationEngine func(taskID, pwd, mode string) (*EngineConfig, error)

	// remoteConns holds SSH connections established by the remote-connect wizard
	// that have not yet been bound to the live env (keyed by connection id).
	remoteConns *remoteConnRegistry

	// PTY manager for terminal sessions.
	ptyMgr *ptyManager

	// skillLoader provides skill listing for slash commands.
	skillLoader *skills.Loader

	// flowLoader provides workflow listing for slash commands (e.g. /repo-audit).
	flowLoader *flow.Loader

	// reloadMCP re-establishes MCP connections from the given server map and
	// swaps in the fresh tool set (the agent is rebuilt by the caller). nil
	// when MCP hot-reload is unavailable. Returns per-server statuses.
	mcpRegistry *tools.MCPRegistry
	reloadMCP   func(servers map[string]*config.MCPServer) ([]tools.MCPStatus, error)
	mcpReloadMu sync.Mutex // preserves config/catalog publication order across startup and settings reloads

	// mcpStatuses is the most recent per-server connection status, used by the
	// management UI. Guarded by mu.
	mcpStatuses map[string]tools.MCPStatus

	// mcpLogins tracks in-progress/finished OAuth logins per server name. Guarded by mu.
	mcpLogins map[string]*mcpLoginState

	// wechatClient is the optional WeChat channel client.
	wechatClient channel.Channel

	// needsSetup is true when no providers are configured. The server starts in
	// setup mode and exposes setup API endpoints while blocking chat operations.
	needsSetup bool
	version    string
	gitCommit  string
	buildTime  string

	// latestRelease looks up the newest published release for /api/version's
	// update check. nil uses release.Latest; tests inject a stub.
	latestRelease func(ctx context.Context) (release.Info, error)

	// usageStore backs the global usage-statistics endpoint. nil falls back to
	// usage.Default(); tests inject a temp-dir store.
	usageStore *usage.Store

	// automations is the automation definition/run store (nil in setup mode).
	// Run execution reuses the Engine via automationRunner; the periodic
	// scheduler is owned by command.runWebServer.
	automations *automation.Store

	// autoRunMu guards autoRunInflight, the set of automation ids with a manual
	// run currently in flight on this server. It is the manual-run analogue of the
	// scheduler's own inflight guard: without it a double-click (or two clients)
	// would launch parallel agent sessions mutating the same project directory.
	autoRunMu       sync.Mutex
	autoRunInflight map[string]bool

	// browserMgr is the process-wide browser-use manager (extension bridge +
	// managed Chrome). Shared with per-task Envs so the settings UI and the
	// agent's browser_* tools drive the same Chrome. nil disables browser use.
	browserMgr *browser.Manager

	// computerMgr is the process-wide computer-use manager, shared with per-task
	// Envs so the settings UI and the agent's computer_* tools see one backend and
	// one view of what is granted. nil disables computer use.
	computerMgr *computer.Manager

	// memoryStart synchronously acquires the pipeline lease and returns its
	// asynchronous completion. The command layer owns the pipeline dependency;
	// the web layer coordinates one memory operation per local project.
	memoryStart    func(context.Context, string) (<-chan error, error)
	memoryRunMu    sync.Mutex
	memoryRuns     map[string]bool
	memoryWarnings map[string]string

	// bleController toggles the BLE status channel live (from the settings
	// endpoint) without an app restart. nil when BLE is not compiled in.
	bleController BLEController

	// cloudSupervisor backs the cloud relay status/config endpoints. nil
	// (headless builds, tests) synthesizes an offline status from the on-disk
	// credentials.
	cloudSupervisor CloudSupervisor

	// cloudLogin is the lazy-initialized device-code login flow behind
	// /api/cloud/login* (lazy because tests construct Server literals).
	cloudLoginMu sync.Mutex
	cloudLogin   *cloudLoginFlow

	// cloudSyncStore is the lazy per-session sync gate store behind
	// /api/cloud/sync* (M19; lazy for the same reason as cloudLogin).
	cloudSyncMu    sync.Mutex
	cloudSyncStore *cloud.SyncStore
	cloudSyncErr   error // sticky load failure

	// artifacts is the process-wide metadata registry shared by local Web and
	// Desktop task engines. nil only in focused server tests.
	artifacts            *artifact.Service
	artifactShares       ArtifactSharePublisher
	loadCloudCredentials func() (*cloud.Credentials, error)
	openArtifact         ArtifactOpener
}

type ArtifactOpener func(context.Context, string, bool) error

// ProviderAuthService is the Web-facing slice of the process-wide managed
// provider account manager. Keeping the interface here makes device-flow and
// provider mutation handlers testable without real OAuth endpoints.
type ProviderAuthService interface {
	Start(context.Context, providerauth.Method) (providerauth.Flow, error)
	Poll(context.Context, providerauth.Method, string) (providerauth.Flow, error)
	Cancel(providerauth.Method, string) error
	Status(context.Context, providerauth.Method) (providerauth.Status, error)
	SetDefault(context.Context, providerauth.Method, string) error
	Remove(context.Context, providerauth.Method, string) error
	Logout(context.Context, providerauth.Method) error
	ValidateBinding(context.Context, providerauth.Binding) error
	Models(context.Context, providerauth.Binding) ([]providerauth.Model, error)
}

// ArtifactSharePublisher is consumed by the local Web API and implemented by
// cloud.ArtifactSharePublisher. Keeping the interface here makes task scoping
// and login behavior independently testable without a Cloud deployment.
type ArtifactSharePublisher interface {
	Publish(context.Context, *cloud.Credentials, cloud.ArtifactShareInput) (*cloud.ArtifactShareResult, error)
	List(context.Context, *cloud.Credentials, string) ([]cloud.ArtifactShareSummary, error)
	Revoke(context.Context, *cloud.Credentials, string) error
}

// BLEController lets the settings endpoint start/stop the BLE status channel at
// runtime. Implemented by *ble.Proxy; kept as an interface so this package does
// not depend on the ble concrete type.
type BLEController interface {
	Enable()
	Disable()
}

// CloudSupervisor exposes the cloud relay status, the live auto_connect
// toggle, the credential-change hook (web login/logout) and the pairing inbox
// to the cloud API endpoints. Implemented by *cloud.Supervisor; kept as an
// interface so this package does not depend on the connector lifecycle.
type CloudSupervisor interface {
	Status() cloud.Status
	SetAutoConnect(bool) error
	SetConfigSync(bool) error
	// SyncCredentials reconciles the connector with the on-disk credentials
	// after a web login/logout.
	SyncCredentials()
	// Persisted pairing audit trail plus approval/revocation actions.
	PairingRecords(ctx context.Context) ([]cloud.Pairing, error)
	ApprovePairing(ctx context.Context, id string) error
	DenyPairing(ctx context.Context, id string) error
	RevokePairing(ctx context.Context, id string) error
	SyncAccountSettings(ctx context.Context) error
	SyncProviderConfigs(ctx context.Context) error
	AccountSyncKeyStatus(ctx context.Context) (*cloud.AccountSyncKeyState, error)
	PendingAccountSyncDevices(ctx context.Context) ([]cloud.AccountSyncKeyRequest, error)
	ApprovedAccountSyncDevices(ctx context.Context) ([]cloud.AccountSyncKeyRequest, error)
	ApproveAccountSyncDevice(ctx context.Context, deviceID string) error
	DenyAccountSyncDevice(ctx context.Context, deviceID string) error
	RevokeAccountSyncDevice(ctx context.Context, deviceID string) error
	LastPaired() (cloud.PairedInfo, bool)
}

// ServerConfig holds the configuration for creating a new Server.
type ServerConfig struct {
	Port                 int
	Host                 string
	OpenBrowser          bool
	Pwd                  string
	WorkspaceKind        session.WorkspaceKind
	Version              string
	GitCommit            string // build commit stamped via ldflags ("unknown" for dev builds)
	BuildTime            string // build timestamp stamped via ldflags ("unknown" for dev builds)
	Agent                *adk.ChatModelAgent
	CreateAgent          func(providerName, modelName string) (*adk.ChatModelAgent, error)
	RebuildForMode       func(planMode bool) (*adk.ChatModelAgent, error)
	RebuildForAutomation automationBuilder
	RebuildForRole       func(roleName, providerName, modelName string) (*AgentRoleBuild, error)
	NewEngine            func(taskID, pwd, mode string) (*EngineConfig, error)                                             // factory for new concurrent task engines (local)
	NewScratchEngine     func(taskID, pwd, mode string) (*EngineConfig, error)                                             // local JCode-managed no-project task factory
	NewRemoteEngine      func(taskID string, executor tools.RemoteExecutor, remotePwd, mode string) (*EngineConfig, error) // remote sibling of NewEngine (SSH or Docker)
	NewAutomationEngine  func(taskID, pwd, mode string) (*EngineConfig, error)                                             // headless sibling of NewEngine for automation runs (drops interactive tools)
	InitialMode          string                                                                                            // unified startup mode string ("approval"/"plan"/"full_access")
	TodoStore            *tools.TodoStore
	Recorder             *session.Recorder
	Tracer               *telemetry.LangfuseTracer
	Env                  *tools.Env
	ProviderName         string
	ModelName            string
	Config               *config.Config
	Registry             *model.ModelRegistry
	ApprovalState        *runner.ApprovalState
	SkillLoader          *skills.Loader
	FlowLoader           *flow.Loader
	MCPRegistry          *tools.MCPRegistry
	ReloadMCP            func(servers map[string]*config.MCPServer) ([]tools.MCPStatus, error) // optional: hot-reload MCP tools
	InitialMCPStatuses   []tools.MCPStatus                                                     // statuses from the startup MCP load
	WechatClient         channel.Channel                                                       // optional WeChat channel
	WebHandler           *handler.WebHandler                                                   // optional: pre-created handler for sharing with tools
	EventHandler         handler.AgentEventHandler                                             // optional: handler for runner (e.g. NotifyingHandler)
	NeedsSetup           bool                                                                  // true when no providers are configured (setup mode)
	TokenUsage           *model.TokenUsage                                                     // optional: shared token tracker (created when nil)
	ContextBreakdownFn   func() usage.ContextBreakdown                                         // optional: live per-task context breakdown
	Profiles             *AgentProfiles
	ToolSearchStats      func() ToolSearchCounts                             // optional: effective ToolSearch catalog counts for the bootstrap task
	Automations          *automation.Store                                   // optional: automation store (nil in setup mode)
	AuthToken            string                                              // bearer token required on non-exempt requests when RequireAuth is set
	RequireAuth          bool                                                // enforce token auth (set when bound to a non-loopback host)
	BrowserManager       *browser.Manager                                    // optional: process-wide browser-use manager shared with per-task Envs
	ComputerManager      *computer.Manager                                   // optional: process-wide computer-use manager shared with per-task Envs
	MemoryStart          func(context.Context, string) (<-chan error, error) // optional: acquire and start one manual local-project memory distillation
	BLEController        BLEController                                       // optional: live BLE status-channel toggle (desktop builds)
	CloudSupervisor      CloudSupervisor                                     // optional: cloud relay status + live auto_connect toggle
	ArtifactService      *artifact.Service                                   // optional: session Artifact registry
	ArtifactShares       ArtifactSharePublisher                              // optional: encrypted Cloud artifact publisher
	CloudCredentials     func() (*cloud.Credentials, error)                  // optional: injectable credential loader
	OpenArtifact         ArtifactOpener                                      // optional: Desktop open/reveal adapter
	ProviderAuth         ProviderAuthService                                 // optional: managed provider login service
}

// NewServer creates a new web server.
func NewServer(cfg *ServerConfig) *Server {
	h := cfg.WebHandler
	if h == nil {
		h = handler.NewWebHandler()
	}
	var eh handler.AgentEventHandler = h
	if cfg.EventHandler != nil {
		eh = cfg.EventHandler
	}
	// The bootstrap Engine carries the per-task run state of the initial session.
	boot := newEngine(&EngineConfig{
		Pwd:                  cfg.Pwd,
		WorkspaceKind:        cfg.WorkspaceKind,
		Handler:              h,
		Agent:                cfg.Agent,
		TodoStore:            cfg.TodoStore,
		Recorder:             cfg.Recorder,
		Env:                  cfg.Env,
		ProviderName:         cfg.ProviderName,
		ModelName:            cfg.ModelName,
		Mode:                 mode.Parse(cfg.InitialMode).String(),
		ApprovalState:        cfg.ApprovalState,
		EventHandler:         eh,
		TokenUsage:           cfg.TokenUsage,
		BreakdownFn:          cfg.ContextBreakdownFn,
		Profiles:             cfg.Profiles,
		ToolSearchStats:      cfg.ToolSearchStats,
		CreateAgent:          cfg.CreateAgent,
		RebuildForMode:       cfg.RebuildForMode,
		RebuildForAutomation: cfg.RebuildForAutomation,
		RebuildForRole:       cfg.RebuildForRole,
	})
	artifactShares := cfg.ArtifactShares
	if artifactShares == nil {
		artifactShares = cloud.NewArtifactSharePublisher(nil)
	}
	loadCloudCredentials := cfg.CloudCredentials
	if loadCloudCredentials == nil {
		loadCloudCredentials = cloud.LoadCredentials
	}
	openArtifact := cfg.OpenArtifact
	if openArtifact == nil && feature.Desktop {
		openArtifact = openArtifactOnDesktop
	}
	s := &Server{
		Engine:               boot,
		tasks:                make(map[string]*Engine),
		port:                 cfg.Port,
		host:                 cfg.Host,
		openBrowser:          cfg.OpenBrowser,
		version:              cfg.Version,
		gitCommit:            cfg.GitCommit,
		buildTime:            cfg.BuildTime,
		wsBroker:             NewWSBroker(),
		newEngine:            cfg.NewEngine,
		newScratchEngine:     cfg.NewScratchEngine,
		newRemoteEngine:      cfg.NewRemoteEngine,
		newAutomationEngine:  cfg.NewAutomationEngine,
		remoteConns:          newRemoteConnRegistry(),
		tracer:               cfg.Tracer,
		cfg:                  cfg.Config,
		registry:             cfg.Registry,
		ptyMgr:               newPTYManager(),
		skillLoader:          cfg.SkillLoader,
		flowLoader:           cfg.FlowLoader,
		reloadMCP:            cfg.ReloadMCP,
		mcpRegistry:          cfg.MCPRegistry,
		mcpStatuses:          make(map[string]tools.MCPStatus),
		mcpLogins:            make(map[string]*mcpLoginState),
		wechatClient:         cfg.WechatClient,
		needsSetup:           cfg.NeedsSetup,
		automations:          cfg.Automations,
		autoRunInflight:      make(map[string]bool),
		authToken:            cfg.AuthToken,
		requireAuth:          cfg.RequireAuth,
		browserMgr:           cfg.BrowserManager,
		computerMgr:          cfg.ComputerManager,
		memoryStart:          cfg.MemoryStart,
		memoryRuns:           make(map[string]bool),
		memoryWarnings:       make(map[string]string),
		bleController:        cfg.BLEController,
		cloudSupervisor:      cfg.CloudSupervisor,
		artifacts:            cfg.ArtifactService,
		artifactShares:       artifactShares,
		loadCloudCredentials: loadCloudCredentials,
		openArtifact:         openArtifact,
		providerAuth:         cfg.ProviderAuth,
	}
	// The bootstrap engine is registered (and its pump started) in Start, once
	// the root context exists.
	for _, st := range cfg.InitialMCPStatuses {
		s.mcpStatuses[st.Name] = st
	}

	// TodoStore/GoalStore → recorder/handler wiring is done PER TASK in the engine
	// factory (command.buildWebTask), so each engine binds its OWN recorder and
	// handler. (The bootstrap engine is built by that same factory.)

	return s
}

// Handler returns the underlying WebHandler for external wiring (e.g. approval routing).
func (s *Server) Handler() *handler.WebHandler {
	return s.activeHandler()
}

// rootCtx returns the server-level context set by Start, or nil before Start
// has run. Background goroutines (the automation scheduler/manual runs) must
// tolerate a nil result, which means the server has not started serving yet.
func (s *Server) rootCtx() context.Context {
	if p := s.ctxPtr.Load(); p != nil {
		return *p
	}
	return nil
}

// Start starts the web server. Blocks until context is cancelled.
func (s *Server) Start(ctx context.Context) error {
	s.ctxPtr.Store(&ctx)
	mux := http.NewServeMux()

	// API routes
	mux.HandleFunc("GET /api/health", s.handleHealth)
	mux.HandleFunc("GET /api/version", s.handleVersion)
	mux.HandleFunc("POST /api/auth/verify", s.handleAuthVerify)
	mux.HandleFunc("GET /api/ws", s.handleWebSocket)
	mux.HandleFunc("POST /api/chat", s.handleChat)
	mux.HandleFunc("GET /api/chat/delivery", s.handleDeliveryScope)
	mux.HandleFunc("GET /api/chat/receipt", s.handleMessageReceipt)
	mux.HandleFunc("POST /api/stop", s.handleStop)
	mux.HandleFunc("POST /api/tasks/{id}/sources", s.handleSessionSources)
	mux.HandleFunc("GET /api/sessions", s.handleListSessions)
	mux.HandleFunc("GET /api/sessions/{id}", s.handleGetSession)
	mux.HandleFunc("GET /api/sessions/{id}/delete-impact", s.handleSessionDeleteImpact)
	mux.HandleFunc("DELETE /api/sessions/{id}", s.guardedTask(s.handleDeleteSession))
	mux.HandleFunc("POST /api/sessions", s.handleNewSession)
	mux.HandleFunc("POST /api/sessions/activate", s.handleActivateSession)
	mux.HandleFunc("GET /api/config", s.handleGetConfig)
	mux.HandleFunc("GET /api/todos", s.handleGetTodos)
	mux.HandleFunc("GET /api/goal", s.handleGetGoal)
	mux.HandleFunc("POST /api/goal", s.handleSetGoal)
	mux.HandleFunc("DELETE /api/goal", s.handleClearGoal)
	mux.HandleFunc("POST /api/approval", s.handleApproval)
	mux.HandleFunc("GET /api/approval/pending", s.handlePendingApproval)
	mux.HandleFunc("POST /api/ask", s.handleAskUser)
	mux.HandleFunc("GET /api/ask/pending", s.handlePendingAskUser)
	mux.HandleFunc("GET /api/files", s.handleListFiles)
	mux.HandleFunc("GET /api/files/content", s.handleReadFile)
	mux.HandleFunc("GET /api/tasks/{id}/worktrees", s.handleTaskWorktrees)
	mux.HandleFunc("POST /api/tasks/{id}/worktrees", s.guardedTask(s.handleTaskWorktrees))
	mux.HandleFunc("POST /api/tasks/{id}/control", s.handleSessionControl)
	mux.HandleFunc("GET /api/tasks/{id}/activity", s.handleActivity)
	mux.HandleFunc("GET /api/tasks/{id}/activity/{child}", s.handleActivity)
	mux.HandleFunc("POST /api/tasks/{id}/activity/{child}/stop", s.guardedTask(s.handleActivity))
	mux.HandleFunc("GET /api/tasks/{id}/artifacts", s.handleListArtifacts)
	mux.HandleFunc("POST /api/tasks/{id}/uploads", s.guardedTask(s.handleTaskUpload))
	mux.HandleFunc("GET /api/tasks/{id}/artifacts/{artifactID}/content", s.handleArtifactContent)
	mux.HandleFunc("GET /api/tasks/{id}/artifacts/{artifactID}/download", s.handleArtifactDownload)
	mux.HandleFunc("HEAD /api/tasks/{id}/artifacts/{artifactID}/download", s.handleArtifactDownload)
	mux.HandleFunc("GET /api/tasks/{id}/files/download", s.handleTaskFileDownload)
	mux.HandleFunc("HEAD /api/tasks/{id}/files/download", s.handleTaskFileDownload)
	mux.HandleFunc("PATCH /api/tasks/{id}/artifacts/viewed", s.handleArtifactsViewed)
	mux.HandleFunc("POST /api/tasks/{id}/artifacts/{artifactID}/shares", s.guardedTask(s.handleCreateArtifactShare))
	mux.HandleFunc("GET /api/tasks/{id}/artifacts/{artifactID}/shares", s.handleListArtifactShares)
	mux.HandleFunc("DELETE /api/tasks/{id}/artifacts/{artifactID}/shares/{shareID}", s.guardedTask(s.handleRevokeArtifactShare))
	// Per-session provider-tool overrides were never a stable product contract.
	// Keep explicit API tombstones so removed GET requests cannot fall through to
	// the SPA index and look successful to older clients.
	mux.HandleFunc("GET /api/tasks/{id}/tool-overrides", http.NotFound)
	mux.HandleFunc("PUT /api/tasks/{id}/tool-overrides/{tool}", http.NotFound)
	if s.openArtifact != nil {
		mux.HandleFunc("POST /api/tasks/{id}/artifacts/{artifactID}/open", s.guardedTask(s.handleOpenArtifact))
		mux.HandleFunc("POST /api/tasks/{id}/artifacts/{artifactID}/reveal", s.guardedTask(s.handleRevealArtifact))
	}
	mux.HandleFunc("GET /api/status", s.handleStatus)
	mux.HandleFunc("GET /api/workspace", s.handleWorkspace)
	mux.HandleFunc("GET /api/git/branches", s.handleGitBranches)
	mux.HandleFunc("POST /api/git/checkout", s.handleGitCheckout)
	mux.HandleFunc("GET /api/tasks", s.handleListAllTasks)
	mux.HandleFunc("GET /api/projects", s.handleListProjects)
	mux.HandleFunc("PATCH /api/tasks/{id}", s.guardedTask(s.handleUpdateTask))
	mux.HandleFunc("GET /api/usage/stats", s.handleUsageStats)
	mux.HandleFunc("GET /api/tasks/{id}/stats", s.handleTaskStats)
	mux.HandleFunc("GET /api/tasks/{id}/checks", s.handleTaskChecks)
	mux.HandleFunc("POST /api/tasks/{id}/checks", s.handleTaskChecks)
	mux.HandleFunc("GET /api/tasks/{id}/budget", s.handleSessionBudget)
	mux.HandleFunc("PATCH /api/tasks/{id}/budget", s.guardedTask(s.handleSessionBudget))
	mux.HandleFunc("GET /api/models", s.handleListModels)
	mux.HandleFunc("POST /api/model", s.handleSwitchModel)
	mux.HandleFunc("GET /api/agents", s.handleListAgents)
	mux.HandleFunc("POST /api/agent", s.handleSwitchAgent)
	mux.HandleFunc("POST /api/tool-restriction", s.handleToolRestriction)
	mux.HandleFunc("GET /api/model-profile", s.handleAgentProfile)
	mux.HandleFunc("POST /api/small-model", s.handleSetSmallModel)
	mux.HandleFunc("POST /api/image-model", s.handleSetImageModel)
	mux.HandleFunc("POST /api/mode", s.handleSwitchMode)
	mux.HandleFunc("POST /api/exec", s.handleExec)
	mux.HandleFunc("GET /api/diff", s.handleDiff)
	mux.HandleFunc("GET /api/sessions/{id}/changes", s.handleSessionChanges)
	mux.HandleFunc("POST /api/sessions/{id}/draft-pr", s.guardedTask(s.handleSessionDraftPR))
	mux.HandleFunc("GET /api/sessions/{id}/draft-pr/preview", s.handleSessionDraftPreview)
	mux.HandleFunc("GET /api/mcp", s.handleListMCP)
	mux.HandleFunc("POST /api/mcp/servers", s.handleCreateMCP)
	mux.HandleFunc("PUT /api/mcp/servers/{name}", s.handleUpdateMCP)
	mux.HandleFunc("DELETE /api/mcp/servers/{name}", s.handleDeleteMCP)
	mux.HandleFunc("POST /api/mcp/{name}/toggle", s.handleToggleMCP)
	mux.HandleFunc("POST /api/mcp/{name}/refresh", s.handleMCPRefresh)
	mux.HandleFunc("POST /api/mcp/{name}/login", s.handleMCPLogin)
	mux.HandleFunc("GET /api/mcp/{name}/login/status", s.handleMCPLoginStatus)
	mux.HandleFunc("GET /api/ssh", s.handleListSSH)
	mux.HandleFunc("POST /api/remote/connect", s.handleRemoteConnect)
	mux.HandleFunc("POST /api/remote/list-dir", s.handleRemoteListDir)
	mux.HandleFunc("POST /api/remote/bind", s.handleRemoteBind)
	mux.HandleFunc("POST /api/remote/cancel", s.handleRemoteCancel)
	mux.HandleFunc("POST /api/remote/save-alias", s.handleRemoteSaveAlias)
	mux.HandleFunc("GET /api/docker/containers", s.handleListContainers)
	mux.HandleFunc("POST /api/remote/save-docker-alias", s.handleRemoteSaveDockerAlias)
	mux.HandleFunc("GET /api/automations", s.handleListAutomations)
	mux.HandleFunc("POST /api/automations", s.handleCreateAutomation)
	mux.HandleFunc("POST /api/automations/preview", s.handlePreviewAutomation)
	mux.HandleFunc("GET /api/automations/runs", s.handleListAutomationRuns)
	mux.HandleFunc("GET /api/automations/{id}", s.handleGetAutomation)
	mux.HandleFunc("PUT /api/automations/{id}", s.handleUpdateAutomation)
	mux.HandleFunc("DELETE /api/automations/{id}", s.handleDeleteAutomation)
	mux.HandleFunc("POST /api/automations/{id}/run", s.handleRunAutomation)
	mux.HandleFunc("POST /api/automations/{id}/wait", s.handleAutomationWait)
	mux.HandleFunc("GET /api/automation-templates", s.handleAutomationTemplates)
	mux.HandleFunc("GET /api/browser/status", s.handleBrowserStatus)
	mux.HandleFunc("POST /api/browser/config", s.handleBrowserConfig)
	mux.HandleFunc("GET /api/browser/ext/ws", s.handleBrowserExtWS)
	mux.HandleFunc("GET /api/browser/shots/{id}", s.handleBrowserShot)
	mux.HandleFunc("GET /api/computer/status", s.handleComputerStatus)
	mux.HandleFunc("POST /api/computer/config", s.handleComputerConfig)
	mux.HandleFunc("POST /api/computer/permissions", s.handleComputerPermissionRequest)
	mux.HandleFunc("GET /api/computer/shots/{id}", s.handleComputerShot)
	mux.HandleFunc("GET /api/tool-search/status", s.handleToolSearchStatus)
	mux.HandleFunc("POST /api/tool-search/config", s.handleToolSearchConfig)
	mux.HandleFunc("GET /api/cloud/status", s.handleCloudStatus)
	mux.HandleFunc("POST /api/cloud/config", s.handleCloudConfig)
	mux.HandleFunc("GET /api/cloud/config-sync", s.handleCloudConfigSync)
	mux.HandleFunc("POST /api/cloud/config-sync/now", s.handleCloudConfigSyncNow)
	mux.HandleFunc("GET /api/cloud/config-sync/requests", s.handleCloudConfigSyncRequests)
	mux.HandleFunc("POST /api/cloud/config-sync/requests/{device_id}/approve", s.handleCloudConfigSyncApprove)
	mux.HandleFunc("POST /api/cloud/config-sync/requests/{device_id}/deny", s.handleCloudConfigSyncDeny)
	mux.HandleFunc("DELETE /api/cloud/config-sync/devices/{device_id}", s.handleCloudConfigSyncRevoke)
	mux.HandleFunc("POST /api/cloud/login", s.handleCloudLogin)
	mux.HandleFunc("GET /api/cloud/login/status", s.handleCloudLoginStatus)
	mux.HandleFunc("POST /api/cloud/logout", s.handleCloudLogout)
	mux.HandleFunc("POST /api/cloud/forget", s.handleCloudForget)
	mux.HandleFunc("GET /api/cloud/pairings", s.handleCloudPairings)
	mux.HandleFunc("POST /api/cloud/pairings/{id}/approve", s.handleCloudPairingApprove)
	mux.HandleFunc("POST /api/cloud/pairings/{id}/deny", s.handleCloudPairingDeny)
	mux.HandleFunc("POST /api/cloud/pairings/{id}/revoke", s.handleCloudPairingRevoke)
	mux.HandleFunc("PATCH /api/account-preferences", s.handleAccountPreferences)
	mux.HandleFunc("GET /api/cloud/sync", s.handleCloudSync)
	mux.HandleFunc("POST /api/cloud/sync/default", s.handleCloudSyncDefault)
	mux.HandleFunc("POST /api/cloud/sync/{session_id}", s.handleCloudSyncSession)
	mux.HandleFunc("GET /api/dev-options/status", s.handleDevOptionsStatus)
	mux.HandleFunc("POST /api/dev-options/config", s.handleDevOptionsConfig)
	mux.HandleFunc("GET /api/memory/status", s.handleMemoryStatus)
	mux.HandleFunc("POST /api/memory/config", s.handleMemoryConfig)
	mux.HandleFunc("POST /api/memory/sync", s.handleMemorySync)
	mux.HandleFunc("DELETE /api/memory", s.handleMemoryClear)
	mux.HandleFunc("GET /api/approval-review-config", s.handleGetApprovalReviewConfig)
	mux.HandleFunc("POST /api/approval-review-config", s.handleSetApprovalReviewConfig)
	mux.HandleFunc("GET /api/skills", s.handleListSkills)
	mux.HandleFunc("POST /api/skills/{name}/toggle", s.handleToggleSkill)
	mux.HandleFunc("GET /api/slash-commands", s.handleSlashCommands)
	mux.HandleFunc("GET /api/browse", s.handleBrowse)
	mux.HandleFunc("POST /api/project/switch", s.handleSwitchProject)
	mux.HandleFunc("POST /api/project/validate", s.handleValidatePaths)
	mux.HandleFunc("POST /api/pty", s.handleCreatePTY)
	mux.HandleFunc("GET /api/pty", s.handleListPTY)
	mux.HandleFunc("DELETE /api/pty/{id}", s.handleKillPTY)
	mux.HandleFunc("GET /api/pty/{id}/ws", s.handlePTYWebSocket)
	mux.HandleFunc("GET /api/approval/mode", s.handleGetApprovalMode)
	mux.HandleFunc("POST /api/approval/mode", s.handleSetApprovalMode)
	mux.HandleFunc("GET /api/channel", s.handleChannelStatus)
	mux.HandleFunc("POST /api/channel/login", s.handleChannelLogin)
	mux.HandleFunc("POST /api/channel/logout", s.handleChannelLogout)
	mux.HandleFunc("POST /api/channel/enable", s.handleChannelEnable)
	mux.HandleFunc("POST /api/channel/disable", s.handleChannelDisable)
	mux.HandleFunc("GET /api/channel/ble", s.handleChannelBLEStatus)
	mux.HandleFunc("POST /api/channel/ble", s.handleSetChannelBLE)

	// Setup API — available in setup mode (no provider configured yet).
	mux.HandleFunc("GET /api/setup/providers", s.handleSetupProviders)
	mux.HandleFunc("GET /api/setup/providers/{id}/models", s.handleSetupProviderModels)
	mux.HandleFunc("POST /api/setup/complete", s.handleSetupComplete)
	mux.HandleFunc("GET /api/setup/status", s.handleSetupStatus)
	mux.HandleFunc("POST /api/setup/validate", s.handleSetupValidate)

	// Provider management API — add/remove providers after initial setup.
	mux.HandleFunc("GET /api/providers", s.handleListProviders)
	mux.HandleFunc("POST /api/providers", s.handleAddProvider)
	mux.HandleFunc("PUT /api/providers/{id}", s.handleUpdateProvider)
	mux.HandleFunc("DELETE /api/providers/{id}", s.handleDeleteProvider)
	// Browse a provider's model catalog. For registry providers this returns the
	// built-in model list; for custom endpoints it queries the live /models
	// endpoint. Each entry is flagged added=true when already configured.
	mux.HandleFunc("GET /api/providers/{id}/models", s.handleProviderCatalog)
	// Managed provider authentication. Device tokens and bearer credentials
	// never cross this boundary; clients receive only flow/account summaries.
	mux.HandleFunc("GET /api/provider-auth/{method}", s.handleProviderAuthStatus)
	mux.HandleFunc("POST /api/provider-auth/{method}/start", s.handleProviderAuthStart)
	mux.HandleFunc("POST /api/provider-auth/{method}/flows/{flow_id}/poll", s.handleProviderAuthPoll)
	mux.HandleFunc("DELETE /api/provider-auth/{method}/flows/{flow_id}", s.handleProviderAuthCancel)
	mux.HandleFunc("POST /api/provider-auth/{method}/default", s.handleProviderAuthSetDefault)
	mux.HandleFunc("DELETE /api/provider-auth/{method}/accounts/{account_id}", s.handleProviderAuthRemove)
	mux.HandleFunc("DELETE /api/provider-auth/{method}", s.handleProviderAuthLogout)

	// History management.
	mux.HandleFunc("POST /api/history/truncate", s.handleTruncateHistory)

	// Model state API — favorites & recent.
	mux.HandleFunc("GET /api/model-state", s.handleGetModelState)
	mux.HandleFunc("POST /api/model-state/favorite", s.handleToggleFavorite)
	mux.HandleFunc("POST /api/model-state/enabled", s.handleToggleModelEnabled)
	mux.HandleFunc("POST /api/model-state/effort", s.handleSetModelEffort)

	// Serve embedded frontend (SPA with fallback to index.html)
	mux.Handle("GET /", newSPAHandler())

	// Auth (token) then CORS. corsMiddleware MUST stay the outer wrapper so
	// OPTIONS preflights are answered there and never reach authMiddleware
	// without an Authorization header. authMiddleware is a no-op unless
	// requireAuth is set (i.e. bound to a non-loopback host).
	corsHandler := corsMiddleware(s.authMiddleware(mux))

	addr := fmt.Sprintf("%s:%d", s.host, s.port)

	srv := &http.Server{
		Addr:    addr,
		Handler: corsHandler,
	}

	// Register the bootstrap engine (adds it to the tasks map + starts its event
	// pump). New task engines register themselves on creation.
	if s.Engine != nil {
		_ = s.registerEngine(s.Engine)
	}

	// Graceful shutdown on context cancellation.
	go func() {
		<-ctx.Done()
		s.ptyMgr.closeAll()
		s.wsBroker.Close()
		_ = srv.Shutdown(context.Background())
	}()

	config.Logger().Printf("[web] server starting on http://%s", addr)
	fmt.Printf("🌐 jcode web server running at http://%s\n", addr)
	fmt.Printf("   Press Ctrl+C to stop\n")

	// Use net.Listen + srv.Serve so we can open the browser right after
	// the port is bound (ListenAndServe would delay until first request).
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("server error: %w", err)
	}

	// Open browser after the port is bound.
	if s.openBrowser {
		url := fmt.Sprintf("http://%s", addr)
		go openBrowser(url)
	}

	if err := srv.Serve(ln); err != nil && err != http.ErrServerClosed {
		return fmt.Errorf("server error: %w", err)
	}
	return nil
}

// --- API Handlers ---

// currentModelSupportsImage checks if the given engine's selected model supports
// image input.
func (s *Server) currentModelSupportsImage(eng *Engine) bool {
	if s.registry == nil || eng == nil {
		return false
	}
	provider, mdl, _ := eng.modelSnapshot()
	_, m, ok := s.registry.LookupModel(provider, mdl)
	return ok && m.SupportsImageInput()
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	eng := s.activeEngine()
	recentProject, recentSessionID := session.LoadMostRecentSession()
	recentWorkspaceKind := session.WorkspaceProject
	if recentSessionID != "" {
		if meta, err := session.FindSessionMeta(recentSessionID); err == nil && meta != nil {
			recentWorkspaceKind = session.NormalizeWorkspaceKind(meta.WorkspaceKind)
		}
	}

	if s.needsSetup || eng == nil {
		pwd := ""
		project := ""
		workspaceKind := session.WorkspaceProject
		if eng != nil {
			pwd = eng.pwd
			project = engineProject(eng)
			workspaceKind = session.NormalizeWorkspaceKind(eng.workspaceKind)
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"status":                "needs_setup",
			"version":               s.version,
			"pwd":                   pwd,
			"project":               project,
			"workspace_key":         project,
			"workspace_kind":        workspaceKind,
			"provider":              "",
			"model":                 "",
			"agent":                 "",
			"mode":                  "build",
			"session_id":            "",
			"recent_project":        recentProject,
			"recent_session_id":     recentSessionID,
			"recent_workspace_kind": recentWorkspaceKind,
			"running":               false,
			"needs_setup":           true,
			"auth_required":         s.requireAuth,
		})
		return
	}

	provider, mdl, modeStr := eng.modelSnapshot()
	sessionID := eng.recUUID()
	// Keep session_id honest: it is always the current active engine, never an
	// implicit last-session alias. Clients use fresh_session to distinguish the
	// unrecorded bootstrap task from a durable/running conversation, while the
	// recent_* fields remain available for explicit history UX.
	eng.emu.Lock()
	freshSession := (eng.recorder == nil || !eng.recorder.HasRecording()) && !eng.running.Load()
	eng.emu.Unlock()
	project := engineProject(eng)
	writeJSON(w, http.StatusOK, map[string]any{
		"status":                "ok",
		"session_control":       1,
		"version":               s.version,
		"pwd":                   eng.pwd,
		"project":               project,
		"workspace_key":         project,
		"workspace_kind":        session.NormalizeWorkspaceKind(eng.workspaceKind),
		"provider":              provider,
		"model":                 mdl,
		"agent":                 eng.curAgentRole(),
		"mode":                  modeStr,
		"session_id":            sessionID,
		"fresh_session":         freshSession,
		"recent_project":        recentProject,
		"recent_session_id":     recentSessionID,
		"recent_workspace_kind": recentWorkspaceKind,
		"running":               eng.running.Load(),
		"image_support":         s.currentModelSupportsImage(eng),
		"auth_required":         s.requireAuth,
	})
}

// statusSnapshot assembles the per-engine status payload (running state,
// provider/model/mode, live token snapshot) shared by GET /api/status and the
// one-shot resume reply (POST /api/sessions), so the two can never drift.
func (s *Server) statusSnapshot(eng *Engine) map[string]any {
	full := eng.tokenUsage.GetFull()
	provider, mdl, modeStr := eng.modelSnapshot()
	project := engineProject(eng)
	return map[string]any{
		"running":        eng.running.Load(),
		"pwd":            eng.pwd,
		"project":        project,
		"workspace_key":  project,
		"workspace_kind": session.NormalizeWorkspaceKind(eng.workspaceKind),
		"provider":       provider,
		"model":          mdl,
		"agent":          eng.curAgentRole(),
		"mode":           modeStr,
		// Live token snapshot so a client reconnecting between turns can render
		// the context bar + cache hit rate without waiting for the next
		// token_update WS event. total_tokens = current context occupancy.
		"token": map[string]any{
			"total_tokens":        eng.tokenUsage.GetLastTotal(),
			"prompt_tokens":       full.PromptTokens,
			"completion_tokens":   full.CompletionTokens,
			"cached_tokens":       full.CachedTokens,
			"reasoning_tokens":    full.ReasoningTokens,
			"cache_write_tokens":  full.CacheWriteTokens,
			"call_count":          full.CallCount,
			"cache_hit_rate":      eng.tokenUsage.CacheHitRate(),
			"cache_supported":     eng.tokenUsage.CacheObserved(),
			"model_context_limit": s.currentModelContextLimit(eng),
		},
	}
}

func (s *Server) handleStatus(w http.ResponseWriter, r *http.Request) {
	eng := s.resolveEngine(r.URL.Query().Get("task_id"))
	if eng == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "task not found"})
		return
	}
	payload := s.statusSnapshot(eng)
	payload["ws_clients"] = s.wsBroker.ClientCount()
	writeJSON(w, http.StatusOK, payload)
}

// currentModelContextLimit resolves the context window of the given engine's
// selected model, or 0 if unknown.
func (s *Server) currentModelContextLimit(eng *Engine) int {
	if s.registry == nil || s.cfg == nil || eng == nil {
		return 0
	}
	provider, mdl, _ := eng.modelSnapshot()
	return model.ResolveContextLimit(s.registry, s.cfg, provider, mdl)
}

// handleWorkspace returns lightweight git workspace info (branch + dirty) for
// the requested task, or the foreground project for legacy callers. Diff stats
// are fetched separately via /api/diff. Empty branch = not a git repo.
func (s *Server) handleWorkspace(w http.ResponseWriter, r *http.Request) {
	pwd := s.activePwd()
	if taskID := r.URL.Query().Get("task_id"); taskID != "" {
		var err error
		pwd, err = s.workspacePwdForTask(taskID)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		if pwd == "" {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "task workspace not found"})
			return
		}
	}

	// Use the request context so the git commands are cancelled if the client
	// disconnects (CodeRabbit review feedback on PR #82).
	// `branch --show-current` (not `rev-parse --abbrev-ref HEAD`) so a freshly
	// initialised repo with no commits still reports its unborn branch (e.g.
	// "main") instead of the literal "HEAD".
	branchCmd := exec.CommandContext(r.Context(), "git", "branch", "--show-current")
	branchCmd.Dir = pwd
	branchCmd.Env = utils.ScrubbedGitEnv()
	branchOut, _ := branchCmd.Output()
	branch := strings.TrimSpace(string(branchOut))

	statusCmd := exec.CommandContext(r.Context(), "git", "--no-optional-locks", "status", "--porcelain")
	statusCmd.Dir = pwd
	statusCmd.Env = utils.ScrubbedGitEnv()
	statusOut, _ := statusCmd.Output()
	dirty := strings.TrimSpace(string(statusOut)) != ""

	writeJSON(w, http.StatusOK, map[string]any{
		"branch": branch,
		"dirty":  dirty,
	})
}

func (s *Server) workspacePwdForTask(taskID string) (string, error) {
	if eng := s.resolveEngine(taskID); eng != nil {
		return eng.pwd, nil
	}
	all, err := session.ListAllSessions()
	if err != nil {
		return "", fmt.Errorf("list task workspaces: %w", err)
	}
	for project, metas := range all {
		for i := range metas {
			if metas[i].UUID == taskID {
				return project, nil
			}
		}
	}
	return "", nil
}

// --- Helpers ---

func writeJSON(w http.ResponseWriter, status int, data any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(data)
}

// isAllowedWebOrigin decides whether a browser request's Origin is trusted.
//
// The server (especially the always-on desktop sidecar) exposes agent control —
// i.e. shell/file tools — over loopback with no auth token, so an unconditional
// `Access-Control-Allow-Origin: *` plus a WebSocket CheckOrigin that returns
// true would let any website the user visits drive the agent or read its live
// event stream via ws://127.0.0.1:<port>. We gate on Origin instead:
//
//   - empty Origin (curl, native client, same-origin navigations) → allow
//   - Origin equal to the request's own Host (same-origin) → allow; this covers
//     local-browser, the desktop webview, and LAN access via `--host 0.0.0.0`
//   - Origin whose host is loopback → allow; this covers the Vite dev proxy
//     (localhost:5173 → 127.0.0.1:<port>)
//   - Origin host "tauri.localhost" → allow; this is the Windows/Linux Tauri
//     shell origin when the desktop app serves the page itself and the frontend
//     reaches the API over an absolute loopback URL (macOS uses tauri://localhost,
//     already covered by the loopback "localhost" case above).
//
// A page on https://evil.com cannot forge its Origin, so it falls through to
// false and is blocked. This is intentionally not a full auth solution (a local
// process can still reach the port); it closes the cross-origin *website* vector.
func isAllowedWebOrigin(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	if origin == "" {
		return true
	}
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" {
		return false
	}
	if u.Host == r.Host {
		return true
	}
	switch u.Hostname() {
	case "127.0.0.1", "localhost", "::1", "tauri.localhost":
		return true
	}
	return false
}

// isBrowserExtensionWS reports whether r is the Chrome extension's WS handshake.
// The bridge authenticates via its own pairing token (see isAuthExempt), so the
// Origin gate must not 403 it merely for carrying a chrome-extension:// Origin.
func isBrowserExtensionWS(r *http.Request) bool {
	return r.Method == http.MethodGet && r.URL.Path == "/api/browser/ext/ws"
}

func corsMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := r.Header.Get("Origin")
		// CORS response headers alone are not an authorization boundary: a hostile
		// page can send a "simple" no-cors POST whose response is unreadable but
		// whose side effect still happens. Reject an untrusted browser Origin before
		// any API handler can mutate config, start an agent, or control the Mac.
		//
		// Exception: the extension WS endpoint. Chrome extensions always send
		// `Origin: chrome-extension://<id>` on the WS handshake, which is never
		// same-origin, so this gate would otherwise 403 the bridge before its own
		// pairing-token auth runs (mirrors the isAuthExempt carve-out). This
		// endpoint only ever upgrades a WS; it performs no config/agent mutation on
		// a cross-origin simple request, so the exemption does not reopen the
		// drive-by-POST vector this middleware exists to close.
		if origin != "" && !isAllowedWebOrigin(r) && !isBrowserExtensionWS(r) {
			http.Error(w, "cross-origin request denied", http.StatusForbidden)
			return
		}
		if origin != "" {
			w.Header().Set("Access-Control-Allow-Origin", origin)
			w.Header().Set("Vary", "Origin")
			w.Header().Set("Access-Control-Allow-Methods", "GET, HEAD, POST, PUT, PATCH, DELETE, OPTIONS")
			w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization, X-Jcode-Session, X-Jcode-Client, X-Jcode-Epoch, If-None-Match")
			w.Header().Set("Access-Control-Expose-Headers", "ETag")
			w.Header().Set("Access-Control-Allow-Credentials", "true")
			w.Header().Set("Access-Control-Max-Age", "86400")
		}
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// openBrowser opens the given URL in the user's default browser.
func openBrowser(url string) {
	if err := utils.OpenURL(url); err != nil {
		config.Logger().Printf("[web] failed to open browser: %v", err)
	}
}
