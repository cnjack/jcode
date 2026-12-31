package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"reflect"
	"sort"
	"strings"
	"time"

	"github.com/cnjack/jcode/internal/config"
	"github.com/cnjack/jcode/internal/tools"
)

// mcpLoginState tracks an in-progress or finished OAuth login for a server.
type mcpLoginState struct {
	Status  string `json:"status"` // pending | authorized | error | needs_client_id
	AuthURL string `json:"auth_url,omitempty"`
	Message string `json:"message,omitempty"`
}

// mcpServerView is the JSON shape returned for one MCP server in the list and
// CRUD responses — enough for the management UI's status badges and edit form.
type mcpServerView struct {
	OnDemand    bool              `json:"on_demand"`
	ToolCount   int               `json:"tool_count"`
	Callable    []string          `json:"callable"`
	Restriction string            `json:"restriction,omitempty"`
	Name        string            `json:"name"`
	Type        string            `json:"type"`
	URL         string            `json:"url,omitempty"`
	Command     string            `json:"command,omitempty"`
	Args        []string          `json:"args,omitempty"`
	Env         []string          `json:"env,omitempty"`
	Headers     map[string]string `json:"headers,omitempty"`
	Timeout     int               `json:"timeout,omitempty"`
	Enabled     bool              `json:"enabled"`
	OAuth       bool              `json:"oauth"`                  // OAuth enabled for this server
	OAuthConfig *mcpOAuthView     `json:"oauth_config,omitempty"` // safe editable fields; secret masked
	HasAuth     bool              `json:"has_auth"`               // a token is stored
	Status      string            `json:"status"`                 // connected | needs_auth | error | disabled | configured
	Error       string            `json:"error,omitempty"`
	Scope       string            `json:"scope"` // global | project — which config layer defines this server
}

type mcpOAuthView struct {
	Enabled               bool     `json:"enabled"`
	ClientID              string   `json:"client_id,omitempty"`
	ClientSecret          string   `json:"client_secret,omitempty"`
	Scopes                []string `json:"scopes,omitempty"`
	AuthServerMetadataURL string   `json:"auth_server_metadata_url,omitempty"`
}

type mcpOAuthReq struct {
	Enabled            bool     `json:"enabled"`
	ClientID           string   `json:"client_id"`
	ClientSecret       string   `json:"client_secret"`
	Scopes             []string `json:"scopes"`
	RemoveClientSecret bool     `json:"remove_client_secret,omitempty"`
}

// mcpServerReq is the request body for creating/updating an MCP server.
type mcpServerReq struct {
	OnDemand      *bool             `json:"on_demand,omitempty"`
	Name          string            `json:"name"`
	Type          string            `json:"type"` // local|stdio|http|sse
	URL           string            `json:"url"`
	Command       string            `json:"command"`
	Args          []string          `json:"args"`
	Env           []string          `json:"env"`
	Headers       map[string]string `json:"headers"`
	RemoveHeaders []string          `json:"remove_headers,omitempty"`
	Timeout       int               `json:"timeout"`
	OAuth         *mcpOAuthReq      `json:"oauth"`
	RemoveOAuth   bool              `json:"remove_oauth,omitempty"`
}

// serverFromReq builds a new config.MCPServer from a request body, normalizing
// the transport ("local" → "stdio"). Update merging is handled separately.
func serverFromReq(req *mcpServerReq) (*config.MCPServer, error) {
	srv := &config.MCPServer{
		Headers:        cleanHeaders(req.Headers),
		TimeoutSeconds: req.Timeout,
	}
	if req.OnDemand != nil {
		srv.OnDemand = *req.OnDemand
	}
	t := req.Type
	if t == "local" {
		t = "stdio"
	}
	switch t {
	case "http", "sse":
		if req.URL == "" {
			return nil, fmt.Errorf("url is required for %s servers", t)
		}
		srv.Type = t
		srv.URL = req.URL
	case "stdio", "":
		if req.Command == "" {
			return nil, fmt.Errorf("command is required for local servers")
		}
		srv.Type = "stdio"
		srv.Command = req.Command
		srv.Args = req.Args
		srv.Env = req.Env
	default:
		return nil, fmt.Errorf("unknown server type %q (use local, http, or sse)", req.Type)
	}
	if req.OAuth != nil && (req.OAuth.Enabled || req.OAuth.ClientID != "" || req.OAuth.ClientSecret != "" || len(req.OAuth.Scopes) > 0) {
		srv.OAuth = &config.MCPOAuthConfig{
			Enabled:      req.OAuth.Enabled || req.OAuth.ClientID != "",
			ClientID:     req.OAuth.ClientID,
			ClientSecret: req.OAuth.ClientSecret,
			Scopes:       req.OAuth.Scopes,
		}
	}
	return srv, nil
}

