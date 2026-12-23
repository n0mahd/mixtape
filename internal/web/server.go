package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	coreagents "github.com/n0mahd/mixtape/internal/core/agents"
	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/core/kernel"
	"github.com/n0mahd/mixtape/internal/hubapi"
	"github.com/n0mahd/mixtape/internal/signer"
	"github.com/n0mahd/mixtape/internal/store"
	"github.com/n0mahd/mixtape/internal/tailscale"
	"github.com/n0mahd/mixtape/internal/webauth"
	"github.com/n0mahd/mixtape/internal/webviews"
)

const (
	maxFormBodyBytes  int64 = 4 * 1024 * 1024
	maxSmallJSONBytes int64 = 256 * 1024
	maxUploadZipBytes int64 = 128 * 1024 * 1024
	maxMarkdownBytes  int64 = 512 * 1024
)

// Server wires all Hub HTML pages, passkey ceremonies, live SSE streams,
// sandboxed artifact routes, and programmatic hubapi routes behind Mixtape's
// security headers, access control, and BREACH compression gate.
type Server struct {
	state       *hubapi.State
	access      hubapi.Access
	artifacts   *ArtifactRuntime
	handler     http.Handler
	rootMux     http.Handler
	hubVersion  string
	devTestMode bool

	flowMu          sync.Mutex
	regFlows        map[string]regFlowState
	authFlows       map[string]authFlowState
	pendingMu       sync.Mutex
	sendReview      map[string]*pendingSendReview
	restartMu       sync.Mutex
	restartExecPath string
	skillUpdates    *skillUpdatesCache
	htmlCache       *htmlMicroCache
	wrappedHooks    *wrappedHooksCache
	boardMarkdown   *boardMarkdownCache
	unsentMu        sync.Mutex
	unsentSet       bool
	unsentKey       unsentCountKey
	unsentVal       int
	unsentAt        time.Time
}

type unsentCountKey struct {
	generation uint64
	latestNum  uint64
	repoFP     uint64
}

type regFlowState struct {
	reg     *signer.PasskeyRegistration
	expires time.Time
}

type authFlowState struct {
	auth    *signer.PasskeyAuthentication
	expires time.Time
}

type pendingSendReview struct {
	id               string
	number           uint64
	manifestBytes    []byte
	review           store.Review
	extraHooks       []webviews.ReviewHookRow
	nonRunnableHooks map[string]bool
	shown            bool
	next             string
	back             string
	sessionKey       string
	summary          string
	note             string
	createdAt        time.Time
}

func (pr *pendingSendReview) needsLook() bool {
	return pr != nil && (pr.review.NeedsLook() || len(pr.extraHooks) > 0)
}

// Option customizes a Server constructed via NewServer or NewHandler.
type Option func(*Server)

// WithArtifactConfig configures the Hub's public artifact serving settings.
func WithArtifactConfig(cfg ArtifactConfig) Option {
	return func(srv *Server) {
		srv.artifacts.SetConfig(cfg)
	}
}

// WithArtifactFileLocks marks whether artifact_bind and/or artifact_public_url
// are locked by hub.toml.
func WithArtifactFileLocks(bindFromFile, publicURLFromFile bool) Option {
	return func(srv *Server) {
		srv.artifacts.SetFileLocks(bindFromFile, publicURLFromFile)
	}
}

// WithPublicListenerControl attaches a live start/rebind/stop controller for
// the isolated public artifact listener.
func WithPublicListenerControl(ctrl PublicListenerControl) Option {
	return func(srv *Server) {
		srv.artifacts.SetListenerControl(ctrl)
	}
}

// WithVersion sets the displayed Hub version string (default: HubUpdater.CurrentVersion()).
func WithVersion(version string) Option {
	return func(srv *Server) {
		if strings.TrimSpace(version) != "" {
			srv.hubVersion = strings.TrimSpace(version)
		}
	}
}

// WithDevTestMode enables local development/test conveniences (never bypassing
// auth or CSRF invariants).
func WithDevTestMode(enabled bool) Option {
	return func(srv *Server) {
		srv.devTestMode = enabled
	}
}

// NewServer constructs a complete Mixtape Hub Server combining internal/web and
// internal/hubapi on one unified HTTP stack.
func NewServer(state *hubapi.State, access hubapi.Access, opts ...Option) *Server {
	if state != nil {
		state.PasskeyOnly = access.IsPasskeyOnly()
	}
	ver := "0.1.0"
	if state != nil && state.HubUpdater != nil && state.HubUpdater.CurrentVersion() != "" {
		ver = state.HubUpdater.CurrentVersion()
	}
	srv := &Server{
		state:         state,
		access:        access,
		artifacts:     NewArtifactRuntime(ArtifactConfig{}),
		hubVersion:    ver,
		regFlows:      make(map[string]regFlowState),
		authFlows:     make(map[string]authFlowState),
		sendReview:    make(map[string]*pendingSendReview),
		skillUpdates:  newSkillUpdatesCache(),
		htmlCache:     newHTMLMicroCache(htmlCacheMaxEntries, htmlCacheMaxTotalBytes, htmlCacheTTL),
		wrappedHooks:  &wrappedHooksCache{},
		boardMarkdown: newBoardMarkdownCache(boardMarkdownCacheMaxEntries),
	}
	for _, opt := range opts {
		if opt != nil {
			opt(srv)
		}
	}
	if state != nil && state.Writer != nil && state.Artifacts != nil {
		srv.artifacts.LoadPersistedSettings(state.Writer.StateDir, state.Writer.Origin, state.Artifacts)
	}

	apiMux := http.NewServeMux()
	hubapi.RegisterRoutes(apiMux, state)

	webMux := http.NewServeMux()
	srv.registerRoutes(webMux)

	dispatcher := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// /mcp serves HTML to browsers and OAuth Remote MCP JSON-RPC to MCP clients.
		if r.URL.Path == "/mcp" {
			if hubapi.IsRemoteMCPRequest(r.Method, r.Header) {
				webauth.MarkNoCompress(w)
				apiMux.ServeHTTP(w, r)
				return
			}
			srv.handleMCPPage(w, r)
			return
		}
		// GET /oauth/authorize renders HTML consent page to browsers and JSON to API callers.
		if r.URL.Path == "/oauth/authorize" && r.Method == http.MethodGet && acceptsHTML(r.Header) {
			srv.handleOAuthAuthorizePage(w, r)
			return
		}
		// Route matching: prefer webMux for exact HTML/UI routes, then hubapi routes, then 404.
		// Always invoke ServeHTTP on the mux (not the returned handler) so Go 1.22+ PathValue is populated.
		if _, pattern := webMux.Handler(r); pattern != "" {
			webMux.ServeHTTP(w, r)
			return
		}
		if _, pattern := apiMux.Handler(r); pattern != "" {
			apiMux.ServeHTTP(w, r)
			return
		}
		srv.handleNotFound(w, r)
	})

	srv.rootMux = dispatcher

	emitHSTS := state == nil || state.Writer == nil || !webauth.IsLocalHTTPOrigin(state.Writer.Origin)
	h := http.Handler(dispatcher)
	h = webauth.CompressMiddleware(webauth.DefaultGzipEncoder())(h)
	h = srv.requireLoginMiddleware(h)
	h = srv.securityHeadersMiddleware(emitHSTS)(h)
	srv.handler = h
	return srv
}

// NewHandler builds the complete HTTP handler for the Mixtape Hub.
func NewHandler(state *hubapi.State, access hubapi.Access, opts ...Option) http.Handler {
	return NewServer(state, access, opts...).Handler()
}

// Handler returns the composed root http.Handler.
func (s *Server) Handler() http.Handler {
	return s.handler
}

// ArtifactsRuntime returns the live artifact runtime (for public listener wiring).
func (s *Server) ArtifactsRuntime() *ArtifactRuntime {
	return s.artifacts
}

