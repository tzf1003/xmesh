package hosted

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/tzf1003/xmesh/internal/mcpmux"
	"github.com/tzf1003/xmesh/internal/oauth"
	"github.com/tzf1003/xmesh/internal/saaswire"
)

const workspaceProtocol = "xmesh-workspace-v1"

// A tab has one transport-authenticated caller for its entire lifetime.
// Neither transfer IDs nor terminal ownership can migrate to a new tab.
type workspace struct {
	releaseAccess func()
	ws            *websocket.Conn
	tenant        *tenant
	device        deviceView
	peer          downstream
	scopes        []string
	agentDone     <-chan struct{}
	catalog       map[string]string // published name -> actual backend
	signedIn      func() bool

	mu       sync.Mutex
	calls    map[uint64]context.CancelFunc
	terminal string
	opening  bool
}

type workspaceCall struct {
	ID     uint64          `json:"id"`
	Tool   string          `json:"tool"`
	Args   json.RawMessage `json:"arguments"`
	Cancel uint64          `json:"cancel"`
}

type workspaceReply struct {
	ID     uint64     `json:"id,omitempty"`
	Error  string     `json:"error,omitempty"`
	Result mcp.Result `json:"result,omitempty"`
}

func (p *Platform) workspace(w http.ResponseWriter, r *http.Request) {
	owner, ok := p.accounts.Current(r)
	if !ok {
		reject(w, 401, "login_required")
		return
	}
	if len(r.Header.Values("Origin")) != 1 || r.Header.Get("Origin") != p.opts.Issuer {
		reject(w, 403, "invalid_origin")
		return
	}
	if r.Method != "GET" || r.URL.RawQuery != "" || r.Header.Get("Sec-WebSocket-Protocol") != workspaceProtocol {
		reject(w, 400, "invalid_request")
		return
	}
	t, err := p.getTenant(owner.TenantID)
	if err != nil {
		reject(w, 503, "tenant_unavailable")
		return
	}
	select {
	case t.workspaces <- struct{}{}:
		defer func() { <-t.workspaces }()
	default:
		reject(w, 429, "workspace_limit")
		return
	}
	ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{workspaceProtocol}})
	if err != nil {
		return
	}
	defer ws.CloseNow()
	ctx, stop := context.WithCancel(t.ctx)
	defer stop()
	s := &workspace{ws: ws, tenant: t, scopes: p.opts.Scopes, calls: make(map[uint64]context.CancelFunc), signedIn: func() bool {
		a, ok := p.accounts.Current(r)
		return ok && a.TenantID == t.id
	}}
	defer func() {
		if s.releaseAccess != nil {
			s.releaseAccess()
		}
	}()
	setup, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	if code := s.connect(setup, stop, p.opts.SaaSWorkspaceGrants); code != "" {
		s.send(ctx, workspaceReply{Error: code})
		return
	}
	cancel()
	defer s.peer.bridge.Close()
	s.serve(ctx, stop)
}

func (s *workspace) send(ctx context.Context, value any) bool {
	write, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	return wsjson.Write(write, s.ws, value) == nil
}

// Extra owner permissions live only as long as the matching authenticated
// management channel. The Agent still enforces its local file and PTY grants.
func (s *workspace) addManagedGrants(grants []string) {
	d := s.device
	if len(grants) == 0 || (!oauth.Allows(grants, d.Name, "fs_write", "") && !oauth.Allows(grants, d.Name, "pty_open", "")) {
		return
	}
	t := s.tenant
	t.enrollment.Lock()
	defer t.enrollment.Unlock()
	ch := t.agents[d.ID]
	if ch == nil || ch.mux == nil || ch.generation != d.Generation || ch.ctx.Err() != nil {
		return
	}
	s.agentDone = ch.ctx.Done()
	s.scopes = slices.Concat(s.scopes, grants)
}