// mergeMCPServerReq applies an update without ever treating a display mask as
// a new credential. Omitted, empty, or current-mask secret values keep the
// stored value. Deletion is deliberately explicit so a stale Settings client
// cannot erase credentials it was never allowed to read.
func mergeMCPServerReq(existing *config.MCPServer, req *mcpServerReq) (*config.MCPServer, error) {
	next, err := serverFromReq(req)
	if err != nil {
		return nil, err
	}
	if existing == nil {
		return next, nil
	}
	next.Disabled = existing.Disabled
	next.Source = existing.Source
	next.Project = existing.Project
	if req.OnDemand == nil {
		next.OnDemand = existing.OnDemand
	}
	if existing.URL != next.URL || existing.Type != next.Type {
		// Masked values belong to the old endpoint. Never copy them across origins.
		for key, v := range next.Headers {
			if old := existing.Headers[key]; old != "" && secretValueUnchanged(v, old) {
				delete(next.Headers, key)
			}
		}
		if next.OAuth != nil && existing.OAuth != nil && secretValueUnchanged(next.OAuth.ClientSecret, existing.OAuth.ClientSecret) {
			next.OAuth.ClientSecret = ""
		}
		return next, nil
	}

	next.Headers = cleanHeaders(existing.Headers)
	for key, value := range cleanHeaders(req.Headers) {
		old, exists := next.Headers[key]
		if exists && secretValueUnchanged(value, old) {
			continue
		}
		if next.Headers == nil {
			next.Headers = make(map[string]string)
		}
		next.Headers[key] = value
	}
	for _, key := range req.RemoveHeaders {
		delete(next.Headers, http.CanonicalHeaderKey(strings.TrimSpace(key)))
	}
	if len(next.Headers) == 0 {
		next.Headers = nil
	}

	if req.RemoveOAuth {
		next.OAuth = nil
		return next, nil
	}
	if req.OAuth == nil {
		next.OAuth = cloneMCPOAuth(existing.OAuth)
		return next, nil
	}
	oauthReq := req.OAuth
	if next.OAuth == nil {
		next.OAuth = &config.MCPOAuthConfig{}
	}
	if existing.OAuth != nil {
		if oauthReq.ClientID == "" {
			next.OAuth.ClientID = existing.OAuth.ClientID
		}
		if !oauthReq.RemoveClientSecret && secretValueUnchanged(oauthReq.ClientSecret, existing.OAuth.ClientSecret) {
			next.OAuth.ClientSecret = existing.OAuth.ClientSecret
		}
		if oauthReq.Scopes == nil {
			next.OAuth.Scopes = append([]string(nil), existing.OAuth.Scopes...)
		}
		next.OAuth.AuthServerMetadataURL = existing.OAuth.AuthServerMetadataURL
		next.OAuth.LoginID = existing.OAuth.LoginID
	}
	if oauthReq.RemoveClientSecret {
		next.OAuth.ClientSecret = ""
	}
	return next, nil
}

func secretValueUnchanged(incoming, stored string) bool {
	return incoming == "" || (stored != "" && incoming == maskSecret(stored))
}

func maskedMCPHeaders(headers map[string]string) map[string]string {
	if len(headers) == 0 {
		return nil
	}
	masked := make(map[string]string, len(headers))
	for key, value := range headers {
		masked[key] = maskSecret(value)
	}
	return masked
}

func safeMCPOAuthView(oauth *config.MCPOAuthConfig) *mcpOAuthView {
	if oauth == nil {
		return nil
	}
	return &mcpOAuthView{
		Enabled:               oauth.Enabled,
		ClientID:              oauth.ClientID,
		ClientSecret:          maskSecret(oauth.ClientSecret),
		Scopes:                append([]string(nil), oauth.Scopes...),
		AuthServerMetadataURL: oauth.AuthServerMetadataURL,
	}
}