func (s *Server) registerRoutes(mux *http.ServeMux) {
	// Static assets, service worker, PWA manifest
	mux.HandleFunc("GET /static/{path...}", webviews.ServeStatic)
	mux.HandleFunc("HEAD /static/{path...}", webviews.ServeStatic)
	mux.HandleFunc("GET /sw.js", webviews.ServeServiceWorker)
	mux.HandleFunc("HEAD /sw.js", webviews.ServeServiceWorker)
	mux.HandleFunc("GET /manifest.webmanifest", s.handleManifest)
	mux.HandleFunc("HEAD /manifest.webmanifest", s.handleManifest)

	// Live UI SSE & Hub self-updater endpoints
	mux.HandleFunc("GET /ui/events", s.handleUIEvents)
	mux.HandleFunc("HEAD /ui/events", s.handleUIEvents)
	mux.HandleFunc("GET /updates/status", s.handleUpdatesStatus)
	mux.HandleFunc("GET /updates/version", s.handleUpdatesVersion)
	mux.HandleFunc("POST /updates/check", s.handleUpdatesCheck)
	mux.HandleFunc("POST /updates/apply", s.handleUpdatesApply)
	mux.HandleFunc("POST /updates/restart", s.handleUpdatesRestart)

	// Auth, sign-in, passkeys, setup links, confirmations, and app hand-offs
	mux.HandleFunc("GET /signin", s.handleSignInPage)
	mux.HandleFunc("POST /signout", s.handleSignOut)
	mux.HandleFunc("GET /setup/{token}", s.handleSetupLink)
	mux.HandleFunc("POST /auth/enrol/start", s.handleEnrolStart)
	mux.HandleFunc("POST /auth/enrol/finish", s.handleEnrolFinish)
	mux.HandleFunc("POST /auth/signin/start", s.handleSignInStart)
	mux.HandleFunc("POST /auth/signin/finish", s.handleSignInFinish)
	mux.HandleFunc("POST /auth/signout", s.handleSignOut)
	mux.HandleFunc("POST /auth/confirm/start", s.handleConfirmStart)
	mux.HandleFunc("POST /auth/confirm/finish", s.handleConfirmFinish)
	mux.HandleFunc("POST /auth/app/start", s.handleAppSignInStart)
	mux.HandleFunc("POST /auth/app/poll", s.handleAppSignInPoll)
	mux.HandleFunc("GET /auth/app/approve/{id}", s.handleAppApprovePage)
	mux.HandleFunc("POST /auth/app/approve/{id}", s.handleAppApprovePost)
	mux.HandleFunc("POST /auth/app/confirm/start", s.handleAppConfirmStart)
	mux.HandleFunc("POST /auth/app/confirm/poll", s.handleAppConfirmPoll)
	mux.HandleFunc("GET /auth/app/confirm/{id}", s.handleAppConfirmPage)
	mux.HandleFunc("POST /auth/app/confirm/{id}", s.handleAppConfirmPost)

	// Friendly alias routes for passkeys, confirm, and app-signin
	mux.HandleFunc("GET /passkeys", s.handlePasskeysRedirect)
	mux.HandleFunc("GET /passkeys/{rest...}", s.handlePasskeysRedirect)
	mux.HandleFunc("POST /passkeys/{id}/remove", s.handleRemoveKey)
	mux.HandleFunc("GET /confirm", s.handleConfirmRedirect)
	mux.HandleFunc("GET /confirm/{id}", s.handleAppConfirmPage)
	mux.HandleFunc("POST /confirm/{id}", s.handleAppConfirmPost)
	mux.HandleFunc("GET /app-signin", s.handleSignInPage)
	mux.HandleFunc("GET /app-signin/{id}", s.handleAppApprovePage)
	mux.HandleFunc("POST /app-signin/{id}", s.handleAppApprovePost)

	// Home, Library, Desktop This Machine, Flags, Markdown preview, Send & Delegation
	mux.HandleFunc("GET /{$}", s.handleOverview)
	mux.HandleFunc("GET /library", s.handleLibraryRedirect)
	mux.HandleFunc("GET /_desktop/this-machine", s.handleDesktopThisMachine)
	mux.HandleFunc("POST /flags/dismiss", s.handleFlagDismiss)
	mux.HandleFunc("POST /flags/restore", s.handleFlagRestore)
	mux.HandleFunc("POST /preview/markdown", s.handlePreviewMarkdown)
	mux.HandleFunc("GET /releases", s.handleReleasesMoved)
	mux.HandleFunc("POST /delegation/start", s.handleDelegationStart)
	mux.HandleFunc("POST /delegation/finish", s.handleDelegationFinish)
	mux.HandleFunc("POST /delegation/revoke", s.handleDelegationRevoke)
	mux.HandleFunc("POST /settings/sync/pause", s.handleDelegationRevoke)
	mux.HandleFunc("POST /send/start", s.handleSendStart)
	mux.HandleFunc("POST /send/finish", s.handleSendFinish)
	mux.HandleFunc("POST /send/review", s.handleSendReviewBuild)
	mux.HandleFunc("GET /send/review/{id}", s.handleSendReviewPage)
	mux.HandleFunc("GET /send/check", s.handleSendCheckPage)

	// Skills, Tidy, Updates, GitHub discovery, Import
	mux.HandleFunc("GET /skills", s.handleSkillsPage)
	mux.HandleFunc("GET /skills/new", s.handleSkillNewForm)
	mux.HandleFunc("POST /skills/new", s.handleSkillNewSave)
	mux.HandleFunc("GET /skills/add-github", s.handleAddGitHubForm)
	mux.HandleFunc("POST /skills/add-github/discover", s.handleAddGitHubDiscover)
	mux.HandleFunc("POST /skills/add-github/install", s.handleAddGitHubInstall)
	mux.HandleFunc("GET /skills/confirm", s.handleSkillsConfirm)
	mux.HandleFunc("POST /skills/bulk", s.handleSkillsBulk)
	mux.HandleFunc("GET /skills/tidy", s.handleTidyPage)
	mux.HandleFunc("POST /skills/tidy", s.handleTidyRun)
	mux.HandleFunc("GET /tidy", s.handleTidyPage)
	mux.HandleFunc("POST /tidy", s.handleTidyRun)
	mux.HandleFunc("GET /skills/updates", s.handleSkillUpdatesList)
	mux.HandleFunc("POST /skills/updates/check", s.handleSkillUpdatesCheck)
	mux.HandleFunc("GET /skills/updates/all", s.handleSkillUpdatesAllPage)
	mux.HandleFunc("POST /skills/updates/all", s.handleSkillUpdatesAllApply)
	mux.HandleFunc("POST /skills/updates/auto", s.handleSkillUpdatesAuto)
	mux.HandleFunc("GET /updates", s.handleSkillUpdatesList)
	mux.HandleFunc("GET /skills/{home}/{name}", s.handleSkillDetail)
	mux.HandleFunc("GET /skills/{home}/{name}/drawer", s.handleSkillDrawer)
	mux.HandleFunc("GET /skills/{home}/{name}/edit", s.handleEditSkillPage)
	mux.HandleFunc("POST /skills/{home}/{name}/edit", s.handleSaveSkillPage)
	mux.HandleFunc("POST /skills/{home}/{name}/duplicate", s.handleSkillDuplicate)
	mux.HandleFunc("POST /skills/{home}/{name}/agents", s.handleSkillAgents)
	mux.HandleFunc("POST /skills/{home}/{name}/machines", s.handleSkillMachines)
	mux.HandleFunc("POST /skills/{home}/{name}/use", s.handleSkillUse)
	mux.HandleFunc("GET /skills/{home}/{name}/files/{path...}", s.handleSkillFileView)
	mux.HandleFunc("GET /skills/{home}/{name}/edit/{path...}", s.handleSkillFileEditPage)
	mux.HandleFunc("POST /skills/{home}/{name}/edit/{path...}", s.handleSkillFileEditSave)
	mux.HandleFunc("GET /skills/{home}/{name}/add", s.handleSkillFileAddPage)
	mux.HandleFunc("GET /skills/{home}/{name}/rename/{path...}", s.handleSkillFileRenamePage)
	mux.HandleFunc("GET /skills/{home}/{name}/delete/{path...}", s.handleSkillFileDeletePage)
	mux.HandleFunc("POST /skills/{home}/{name}/files", s.handleSkillFilesChange)
	mux.HandleFunc("GET /skills/{home}/{name}/update", s.handleSkillUpdatePreview)
	mux.HandleFunc("POST /skills/{home}/{name}/update", s.handleSkillUpdateApply)

	// Import routes
	mux.HandleFunc("GET /import", s.handleImportOverview)
	mux.HandleFunc("POST /import/skill", s.handleImportSkill)
	mux.HandleFunc("POST /import/skill/theirs", s.handleImportSkillTheirs)
	mux.HandleFunc("POST /import/skills", s.handleImportAllSkills)
	mux.HandleFunc("POST /import/note", s.handleImportNote)
	mux.HandleFunc("POST /import/stray-note", s.handleImportStrayNote)
	mux.HandleFunc("POST /import/notes", s.handleImportAllNotes)
	mux.HandleFunc("POST /import/instructions", s.handleImportAllInstructions)
	mux.HandleFunc("POST /import/hook", s.handleImportHook)
	mux.HandleFunc("POST /import/remote-hook", s.handleImportRemoteHook)
	mux.HandleFunc("POST /import/hooks", s.handleImportAllHooks)
	mux.HandleFunc("POST /import/keep", s.handleImportKeep)
	mux.HandleFunc("GET /import/compare", s.handleImportCompare)
	mux.HandleFunc("GET /import/compare-copies", s.handleCompareCopies)
	mux.HandleFunc("POST /import/subagent", s.handleImportSubagent)
	mux.HandleFunc("POST /import/subagents", s.handleImportAllSubagents)
	mux.HandleFunc("POST /import/subagent/keep", s.handleImportSubagentKeep)
	mux.HandleFunc("GET /import/subagent/compare", s.handleImportSubagentCompare)

	// Instructions
	mux.HandleFunc("GET /instructions", s.handleInstructionsPage)
	mux.HandleFunc("POST /instructions/claude-agents-md", s.handleClaudeAgentsMD)
	mux.HandleFunc("GET /instructions/{scope}/{file}", s.handleInstructionDetail)
	mux.HandleFunc("GET /instructions/{scope}/{file}/edit", s.handleEditInstructionPage)
	mux.HandleFunc("POST /instructions/{scope}/{file}/edit", s.handleSaveInstructionPage)
	mux.HandleFunc("POST /instructions/{scope}/{file}/agents", s.handleInstructionAgents)
	mux.HandleFunc("GET /instructions/{scope}/{file}/{action}", s.handleInstructionConfirm)
	mux.HandleFunc("POST /instructions/{scope}/{file}/{action}", s.handleInstructionAction)

	// Memory & Proposals
	mux.HandleFunc("GET /memory", s.handleMemoryPage)
	mux.HandleFunc("POST /memory/dream", s.handleSaveDreamMemory)
	mux.HandleFunc("GET /memory/confirm", s.handleMemoryConfirm)
	mux.HandleFunc("POST /memory/bulk", s.handleMemoryBulk)
	mux.HandleFunc("GET /memory/{name}", s.handleMemoryDetail)
	mux.HandleFunc("GET /memory/{name}/edit", s.handleEditMemoryPage)
	mux.HandleFunc("POST /memory/{name}/edit", s.handleSaveMemoryPage)
	mux.HandleFunc("POST /memory/{name}/duplicate", s.handleMemoryDuplicate)
	mux.HandleFunc("POST /memory/{name}/delete", s.handleMemoryDelete)
	mux.HandleFunc("GET /proposals", s.handleProposalsPage)
	mux.HandleFunc("GET /from-machines", s.handleProposalsPage)
	mux.HandleFunc("POST /proposals/{id}/approve", s.handleProposalApprove)
	mux.HandleFunc("POST /proposals/{id}/decline", s.handleProposalDecline)
	mux.HandleFunc("GET /edit/{rest...}", s.handleEditRedirect)

	// Hooks & Subagents
	mux.HandleFunc("GET /hooks", s.handleHooksPage)
	mux.HandleFunc("GET /hooks/new", s.handleHookNewForm)
	mux.HandleFunc("POST /hooks/new", s.handleHookCreate)
	mux.HandleFunc("POST /hooks/new/import", s.handleHookImportSnippet)
	mux.HandleFunc("GET /hooks/{scope}/{name}/edit", s.handleHookEditForm)
	mux.HandleFunc("POST /hooks/{scope}/{name}/edit", s.handleHookSave)
	mux.HandleFunc("POST /hooks/{scope}/{name}/enabled", s.handleHookSetEnabled)
	mux.HandleFunc("POST /hooks/{scope}/{name}/delete", s.handleHookDelete)
	mux.HandleFunc("POST /hooks/{scope}/{name}/script", s.handleHookRepairScript)
	mux.HandleFunc("POST /hooks/{scope}/{name}/machine", s.handleHookRepairMachine)

	mux.HandleFunc("GET /subagents", s.handleSubagentsPage)
	mux.HandleFunc("GET /subagents/new", s.handleSubagentNewForm)
	mux.HandleFunc("POST /subagents/new", s.handleSubagentCreate)
	mux.HandleFunc("GET /subagents/{name}", s.handleSubagentDetail)
	mux.HandleFunc("GET /subagents/{name}/edit", s.handleSubagentEditForm)
	mux.HandleFunc("POST /subagents/{name}/edit", s.handleSubagentSave)
	mux.HandleFunc("POST /subagents/{name}/delete", s.handleSubagentDelete)
	mux.HandleFunc("POST /settings/subagents", s.handleSettingsSubagents)

	// MCP UI, Keys & Gateway UI
	mux.HandleFunc("GET /mcp/new", s.handleMCPNewForm)
	mux.HandleFunc("GET /mcp/activity", s.handleMCPActivityPage)
	mux.HandleFunc("POST /mcp/save", s.handleMCPSave)
	mux.HandleFunc("POST /mcp/bring-in", s.handleMCPBringIn)
	mux.HandleFunc("POST /mcp/keys", s.handleMCPKeySet)
	mux.HandleFunc("GET /mcp/{a}/{b}", s.handleMCPTwoSegGet)
	mux.HandleFunc("POST /mcp/{a}/{b}", s.handleMCPTwoSegPost)
	mux.HandleFunc("GET /mcp/{a}/{b}/{c}", s.handleMCPThreeSegGet)
	mux.HandleFunc("POST /mcp/{a}/{b}/{c}", s.handleMCPThreeSegPost)

	// Artifacts pages, browser upload, sandboxed previews (/a/*), and hub-local share fallback (/s/*)
	mux.HandleFunc("GET /artifacts", s.handleArtifactsPage)
	mux.HandleFunc("GET /artifacts/domains", s.handleArtifactsDomainsPage)
	mux.HandleFunc("POST /artifacts/domains", s.handleArtifactsDomainAdd)
	mux.HandleFunc("POST /artifacts/domains/check", s.handleArtifactsDomainCheck)
	mux.HandleFunc("POST /artifacts/domains/attach", s.handleArtifactsDomainAttach)
	mux.HandleFunc("POST /artifacts/domains/remove", s.handleArtifactsDomainRemove)
	mux.HandleFunc("POST /artifacts/domains/{name}/check", s.handleArtifactsDomainCheck)
	mux.HandleFunc("POST /artifacts/domains/{name}/remove", s.handleArtifactsDomainRemove)
	mux.HandleFunc("POST /artifacts/upload", s.handleArtifactsUpload)
	mux.HandleFunc("POST /artifacts/upload/start", s.handleArtifactsUploadStart)
	mux.HandleFunc("PUT /artifacts/upload/blob/{sha}", s.handleArtifactsUploadBlob)
	mux.HandleFunc("POST /artifacts/upload/finish", s.handleArtifactsUploadFinish)
	mux.HandleFunc("POST /artifacts/upload/zip", s.handleArtifactsUploadZip)
	mux.HandleFunc("GET /artifacts/{slug}", s.handleArtifactDetailPage)
	mux.HandleFunc("GET /artifacts/{slug}/export", s.handleArtifactExport)
	mux.HandleFunc("GET /artifacts/{slug}/export.zip", s.handleArtifactExport)
	mux.HandleFunc("POST /artifacts/{slug}/visibility", s.handleArtifactVisibility)
	mux.HandleFunc("POST /artifacts/{slug}/promote", s.handleArtifactPromote)
	mux.HandleFunc("POST /artifacts/{slug}/comments", s.handleArtifactCommentAdd)
	mux.HandleFunc("POST /artifacts/{slug}/comments/{id}/resolve", s.handleArtifactCommentResolve)
	mux.HandleFunc("POST /artifacts/{slug}/shares", s.handleArtifactShareCreate)
	mux.HandleFunc("POST /artifacts/{slug}/shares/{id}/revoke", s.handleArtifactShareRevoke)
	mux.HandleFunc("POST /artifacts/{slug}/delete", s.handleArtifactDelete)
	mux.HandleFunc("POST /artifacts/{slug}/restore", s.handleArtifactRestore)
	mux.HandleFunc("POST /settings/artifacts", s.handleSettingsArtifacts)
	mux.HandleFunc("POST /settings/artifacts/public", s.handleSettingsArtifactsPublic)
	mux.HandleFunc("GET /a/{site}", s.handleArtifactPreviewRoot)
	mux.HandleFunc("HEAD /a/{site}", s.handleArtifactPreviewRoot)
	mux.HandleFunc("GET /a/{site}/{rest...}", s.handleArtifactPreviewPath)
	mux.HandleFunc("HEAD /a/{site}/{rest...}", s.handleArtifactPreviewPath)
	mux.HandleFunc("GET /s/{token}", s.handleShareOnHubNotFound)
	mux.HandleFunc("GET /s/{token}/{rest...}", s.handleShareOnHubNotFound)

	// Board, Cookies, Machines, Settings
	mux.HandleFunc("GET /board", s.handleBoardPage)
	mux.HandleFunc("POST /board/action", s.handleBoardAction)

	mux.HandleFunc("GET /cookies", s.handleCookiesPage)
	mux.HandleFunc("GET /cookies/d/{domain}/drawer", s.handleCookieDrawer)
	mux.HandleFunc("GET /browser-signins/d/{domain}/drawer", s.handleCookieDrawer)
	mux.HandleFunc("POST /settings/cookies", s.handleCookiesToggle)
	mux.HandleFunc("POST /settings/browser-signins", s.handleCookiesToggle)
	mux.HandleFunc("POST /cookies/keep", s.handleCookiesKeep)
	mux.HandleFunc("POST /browser-signins/keep", s.handleCookiesKeep)
	mux.HandleFunc("POST /cookies/remove", s.handleCookiesRemove)
	mux.HandleFunc("POST /browser-signins/remove", s.handleCookiesRemove)
	mux.HandleFunc("POST /cookies/revoke", s.handleCookiesRevoke)
	mux.HandleFunc("POST /browser-signins/revoke", s.handleCookiesRevoke)
	mux.HandleFunc("POST /cookies/revoke-all", s.handleCookiesRevokeAll)
	mux.HandleFunc("POST /browser-signins/revoke-all", s.handleCookiesRevokeAll)
	mux.HandleFunc("POST /cookies/policy", s.handleCookiesPolicy)
	mux.HandleFunc("POST /browser-signins/policy", s.handleCookiesPolicy)
	mux.HandleFunc("POST /cookies/machines/{id}/role", s.handleCookiesRole)
	mux.HandleFunc("POST /browser-signins/machines/{id}/role", s.handleCookiesRole)

	mux.HandleFunc("GET /machines", s.handleMachinesPage)
	mux.HandleFunc("GET /machines/list", s.handleMachinesListFragment)
	mux.HandleFunc("POST /machines/pair", s.handleMachinesPairCode)
	mux.HandleFunc("POST /machines/forget", s.handleMachinesForget)
	mux.HandleFunc("POST /machines/{id}/remove", s.handleMachineUnpair)
	mux.HandleFunc("POST /machines/{id}/gateway/revoke", s.handleMachineGatewayRevoke)

	// Persistent Agent Workspaces (Phase 1C + Phase 2 Flows 1A, 1B, 2, 3)
	mux.HandleFunc("GET /agents", s.handleAgentsPage)
	mux.HandleFunc("POST /agents/connect", s.handleAgentConnect)
	mux.HandleFunc("POST /agents/import-discovered", s.handleAgentsImportDiscovered)
	mux.HandleFunc("GET /agents/import-discovered", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Allow", http.MethodPost)
		s.writeForbiddenOrJSON(w, r, http.StatusMethodNotAllowed, "Use POST to import discovered agents.")
	})
	mux.HandleFunc("POST /agents/signin/probe", s.handleAgentsSignInProbe)
	mux.HandleFunc("GET /agents/signin/probe", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Allow", http.MethodPost)
		s.writeForbiddenOrJSON(w, r, http.StatusMethodNotAllowed, "Use POST to probe a remote agent platform.")
	})
	mux.HandleFunc("POST /agents/signin/import", s.handleAgentsSignInImport)
	mux.HandleFunc("GET /agents/signin/import", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Allow", http.MethodPost)
		s.writeForbiddenOrJSON(w, r, http.StatusMethodNotAllowed, "Use POST to import remote agents.")
	})
	mux.HandleFunc("GET /agents/{slug}", s.handleAgentDetail)
	mux.HandleFunc("GET /agents/{slug}/avatar", s.handleAgentAvatar)
	mux.HandleFunc("HEAD /agents/{slug}/avatar", s.handleAgentAvatar)
	mux.HandleFunc("GET /agents/{slug}/bundle.zip", s.handleAgentBundleZip)
	mux.HandleFunc("GET /agents/{slug}/migrate", func(w http.ResponseWriter, r *http.Request) {
		slug, err := kernel.NewSlug(strings.TrimSpace(r.PathValue("slug")))
		if err != nil {
			s.handleNotFound(w, r)
			return
		}
		http.Redirect(w, r, "/agents/"+string(slug)+"?migrate=1#migrate-agent", http.StatusSeeOther)
	})
	mux.HandleFunc("POST /agents/{slug}/migrate/preview", s.handleAgentMigratePreview)
	mux.HandleFunc("GET /agents/{slug}/migrate/preview", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Allow", http.MethodPost)
		s.writeForbiddenOrJSON(w, r, http.StatusMethodNotAllowed, "Use POST to preview an agent migration.")
	})
	mux.HandleFunc("POST /agents/{slug}/migrate", s.handleAgentMigrateExecute)
	mux.HandleFunc("POST /agents/{slug}/migrate/undo", s.handleAgentMigrateUndo)
	mux.HandleFunc("GET /agents/{slug}/migrate/undo", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Allow", http.MethodPost)
		s.writeForbiddenOrJSON(w, r, http.StatusMethodNotAllowed, "Use POST to undo an agent migration.")
	})
	mux.HandleFunc("POST /agents/{slug}/mode", s.handleAgentMode)
	mux.HandleFunc("GET /agents/{slug}/mode", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Allow", http.MethodPost)
		s.writeForbiddenOrJSON(w, r, http.StatusMethodNotAllowed, "Use POST to update agent sync mode.")
	})
	mux.HandleFunc("POST /agents/{slug}/skills", s.handleAgentSkills)
	mux.HandleFunc("GET /agents/{slug}/skills", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Allow", http.MethodPost)
		s.writeForbiddenOrJSON(w, r, http.StatusMethodNotAllowed, "Use POST to update agent workspace skills.")
	})
	mux.HandleFunc("POST /agents/{slug}/conflicts/resolve", s.handleAgentConflictResolve)
	mux.HandleFunc("GET /agents/{slug}/conflicts/resolve", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Allow", http.MethodPost)
		s.writeForbiddenOrJSON(w, r, http.StatusMethodNotAllowed, "Use POST to resolve agent sync conflicts.")
	})
	mux.HandleFunc("POST /agents/{slug}/push/preview", s.handleAgentPushPreview)
	mux.HandleFunc("GET /agents/{slug}/push/preview", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Allow", http.MethodPost)
		s.writeForbiddenOrJSON(w, r, http.StatusMethodNotAllowed, "Use POST to preview an agent push.")
	})
	mux.HandleFunc("POST /agents/{slug}/push", s.handleAgentPushExecute)
	mux.HandleFunc("GET /agents/{slug}/push", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Allow", http.MethodPost)
		s.writeForbiddenOrJSON(w, r, http.StatusMethodNotAllowed, "Use POST to execute an agent push.")
	})
	mux.HandleFunc("POST /agents/{slug}/remove", s.handleAgentRemove)
	mux.HandleFunc("GET /agents/{slug}/remove", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Allow", http.MethodPost)
		s.writeForbiddenOrJSON(w, r, http.StatusMethodNotAllowed, "Use POST to disconnect an agent workspace.")
	})

	// Routines & Scheduled Tasks (Phase 1D — Read-only backup & visibility)
	mux.HandleFunc("GET /routines", s.handleRoutinesPage)
	mux.HandleFunc("POST /routines/settings", s.handleRoutinesSettings)
	mux.HandleFunc("GET /routines/settings", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Allow", http.MethodPost)
		s.writeForbiddenOrJSON(w, r, http.StatusMethodNotAllowed, "Use POST to update routine backup settings.")
	})
	mux.HandleFunc("GET /routines/{slug}", s.handleRoutineDetail)
	mux.HandleFunc("POST /routines/{slug}/remove", s.handleRoutineRemove)
	mux.HandleFunc("GET /routines/{slug}/remove", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Allow", http.MethodPost)
		s.writeForbiddenOrJSON(w, r, http.StatusMethodNotAllowed, "Use POST to remove a routine backup.")
	})

	mux.HandleFunc("GET /settings", s.handleSettingsPage)
	mux.HandleFunc("POST /settings", s.handleSettingsSave)
	mux.HandleFunc("POST /settings/dream", s.handleSaveDreamSettings)
	mux.HandleFunc("POST /settings/signout-everywhere", s.handleSignOutEverywhere)
	mux.HandleFunc("POST /settings/passkey-window", s.handleSavePasskeyWindow)
	mux.HandleFunc("POST /settings/passkey-lock", s.handleLockPasskeyVerification)
	mux.HandleFunc("POST /settings/keys/{id}/remove", s.handleRemoveKey)
	mux.HandleFunc("POST /settings/tokens", s.handleCreateToken)
	mux.HandleFunc("POST /settings/tokens/{id}/remove", s.handleRemoveToken)
	mux.HandleFunc("POST /settings/connected-apps/{id}/revoke", s.handleRevokeConnectedApp)
}