func (s *workspace) connect(ctx context.Context, invalidate context.CancelFunc, grants []string) string {
	s.ws.SetReadLimit(1024)
	kind, raw, err := s.ws.Read(ctx)
	var hello struct {
		DeviceID string `json:"device_id"`
	}
	if err != nil || kind != websocket.MessageText || !saaswire.Decode(raw, &hello) || hello.DeviceID == "" {
		return "invalid_request"
	}
	if !s.signedIn() {
		return "login_required"
	}
	t := s.tenant
	for _, d := range t.devices() {
		if d.ID == hello.DeviceID {
			s.device = d
			break
		}
	}
	d := s.device
	if d.ID == "" {
		return "unknown_device"
	}
	if !d.Online {
		return "device_unavailable"
	}
	if !t.inPlan(d.ID) {
		return "device_limit"
	}
	if !oauth.Allows(s.scopes, "", "devices_list", "") {
		return "policy_denied"
	}
	s.releaseAccess = t.maintenance.enter(d.ID, false)
	if s.releaseAccess == nil {
		return "agent_busy"
	}
	s.addManagedGrants(grants)
	peer, err := t.openPeer(ctx, d, saaswire.WorkspaceClient, mcpmux.Options{Changed: invalidate})
	if err != nil {
		return "device_unavailable"
	}
	tools, err := peer.bridge.Tools(ctx)
	if err != nil || peer.session.Closed() || !t.reg.active(t.id, d.ID) || !s.signedIn() {
		peer.bridge.Close()
		return "device_unavailable"
	}
	s.catalog = make(map[string]string)
	visible := []*mcp.Tool{}
	external := []string{}
	for _, tool := range tools {
		if tool == nil || !mcpmux.ValidMCPToolName(tool.Name) {
			continue
		}
		backend := mcpmux.ToolBackend(tool)
		if !allowed(s.scopes, d.Name, tool.Name, backend) {
			continue
		}
		if strings.HasPrefix(mcpmux.CanonicalToolBase(tool.Name), "pty_") &&
			(backend != "" || !slices.Contains([]string{"pty_open", "pty_read", "pty_write", "pty_resize", "pty_signal", "pty_close"}, tool.Name)) {
			continue
		}
		if _, duplicate := s.catalog[tool.Name]; duplicate {
			continue
		}
		s.catalog[tool.Name] = backend
		if backend != "" {
			external = append(external, tool.Name)
		}
		visible = append(visible, &mcp.Tool{Name: tool.Name, Description: tool.Description, InputSchema: tool.InputSchema})
	}
	s.peer = peer
	if !s.send(ctx, map[string]any{"device_id": d.ID, "alias": d.Name, "tools": visible, "external": external,
		"terminal_scope": oauth.Allows(s.scopes, d.Name, "pty_open", ""),
		"write_scope":    oauth.Allows(s.scopes, d.Name, "fs_write", "")}) {
		peer.bridge.Close()
		return "device_unavailable"
	}
	return ""
}

func (s *workspace) authorized() bool {
	select {
	case <-s.agentDone:
		return false
	default:
	}
	grant, ok := s.tenant.trust.Find(s.device.ID)
	return ok && grant.Generation == s.device.Generation && !s.peer.session.Closed() &&
		s.tenant.reg.active(s.tenant.id, s.device.ID) && s.tenant.inPlan(s.device.ID)
}

// Device links retain logical sessions during the recovery window. The
// interactive console needs a live carrier before it can accept more input.
func (s *workspace) online() bool {
	state := s.tenant.links.Activity(s.device.ID).State
	return state == "online" || state == "unstable"
}

// Recheck idle connections too. Cancelling a tab interrupts waiting reads and
// outstanding device calls. A changed catalog requires a fresh connection.
func (s *workspace) watch(ctx context.Context, stop context.CancelFunc) {
	tick := time.NewTicker(15 * time.Second)
	defer tick.Stop()
	link := time.NewTicker(2 * time.Second)
	defer link.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.agentDone:
			stop()
			return
		case <-link.C:
			if !s.online() || s.peer.session.Closed() {
				stop()
				return
			}
		case <-tick.C:
			if !s.signedIn() {
				s.send(ctx, workspaceReply{Error: "login_required"})
				stop()
				return
			}
			if !s.authorized() {
				stop()
				return
			}
			ping, cancel := context.WithTimeout(ctx, 10*time.Second)
			err := s.ws.Ping(ping)
			cancel()
			if err != nil {
				stop()
				return
			}
		}
	}
}

