package saasagent

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/tzf1003/xmesh/internal/mcpmux"
	"github.com/tzf1003/xmesh/internal/oauth"
	"github.com/tzf1003/xmesh/internal/saaslink"
	"github.com/tzf1003/xmesh/internal/saaswire"
)

type Login interface {
	Token(context.Context) (string, error)
	LocalToken() string
	LocalTokenRef() string
}

type connector struct {
	service *Service
	login   Login
	monitor *saaslink.Monitor
	root    context.Context
	caller  *saaslink.Caller
	mu      sync.Mutex
	calls   map[string]*callState
}
type callState struct {
	hash         [32]byte
	until        time.Time
	state, trace string
}

var requestID = regexp.MustCompile(`^[0-9a-f]{32}$`)

type localListener struct {
	url     string
	monitor *saaslink.Monitor
	done    chan struct{}
	stop    func()
}

func (s *Service) listen(ctx context.Context, login Login) (*localListener, error) {
	if len(login.LocalToken()) < 32 {
		return nil, errors.New("本地连接器需要有效的钥匙串授权")
	}
	s.mu.RLock()
	port := s.settings.ConnectorPort
	s.mu.RUnlock()
	automatic := port == 0
	if automatic {
		port = 17689
	}
	ln, err := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil && automatic {
		ln, err = net.Listen("tcp4", "127.0.0.1:0")
	}
	if err != nil {
		return nil, err
	}
	address := ln.Addr().String()
	url := "http://" + address + "/mcp"
	monitor := new(saaslink.Monitor)
	monitor.Init(s.opt.Binding.Server, url)
	monitor.Online(true)
	c := &connector{service: s, login: login, monitor: monitor, root: ctx, caller: s.network.Caller(ctx, monitor), calls: make(map[string]*callState)}
	server := &http.Server{Handler: c.handler(address), BaseContext: func(net.Listener) context.Context { return ctx }, ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 45 * time.Second, MaxHeaderBytes: 16 << 10}
	config := map[string]any{"mcpServers": map[string]any{"xmesh": map[string]any{"type": "http", "url": url, "headers": map[string]string{"Authorization": "Bearer ${XMESH_LOCAL_TOKEN}"}}}}
	exe, err := os.Executable()
	if err != nil {
		ln.Close()
		return nil, err
	}
	stdio := map[string]any{"mcpServers": map[string]any{"xmesh": map[string]any{"command": exe, "args": []string{"connector", "stdio", "--server", s.opt.Binding.Server}}}}
	if err := WritePrivate(filepath.Join(s.opt.State, "mcp-stdio.json"), stdio); err != nil {
		ln.Close()
		return nil, err
	}
	path := filepath.Join(s.opt.State, "mcp.json")
	if err = WritePrivate(path, config); err == nil {
		err = WritePrivate(filepath.Join(s.opt.State, "connector.json"), map[string]string{"url": url, "local_token_ref": login.LocalTokenRef()})
	}
	if err != nil {
		ln.Close()
		return nil, err
	}
	done := make(chan struct{})
	go func() { defer close(done); _ = server.Serve(ln) }()
	return &localListener{url, monitor, done, func() { server.Close(); <-done; os.Remove(filepath.Join(s.opt.State, "connector.json")) }}, nil
}
func (c *connector) handler(address string) http.Handler {
	s := c.service
	stream := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return c.tools() }, &mcp.StreamableHTTPOptions{SessionTimeout: 15 * time.Minute, MaxRequestBodyBytes: 16 << 20})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		host, _, _ := net.SplitHostPort(r.RemoteAddr)
		if host != "127.0.0.1" || r.Host != address || len(r.Header.Values("Origin")) != 0 || r.URL.RawQuery != "" || r.URL.RawPath != "" {
			w.WriteHeader(403)
			return
		}
		if r.URL.Path == "/healthz" && r.Method == "GET" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true}`))
			return
		}
		token := c.login.LocalToken()
		if token == "" || len(r.Header.Values("Authorization")) != 1 || subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+token)) != 1 {
			w.WriteHeader(401)
			return
		}
		switch r.URL.Path {
		case "/status":
			if r.Method != "GET" {
				w.WriteHeader(405)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(s.connectorStatus())
		case "/mcp":
			stream.ServeHTTP(w, r)
		default:
			http.NotFound(w, r)
		}
	})
}
func answer(v any, bad bool) (*mcp.CallToolResult, error) {
	b, _ := json.Marshal(v)
	return &mcp.CallToolResult{IsError: bad, StructuredContent: v, Content: []mcp.Content{&mcp.TextContent{Text: string(b)}}}, nil
}
func failure(code string) (*mcp.CallToolResult, error) {
	return answer(map[string]string{"error": code}, true)
}
func (c *connector) tools() *mcp.Server {
	s := mcp.NewServer(&mcp.Implementation{Name: "xmesh-connector", Version: c.service.opt.Version}, nil)
	text := map[string]string{"type": "string"}
	id := map[string]string{"type": "string", "pattern": requestID.String()}
	add := func(name, description string, props map[string]any, required ...string) {
		schema := map[string]any{"type": "object", "additionalProperties": false}
		if len(props) != 0 {
			schema["properties"] = props
		}
		if len(required) != 0 {
			schema["required"] = required
		}
		s.AddTool(&mcp.Tool{Name: name, Description: description, InputSchema: schema}, c.handle)
	}
	add("devices_list", "List devices available to this connector.", nil)
	add("tools_search", "List the authorized tools and schemas of one device alias or ID.", map[string]any{"device": text, "pattern": text}, "device")
	add("tools_call", "Call an authorized tool. Use a unique request_id for each mutation and check request_status after an interruption.", map[string]any{"device": text, "tool": text, "arguments": map[string]string{"type": "object"}, "request_id": id}, "device", "tool")
	add("request_status", "Check an operation in the two-minute recovery window. An unknown outcome requires reconciliation before any retry.", map[string]any{"request_id": id}, "request_id")
	return s
}

type query struct {
	Device    string                     `json:"device"`
	Tool      string                     `json:"tool"`
	Pattern   string                     `json:"pattern"`
	Arguments map[string]json.RawMessage `json:"arguments"`
	Request   string                     `json:"request_id"`
}

func (c *connector) handle(ctx context.Context, r *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	defer c.service.connectorControl.notify()
	var in query
	if len(r.Params.Arguments) > 0 && !saaswire.Decode(r.Params.Arguments, &in) {
		return failure("invalid_request")
	}
	if r.Params.Name == "request_status" {
		return c.status(in.Request)
	}
	if r.Params.Name == "tools_call" && in.Tool == "" {
		return failure("invalid_request")
	}
	// Preserve the activated binding and the selected compatibility policy.
	call, stop := context.WithTimeout(c.root, 60*time.Second)
	cancel := context.AfterFunc(ctx, stop)
	defer cancel()
	defer stop()
	token, err := c.login.Token(call)
	if err != nil {
		return failure("login_required")
	}
	devices, err := c.service.network.Devices(call, token)
	if err != nil {
		return failure("platform_unavailable")
	}
	if r.Params.Name == "devices_list" {
		return answer(map[string]any{"devices": devices}, false)
	}
	for _, d := range devices {
		if in.Device != d.Name && in.Device != d.ID {
			continue
		}
		if !d.Online {
			c.monitor.Offline()
			return failure("agent_unavailable")
		}
		return c.forward(call, r, in, token, d)
	}
	return failure("unknown_device")
}
func (c *connector) status(id string) (*mcp.CallToolResult, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if v := c.calls[id]; v != nil && time.Now().Before(v.until) {
		return answer(map[string]string{"request_id": id, "state": v.state, "trace_id": v.trace}, false)
	}
	return answer(map[string]string{"request_id": id, "state": "unknown"}, false)
}
func (c *connector) forward(ctx context.Context, r *mcp.CallToolRequest, in query, token string, d saaswire.Device) (*mcp.CallToolResult, error) {
	op := "catalog"
	if r.Params.Name == "tools_call" {
		op = "call"
	}
	if op == "call" {
		if in.Request == "" {
			var b [16]byte
			rand.Read(b[:])
			in.Request = hex.EncodeToString(b[:])
		}
		if !requestID.MatchString(in.Request) {
			return failure("invalid_request")
		}
		raw, _ := json.Marshal(in)
		h := sha256.Sum256(raw)
		c.mu.Lock()
		now := time.Now()
		for id, item := range c.calls {
			if now.After(item.until) {
				delete(c.calls, id)
			}
		}
		if old := c.calls[in.Request]; old != nil {
			c.mu.Unlock()
			if old.hash != h {
				return failure("request_id_conflict")
			}
			return c.status(in.Request)
		}
		if len(c.calls) >= 4096 {
			c.mu.Unlock()
			return failure("connector_busy")
		}
		state := &callState{hash: h, until: now.Add(3 * time.Minute), state: "running"}
		c.calls[in.Request] = state
		c.mu.Unlock()
		defer func() {
			c.mu.Lock()
			defer c.mu.Unlock()
			if state.state == "running" {
				state.state = "not_submitted"
			}
			state.until = time.Now().Add(2 * time.Minute)
		}()
	}
	link, bridge, tools, err := c.prepare(ctx, token, d, op)
	if errors.Is(err, saaslink.ErrQuota) {
		return failure("quota_unavailable")
	}
	if err != nil {
		return failure("agent_unavailable")
	}
	defer func() { link.CloseWithError(transportFailure(err)) }()
	defer bridge.Close()
	claims := link.Claims
	list := []*mcp.Tool{}
	allowed := false
	for _, tool := range tools {
		if mcpmux.ToolBackend(tool) != "" || !oauth.Allows(claims.Scopes, d.Name, tool.Name, "") {
			continue
		}
		if tool.Name == in.Tool {
			allowed = true
		}
		if in.Pattern == "*" || strings.Contains(strings.ToLower(tool.Name), strings.ToLower(in.Pattern)) {
			list = append(list, tool)
		}
	}
	if op == "catalog" {
		return answer(map[string]any{"tools": list}, false)
	}
	if !allowed || !oauth.AllowsArguments(claims.Scopes, d.Name, in.Tool, in.Arguments) {
		return failure("policy_denied")
	}
	if in.Arguments == nil {
		in.Arguments = map[string]json.RawMessage{}
	}
	c.mu.Lock()
	v := c.calls[in.Request]
	v.trace = claims.Session
	v.state = "unknown"
	c.mu.Unlock()
	reply, err := bridge.Call(mcpmux.WithTraceID(ctx, claims.Session), in.Tool, in.Arguments, mcpmux.Progress{Original: r.Params.GetProgressToken(), Send: r.Session.NotifyProgress})
	if err == nil && reply == nil {
		err = saaslink.ErrOffline
	}
	if err != nil {
		return answer(map[string]string{"error": "outcome_unknown", "request_id": in.Request, "trace_id": claims.Session}, true)
	}
	c.mu.Lock()
	v.state = "complete"
	if reply.IsError {
		v.state = "failed"
	}
	c.mu.Unlock()
	if reply.Meta == nil {
		reply.Meta = mcp.Meta{}
	}
	reply.Meta["xmesh/trace_id"] = claims.Session
	reply.Meta["xmesh/request_id"] = in.Request
	return reply, nil
}

// A peer can answer an RPC with an error over a perfectly healthy link.
func transportFailure(err error) error {
	if _, answered := mcpmux.ProtocolError(err); answered {
		return nil
	}
	return err
}

// Only initialization and catalog lookup can move to a fresh ticket. The
// tool call stays outside this loop, including when the reply is lost.
func (c *connector) prepare(ctx context.Context, token string, d saaswire.Device, op string) (*saaslink.Link, *mcpmux.Bridge, []*mcp.Tool, error) {
	for attempt := 0; ; attempt++ {
		link, err := c.caller.Open(ctx, token, d, op)
		if err != nil {
			return nil, nil, nil, err
		}
		setup, stop := context.WithTimeout(ctx, link.SetupTimeout())
		bridge, err := mcpmux.Connect(setup, link.Transport(), mcpmux.Options{})
		var tools []*mcp.Tool
		if err == nil {
			tools, err = bridge.Tools(setup)
		}
		if err != nil && setup.Err() != nil {
			err = setup.Err()
		}
		stop()
		if err == nil {
			return link, bridge, tools, nil
		}
		failure := transportFailure(err)
		link.CloseWithError(failure)
		if bridge != nil {
			bridge.Close()
		}
		if attempt != 0 || !link.Direct() || ctx.Err() != nil || failure == nil {
			return nil, nil, nil, err
		}
	}
}