// ---------------------------------------------------------------- Middleware

type securityOverride struct {
	artifactPassthrough bool
	framesSelf          bool
	formActionOrigin    string
	immutable           bool
	csp                 string
	cacheControl        string
}

type secRespWriter struct {
	http.ResponseWriter
	emitHSTS    bool
	isStatic    bool
	override    securityOverride
	wroteHeader bool
}

func (w *secRespWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

func (w *secRespWriter) SetArtifactPassthrough() {
	w.override.artifactPassthrough = true
}

func (w *secRespWriter) Flush() {
	if !w.wroteHeader {
		w.applyHeaders()
	}
	if fl, ok := w.ResponseWriter.(http.Flusher); ok {
		fl.Flush()
	}
}

func (w *secRespWriter) applyHeaders() {
	if w.wroteHeader {
		return
	}
	w.wroteHeader = true
	webauth.ApplySecurityHeaders(w.Header(), webauth.SecurityHeadersOptions{
		EmitHSTS:            w.emitHSTS,
		FramesSelf:          w.override.framesSelf,
		FormActionOrigin:    w.override.formActionOrigin,
		Immutable:           w.isStatic || w.override.immutable || w.override.cacheControl != "",
		ArtifactPassthrough: w.override.artifactPassthrough,
	})
	if !w.override.artifactPassthrough {
		if w.override.csp != "" {
			w.Header().Set("Content-Security-Policy", w.override.csp)
		}
		if w.override.cacheControl != "" {
			w.Header().Set("Cache-Control", w.override.cacheControl)
		}
	}
}

func (w *secRespWriter) WriteHeader(code int) {
	w.applyHeaders()
	w.ResponseWriter.WriteHeader(code)
}

func (w *secRespWriter) Write(p []byte) (int, error) {
	w.applyHeaders()
	return w.ResponseWriter.Write(p)
}

func unwrapSecWriter(w http.ResponseWriter) *secRespWriter {
	for range 32 {
		if w == nil {
			return nil
		}
		if sw, ok := w.(*secRespWriter); ok {
			return sw
		}
		u, ok := w.(interface{ Unwrap() http.ResponseWriter })
		if !ok {
			return nil
		}
		w = u.Unwrap()
	}
	return nil
}

func markArtifactPassthrough(w http.ResponseWriter) {
	if sw := unwrapSecWriter(w); sw != nil {
		sw.override.artifactPassthrough = true
	}
}

func markFramesSelf(w http.ResponseWriter) {
	if sw := unwrapSecWriter(w); sw != nil {
		sw.override.framesSelf = true
	}
}

func markFormActionOrigin(w http.ResponseWriter, origin string) {
	if sw := unwrapSecWriter(w); sw != nil {
		sw.override.formActionOrigin = origin
	}
}

func markCustomCSP(w http.ResponseWriter, csp string) {
	if sw := unwrapSecWriter(w); sw != nil {
		sw.override.csp = csp
	}
}

func markCustomCacheControl(w http.ResponseWriter, cacheControl string) {
	if sw := unwrapSecWriter(w); sw != nil {
		sw.override.cacheControl = cacheControl
	}
}

func (s *Server) securityHeadersMiddleware(emitHSTS bool) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			isStatic := strings.HasPrefix(r.URL.Path, "/static/") ||
				r.URL.Path == "/sw.js" ||
				r.URL.Path == "/manifest.webmanifest"
			sw := &secRespWriter{
				ResponseWriter: w,
				emitHSTS:       emitHSTS,
				isStatic:       isStatic,
			}
			next.ServeHTTP(sw, r)
			if !sw.wroteHeader {
				sw.applyHeaders()
			}
		})
	}
}

