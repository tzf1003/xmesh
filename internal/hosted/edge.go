package hosted

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/tzf1003/xmesh/internal/devicelink"
	"github.com/tzf1003/xmesh/internal/mcpmux"
	"github.com/tzf1003/xmesh/internal/oauth"
)

// Every tenant owns a separate HTTP session namespace. The SDK also checks
// the OAuth grant and effective scopes when an existing MCP session is used.
func (t *tenant) mcpHandler() http.Handler {
	stream := mcp.NewStreamableHTTPHandler(func(r *http.Request) *mcp.Server {
		token, ok := oauth.FromContext(r.Context())
		if !ok {
			return nil
		}
		return t.newView(token)
	}, &mcp.StreamableHTTPOptions{SessionTimeout: 15 * time.Minute, MaxRequestBodyBytes: 16 << 20})
	verified := auth.RequireBearerToken(func(ctx context.Context, _ string, _ *http.Request) (*auth.TokenInfo, error) {
		tok, ok := oauth.FromContext(ctx)
		if !ok || tok.Family == "" {
			return nil, auth.ErrInvalidToken
		}
		scopes := slices.Clone(tok.Scopes)
		slices.Sort(scopes)
		key := fmt.Sprintf("%x", sha256.Sum256([]byte(strings.Join([]string{t.id, tok.ClientID, tok.Family, strings.Join(scopes, " ")}, "\x00"))))
		return &auth.TokenInfo{UserID: key, Scopes: scopes, Expiration: tok.Expires}, nil
	}, nil)(stream)
	return http.NewCrossOriginProtection().Handler(verified)
}

type downstream struct {
	generation uint64
	bridge     *mcpmux.Bridge
	session    *devicelink.Session
}
type view struct {
	tenant    *tenant
	token     oauth.Token
	server    *mcp.Server
	once      sync.Once
	mu        sync.Mutex
	closed    bool
	peers     map[string]downstream
	jobs      map[string]*refreshJob
	refreshMu sync.Mutex
	answered  map[string]bool      // devices whose tool list arrived, guarded by mu
	missed    map[string]time.Time // when a device outlasted the long wait, guarded by mu
	exposed   map[string][32]byte
	catalog   []target
}

func (t *tenant) newView(tok oauth.Token) *mcp.Server {
	v := &view{tenant: t, token: tok, peers: make(map[string]downstream), jobs: map[string]*refreshJob{}, answered: map[string]bool{}, missed: map[string]time.Time{}, exposed: make(map[string][32]byte)}
	v.server = mcp.NewServer(&mcp.Implementation{Name: "xmesh-server", Version: "1"}, &mcp.ServerOptions{Capabilities: &mcp.ServerCapabilities{Tools: &mcp.ToolCapabilities{ListChanged: true}}})
	if oauth.Allows(tok.Scopes, "", "devices_list", "") {
		v.server.AddTool(&mcp.Tool{Name: "devices_list", Description: "List the devices bound to this workspace and their connection status.", InputSchema: map[string]any{"type": "object", "additionalProperties": false}}, func(ctx context.Context, r *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return result(map[string]any{"devices": t.devices()}, false), nil
		})
	}
	v.addSelectors()
	v.server.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, r mcp.Request) (mcp.Result, error) {
			if method == "tools/list" || method == "tools/call" {
				upstream := r.GetSession().(*mcp.ServerSession)
				v.once.Do(func() { go func() { _ = upstream.Wait(); v.close() }() })
				if method == "tools/list" {
					v.refresh(ctx, upstream, nil)
				} else if call := r.(*mcp.CallToolRequest).Params; call.Name != "devices_list" && !v.routable(call.Name, call.Arguments) {
					v.refresh(ctx, upstream, func() bool { return v.routable(call.Name, call.Arguments) })
				}
				if method == "tools/call" {
					call := r.(*mcp.CallToolRequest).Params
					from := caller{tool: call.Name}
					if info := upstream.InitializeParams(); info != nil && info.ClientInfo != nil {
						from.client = info.ClientInfo.Name
					}
					return t.metered(context.WithValue(ctx, callerKey{}, from), call.Arguments, func(ctx context.Context) (mcp.Result, error) {
						return next(ctx, method, r)
					})
				}
			}
			return next(ctx, method, r)
		}
	})
	return v.server
}

