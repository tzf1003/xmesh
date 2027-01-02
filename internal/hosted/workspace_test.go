package hosted

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/tzf1003/xmesh/internal/hostwire"
	"github.com/tzf1003/xmesh/internal/oauth"
	"github.com/tzf1003/xmesh/internal/saasagent"
)

type workspaceTestClient struct {
	t     *testing.T
	ws    *websocket.Conn
	tools []string
	next  int
}

func openWorkspace(t *testing.T, f *resultFixture, opt saasagent.Options, cookie *http.Cookie, want string) *workspaceTestClient {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	ten, err := f.p.getTenant(opt.Binding.TenantID)
	if err != nil {
		t.Fatal(err)
	}
	for ten.links.Activity(opt.Binding.DeviceID).State != "online" && ctx.Err() == nil {
		time.Sleep(10 * time.Millisecond)
	}
	link := hostwire.Link{FP: opt.Binding.FP}
	h := make(http.Header)
	h.Set("Origin", f.p.opts.Issuer)
	h.Set("Cookie", cookie.String())
	ws, _, err := websocket.Dial(ctx, "wss://"+f.p.authority+"/v1/workspace", &websocket.DialOptions{
		HTTPClient: &http.Client{Transport: &http.Transport{TLSClientConfig: link.TLSConfig(nil)}},
		HTTPHeader: h, Subprotocols: []string{"xmesh-workspace-v1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ws.CloseNow() })
	ws.SetReadLimit(4 << 20)
	if err := wsjson.Write(ctx, ws, map[string]string{"device_id": opt.Binding.DeviceID}); err != nil {
		t.Fatal(err)
	}
	var reply struct {
		Device string `json:"device_id"`
		Error  string `json:"error"`
		Tools  []struct {
			Name   string
			Schema any `json:"inputSchema"`
		}
	}
	if err := wsjson.Read(ctx, ws, &reply); err != nil || reply.Error != want {
		t.Fatalf("open: %v error=%q", err, reply.Error)
	}
	c := &workspaceTestClient{t: t, ws: ws}
	if want != "" {
		return c
	}
	if reply.Device != opt.Binding.DeviceID {
		t.Fatal("wrong target")
	}
	for _, tool := range reply.Tools {
		if tool.Schema == nil {
			t.Fatalf("no input schema for %s", tool.Name)
		}
		c.tools = append(c.tools, tool.Name)
	}
	return c
}

func (c *workspaceTestClient) call(name, args, want string) map[string]any {
	c.t.Helper()
	c.next++
	ctx, cancel := context.WithTimeout(c.t.Context(), 8*time.Second)
	defer cancel()
	request := map[string]any{"id": c.next, "tool": name, "arguments": json.RawMessage(args)}
	if err := wsjson.Write(ctx, c.ws, request); err != nil {
		c.t.Fatal(err)
	}
	var reply struct {
		ID     int
		Error  string
		Result struct {
			Structured map[string]any `json:"structuredContent"`
			Meta       map[string]any `json:"_meta"`
			IsError    bool
		}
	}
	if err := wsjson.Read(ctx, c.ws, &reply); err != nil {
		c.t.Fatal(err)
	}
	if reply.Error != want || reply.ID != c.next || want == "" && (reply.Result.IsError || reply.Result.Meta["xmesh/trace_id"] == nil) {
		c.t.Fatalf("%s id=%d error=%q result error=%v code=%v", name, reply.ID, reply.Error, reply.Result.IsError, reply.Result.Structured["error"])
	}
	return reply.Result.Structured
}

func TestWorkspaceOwnerScopeAndUsage(t *testing.T) {
	f, opt := newControlAgent(t)
	for _, tc := range []struct {
		auth   bool
		origin string
		status int
	}{
		{false, f.p.opts.Issuer, 401}, {true, "https://example.invalid", 403}, {true, "", 403},
	} {
		req := httptest.NewRequest(http.MethodGet, f.p.opts.Issuer+"/v1/workspace", nil)
		req.Header.Set("Sec-WebSocket-Protocol", "xmesh-workspace-v1")
		if tc.auth {
			req.AddCookie(f.owner)
		}
		if tc.origin != "" {
			req.Header.Set("Origin", tc.origin)
		}
		w := httptest.NewRecorder()
		f.p.ServeHTTP(w, req)
		if w.Code != tc.status {
			t.Fatalf("handshake %d, want %d", w.Code, tc.status)
		}
	}
	_, other := connectAccount(t, f.p, "other@example.test")
	openWorkspace(t, f, opt, other, "unknown_device")
	c := openWorkspace(t, f, opt, f.owner, "")
	if !slices.Contains(c.tools, "sys_info") || !slices.Contains(c.tools, "fs_list") || slices.Contains(c.tools, "fs_write") || slices.Contains(c.tools, "pty_open") {
		t.Fatal(c.tools)
	}
	c.call("fs_write", `{"path":"sample","content":"text"}`, "tool_unavailable")
	c.call("pty_open", `{"cols":80,"rows":24}`, "tool_unavailable")
	res := c.call("sys_info", "{}", "")
	if res["hostname"] != "laptop" {
		t.Fatal("expected bound agent")
	}
	if got := f.p.usage.Snapshot(opt.Binding.TenantID); got.Requests != 1 || got.RxBytes == 0 || got.TxBytes == 0 {
		t.Fatal(got)
	}
	checkConnect(t, f.post("/v1/logout", "{}"), 200, "")
	c.call("sys_info", "{}", "login_required")
}

func setDeveloperAccess(t *testing.T, f *resultFixture, opt saasagent.Options) {
	t.Helper()
	for deadline := time.Now().Add(8 * time.Second); ; {
		if _, err := os.Stat(filepath.Join(opt.State, "runtime.json")); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("management channel not ready")
		}
		time.Sleep(10 * time.Millisecond)
	}
	// The Agent writes runtime.json as soon as its handshake completes, which can
	// be before the platform has published the channel that carries commands.
	ten, err := f.p.getTenant(opt.Binding.TenantID)
	if err != nil {
		t.Fatal(err)
	}
	waitAgentRegistration(t, ten, opt.Binding.DeviceID, nil)
	input := record{"revision": 1, "access": "developer", "directory": ".", "retention_days": 30}
	cmd := record{"device_id": opt.Binding.DeviceID, "request_id": newTraceID(), "action": "config.apply", "input": input}
	r := f.post("/v1/agent", string(asRaw(cmd)))
	if r.Code != 200 {
		t.Fatal("developer access", r.Code)
	}
}

func TestWorkspaceFilesAndTerminal(t *testing.T) {
	f, opt := startControlAgent(t, []string{"devices:read", "sys:*", "fs:*", "pty:*"}, func(o *saasagent.Options) {
		o.Terminal = true
	})
	setDeveloperAccess(t, f, opt)
	c := openWorkspace(t, f, opt, f.owner, "")
	if !slices.Contains(c.tools, "pty_open") || slices.Contains(c.tools, "pty_transfer") || slices.Contains(c.tools, "pty_list") {
		t.Fatal(c.tools)
	}
	c.call("fs_mkdir", `{"path":"src"}`, "")
	c.call("fs_write", `{"path":"src/sample.txt","content":"测试文件"}`, "")
	if b, err := os.ReadFile(filepath.Join(opt.Workspace, "src", "sample.txt")); err != nil || string(b) != "测试文件" {
		t.Fatal("workspace write", err)
	}
	first := c.call("fs_download", `{"path":"src/sample.txt","chunk_size":3}`, "")
	final := c.call("fs_download", `{"path":"src/sample.txt","byte_offset":3,"transfer_id":"`+first["transfer_id"].(string)+`"}`, "")
	if final["eof"] != true || final["file_bytes"] != float64(len("测试文件")) {
		t.Fatal("download did not continue")
	}
	o := c.call("pty_open", `{"cols":80,"rows":24}`, "")
	id := o["session_id"].(string)
	other := openWorkspace(t, f, opt, f.owner, "")
	other.call("pty_read", `{"session_id":"`+id+`"}`, "terminal_unavailable")
	c.call("pty_read", `{"session_id":"`+id+`","SESSION_ID":"other"}`, "terminal_unavailable")
	c.call("pty_open", `{"cols":80,"rows":24}`, "terminal_unavailable")
	c.call("pty_resize", `{"session_id":"`+id+`","cols":100,"rows":30}`, "")
	// The terminal can echo input and emit control sequences around output.
	// Only execution of the command produces the contiguous marker.
	command := "printf 'XMesh%s\\n' ConsoleTest\r"
	if runtime.GOOS == "windows" {
		command = "Write-Output ('XMesh'+'ConsoleTest')\r"
	}
	input, _ := json.Marshal(map[string]string{"session_id": id, "data": command})
	c.call("pty_write", string(input), "")
	var text strings.Builder
	var cursor any = 0
	for deadline := time.Now().Add(12 * time.Second); time.Now().Before(deadline); {
		raw, _ := json.Marshal(map[string]any{"session_id": id, "cursor": cursor, "wait_ms": 500})
		r := c.call("pty_read", string(raw), "")
		text.WriteString(r["data"].(string))
		cursor = r["next_cursor"]
		if strings.Contains(text.String(), "XMeshConsoleTest") || r["eof"] == true {
			break
		}
	}
	if !strings.Contains(text.String(), "XMeshConsoleTest") {
		t.Fatal("shell did not produce command output")
	}
	c.call("pty_close", `{"session_id":"`+id+`"}`, "")
	c.call("pty_read", `{"session_id":"`+id+`"}`, "terminal_unavailable")
}

func TestWorkspaceManagedGrants(t *testing.T) {
	f, opt := startControlAgentWithGrants(t, nil, []string{"fs:write:laptop", "pty:*"}, func(o *saasagent.Options) {
		o.Terminal = true
	})
	ten, err := f.p.getTenant(opt.Binding.TenantID)
	if err != nil {
		t.Fatal(err)
	}
	var channel *agentChannel
	for until := time.Now().Add(5 * time.Second); time.Now().Before(until); {
		ten.enrollment.Lock()
		channel = ten.agents[opt.Binding.DeviceID]
		ten.enrollment.Unlock()
		if channel != nil && channel.mux != nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if channel == nil || channel.mux == nil {
		t.Fatal("SaaS channel unavailable")
	}
	setDeveloperAccess(t, f, opt)
	c := openWorkspace(t, f, opt, f.owner, "")
	for _, tool := range []string{"fs_write", "pty_open"} {
		if !slices.Contains(c.tools, tool) || oauth.Allows(f.p.opts.Scopes, opt.Name, tool, "") {
			t.Fatalf("expected owner-only grant for %s", tool)
		}
	}
	c.call("fs_write", `{"path":"sample.txt","content":"hello"}`, "")
	channel.cancel()
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	if _, _, err := c.ws.Read(ctx); err == nil || ctx.Err() != nil {
		t.Fatal("workspace survived replacement of its management channel")
	}
}

func TestWorkspaceGrantsRequireMatchingManagedAgent(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	ch := &agentChannel{generation: 4, ctx: ctx, mux: &agentMux{}}
	ten := &tenant{agents: map[string]*agentChannel{"managed": ch}}
	for _, d := range []deviceView{{ID: "classic", Name: "studio", Generation: 4}, {ID: "managed", Name: "studio", Generation: 3}, {ID: "managed", Name: "other", Generation: 4}} {
		s := &workspace{tenant: ten, device: d, scopes: []string{"devices:read"}}
		s.addManagedGrants([]string{"fs:write:studio", "pty:studio"})
		if len(s.scopes) != 1 || s.agentDone != nil {
			t.Fatal("unmatched managed grant")
		}
	}
	cancel()
	s := &workspace{tenant: ten, device: deviceView{ID: "managed", Name: "studio", Generation: 4}}
	s.addManagedGrants([]string{"pty:*"})
	if len(s.scopes) != 0 {
		t.Fatal("inactive channel granted access")
	}
	for _, grant := range []string{"exec:*", "fs:*", "pty:", "backend:*:*", "fs:write:bad/name"} {
		p, err := Open(t.Context(), Options{Dir: t.TempDir(), Issuer: "https://example.test", Fingerprint: strings.Repeat("a", 64), SaaSWorkspaceGrants: []string{grant}})
		if err == nil {
			p.Close()
			t.Fatalf("accepted %s", grant)
		}
	}
}

func TestWorkspaceLocalTerminalOptIn(t *testing.T) {
	f, opt := startControlAgent(t, []string{"devices:read", "sys:*", "fs:read:*", "pty:*"}, nil)
	setDeveloperAccess(t, f, opt)
	c := openWorkspace(t, f, opt, f.owner, "")
	if slices.Contains(c.tools, "pty_open") || slices.Contains(c.tools, "fs_write") {
		t.Fatal(c.tools)
	}
	c.call("pty_open", `{"cols":80,"rows":24}`, "tool_unavailable")
}

// A long read must not block other requests or survive cancellation. Closing
// the websocket also frees the tab's PTY without depending on another tab.
func TestWorkspaceCancelAndDisconnect(t *testing.T) {
	f, opt := startControlAgent(t, []string{"devices:read", "sys:*", "pty:*"}, func(o *saasagent.Options) {
		o.Terminal = true
	})
	setDeveloperAccess(t, f, opt)
	c := openWorkspace(t, f, opt, f.owner, "")
	observer := openWorkspace(t, f, opt, f.owner, "")
	o := c.call("pty_open", `{"cols":80,"rows":24}`, "")
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	send := func(value any) {
		t.Helper()
		if err := wsjson.Write(ctx, c.ws, value); err != nil {
			t.Fatal(err)
		}
	}
	expect := func(id int, code string) {
		t.Helper()
		var reply struct {
			ID    int
			Error string
		}
		if err := wsjson.Read(ctx, c.ws, &reply); err != nil || reply.ID != id || reply.Error != code {
			t.Fatalf("reply %v, err %v", reply, err)
		}
	}
	send(map[string]any{"id": 2, "tool": "pty_read", "arguments": map[string]any{
		"session_id": o["session_id"], "cursor": 1 << 30, "wait_ms": 25000,
	}})
	send(map[string]any{"id": 3, "tool": "sys_info", "arguments": map[string]any{}})
	expect(3, "")
	send(map[string]int{"cancel": 2})
	expect(2, "call_interrupted")
	limits := func() map[string]any {
		return observer.call("sys_info", "{}", "")["limits"].(map[string]any)
	}
	if limits()["pty_active"] != float64(1) {
		t.Fatal("cancellation should leave the terminal live")
	}
	c.ws.CloseNow()
	for ctx.Err() == nil {
		state := limits()
		if state["pty_in_use"] == float64(0) && state["pty_closed"] == float64(1) {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("tab PTY was not closed on disconnect")
}

func TestWorkspaceDeviceRevocation(t *testing.T) {
	f, opt := startControlAgent(t, nil, nil, saasagent.ErrUnavailable)
	c := openWorkspace(t, f, opt, f.owner, "")
	c.call("sys_info", "{}", "")
	checkConnect(t, f.post("/v1/revoke", `{"device_id":"`+opt.Binding.DeviceID+`"}`), 200, `{"ok":true}`)
	ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
	defer cancel()
	if _, _, err := c.ws.Read(ctx); err == nil || ctx.Err() != nil {
		t.Fatalf("expected idle socket to close after revocation, err=%v", err)
	}
}