func (s *workspace) serve(ctx context.Context, stop context.CancelFunc) {
	var running sync.WaitGroup
	running.Go(func() { s.watch(ctx, stop) })
	defer func() {
		stop()
		running.Wait()
		// End the tab's process even on a lost browser connection. Recheck
		// trust, admission and quota as for an explicit terminal close.
		if s.terminal != "" && s.authorized() && s.online() {
			end, cancel := context.WithTimeout(s.tenant.ctx, 2*time.Second)
			defer cancel()
			args, _ := json.Marshal(map[string]string{"session_id": s.terminal})
			_, _ = s.invoke(end, workspaceCall{Tool: "pty_close", Args: args})
		}
	}()
	// Holds one 1 MiB file block after base64 encoding and JSON framing.
	s.ws.SetReadLimit(2 << 20)
	var last uint64
	for {
		idle, cancel := context.WithTimeout(ctx, 15*time.Minute)
		kind, raw, err := s.ws.Read(idle)
		cancel()
		if err != nil {
			return
		}
		var req workspaceCall
		if kind != websocket.MessageText || !saaswire.Decode(raw, &req) {
			s.send(ctx, workspaceReply{Error: "invalid_request"})
			return
		}
		if !s.signedIn() {
			s.send(ctx, workspaceReply{ID: req.ID, Error: "login_required"})
			return
		}
		if !s.online() || !s.authorized() {
			s.send(ctx, workspaceReply{Error: "device_unavailable"})
			return
		}
		if req.Cancel > 0 && req.ID == 0 && req.Tool == "" && req.Args == nil {
			s.mu.Lock()
			if cancel := s.calls[req.Cancel]; cancel != nil {
				cancel()
			}
			s.mu.Unlock()
			continue
		}
		if req.Cancel != 0 || req.ID <= last || req.ID >= 1<<53 || req.Tool == "" || len(req.Args) == 0 || req.Args[0] != '{' {
			s.send(ctx, workspaceReply{ID: req.ID, Error: "invalid_request"})
			return
		}
		last = req.ID
		if _, ok := s.catalog[req.Tool]; !ok {
			if !s.send(ctx, workspaceReply{ID: req.ID, Error: "tool_unavailable"}) {
				return
			}
			continue
		}
		s.mu.Lock()
		if len(s.calls) >= 6 {
			s.mu.Unlock()
			if !s.send(ctx, workspaceReply{ID: req.ID, Error: "workspace_busy"}) {
				return
			}
			continue
		}
		call, cancel := context.WithTimeout(ctx, 90*time.Second)
		s.calls[req.ID] = cancel
		if req.Tool == "pty_open" || req.Tool == "pty_close" {
			// Keep lifecycle receipts so an individually cancelled request
			// cannot make the tab lose ownership of a running process.
			s.calls[req.ID] = nil
		}
		s.mu.Unlock()
		running.Go(func() {
			defer cancel()
			reply := s.call(call, req)
			s.mu.Lock()
			delete(s.calls, req.ID)
			s.mu.Unlock()
			if !s.signedIn() {
				reply = workspaceReply{ID: req.ID, Error: "login_required"}
			} else if !s.authorized() {
				reply = workspaceReply{ID: req.ID, Error: "device_unavailable"}
			}
			if !s.send(ctx, reply) || reply.Error == "login_required" || reply.Error == "device_unavailable" {
				stop()
			}
		})
	}
}

func (s *workspace) invoke(ctx context.Context, req workspaceCall) (mcp.Result, error) {
	// A terminal polls continuously. Opening and closing it is history, the
	// keystrokes and screen reads in between are not.
	ctx = context.WithValue(ctx, callerKey{}, caller{tool: req.Tool, client: "控制台",
		quiet: req.Tool == "pty_read" || req.Tool == "pty_write" || req.Tool == "pty_resize"})
	return s.tenant.metered(ctx, req.Args, func(ctx context.Context) (mcp.Result, error) {
		return s.tenant.dispatch(ctx, s.scopes, s.device, s.peer, req.Tool, s.catalog[req.Tool], req.Args, mcpmux.Progress{})
	})
}

func (s *workspace) call(ctx context.Context, req workspaceCall) workspaceReply {
	reply := workspaceReply{ID: req.ID}
	if strings.HasPrefix(req.Tool, "pty_") {
		if !s.allowTerminal(req) {
			reply.Error = "terminal_unavailable"
			return reply
		}
		defer func() { s.updateTerminal(req, reply.Result) }()
	}
	out, err := s.invoke(ctx, req)
	switch {
	case err != nil || ctx.Err() != nil:
		reply.Error = "call_interrupted"
	default:
		reply.Result = out
	}
	return reply
}

// Native PTY reads can observe other callers. The console confines all PTY
// operations to the single session created on this socket.
func (s *workspace) allowTerminal(req workspaceCall) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if req.Tool == "pty_open" {
		var params struct {
			Cols int    `json:"cols"`
			Rows int    `json:"rows"`
			CWD  string `json:"cwd"`
		}
		if s.terminal != "" || s.opening || !saaswire.Decode(req.Args, &params) {
			return false
		}
		s.opening = true
		return true
	}
	// Decode using exact field names before forwarding. The Agent also
	// unmarshals into a struct, so checking just one key in a map is insufficient.
	var params struct {
		SessionID string `json:"session_id"`
		Data      string `json:"data"`
		Cursor    uint64 `json:"cursor"`
		MaxBytes  int    `json:"max_bytes"`
		WaitMS    int    `json:"wait_ms"`
		Cols      int    `json:"cols"`
		Rows      int    `json:"rows"`
		Signal    string `json:"signal"`
	}
	return s.terminal != "" && saaswire.Decode(req.Args, &params) && params.SessionID == s.terminal
}

func (s *workspace) updateTerminal(req workspaceCall, out mcp.Result) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if req.Tool == "pty_open" {
		s.opening = false
	}
	reply, ok := out.(*mcp.CallToolResult)
	if !ok || reply == nil || reply.IsError {
		return
	}
	data, _ := reply.StructuredContent.(map[string]any)
	if req.Tool == "pty_open" {
		s.terminal, _ = data["session_id"].(string)
	} else if req.Tool == "pty_close" || req.Tool == "pty_read" && data["eof"] == true {
		var args struct {
			ID string `json:"session_id"`
		}
		if json.Unmarshal(req.Args, &args) == nil && args.ID == s.terminal {
			s.terminal = ""
		}
	}
}
