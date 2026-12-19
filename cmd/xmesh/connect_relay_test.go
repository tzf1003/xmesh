package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/tzf1003/xmesh/internal/device"
	"github.com/tzf1003/xmesh/internal/devicelink"
	"github.com/tzf1003/xmesh/internal/hostclient"
	"github.com/tzf1003/xmesh/internal/hostwire"
)

type connectOutput struct {
	buf    bytes.Buffer
	online chan struct{}
}

func (o *connectOutput) Write(data []byte) (int, error) {
	if bytes.Contains(data, []byte("已连接平台。")) {
		select {
		case o.online <- struct{}{}:
		default:
		}
	}
	return o.buf.Write(data)
}

// A loopback TLS fixture exercises the public pairing API, pinned mTLS
// redemption, outbound WebSocket and the actual MCP permission boundary.
func TestConnectForegroundLifecycle(t *testing.T) {
	home, _ := connectHome(t)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	peer, err := device.NewIdentity()
	if err != nil {
		t.Fatal(err)
	}
	trust, err := device.OpenTrust(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir := device.NewDirectory(ctx, trust, peer.ID)
	defer dir.Close()
	if err := dir.SetProvider(device.ServerRelay, 1, true); err != nil {
		t.Fatal(err)
	}
	manager, err := devicelink.NewManager(ctx, devicelink.Options{
		Identity: peer, Trust: trust, Directory: dir,
		PathOrder: func() []device.PathKind { return []device.PathKind{device.ServerRelay} },
		Dial: func(context.Context, string, device.Path) (*websocket.Conn, error) {
			t.Error("server attempted an inbound connection to the CLI")
			return nil, devicelink.ErrUnavailable
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	mux := http.NewServeMux()
	server := httptest.NewUnstartedServer(mux)
	server.TLS = &tls.Config{ClientAuth: tls.RequestClientCert}
	server.StartTLS()
	defer server.Close()
	const tenant = "t-abcdef123456"
	challenge := testConnectChallenge()
	link := hostwire.Link{Server: server.URL, FP: hostwire.Fingerprint(server.Certificate()), Token: hostwire.NewToken()}
	var starts, polls, redeems, refusal atomic.Int32
	mux.HandleFunc("POST /v1/connect/{action}", func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil || r.URL.RawQuery != "" || r.Header.Get("Content-Type") != "application/json" || len(r.TLS.PeerCertificates) > 0 ||
			r.Header.Get("Origin") != "" || r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" {
			t.Error("expected an anonymous JSON request")
		}
		switch r.PathValue("action") {
		case "start":
			starts.Add(1)
			if string(body) != "{}" {
				t.Error("start body must be an empty object")
			}
			w.Header().Set("Set-Cookie", "ignored=1; Path=/")
			w.WriteHeader(201)
			_ = json.NewEncoder(w).Encode(challenge)
		case "poll":
			polls.Add(1)
			if string(body) != fmt.Sprintf(`{"device_code":%q}`, challenge.DeviceCode) {
				t.Error("bad poll body")
			}
			_ = json.NewEncoder(w).Encode(map[string]string{"url": link.URL(), "email": "alice@example.test"})
		default:
			t.Error("unknown endpoint")
		}
	})
	mux.HandleFunc("POST /v1/bootstrap/redeem", func(w http.ResponseWriter, r *http.Request) {
		redeems.Add(1)
		var request hostwire.Request
		if json.NewDecoder(r.Body).Decode(&request) != nil || request.Token != link.Token || request.Verify(server.URL, time.Now()) != nil ||
			len(r.TLS.PeerCertificates) != 1 || !strings.HasSuffix(request.Device.Name, "-connect") {
			t.Error("bad mTLS redemption")
			w.WriteHeader(401)
			return
		}
		if err := trust.Grant(ctx, request.Device, []string{"tag:peer"}, nil); err != nil {
			t.Error(err)
		}
		_ = json.NewEncoder(w).Encode(hostwire.Binding{Server: server.URL, FP: link.FP, TenantID: tenant, DeviceID: request.Device.DeviceID, Peer: peer.Document("edge")})
	})
	prefix := "/v1/relay/" + tenant
	handler := http.StripPrefix(prefix, manager.Handler(device.ServerRelay))
	mux.HandleFunc("GET "+prefix+devicelink.LinkPath, func(w http.ResponseWriter, r *http.Request) {
		if status := refusal.Load(); status != 0 {
			w.WriteHeader(int(status))
			return
		}
		handler.ServeHTTP(w, r)
	})
	args := []string{"--server", server.URL}
	var all strings.Builder
	run := func(input string, forget bool, online func()) error {
		t.Helper()
		child, stop := context.WithCancel(ctx)
		defer stop()
		flags := args
		if forget {
			flags = append(flags, "--forget")
		}
		out := &connectOutput{online: make(chan struct{}, 1)}
		done := make(chan error, 1)
		go func() { done <- connectCommand(child, flags, strings.NewReader(input), out, server.Client().Transport) }()
		if online != nil {
			select {
			case <-out.online:
				online()
				if refusal.Load() == 0 {
					stop()
				}
			case err := <-done:
				t.Fatal("node exited before connecting", err)
			case <-ctx.Done():
				t.Fatal("node did not connect")
			}
		}
		select {
		case err := <-done:
			if ctx.Err() != nil {
				t.Fatal("lifecycle exceeded deadline")
			}
			all.WriteString(out.buf.String())
			return err
		case <-ctx.Done():
			t.Fatal("node silently waited after refusal")
			return ctx.Err()
		}
	}
	var id string
	if err := run("yes\n", false, func() {
		peers := trust.Snapshot()
		if len(peers) != 1 {
			t.Fatal("expected one device")
		}
		id = peers[0].Document.DeviceID
		checkConnectTools(t, ctx, manager, id, home)
	}); err != nil {
		t.Fatal("foreground stop", err)
	}
	node, err := (connectOptions{server: server.URL}).prepareNode(io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	checkBinding := func() {
		t.Helper()
		b, err := hostclient.Resume(ctx, node.state)
		if err != nil || b.DeviceID != id || b.Server != server.URL {
			t.Fatal("device identity changed", err)
		}
	}
	checkBinding()
	if err := run("y\n", false, func() {
		refusal.Store(401)
		if err := trust.Revoke(ctx, id); err != nil {
			t.Fatal(err)
		}
	}); err == nil || !strings.Contains(err.Error(), "connect --forget --server") {
		t.Fatal("revocation should exit with recovery instructions", err)
	}
	checkBinding()
	if err := run("n\n", true, nil); err == nil || !strings.Contains(err.Error(), "已取消") {
		t.Fatal("--forget required local confirmation", err)
	}
	checkBinding()
	refusal.Store(403)
	if err := run("yes\n", false, nil); err == nil || !strings.Contains(err.Error(), "免安装") {
		t.Fatal("initial refusal should stop with recovery instructions", err)
	}
	if starts.Load() != 1 || polls.Load() != 1 || redeems.Load() != 1 {
		t.Fatal("resuming or refusing to forget should not consume a pairing")
	}
	refusal.Store(0)
	if err := run("yes\ny\n", true, func() {}); err != nil {
		t.Fatal("re-pair", err)
	}
	checkBinding()
	if starts.Load() != 2 || polls.Load() != 2 || redeems.Load() != 2 {
		t.Fatal("expected a fresh authorization after confirming --forget")
	}
	for _, text := range []string{"服务器: " + server.URL, "配对码: " + challenge.Code, "授权邮箱: alice@example.test", link.FP, "复用独立绑定", "已连接平台", "已退出前台连接", "确认清除并重新配对"} {
		if !strings.Contains(all.String(), text) {
			t.Error("missing lifecycle output", text)
		}
	}
	assertSafe := func(raw string) {
		if strings.Contains(raw, challenge.DeviceCode) || strings.Contains(raw, link.Token) || strings.Contains(raw, "xmesh://bind?") {
			t.Fatal("sensitive information escaped the pairing exchange")
		}
	}
	assertSafe(all.String())
	if err := filepath.WalkDir(node.state, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		if d.Name() == "xmesh.yaml" || strings.HasPrefix(d.Name(), "control.") {
			t.Fatal("unexpected service configuration or control endpoint")
		}
		b, err := os.ReadFile(path)
		assertSafe(string(b))
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func checkConnectTools(t *testing.T, ctx context.Context, manager *devicelink.Manager, id, home string) {
	t.Helper()
	tr, err := manager.Open(ctx, id, "test-client")
	if err != nil {
		t.Fatal(err)
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "connect-test", Version: "1"}, nil)
	session, err := client.Connect(ctx, tr, &mcp.ClientSessionOptions{ProtocolVersion: "2025-11-25"})
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	tools, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tool := range tools.Tools {
		names = append(names, tool.Name)
	}
	slices.Sort(names)
	if !slices.Equal(names, []string{"fs_read", "sys_info"}) {
		t.Fatal("unexpected tool surface", names)
	}
	share := filepath.Join(home, "XMesh Share")
	for _, dir := range []string{home, share} {
		if err := os.WriteFile(filepath.Join(dir, "marker.txt"), []byte("test-marker"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	call := func(name string, args map[string]any, want string) {
		t.Helper()
		r, err := session.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
		if err != nil || r.IsError != (want == "") || !strings.Contains(fmt.Sprint(r.StructuredContent), want) {
			t.Fatalf("unexpected result for %s: %v, %v", name, r, err)
		}
	}
	call("sys_info", map[string]any{}, "-connect")
	call("fs_read", map[string]any{"path": "marker.txt"}, "test-marker")
	call("fs_read", map[string]any{"path": "../marker.txt"}, "")
	call("fs_read", map[string]any{"path": "marker.txt", "cwd": home}, "")
	if os.Symlink(filepath.Join(home, "marker.txt"), filepath.Join(share, "link")) == nil {
		call("fs_read", map[string]any{"path": "link"}, "")
	}
	call("fs_write", map[string]any{"path": "marker.txt", "content": "changed"}, "")
	call("exec_run", map[string]any{}, "")
	call("pty_open", map[string]any{}, "")
	call("fs_read", map[string]any{"path": "marker.txt"}, "test-marker")
}