func redactMCPServerSecrets(message string, servers ...*config.MCPServer) string {
	if message == "" {
		return ""
	}
	secrets := make([]string, 0)
	for _, server := range servers {
		if server == nil {
			continue
		}
		for _, value := range server.Headers {
			if value != "" {
				secrets = append(secrets, value)
			}
		}
		if server.OAuth != nil && server.OAuth.ClientSecret != "" {
			secrets = append(secrets, server.OAuth.ClientSecret)
		}
	}
	sort.Slice(secrets, func(i, j int) bool { return len(secrets[i]) > len(secrets[j]) })
	for _, secret := range secrets {
		message = strings.ReplaceAll(message, secret, "[redacted]")
	}
	return message
}

func redactMCPConfigSecrets(message string, servers map[string]*config.MCPServer) string {
	values := make([]*config.MCPServer, 0, len(servers))
	for _, server := range servers {
		values = append(values, server)
	}
	return redactMCPServerSecrets(message, values...)
}

func cloneMCPServers(in map[string]*config.MCPServer) map[string]*config.MCPServer {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]*config.MCPServer, len(in))
	for name, srv := range in {
		out[name] = srv.Clone()
	}
	return out
}

func cloneMCPOAuth(in *config.MCPOAuthConfig) *config.MCPOAuthConfig {
	if in == nil {
		return nil
	}
	cp := *in
	cp.Scopes = append([]string(nil), in.Scopes...)
	return &cp
}

func cloneMCPServer(srv *config.MCPServer) *config.MCPServer { return srv.Clone() }

// WatchMCP serializes completion notifications with config reloads. Notifications
// only mark the catalog dirty; a queued event can never restore an old snapshot.
func (s *Server) WatchMCP(ctx context.Context) {
	if s.mcpRegistry == nil {
		return
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.mcpRegistry.Changes():
			if ctx.Err() != nil {
				return
			}
			if err := s.reloadMCPAndRebuild(); err != nil {
				config.Logger().Printf("[mcp] refresh agents: %v", err)
			}
			if s.wsBroker != nil {
				s.wsBroker.Broadcast(WSEvent{Type: "mcp_changed"})
			}
		}
	}
}

func (s *Server) handleMCPRefresh(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if s.mcpRegistry == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "MCP connections unavailable"})
		return
	}
	s.mcpReloadMu.Lock()
	err := s.mcpRegistry.Refresh(name)
	if err == nil {
		s.mu.Lock()
		if s.mcpStatuses == nil {
			s.mcpStatuses = make(map[string]tools.MCPStatus)
		}
		s.mcpStatuses[name] = tools.MCPStatus{Name: name, Connecting: true}
		s.mu.Unlock()
	}
	s.mcpReloadMu.Unlock()
	if err != nil {
		writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]bool{"ok": true})
}

// ReloadMCPInBackground connects configured MCP servers without blocking web
// startup. Slow or unreachable MCP servers should update settings/tool state
// when they finish, never delay /api/health or the desktop window.
func (s *Server) ReloadMCPInBackground() {
	if s.reloadMCP == nil {
		return
	}
	go func() {
		config.Logger().Printf("[web] loading MCP tools in background")
		if err := s.reloadMCPAndRebuild(); err != nil {
			config.Logger().Printf("[web] background MCP reload failed: %v", err)
		} else {
			config.Logger().Printf("[web] background MCP reload finished")
		}
		s.wsBroker.Broadcast(WSEvent{Type: "mcp_changed", Data: map[string]string{"source": "startup"}})
	}()
}

// reloadMCPAndRebuild reconnects MCP servers from the current config and
// rebuilds every live task agent so additions and revocations take effect
// without a restart. Rebuilding only the foreground task would leave a
// background task holding executable endpoints from the previous MCP catalog.
func (s *Server) reloadMCPAndRebuild() error {
	// Reload publishes process-wide MCP tools before rebuilding live agents. Keep
	// the entire snapshot -> catalog -> agent -> status sequence ordered so a
	// slow startup reload cannot finish after a newer Settings reload and restore
	// tools that the user has already revoked.
	s.mcpReloadMu.Lock()
	defer s.mcpReloadMu.Unlock()

	var statuses []tools.MCPStatus
	if s.reloadMCP != nil {
		s.cfgMu.Lock()
		var servers map[string]*config.MCPServer
		if s.cfg != nil {
			servers = cloneMCPServers(s.cfg.MCPServers)
		}
		s.cfgMu.Unlock()
		var err error
		statuses, err = s.reloadMCP(servers)
		if err != nil {
			return errors.New(redactMCPConfigSecrets(err.Error(), servers))
		}
	}
	// Announce availability only after the next request will use the new
	// catalog. Discovery runs outside the publication critical section.
	err := s.rebuildToolAgents()
	if s.reloadMCP != nil {
		s.mu.Lock()
		s.mcpStatuses = make(map[string]tools.MCPStatus, len(statuses))
		for _, st := range statuses {
			s.mcpStatuses[st.Name] = st
		}
		s.mu.Unlock()
	}
	return err
}