func passkeyOnlyExempt(method, path string) bool {
	if strings.Contains(path, "..") {
		return false
	}
	readOnly := method == http.MethodGet || method == http.MethodHead
	if readOnly && (strings.HasPrefix(path, "/static/") || path == "/sw.js" || path == "/favicon.ico" || path == "/manifest.webmanifest") {
		return true
	}
	if path == "/signin" || strings.HasPrefix(path, "/setup/") || strings.HasPrefix(path, "/auth/") {
		return true
	}
	if strings.HasPrefix(path, "/api/") || strings.HasPrefix(path, "/gateway/") {
		return true
	}
	if readOnly && (path == "/install" || path == "/install.sh" || strings.HasPrefix(path, "/install/")) {
		return true
	}
	if readOnly && strings.HasPrefix(path, "/a/~") {
		return true
	}
	return false
}

func hasPathTraversal(r *http.Request) bool {
	check := func(p string) bool {
		low := strings.ToLower(p)
		if strings.Contains(low, "%2e%2e") || strings.Contains(low, "%2e.") || strings.Contains(low, ".%2e") {
			return true
		}
		for _, seg := range strings.Split(low, "/") {
			if seg == ".." {
				return true
			}
			if decoded, err := url.PathUnescape(seg); err == nil && decoded == ".." {
				return true
			}
		}
		return false
	}
	return check(r.URL.Path) || (r.URL.RawPath != "" && check(r.URL.RawPath))
}

