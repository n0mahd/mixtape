package hubapi

import (
	"errors"
	"net/http"
	"strings"

	"github.com/n0mahd/mixtape/internal/tailscale"
	"github.com/n0mahd/mixtape/internal/webauth"
)

// RegisterRoutes mounts all programmatic, Core MCP, Admin JSON, Machine Sync,
// Release, Tree Pack, Cookie Sync, Live Work Board, Artifacts, Install, Gateway,
// and OAuth 2.1 routes onto mux. Both standalone API servers and the upcoming
// HTML UI (`internal/web`) call RegisterRoutes on their shared ServeMux.
func RegisterRoutes(mux *http.ServeMux, s *State) {
	// Built-in Core MCP & MCP Gateway
	mux.HandleFunc("/gateway/mixtape", s.HandleCoreMCP)
	mux.HandleFunc("/gateway/all", s.HandleGatewayMeta)
	mux.HandleFunc("/gateway/{server}", s.HandleGatewayServer)
	mux.HandleFunc("POST /api/gateway/token", s.HandleAPIGatewayToken)

	// Remote MCP OAuth 2.1 (RFC 9728, RFC 8414, RFC 7591, PKCE S256)
	mux.HandleFunc("GET /.well-known/oauth-protected-resource", s.HandleOAuthProtectedResource)
	mux.HandleFunc("GET /.well-known/oauth-protected-resource/mcp", s.HandleOAuthProtectedResource)
	mux.HandleFunc("GET /.well-known/oauth-authorization-server", s.HandleOAuthAuthServerMetadata)
	mux.HandleFunc("POST /oauth/register", s.HandleOAuthRegister)
	mux.HandleFunc("GET /oauth/authorize", s.HandleOAuthAuthorizeGet)
	mux.HandleFunc("POST /oauth/authorize", s.HandleOAuthAuthorizePost)
	mux.HandleFunc("POST /oauth/token", s.HandleOAuthToken)
	mux.HandleFunc("POST /settings/connected-apps/{id}/revoke", s.HandleOAuthRevokeApp)
	mux.HandleFunc("/mcp", s.HandleRemoteMCP)

	// Machine Sync, Pairing, Releases, Packs, Reports, Events, Builds & Install
	mux.HandleFunc("POST /api/pair", s.HandleAPIPair)
	mux.HandleFunc("GET /api/release", s.HandleAPIRelease)
	mux.HandleFunc("GET /api/events", s.HandleAPIEvents)
	mux.HandleFunc("GET /api/source/{key}/{commit}", s.HandleAPISource)
	mux.HandleFunc("GET /api/pack", s.HandleAPIPack)
	mux.HandleFunc("POST /api/report", s.HandleAPIReport)
	mux.HandleFunc("GET /api/proposals", s.HandleAPIProposalsList)
	mux.HandleFunc("POST /api/proposals", s.HandleAPIProposalsSubmit)
	mux.HandleFunc("GET /api/outbox", s.HandleAPIProposalsList)
	mux.HandleFunc("POST /api/outbox", s.HandleAPIProposalsSubmit)
	mux.HandleFunc("GET /api/builds", s.HandleAPIBuilds)
	mux.HandleFunc("GET /api/builds/{name}", s.HandleInstallBinary)
	mux.HandleFunc("GET /install", s.HandleInstallScript)
	mux.HandleFunc("GET /install.sh", s.HandleInstallScript)
	mux.HandleFunc("GET /install/{name}", s.HandleInstallBinary)

	// Delegation & Owner Send APIs
	mux.HandleFunc("GET /delegation/status", s.HandleDelegationStatus)
	mux.HandleFunc("POST /delegation/start", s.HandleDelegationStart)
	mux.HandleFunc("POST /delegation/finish", s.HandleDelegationFinish)
	mux.HandleFunc("POST /delegation/revoke", s.HandleDelegationRevoke)
	mux.HandleFunc("POST /settings/sync/pause", s.HandleDelegationRevoke)
	mux.HandleFunc("POST /send/start", s.HandleSendStart)
	mux.HandleFunc("POST /send/finish", s.HandleSendFinish)
	mux.HandleFunc("GET /api/pending", s.HandleAPIPending)

	// Dreaming Machine APIs
	mux.HandleFunc("GET /api/dream/status", s.HandleAPIDreamStatus)
	mux.HandleFunc("POST /api/dream/report", s.HandleAPIDreamReport)

	// External Agent Workspace Sync & Admin APIs
	mux.HandleFunc("POST /api/agents/sync", s.HandleAPIAgentsSync)
	mux.HandleFunc("GET /api/agents/pending-pushes", s.HandleAPIAgentsPendingPushes)
	mux.HandleFunc("POST /api/agents/push-ack", s.HandleAPIAgentsPushAck)
	mux.HandleFunc("GET /api/admin/agents", s.HandleAdminAgentsList)
	mux.HandleFunc("POST /api/admin/agents", s.HandleAdminAgentCreate)
	mux.HandleFunc("GET /api/admin/agents/discovered", s.HandleAdminAgentsDiscovered)
	mux.HandleFunc("POST /api/admin/agents/probe", s.HandleAdminAgentsProbe)
	mux.HandleFunc("POST /api/admin/agents/batch-connect", s.HandleAdminAgentsBatchConnect)
	mux.HandleFunc("GET /api/admin/agents/{slug}", s.HandleAdminAgentGet)
	mux.HandleFunc("DELETE /api/admin/agents/{slug}", s.HandleAdminAgentDelete)
	mux.HandleFunc("POST /api/admin/agents/{slug}/sync-remote", s.HandleAdminAgentSyncRemote)
	mux.HandleFunc("POST /api/admin/agents/{slug}/migrate/preview", s.HandleAdminAgentMigratePreview)
	mux.HandleFunc("POST /api/admin/agents/{slug}/migrate", s.HandleAdminAgentMigrate)
	mux.HandleFunc("POST /api/admin/agents/{slug}/migrate/undo", s.HandleAdminAgentMigrateUndo)
	mux.HandleFunc("GET /api/admin/agents/{slug}/bundle.zip", s.HandleAdminAgentBundleZip)
	mux.HandleFunc("POST /api/admin/agents/{slug}/mode", s.HandleAdminAgentMode)
	mux.HandleFunc("PUT /api/admin/agents/{slug}/skills", s.HandleAdminAgentSkills)
	mux.HandleFunc("POST /api/admin/agents/{slug}/conflicts/resolve", s.HandleAdminAgentResolveConflict)
	mux.HandleFunc("POST /api/admin/agents/{slug}/push/preview", s.HandleAdminAgentPushPreview)
	mux.HandleFunc("POST /api/admin/agents/{slug}/push", s.HandleAdminAgentPush)

	// Routines (Scheduled Tasks Backup) Sync & Admin APIs
	mux.HandleFunc("POST /api/routines/sync", s.HandleAPIRoutinesSync)
	mux.HandleFunc("GET /api/admin/routines/settings", s.HandleAdminRoutinesSettingsGet)
	mux.HandleFunc("PATCH /api/admin/routines/settings", s.HandleAdminRoutinesSettingsPatch)
	mux.HandleFunc("GET /api/admin/routines", s.HandleAdminRoutinesList)
	mux.HandleFunc("GET /api/admin/routines/{slug}", s.HandleAdminRoutineGet)
	mux.HandleFunc("DELETE /api/admin/routines/{slug}", s.HandleAdminRoutineDelete)

	// Cookie Sync Machine & Admin APIs
	mux.HandleFunc("GET /api/cookies/policy", s.HandleAPICookiesPolicy)
	mux.HandleFunc("POST /api/cookies/sync", s.HandleAPICookiesSync)
	mux.HandleFunc("GET /api/cookies/domains", s.HandleAPICookiesDomains)
	mux.HandleFunc("GET /api/admin/cookies", s.HandleAdminCookiesList)
	mux.HandleFunc("GET /api/admin/cookies/discovered", s.HandleAdminCookiesDiscovered)
	mux.HandleFunc("POST /api/admin/cookies/revoke", s.HandleAdminCookiesRevoke)
	mux.HandleFunc("POST /api/admin/cookies/off", s.HandleAdminCookiesOff)

	// Live Work Board Machine, Preview & Admin APIs
	mux.HandleFunc("POST /api/board/report", s.HandleAPIBoardReport)
	mux.HandleFunc("GET /api/board/snapshot", s.HandleAPIBoardSnapshot)
	mux.HandleFunc("GET /api/board/actions", s.HandleAPIBoardActions)
	mux.HandleFunc("POST /api/board/actions/{id}/result", s.HandleAPIBoardActionResult)
	mux.HandleFunc("PUT /api/board/previews/{file}", s.HandleAPIBoardPutPreview)
	mux.HandleFunc("PUT /api/board/contexts/{sha256}", s.HandleAPIBoardPutContext)
	mux.HandleFunc("GET /api/board/preview/{machine_id}/{file}", s.HandleBoardPreview)
	mux.HandleFunc("GET /board/preview/{machine_id}/{file}", s.HandleBoardPreview)
	mux.HandleFunc("GET /api/admin/board", s.HandleAdminBoard)
	mux.HandleFunc("GET /api/admin/board/contexts/{machine_id}/{sha256}", s.HandleAdminBoardContext)
	mux.HandleFunc("GET /api/admin/board/actions", s.HandleAdminBoardActions)
	mux.HandleFunc("POST /api/admin/board/action", s.HandleAdminBoardAction)

	// Artifacts Machine & Admin APIs
	mux.HandleFunc("GET /api/artifacts/index", s.HandleAPIArtifactsIndex)
	mux.HandleFunc("GET /api/artifacts/{slug}", s.HandleAPIArtifactShow)
	mux.HandleFunc("GET /api/artifacts/{a}/{b}", s.handleAPIArtifactTwoSeg)
	mux.HandleFunc("GET /api/artifacts/{slug}/v/{n}", s.HandleAPIArtifactManifest)
	mux.HandleFunc("POST /api/artifacts/{slug}/publish/start", s.HandleAPIArtifactPublishStart)
	mux.HandleFunc("PUT /api/artifacts/{slug}/draft/{id}/blob/{sha}", s.HandleAPIArtifactPutBlob)
	mux.HandleFunc("POST /api/artifacts/{slug}/draft/{id}/finish", s.HandleAPIArtifactFinish)
	mux.HandleFunc("POST /api/artifacts/{slug}/zip", s.HandleAPIArtifactZip)
	mux.HandleFunc("POST /api/artifacts/{slug}/promote", s.HandleAPIArtifactPromote)
	mux.HandleFunc("POST /api/artifacts/{slug}/comments", s.HandleAPIArtifactCommentsPost)
	mux.HandleFunc("GET /api/admin/artifacts/domains", s.HandleAdminArtifactDomainsList)
	mux.HandleFunc("POST /api/admin/artifacts/domains", s.HandleAdminArtifactDomainAdd)
	mux.HandleFunc("POST /api/admin/artifacts/domains/check", s.HandleAdminArtifactDomainCheck)
	mux.HandleFunc("POST /api/admin/artifacts/domains/attach", s.HandleAdminArtifactDomainAttach)
	mux.HandleFunc("POST /api/admin/artifacts/domains/remove", s.HandleAdminArtifactDomainRemove)
	mux.HandleFunc("POST /api/admin/artifacts/{slug}/visibility", s.HandleAdminArtifactVisibility)
	mux.HandleFunc("GET /api/admin/artifacts/{slug}/shares", s.HandleAdminArtifactSharesList)
	mux.HandleFunc("POST /api/admin/artifacts/{slug}/shares", s.HandleAdminArtifactShareCreate)
	mux.HandleFunc("POST /api/admin/artifacts/{slug}/shares/{id}/revoke", s.HandleAdminArtifactShareRevoke)
	mux.HandleFunc("POST /api/admin/artifacts/{slug}/delete", s.HandleAdminArtifactDelete)
	mux.HandleFunc("POST /api/admin/artifacts/{slug}/restore", s.HandleAdminArtifactRestore)
	mux.HandleFunc("POST /api/admin/settings/artifacts", s.HandleAdminSettingsArtifacts)

	// Admin CLI JSON APIs (`/api/admin/*`)
	mux.HandleFunc("GET /api/admin/machines", s.HandleAdminMachinesList)
	mux.HandleFunc("POST /api/admin/machines", s.HandleAdminAddMachine)
	mux.HandleFunc("DELETE /api/admin/machines/{target}", s.HandleAdminRemoveMachine)
	mux.HandleFunc("POST /api/admin/pair-code", s.HandleAdminPairCode)

	mux.HandleFunc("GET /api/admin/skills", s.HandleAdminSkillsList)
	mux.HandleFunc("POST /api/admin/skills/github", s.HandleAdminSkillsGitHub)
	mux.HandleFunc("GET /api/admin/skills/outside", s.HandleAdminSkillsOutside)
	mux.HandleFunc("POST /api/admin/skills/import", s.HandleAdminSkillsImport)
	mux.HandleFunc("GET /api/admin/skills/updates", s.HandleAdminSkillsUpdatesGet)
	mux.HandleFunc("POST /api/admin/skills/updates/check", s.HandleAdminSkillsUpdatesCheck)
	mux.HandleFunc("POST /api/admin/skills/updates/apply", s.HandleAdminSkillsUpdatesApply)
	mux.HandleFunc("GET /api/admin/skills/{home}/{name}", s.HandleAdminSkillGet)
	mux.HandleFunc("PUT /api/admin/skills/{home}/{name}", s.HandleAdminSkillPut)
	mux.HandleFunc("DELETE /api/admin/skills/{home}/{name}", s.HandleAdminSkillDelete)
	mux.HandleFunc("POST /api/admin/skills/{home}/{name}/agents", s.HandleAdminSkillAgents)
	mux.HandleFunc("GET /api/admin/skills/{home}/{name}/machines", s.HandleAdminSkillMachinesGet)
	mux.HandleFunc("POST /api/admin/skills/{home}/{name}/machines", s.HandleAdminSkillMachinesPost)
	mux.HandleFunc("POST /api/admin/skills/{home}/{name}/scope", s.HandleAdminSkillScope)

	mux.HandleFunc("GET /api/admin/instructions", s.HandleAdminInstructionsList)
	mux.HandleFunc("POST /api/admin/instructions/claude-mode", s.HandleAdminClaudeMode)
	mux.HandleFunc("GET /api/admin/instructions/outside", s.HandleAdminInstructionsOutside)
	mux.HandleFunc("POST /api/admin/instructions/import", s.HandleAdminInstructionsImport)
	mux.HandleFunc("POST /api/admin/instructions/{scope}/{file}/agents", s.HandleAdminInstructionAgents)
	mux.HandleFunc("GET /api/admin/instructions/{scope}", s.HandleAdminInstructionGet)
	mux.HandleFunc("PUT /api/admin/instructions/{scope}", s.HandleAdminInstructionPut)

	mux.HandleFunc("GET /api/admin/memory", s.HandleAdminMemoryList)
	mux.HandleFunc("GET /api/admin/memory/outside", s.HandleAdminMemoryOutside)
	mux.HandleFunc("POST /api/admin/memory/import", s.HandleAdminMemoryImport)
	mux.HandleFunc("GET /api/admin/memory/{name...}", s.HandleAdminMemoryGet)
	mux.HandleFunc("PUT /api/admin/memory/{name...}", s.HandleAdminMemoryPut)
	mux.HandleFunc("DELETE /api/admin/memory/{name...}", s.HandleAdminMemoryDelete)

	mux.HandleFunc("GET /api/admin/hooks", s.HandleAdminHooksList)
	mux.HandleFunc("POST /api/admin/hooks/import", s.HandleAdminHooksImport)
	mux.HandleFunc("GET /api/admin/hooks/{scope}/{name}", s.HandleAdminHookGet)
	mux.HandleFunc("PUT /api/admin/hooks/{scope}/{name}", s.HandleAdminHookPut)
	mux.HandleFunc("DELETE /api/admin/hooks/{scope}/{name}", s.HandleAdminHookDelete)
	mux.HandleFunc("POST /api/admin/hooks/{scope}/{name}/enabled", s.HandleAdminHookSetEnabled)

	mux.HandleFunc("GET /api/admin/mcp", s.HandleAdminMCPList)
	mux.HandleFunc("GET /api/admin/mcp/outside", s.HandleAdminMCPOutside)
	mux.HandleFunc("POST /api/admin/mcp/import", s.HandleAdminMCPImport)
	mux.HandleFunc("GET /api/admin/mcp/secrets", s.HandleAdminMCPSecretsList)
	mux.HandleFunc("PUT /api/admin/mcp/secrets/{name}", s.HandleAdminMCPSecretPut)
	mux.HandleFunc("DELETE /api/admin/mcp/secrets/{name}", s.HandleAdminMCPSecretDelete)
	mux.HandleFunc("GET /api/admin/mcp/activity", s.HandleAdminMCPActivity)
	mux.HandleFunc("PUT /api/admin/mcp/{name}", s.HandleAdminMCPPut)
	mux.HandleFunc("DELETE /api/admin/mcp/{name}", s.HandleAdminMCPDelete)

	mux.HandleFunc("GET /api/admin/subagents", s.HandleAdminSubagentsList)
	mux.HandleFunc("GET /api/admin/subagents/outside", s.HandleAdminSubagentsOutside)
	mux.HandleFunc("POST /api/admin/subagents/import", s.HandleAdminSubagentsImport)

	mux.HandleFunc("GET /api/admin/review", s.HandleAdminReviewList)
	mux.HandleFunc("POST /api/admin/review/bring-in", s.HandleAdminReviewBringIn)
	mux.HandleFunc("GET /api/admin/projects", s.HandleAdminProjectsList)

	mux.HandleFunc("GET /api/admin/proposals", s.HandleAdminProposalsList)
	mux.HandleFunc("POST /api/admin/proposals/{id}/approve", s.HandleAdminProposalApprove)
	mux.HandleFunc("POST /api/admin/proposals/{id}/decline", s.HandleAdminProposalDecline)

	mux.HandleFunc("GET /api/admin/settings", s.HandleAdminSettingsGet)
	mux.HandleFunc("PATCH /api/admin/settings", s.HandleAdminSettingsPatch)
	mux.HandleFunc("GET /api/admin/dream", s.HandleAdminDreamGet)
	mux.HandleFunc("PATCH /api/admin/dream", s.HandleAdminDreamPatch)
	mux.HandleFunc("GET /api/admin/sync", s.HandleAdminSyncStatus)
	mux.HandleFunc("POST /api/admin/sync/pause", s.HandleAdminSyncPause)
	mux.HandleFunc("POST /api/admin/sync/lock", s.HandleAdminSyncPause)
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

// RequireLoginMiddleware enforces Access (Tailscale peercred or fail-closed PasskeyOnly)
// while permitting public OAuth 2.1 discovery/DCR/token and self-authenticated `/mcp`
// requests in both modes.
func RequireLoginMiddleware(s *State, access Access) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if IsPublicOAuthEndpoint(r.Method, r.URL.Path, r.Header) {
				next.ServeHTTP(w, r)
				return
			}
			switch access.Mode {
			case AccessModeTailscale:
				allowed, err := access.AllowsTailscale(r)
				if err != nil {
					var notTS *tailscale.NotTailscaledError
					if errors.As(err, &notTS) {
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
			case AccessModePasskeyOnly:
				if passkeyOnlyExempt(r.Method, r.URL.Path) {
					next.ServeHTTP(w, r)
					return
				}
				signedIn := s != nil && s.Writer != nil && s.Writer.Auth != nil
				if signedIn {
					_, signedIn = s.Writer.Auth.Session(r.Header)
				}
				if signedIn {
					next.ServeHTTP(w, r)
					return
				}
				if (r.Method == http.MethodGet || r.Method == http.MethodHead) && r.URL.Path != "/ui/events" && !strings.HasPrefix(r.URL.Path, "/updates/") {
					http.Redirect(w, r, webauth.SignInHref(r.URL.RequestURI()), http.StatusSeeOther) // #nosec G710 -- SignInHref always emits a validated relative /signin?next= path
					return
				}
				writePlain(w, http.StatusUnauthorized, "Sign in with a passkey first.\n")
			default:
				writePlain(w, http.StatusForbidden, "Unsupported access mode.\n")
			}
		})
	}
}

// NewRouter constructs the complete HTTP handler for internal/hubapi wrapped in
// access control and security headers middleware.
func NewRouter(s *State, access Access) http.Handler {
	if s != nil {
		s.PasskeyOnly = access.IsPasskeyOnly()
	}
	mux := http.NewServeMux()
	RegisterRoutes(mux, s)

	emitHSTS := s == nil || s.Writer == nil || !webauth.IsLocalHTTPOrigin(s.Writer.Origin)
	h := RequireLoginMiddleware(s, access)(mux)
	h = webauth.SecurityHeadersMiddleware(emitHSTS)(h)
	return h
}