// mcpServerStatus derives the UI status string for a server from its config and
// last-known connection status.
func mcpServerStatus(snapshot map[string]tools.MCPStatus, name string, srv *config.MCPServer) (status, errMsg string) {
	if srv.Disabled {
		return "disabled", ""
	}
	st, ok := snapshot[name]
	switch {
	case !ok:
		return "configured", ""
	case st.Idle:
		return "idle", ""
	case st.Connecting:
		return "connecting", ""
	case st.NeedsAuth:
		return "needs_auth", ""
	case st.Running:
		return "connected", ""
	case st.Error != nil:
		return "error", st.Error.Error()
	default:
		return "configured", ""
	}
}

func (s *Server) handleListMCP(w http.ResponseWriter, r *http.Request) {
	s.cfgMu.Lock()
	var configured map[string]*config.MCPServer
	if s.cfg != nil {
		configured = cloneMCPServers(s.cfg.MCPServers)
	}
	s.cfgMu.Unlock()

	s.mu.RLock()
	snapshot := maps.Clone(s.mcpStatuses)
	s.mu.RUnlock()
	var counts ToolSearchCounts
	if eng := s.resolveEngine(r.URL.Query().Get("task_id")); eng != nil && eng.toolSearchStats != nil && !eng.catalogFailed.Load() {
		counts = eng.toolSearchStats()
	}
	servers := make(map[string]mcpServerView)
	for name, srv := range configured {
		if srv == nil {
			continue
		}
		status, errMsg := mcpServerStatus(snapshot, name, srv)
		errMsg = redactMCPServerSecrets(errMsg, srv)
		scope := srv.Source
		if scope == "" {
			scope = "global"
		}
		count := snapshot[name].ToolCount
		callable := []string{}
		reason := ""
		if status == "connected" && count > 0 {
			callable = append(callable, counts.MCPNames[name]...)
			sort.Strings(callable)
			switch {
			case counts.PlanMode:
				reason = "plan"
			case counts.MCPNames == nil:
				reason = "no_session"
			case len(callable) < count:
				reason = "scope"
			}
		}
		servers[name] = mcpServerView{
			OnDemand: srv.OnDemand, ToolCount: count, Callable: callable, Restriction: reason,
			Name:        name,
			Type:        srv.Type,
			URL:         srv.URL,
			Command:     srv.Command,
			Args:        srv.Args,
			Env:         srv.Env,
			Headers:     maskedMCPHeaders(srv.Headers),
			Timeout:     srv.TimeoutSeconds,
			Enabled:     !srv.Disabled,
			OAuth:       srv.OAuth != nil && srv.OAuth.Enabled,
			OAuthConfig: safeMCPOAuthView(srv.OAuth),
			HasAuth:     tools.HasMCPOAuthToken(tools.MCPAuthBinding(name, srv)),
			Status:      status,
			Error:       errMsg,
			Scope:       scope,
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"servers": servers})
}