func (s *Server) requireLoginMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hasPathTraversal(r) {
			writePlain(w, http.StatusNotFound, "Not in the mixtape.\n")
			return
		}
		// Strip untrusted client-supplied live-refresh marker before deciding.
		r.Header.Del(webauth.AllowLiveRefreshHeader)
		if r.Method == http.MethodGet && webauth.AllowLiveRefresh(r.URL.Path) {
			r.Header.Set(webauth.AllowLiveRefreshHeader, "1")
		}
		if hubapi.IsPublicOAuthEndpoint(r.Method, r.URL.Path, r.Header) {
			next.ServeHTTP(w, r)
			return
		}
		switch s.access.Mode {
		case hubapi.AccessModeTailscale:
			allowed, err := s.access.AllowsTailscale(r)
			if err != nil {
				var notTS *tailscale.NotTailscaledError
				if errors.As(err, &notTS) {
					if notTS.HasUID {
						fmt.Fprintf(os.Stderr, "refused a request from user id %d: only tailscaled (user id %d) can say who a request is from\n", notTS.UID, s.access.Serve.UID())
					}
					writePlain(w, http.StatusForbidden, "Mixtape answers only requests that come through tailscale serve.\n")
					return
				}
				writePlain(w, http.StatusForbidden, "Mixtape is open only to its owner's Tailscale login.\n")
				return
			}
			if !allowed {
				writePlain(w, http.StatusForbidden, "Mixtape is open only to its owner's Tailscale login.\n")
				return
			}
			next.ServeHTTP(w, r)
		case hubapi.AccessModePasskeyOnly:
			if passkeyOnlyExempt(r.Method, r.URL.Path) {
				next.ServeHTTP(w, r)
				return
			}
			signedIn := s.state != nil && s.state.Writer != nil && s.state.Writer.Auth != nil
			if signedIn {
				_, signedIn = s.state.Writer.Auth.Session(r.Header)
			}
			if signedIn {
				next.ServeHTTP(w, r)
				return
			}
			if (r.Method == http.MethodGet || r.Method == http.MethodHead) &&
				r.URL.Path != "/ui/events" &&
				!strings.HasPrefix(r.URL.Path, "/updates/") {
				http.Redirect(w, r, webauth.SignInHref(r.URL.RequestURI()), http.StatusSeeOther) // #nosec G710 -- SignInHref emits a validated relative /signin?next= path
				return
			}
			writePlain(w, http.StatusUnauthorized, "Sign in with a passkey first.\n")
		default:
			writePlain(w, http.StatusForbidden, "Unsupported access mode.\n")
		}
	})
}

// ---------------------------------------------------------------- Common Handlers

func (s *Server) handleManifest(w http.ResponseWriter, r *http.Request) {
	rClone := r.Clone(r.Context())
	rClone.URL.Path = "/static/manifest.webmanifest"
	webviews.ServeStatic(w, rClone)
}