// The console and OAuth MCP surface share the same quota, trace and usage events.
func (t *tenant) metered(ctx context.Context, args json.RawMessage, call func(context.Context) (mcp.Result, error)) (mcp.Result, error) {
	if e := t.billing.Admit(t.id); e != nil {
		return result(map[string]string{"error": "quota_unavailable"}, true), nil
	}
	start := time.Now()
	from, _ := ctx.Value(callerKey{}).(caller)
	ev := &UsageEvent{TenantContext: TenantContext{TenantID: t.id, TraceID: newTraceID()}, ToolGroup: "gateway", Tool: from.tool, Client: from.client}
	reply, e := call(context.WithValue(ctx, usageKey{}, ev))
	ev.Failed = e != nil
	if reply, ok := reply.(*mcp.CallToolResult); ok && reply != nil {
		if reply.Meta == nil {
			reply.Meta = mcp.Meta{}
		}
		reply.Meta["xmesh/trace_id"] = ev.TraceID
		ev.Failed = ev.Failed || reply.IsError
	}
	encoded, _ := json.Marshal(reply)
	ev.RxBytes, ev.TxBytes, ev.Duration = int64(len(args)), int64(len(encoded)), time.Since(start)
	if t.usage != nil {
		t.usage(*ev)
	}
	if !from.quiet && t.control != nil {
		t.control.recordCall(*ev)
	}
	if err := t.billing.Record(t.id, ev.RxBytes, ev.TxBytes); err != nil {
		slog.Warn("usage write failed")
	}
	return reply, e
}

func result(x any, bad bool) *mcp.CallToolResult {
	b, _ := json.Marshal(x)
	return &mcp.CallToolResult{IsError: bad, StructuredContent: x, Content: []mcp.Content{&mcp.TextContent{Text: string(b)}}}
}
func (v *view) forward(d deviceView, peer downstream, tool, backend string) mcp.ToolHandler {
	return func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return v.tenant.dispatch(ctx, v.token.Scopes, d, peer, tool, backend, req.Params.Arguments,
			mcpmux.Progress{Original: req.Params.GetProgressToken(), Send: req.Session.NotifyProgress})
	}
}

func (t *tenant) dispatch(ctx context.Context, scopes []string, d deviceView, peer downstream, tool, backend string, raw json.RawMessage, progress mcpmux.Progress) (*mcp.CallToolResult, error) {
	denied := func() (*mcp.CallToolResult, error) {
		return result(map[string]string{"error": "policy_denied"}, true), nil
	}
	grant, ok := t.trust.Find(d.ID)
	if !ok || grant.Generation != d.Generation || peer.generation != d.Generation || !t.reg.active(t.id, d.ID) || peer.session.Closed() {
		return denied()
	}
	args := map[string]json.RawMessage{}
	if len(raw) > 0 && json.Unmarshal(raw, &args) != nil {
		return denied()
	}
	target := backend
	if strings.HasPrefix(tool, "backend_") || strings.HasPrefix(tool, "backend.") {
		if target == "" {
			_ = json.Unmarshal(args["name"], &target)
		}
	}
	if !allowed(scopes, d.Name, tool, backend) || (backend == "" && !oauth.Allows(scopes, d.Name, tool, target)) || !oauth.AllowsArguments(scopes, d.Name, tool, args) {
		return denied()
	}
	ev := ctx.Value(usageKey{}).(*UsageEvent)
	// Selectors such as tools_call are recorded as the tool they reach.
	ev.DeviceID, ev.ToolGroup, ev.Tool = d.ID, toolGroup(tool, backend), tool
	if !t.admit(ctx, ev.TenantContext, "call") || !t.inPlan(d.ID) {
		return denied()
	}
	ctx = mcpmux.WithTraceID(ctx, ev.TraceID)
	out, e := peer.bridge.Call(ctx, tool, args, progress)
	if e != nil {
		if errors.Is(e, context.Canceled) {
			return nil, context.Canceled
		}
		return result(map[string]string{"error": "device_unavailable"}, true), nil
	}
	return out, nil
}