func (s *Server) handleCreateMCP(w http.ResponseWriter, r *http.Request) {
	var req mcpServerReq
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<18)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request"})
		return
	}
	if req.Name == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "name is required"})
		return
	}
	srv, err := serverFromReq(&req)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	s.cfgMu.Lock()
	if s.cfg == nil {
		s.cfgMu.Unlock()
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "config unavailable"})
		return
	}
	previous := cloneMCPServers(s.cfg.MCPServers)
	if s.cfg.MCPServers == nil {
		s.cfg.MCPServers = make(map[string]*config.MCPServer)
	}
	if _, exists := s.cfg.MCPServers[req.Name]; exists {
		s.cfgMu.Unlock()
		writeJSON(w, http.StatusConflict, map[string]string{"error": "a server with that name already exists"})
		return
	}
	s.cfg.MCPServers[req.Name] = srv
	if err := config.SaveConfig(s.cfg); err != nil {
		s.cfg.MCPServers = previous
		s.cfgMu.Unlock()
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	s.cfgMu.Unlock()

	if err := s.reloadMCPAndRebuild(); err != nil {
		config.Logger().Printf("[web] mcp create reload failed: %v", err)
	}
	s.wsBroker.Broadcast(WSEvent{Type: "mcp_changed", Data: map[string]string{"name": req.Name}})
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "name": req.Name})
}

func (s *Server) handleUpdateMCP(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	var req mcpServerReq
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<18)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request"})
		return
	}
	s.cfgMu.Lock()
	if s.cfg == nil {
		s.cfgMu.Unlock()
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "config unavailable"})
		return
	}
	existing, ok := s.cfg.MCPServers[name]
	if !ok {
		s.cfgMu.Unlock()
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "server not found"})
		return
	}
	srv, err := mergeMCPServerReq(existing, &req)
	if err != nil {
		s.cfgMu.Unlock()
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	previous := cloneMCPServers(s.cfg.MCPServers)
	s.cfg.MCPServers[name] = srv
	if err := config.SaveConfig(s.cfg); err != nil {
		s.cfg.MCPServers = previous
		s.cfgMu.Unlock()
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	s.cfgMu.Unlock()

	if err := s.reloadMCPAndRebuild(); err != nil {
		config.Logger().Printf("[web] mcp update reload failed: %v", err)
	}
	s.wsBroker.Broadcast(WSEvent{Type: "mcp_changed", Data: map[string]string{"name": name}})
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "name": name})
}

func (s *Server) handleDeleteMCP(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	s.cfgMu.Lock()
	if s.cfg == nil {
		s.cfgMu.Unlock()
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "config unavailable"})
		return
	}
	if _, ok := s.cfg.MCPServers[name]; !ok {
		s.cfgMu.Unlock()
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "server not found"})
		return
	}
	previous := cloneMCPServers(s.cfg.MCPServers)
	delete(s.cfg.MCPServers, name)
	if err := config.SaveConfig(s.cfg); err != nil {
		s.cfg.MCPServers = previous
		s.cfgMu.Unlock()
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	s.cfgMu.Unlock()

	s.mu.Lock()
	delete(s.mcpStatuses, name)
	delete(s.mcpLogins, name)
	s.mu.Unlock()

	_ = tools.DeleteMCPOAuthToken(tools.MCPAuthBinding(name, previous[name]))
	if err := s.reloadMCPAndRebuild(); err != nil {
		config.Logger().Printf("[web] mcp delete reload failed: %v", err)
	}
	s.wsBroker.Broadcast(WSEvent{Type: "mcp_changed", Data: map[string]string{"name": name}})
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok"})
}