func (s *Server) handleNotFound(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet && acceptsHTML(r.Header) && !strings.HasPrefix(r.URL.Path, "/api/") && !strings.HasPrefix(r.URL.Path, "/gateway/") {
		var page webviews.Page
		if s.state != nil {
			if frame, err := s.state.Frame(); err == nil {
				page = s.buildFramePage(r.Header, "", "Not found", frame)
			}
		}
		if page.Title == "" {
			page.Title = "Not found"
		}
		s.renderPageStatus(w, http.StatusNotFound, "not_found.html", webviews.NotFoundPage{Page: page})
		return
	}
	writePlain(w, http.StatusNotFound, "Not in the mixtape.\n")
}

// ---------------------------------------------------------------- Rendering & Response Helpers

func (s *Server) frameOrEmpty() hubapi.Frame {
	if s.state == nil {
		return hubapi.Frame{}
	}
	frame, err := s.state.Frame()
	if err != nil {
		return hubapi.Frame{}
	}
	return frame
}

func (s *Server) renderPage(w http.ResponseWriter, name string, data any) {
	s.renderPageStatus(w, http.StatusOK, name, data)
}

func (s *Server) renderPageStatus(w http.ResponseWriter, status int, name string, data any) {
	var buf bytes.Buffer
	if err := webviews.DefaultEngine().RenderPage(&buf, name, data); err != nil {
		writePlain(w, http.StatusInternalServerError, "Something went wrong.\n")
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	ignoreErr(writeAll(w, buf.Bytes()))
}

func (s *Server) renderPartial(w http.ResponseWriter, name string, data any) {
	var buf bytes.Buffer
	if err := webviews.DefaultEngine().RenderPartial(&buf, name, data); err != nil {
		writePlain(w, http.StatusInternalServerError, "Something went wrong.\n")
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	ignoreErr(writeAll(w, buf.Bytes()))
}

func writePlain(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(status)
	ignoreErr(writeAll(w, []byte(msg)))
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	raw, err := json.Marshal(payload)
	if err != nil {
		writePlain(w, http.StatusInternalServerError, "Failed to encode response.\n")
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	ignoreErr(writeAll(w, raw))
}

func writeJSONNoCompress(w http.ResponseWriter, status int, payload any) {
	webauth.MarkNoCompress(w)
	writeJSON(w, status, payload)
}

func writeJSONError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

func writeAll(w io.Writer, b []byte) error {
	_, err := w.Write(b)
	return err
}

func ignoreErr(err error) {
	_ = err
}

func acceptsHTML(h http.Header) bool {
	for _, v := range h.Values("Accept") {
		if strings.Contains(strings.ToLower(v), "text/html") {
			return true
		}
	}
	return false
}

func wantsJSON(h http.Header) bool {
	for _, v := range h.Values("Accept") {
		if strings.Contains(strings.ToLower(v), "application/json") {
			return true
		}
	}
	return false
}

func csrfHeader(h http.Header) string {
	return strings.TrimSpace(h.Get("X-Mixtape-CSRF"))
}

func readBoundedForm(r *http.Request, limit int64) (url.Values, error) {
	if limit <= 0 {
		limit = maxFormBodyBytes
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(raw)) > limit {
		return nil, errors.New("request body too large")
	}
	return url.ParseQuery(string(raw))
}

func decodeBoundedJSON(r *http.Request, limit int64, dst any) error {
	if limit <= 0 {
		limit = maxSmallJSONBytes
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, limit+1))
	if err != nil {
		return err
	}
	if int64(len(raw)) > limit {
		return errors.New("request body too large")
	}
	return json.Unmarshal(raw, dst)
}

// requireOwnerPage enforces that the hub is writable (else 404) and the
// browser has a live passkey session (else 303 redirect to /signin?next=...).
// Matches Rust's edit::require_session / writer() on owner-only HTML pages.
func (s *Server) requireOwnerPage(w http.ResponseWriter, r *http.Request) (string, bool) {
	if s.state == nil || s.state.Writer == nil {
		writePlain(w, http.StatusNotFound, "This hub is read-only.\n")
		return "", false
	}
	sessKey, ok := s.state.Writer.Auth.SessionKey(r.Header)
	if !ok {
		http.Redirect(w, r, webauth.SignInHref(r.URL.RequestURI()), http.StatusSeeOther) // #nosec G710 -- SignInHref returns validated relative path
		return "", false
	}
	return sessKey, true
}

// requireOwnerForm parses a bounded form body and verifies the hub is writable,
// the browser holds a live passkey session, Origin/Referer matches, and the
// masked CSRF token matches (from form field "csrf" or X-Mixtape-CSRF header).
func (s *Server) requireOwnerForm(w http.ResponseWriter, r *http.Request) (url.Values, string, bool) {
	if s.state == nil || s.state.Writer == nil {
		s.writeForbiddenOrJSON(w, r, http.StatusNotFound, "This hub is read-only.")
		return nil, "", false
	}
	form, err := readBoundedForm(r, maxFormBodyBytes)
	if err != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, "Invalid form submission.")
		return nil, "", false
	}
	csrf := form.Get("csrf")
	if csrf == "" {
		csrf = csrfHeader(r.Header)
	}
	sessKey, _, ok := s.state.Writer.Auth.ValidateSessionAndCSRF(r.Header, s.state.Writer.Origin, csrf)
	if !ok {
		s.writeForbiddenOrJSON(w, r, http.StatusForbidden, "Your session ended. Sign in again; nothing changed.")
		return nil, "", false
	}
	return form, sessKey, true
}

func (s *Server) requireOwnerEditForm(w http.ResponseWriter, r *http.Request) (url.Values, string, bool) {
	if s.state == nil || s.state.Writer == nil {
		s.writeForbiddenOrJSON(w, r, http.StatusNotFound, "This hub is read-only.")
		return nil, "", false
	}
	form, err := readBoundedForm(r, maxFormBodyBytes)
	if err != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, "Invalid form submission.")
		return nil, "", false
	}
	csrf := form.Get("csrf")
	if csrf == "" {
		csrf = csrfHeader(r.Header)
	}
	sessKey, _, ok := s.state.Writer.Auth.ValidateSessionAndCSRF(r.Header, s.state.Writer.Origin, csrf)
	if !ok {
		s.writeForbiddenOrJSON(w, r, http.StatusForbidden, "Sign in again; your text wasn't saved.")
		return nil, "", false
	}
	return form, sessKey, true
}

func (s *Server) requireOwnerHeader(w http.ResponseWriter, r *http.Request) (string, bool) {
	if s.state == nil || s.state.Writer == nil {
		s.writeForbiddenOrJSON(w, r, http.StatusNotFound, "This hub is read-only.")
		return "", false
	}
	sessKey, _, ok := s.state.Writer.Auth.ValidateSessionAndCSRF(r.Header, s.state.Writer.Origin, csrfHeader(r.Header))
	if !ok {
		s.writeForbiddenOrJSON(w, r, http.StatusForbidden, "Your session ended. Sign in again; nothing changed.")
		return "", false
	}
	return sessKey, true
}

func (s *Server) writeForbiddenOrJSON(w http.ResponseWriter, r *http.Request, status int, msg string) {
	if wantsJSON(r.Header) {
		writeJSONError(w, status, msg)
		return
	}
	writePlain(w, status, msg+"\n")
}

// finishEditSave responds to a saved file edit with ?saved=<sha>[&sent=1] or
// ?flash=unchanged, matching Rust's edit::save_file semantics (returning Done JSON
// for fetch/Accept: application/json so passkey.js navigates instead of double-posting).
func (s *Server) finishEditSave(w http.ResponseWriter, r *http.Request, baseURL, sha string, repoKind catalog.RepoKind) {
	if sha == "" {
		target := baseURL + "?flash=unchanged"
		if wantsJSON(r.Header) {
			writeJSON(w, http.StatusOK, hubapi.NewDone(target, false, nil))
			return
		}
		http.Redirect(w, r, target, http.StatusSeeOther) // #nosec G710 -- baseURL is an internal relative route
		return
	}
	sent := false
	if s.state != nil && s.state.Writer != nil {
		if _, isKnowledge := repoKind.(catalog.RepoKnowledge); isKnowledge && s.state.Writer.Delegation.IsActive(nowUnix()) {
			sent = true
		}
		hubapi.NudgeSync(s.state)
	}
	target := baseURL + "?saved=" + url.QueryEscape(sha)
	if sent {
		target += "&sent=1"
	} else if _, isPublic := repoKind.(catalog.RepoPublicSkills); isPublic {
		target += "&public=1"
	}
	if wantsJSON(r.Header) {
		writeJSON(w, http.StatusOK, hubapi.NewDone(target, sent, nil))
		return
	}
	http.Redirect(w, r, target, http.StatusSeeOther) // #nosec G710 -- baseURL is an internal relative route
}

func editFlashFromQuery(q url.Values) string {
	if q.Get("flash") == "unchanged" {
		return "Nothing changed, so nothing was committed."
	}
	if sha := q.Get("saved"); sha != "" {
		if q.Get("public") == "1" {
			return "Saved. Public skills reach your machines after you push them"
		}
		if q.Get("sent") == "1" {
			return "Saved"
		}
		short := sha
		if len(short) > 10 {
			short = short[:10]
		}
		return "Saved and committed as " + short + "."
	}
	if q.Get("sent") == "1" {
		return "Saved"
	}
	return ""
}

func (s *Server) editorNoteForRepo(repoKind catalog.RepoKind, syncOn bool) string {
	switch k := repoKind.(type) {
	case catalog.RepoKnowledge:
		if syncOn {
			return "Saving commits to the knowledge repo and syncs it to your machines."
		}
		return "Saving commits to the knowledge repo."
	case catalog.RepoPublicSkills:
		if syncOn {
			return "Saving commits to the public skills repo and syncs it to your machines. Mixtape never pushes it."
		}
		return "Saving commits to the public skills repo. Mixtape never pushes it."
	case catalog.RepoProject:
		if s.state != nil && s.state.Writer != nil && s.state.Writer.Settings().PushAfterSave {
			return fmt.Sprintf("Saving commits to %s's main branch and pushes it, which may deploy it.", k.Slug.String())
		}
		return fmt.Sprintf("Saving commits to %s's main branch.", k.Slug.String())
	default:
		return ""
	}
}

func appendSentParam(next string) string {
	path, frag, hasFrag := strings.Cut(next, "#")
	sep := "?"
	if strings.Contains(path, "?") {
		sep = "&"
	}
	out := path + sep + "sent=1"
	if hasFrag {
		out += "#" + frag
	}
	return out
}

// finishSave responds to a completed mutation, nudging background sync and
// returning optimistic JSON (with requested fragments via webviews.RenderFragments)
// or a 303 redirect to next.
func (s *Server) finishSave(w http.ResponseWriter, r *http.Request, next string) {
	safeNext := webauth.SafeNext(next)
	sent := false
	if s.state != nil && s.state.Writer != nil {
		sent = s.state.Writer.Delegation.IsActive(nowUnix())
		hubapi.NudgeSync(s.state)
	}
	isLocal := strings.HasPrefix(safeNext, "/settings") ||
		strings.HasPrefix(safeNext, "/machines") ||
		strings.HasPrefix(safeNext, "/cookies") ||
		strings.HasPrefix(safeNext, "/board") ||
		strings.HasPrefix(safeNext, "/artifacts")
	if sent && !isLocal && !strings.Contains(safeNext, "sent=") {
		safeNext = appendSentParam(safeNext)
	}
	if wantsJSON(r.Header) {
		done := hubapi.NewDone(safeNext, sent && !isLocal, nil)
		// REV-180 Nit #3: Go net/http puts Host in r.Host rather than r.Header,
		// so propagate r.Host onto the header clone passed to RenderFragments.
		hdr := r.Header.Clone()
		if r.Host != "" && hdr.Get("Host") == "" {
			hdr.Set("Host", r.Host)
		}
		if frags, ok := webviews.RenderFragments(r.Context(), hdr, s.handler); ok && len(frags) > 0 {
			done.Fragments = frags
		}
		writeJSON(w, http.StatusOK, done)
		return
	}
	http.Redirect(w, r, safeNext, http.StatusSeeOther) // #nosec G710 -- safeNext validated via webauth.SafeNext
}

// ---------------------------------------------------------------- Page Frame & Navigation

func (s *Server) syncState() *webviews.SyncState {
	if s.state == nil || s.state.Writer == nil {
		return nil
	}
	w := s.state.Writer
	if !w.Signer.HasKeys() {
		return nil
	}
	now := nowUnix()
	var st webviews.SyncState
	switch {
	case w.Delegation.IsPaused():
		st = webviews.SyncStatePaused
	case !w.Delegation.IsActive(now):
		st = webviews.SyncStateOff
	default:
		busy, last := w.Sync.Activity()
		switch {
		case busy:
			st = webviews.SyncStateSyncing
		case last != nil && (last.Status == hubapi.AutoReleaseFailed || last.Status == hubapi.AutoReleaseNeedsPasskey):
			st = webviews.SyncStateHeld
		default:
			st = webviews.SyncStateSynced
		}
	}
	return &st
}

func (s *Server) buildNav(section, scope string) []webviews.NavItem {
	supportsAll := func(href string) bool {
		return href == "/skills" || href == "/instructions"
	}
	supportsAgent := func(href string) bool {
		return href == "/instructions" || href == "/memory"
	}
	carry := func(href string, scopedPage bool) string {
		if !scopedPage || scope == "" || scope == "global" || (scope == "all" && !supportsAll(href)) {
			return href
		}
		if strings.HasPrefix(scope, "agent:") && !supportsAgent(href) {
			return href
		}
		return href + "?scope=" + url.QueryEscape(scope)
	}
	var items []webviews.NavItem
	if s.state != nil && s.state.Board != nil {
		needs := 0
		for _, rep := range s.state.Board.ListReports() {
			needs += len(rep.WaitingOnYou)
		}
		items = append(items, webviews.NavItem{
			Stripe: webviews.Stripe("/board"),
			Icon:   webviews.SectionIcon("Board"),
			Label:  "Board",
			Href:   "/board",
			Active: section == "/board",
			Badge:  needs,
		})
	}
	items = append(items,
		webviews.NavItem{Stripe: webviews.Stripe("/skills"), Icon: webviews.SectionIcon("Skills"), Label: "Skills", Href: carry("/skills", true), Active: section == "/skills", Sep: len(items) > 0},
		webviews.NavItem{Stripe: webviews.Stripe("/instructions"), Icon: webviews.SectionIcon("Instructions"), Label: "Instructions", Href: carry("/instructions", true), Active: section == "/instructions"},
		webviews.NavItem{Stripe: webviews.Stripe("/memory"), Icon: webviews.SectionIcon("Memory"), Label: "Memory", Href: carry("/memory", true), Active: section == "/memory"},
		webviews.NavItem{Stripe: webviews.Stripe("/hooks"), Icon: webviews.SectionIcon("Hooks"), Label: "Hooks", Href: "/hooks", Active: section == "/hooks"},
		webviews.NavItem{Stripe: webviews.Stripe("/mcp"), Icon: webviews.SectionIcon("MCP"), Label: "MCP", Href: "/mcp", Active: section == "/mcp"},
	)
	if s.state != nil && s.state.SubagentsEnabled() {
		items = append(items, webviews.NavItem{
			Stripe: webviews.Stripe("/subagents"),
			Icon:   webviews.SectionIcon("Subagents"),
			Label:  "Subagents",
			Href:   "/subagents",
			Active: section == "/subagents",
		})
	}
	if s.state != nil && s.state.Writer != nil && s.state.Writer.Settings().Cookies && s.state.Cookies != nil {
		items = append(items, webviews.NavItem{
			Stripe: webviews.Stripe("/cookies"),
			Icon:   webviews.SectionIcon("Cookies"),
			Label:  "Cookies",
			Href:   "/cookies",
			Active: section == "/cookies",
		})
	}
	items = append(items, webviews.NavItem{
		Stripe: "",
		Icon:   webviews.SectionIcon("Machines"),
		Label:  "Machines",
		Href:   "/machines",
		Active: section == "/machines",
		Sep:    true,
	})
	agentsConnected := 0
	agentsDiscovered := 0
	if s.state != nil {
		if cat, err := s.state.Catalog(); err == nil && cat != nil {
			agentsConnected = len(cat.Workspaces)
		}
		agentsDiscovered = len(s.state.DiscoveredAgents())
	}
	agentsNav := webviews.NavItem{
		Stripe:        "",
		Icon:          webviews.SectionIcon("Agents"),
		Label:         "Agents",
		Href:          "/agents",
		Active:        section == "/agents",
		Badge:         agentsConnected,
		BadgeReady:    agentsDiscovered > 0,
		BadgeShowZero: agentsDiscovered > 0,
		BadgeMuted:    agentsDiscovered == 0,
	}
	if agentsDiscovered > 0 {
		agentsNav.BadgeAria = fmt.Sprintf("%d connected, %d ready to import", agentsConnected, agentsDiscovered)
		agentsNav.BadgeTitle = fmt.Sprintf("%d connected · %d ready to import", agentsConnected, agentsDiscovered)
	} else if agentsConnected > 0 {
		agentsNav.BadgeAria = fmt.Sprintf("%d connected", agentsConnected)
		agentsNav.BadgeTitle = fmt.Sprintf("%d connected", agentsConnected)
	}
	items = append(items, agentsNav)
	if s.state != nil && s.state.ArtifactsActive() != nil {
		items = append(items, webviews.NavItem{
			Stripe: "",
			Icon:   webviews.SectionIcon("Artifacts"),
			Label:  "Artifacts",
			Href:   "/artifacts",
			Active: section == "/artifacts",
		})
	}
	return items
}