func (s *Server) handleToggleMCP(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if name == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "name is required"})
		return
	}
	var req struct {
		Enabled bool `json:"enabled"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request"})
		return
	}
	s.cfgMu.Lock()
	if s.cfg == nil {
		s.cfgMu.Unlock()
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "config unavailable"})
		return
	}
	srv, ok := s.cfg.MCPServers[name]
	if !ok {
		s.cfgMu.Unlock()
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "server not found"})
		return
	}
	previous := cloneMCPServers(s.cfg.MCPServers)
	updated := cloneMCPServer(srv)
	updated.Disabled = !req.Enabled
	s.cfg.MCPServers[name] = updated
	if err := config.SaveConfig(s.cfg); err != nil {
		s.cfg.MCPServers = previous
		s.cfgMu.Unlock()
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	s.cfgMu.Unlock()

	if err := s.reloadMCPAndRebuild(); err != nil {
		config.Logger().Printf("[web] mcp toggle reload failed: %v", err)
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "name": name, "enabled": req.Enabled})
}

// handleMCPLogin starts the OAuth authorization flow for an HTTP/SSE server in
// the background and opens the user's browser. Progress is polled via
// handleMCPLoginStatus.
func (s *Server) handleMCPLogin(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	s.cfgMu.Lock()
	var srv *config.MCPServer
	if s.cfg != nil {
		srv = cloneMCPServer(s.cfg.MCPServers[name])
	}
	s.cfgMu.Unlock()
	if srv == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "server not found"})
		return
	}
	if srv.URL == "" || (srv.Type != "http" && srv.Type != "sse") {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "OAuth login only applies to http/sse servers"})
		return
	}

	s.mu.Lock()
	if existing := s.mcpLogins[name]; existing != nil && existing.Status == "pending" {
		s.mu.Unlock()
		writeJSON(w, http.StatusConflict, map[string]string{"error": "a login is already in progress"})
		return
	}
	s.mcpLogins[name] = &mcpLoginState{Status: "pending"}
	s.mu.Unlock()

	go s.runMCPLogin(name)
	writeJSON(w, http.StatusOK, map[string]any{"status": "pending"})
}

func (s *Server) setMCPLogin(name, status, msg string) {
	s.mu.Lock()
	st := s.mcpLogins[name]
	if st == nil {
		st = &mcpLoginState{}
		s.mcpLogins[name] = st
	}
	st.Status = status
	st.Message = msg
	s.mu.Unlock()
}

func (s *Server) runMCPLogin(name string) {
	root := s.rootCtx()
	if root == nil {
		root = context.Background()
	}
	ctx, cancel := context.WithTimeout(root, 5*time.Minute)
	defer cancel()

	s.cfgMu.Lock()
	var srv *config.MCPServer
	if s.cfg != nil {
		srv = cloneMCPServer(s.cfg.MCPServers[name])
	}
	s.cfgMu.Unlock()
	if srv == nil {
		s.setMCPLogin(name, "error", "server not found")
		return
	}
	started := srv.Clone()

	err := tools.PerformMCPOAuthLogin(ctx, name, srv, func(authURL string) {
		s.mu.Lock()
		if st := s.mcpLogins[name]; st != nil {
			st.AuthURL = authURL
		}
		s.mu.Unlock()
		s.wsBroker.Broadcast(WSEvent{Type: "mcp_login", Data: map[string]string{"name": name, "auth_url": authURL}})
		openBrowser(authURL)
	})
	if err != nil {
		status := "error"
		if errors.Is(err, tools.ErrOAuthNeedsClientID) {
			status = "needs_client_id"
		}
		safeMessage := redactMCPServerSecrets(err.Error(), srv)
		s.setMCPLogin(name, status, safeMessage)
		config.Logger().Printf("[web] mcp login %q failed: %s", name, safeMessage)
		return
	}

	// Bind the login to exactly the settings that opened the browser.
	s.cfgMu.Lock()
	var live *config.MCPServer
	if s.cfg != nil {
		live = s.cfg.MCPServers[name]
	}
	if !reflect.DeepEqual(live, started) {
		s.cfgMu.Unlock()
		_ = tools.DeleteMCPOAuthToken(tools.MCPAuthBinding(name, srv))
		s.setMCPLogin(name, "error", "server changed during OAuth login; sign in again")
		return
	}
	previousOAuth := live.OAuth
	live.OAuth = srv.OAuth
	var saveErr error
	if saveErr = config.SaveConfig(s.cfg); saveErr != nil {
		live.OAuth = previousOAuth
	}
	s.cfgMu.Unlock()
	if saveErr != nil {
		_ = tools.DeleteMCPOAuthToken(tools.MCPAuthBinding(name, srv))
		s.setMCPLogin(name, "error", "failed to save OAuth configuration")
		config.Logger().Printf("[web] mcp login %q: save config failed: %v", name, saveErr)
		return
	}

	if reErr := s.reloadMCPAndRebuild(); reErr != nil {
		config.Logger().Printf("[web] mcp login %q: reload failed: %v", name, reErr)
	}
	s.setMCPLogin(name, "authorized", "")
	s.wsBroker.Broadcast(WSEvent{Type: "mcp_changed", Data: map[string]string{"name": name}})
}

func (s *Server) handleMCPLoginStatus(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	s.mu.RLock()
	st := s.mcpLogins[name]
	var snapshot mcpLoginState
	if st != nil {
		snapshot = *st
	}
	s.mu.RUnlock()
	if st == nil {
		writeJSON(w, http.StatusOK, map[string]string{"status": "idle"})
		return
	}
	writeJSON(w, http.StatusOK, snapshot)
}