func (s *Server) decoratePage(page *webviews.Page, h http.Header) {
	s.decoratePageWithCtx(page, context.Background(), h)
}

func (s *Server) decoratePageWithCtx(page *webviews.Page, ctx context.Context, h http.Header) {
	if s.state == nil {
		return
	}
	page.PasskeyOnly = s.state.PasskeyOnly
	hctx, hasHCtx := htmlCacheCtxFrom(ctx)
	if s.state.Writer != nil {
		page.CanSignIn = true
		if sess, ok := s.state.Writer.Auth.Session(h); ok {
			page.SignedIn = true
			if hasHCtx && hctx.useSentinel {
				page.CSRF = hctx.sentinel
			} else {
				page.CSRF = webauth.MaskCSRF(sess.CSRF.Expose())
			}
			if hasHCtx && hctx.hasPreTakenNotice {
				page.Notice = hctx.preTakenNotice
			} else if h.Get(webviews.FragmentInternalHeader) == "" {
				if notice, has := s.state.Writer.Auth.TakeNotice(h); has {
					page.Notice = notice
				}
			}
		}
		page.Sync = s.syncState()
	}
	if h.Get(webauth.AllowLiveRefreshHeader) == "1" && s.state.UIEvents != nil {
		gen := s.state.UIEvents.Current()
		page.UIGen = &gen
	}
}

func normalizeScope(section string, projects []catalog.ProjectView, workspaces []coreagents.WorkspaceView, raw string) string {
	return webviews.NormalizeScopeParam(section, projects, workspaces, raw)
}

func (s *Server) buildScopeChoices(section string, projects []catalog.ProjectView, workspaces []coreagents.WorkspaceView, activeScope string) ([]webviews.Choice, []webviews.ChoiceGroup) {
	return webviews.BuildScopeChoicesAndGroups(section, projects, workspaces, activeScope)
}

func (s *Server) buildMachineChoices(activeMachine string) []webviews.Choice {
	if s.state == nil {
		return nil
	}
	hub := s.state.HubName
	choices := []webviews.Choice{
		{Value: hub, Label: hub, Checked: activeMachine == "" || strings.EqualFold(activeMachine, hub)},
	}
	seen := map[string]struct{}{strings.ToLower(hub): {}}
	for _, m := range s.state.KnownMachines() {
		low := strings.ToLower(m)
		if _, ok := seen[low]; ok {
			continue
		}
		seen[low] = struct{}{}
		choices = append(choices, webviews.Choice{
			Value:    m,
			Label:    m,
			Checked:  false,
			Disabled: true,
		})
	}
	return choices
}

func (s *Server) buildPage(h http.Header, section, title string, snap *hubapi.Snapshot, scope string, showScope bool) webviews.Page {
	return s.buildPageWithCtx(context.Background(), h, section, title, snap, scope, showScope)
}

func (s *Server) buildPageForRequest(r *http.Request, section, title string, snap *hubapi.Snapshot, scope string, showScope bool) webviews.Page {
	return s.buildPageWithCtx(r.Context(), r.Header, section, title, snap, scope, showScope)
}

func (s *Server) buildPageWithCtx(ctx context.Context, h http.Header, section, title string, snap *hubapi.Snapshot, scope string, showScope bool) webviews.Page {
	var projects []catalog.ProjectView
	var workspaces []coreagents.WorkspaceView
	problems := 0
	if snap != nil {
		projects = snap.Projects
		if snap.Catalog != nil {
			problems = len(snap.Catalog.Problems)
			workspaces = snap.Catalog.Workspaces
		}
	}
	normScope := normalizeScope(section, projects, workspaces, scope)
	scopes, scopeGroups := s.buildScopeChoices(section, projects, workspaces, normScope)
	page := webviews.Page{
		Title:       title,
		Section:     section,
		Hub:         s.state.HubName,
		Nav:         s.buildNav(section, normScope),
		Problems:    problems,
		Scope:       normScope,
		Scopes:      scopes,
		ScopeGroups: scopeGroups,
		ShowScope:   showScope,
		Machines:    s.buildMachineChoices(""),
	}
	s.decoratePageWithCtx(&page, ctx, h)
	return page
}

func (s *Server) buildFramePage(h http.Header, section, title string, frame hubapi.Frame) webviews.Page {
	return s.buildFramePageWithCtx(context.Background(), h, section, title, frame)
}

func (s *Server) buildFramePageForRequest(r *http.Request, section, title string, frame hubapi.Frame) webviews.Page {
	return s.buildFramePageWithCtx(r.Context(), r.Header, section, title, frame)
}

func (s *Server) buildFramePageWithCtx(ctx context.Context, h http.Header, section, title string, frame hubapi.Frame) webviews.Page {
	scopes, scopeGroups := s.buildScopeChoices(section, frame.Projects, nil, "global")
	page := webviews.Page{
		Title:       title,
		Section:     section,
		Hub:         s.state.HubName,
		Nav:         s.buildNav(section, "global"),
		Problems:    frame.Problems,
		Scope:       "global",
		Scopes:      scopes,
		ScopeGroups: scopeGroups,
		ShowScope:   false,
		Machines:    s.buildMachineChoices(""),
	}
	s.decoratePageWithCtx(&page, ctx, h)
	return page
}

// ---------------------------------------------------------------- Misc Formatting Helpers

func (s *Server) shortenHome(p string) string {
	if s == nil || s.state == nil || s.state.Sources.Home == "" || p == "" {
		return p
	}
	return webviews.ShortenHome(s.state.Sources.Home, p)
}

func nowUnix() uint64 {
	return webauth.NowUnix()
}

func formatDay(ts uint64) string {
	return webviews.FormatDay(ts)
}

func formatRelTime(ts uint64) string {
	if ts == 0 {
		return "never"
	}
	now := nowUnix()
	if ts > now {
		return "just now"
	}
	diff := now - ts
	switch {
	case diff < 60:
		return "just now"
	case diff < 3600:
		return fmt.Sprintf("%dm ago", diff/60)
	case diff < 86400:
		return fmt.Sprintf("%dh ago", diff/3600)
	default:
		return formatDay(ts)
	}
}

func humanBytes(n uint64) string {
	return webviews.HumanBytes(n)
}

func safeTailscaleLogin(h http.Header) string {
	raw := h.Get(tailscale.LoginHeader)
	if raw == "" {
		return "unknown login"
	}
	var b strings.Builder
	count := 0
	for _, r := range raw {
		if r < 0x20 || r == 0x7f {
			continue
		}
		b.WriteRune(r)
		count++
		if count >= 120 {
			break
		}
	}
	if b.Len() == 0 {
		return "unknown login"
	}
	return b.String()
}

func allowCredentialsFor(w *hubapi.Writer) []map[string]string {
	if w == nil || w.Signer == nil {
		return []map[string]string{}
	}
	keys := w.Signer.OwnerKeys()
	out := make([]map[string]string, 0, len(keys))
	for _, k := range keys {
		out = append(out, map[string]string{
			"id":   k.CredentialID,
			"type": "public-key",
		})
	}
	return out
}

func knowledgeRelPath(root, full string) string {
	rel, err := filepath.Rel(root, full)
	if err != nil {
		return full
	}
	return filepath.ToSlash(rel)
}

func agentMarksFor(kinds []kernel.HarnessKind) []webviews.AgentMark {
	out := make([]webviews.AgentMark, 0, len(kinds))
	for _, k := range kinds {
		out = append(out, webviews.AgentMark{
			Icon:  webviews.AgentMarkSVG(k),
			Label: webviews.ShortHarnessName(k),
		})
	}
	return out
}

func formAgentInfo(k kernel.HarnessKind) webviews.FormAgentInfo {
	return webviews.FormAgentInfo{
		ID:   k.ID(),
		Name: k.DisplayName(),
		Icon: webviews.Icon(k),
	}
}

func trustedIcon(svg template.HTML) template.HTML {
	return svg
}
