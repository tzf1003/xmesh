package app

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/tzf1003/xmesh/internal/atomicfile"
	"github.com/tzf1003/xmesh/internal/device"
	"github.com/tzf1003/xmesh/internal/devicelink"
	"github.com/tzf1003/xmesh/internal/hostclient"
	"github.com/tzf1003/xmesh/internal/hostwire"
)

// Use separate HTTPS and link identities as a hosted server with multiple
// tenants does. Only the device has a dialer.
func hostedTestServer(t *testing.T, local *device.Identity) (*devicelink.Manager, hostwire.Link) {
	t.Helper()
	const tenant = "t-abc012345678"
	peer, err := device.NewIdentity()
	if err != nil {
		t.Fatal(err)
	}
	trust, err := device.OpenTrust(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := trust.Grant(t.Context(), local.Document("agent"), []string{"tag:peer"}, nil); err != nil {
		t.Fatal(err)
	}
	dir := device.NewDirectory(t.Context(), trust, peer.ID)
	t.Cleanup(dir.Close)
	if err := dir.SetProvider(device.ServerRelay, 1, true); err != nil {
		t.Fatal(err)
	}
	m, err := devicelink.NewManager(t.Context(), devicelink.Options{
		Identity: peer, Trust: trust, Directory: dir,
		PathOrder: func() []device.PathKind { return []device.PathKind{device.ServerRelay} },
		Dial: func(context.Context, string, device.Path) (*websocket.Conn, error) {
			t.Error("server attempted to dial the Agent")
			return nil, devicelink.ErrUnavailable
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	srv := httptest.NewUnstartedServer(mux)
	srv.TLS = &tls.Config{ClientAuth: tls.RequireAnyClientCert}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	t.Cleanup(func() { _ = m.Close() })
	link := hostwire.Link{Server: srv.URL, Token: hostwire.NewToken(), FP: hostwire.Fingerprint(srv.Certificate())}
	mux.HandleFunc("POST /v1/bootstrap/redeem", func(w http.ResponseWriter, r *http.Request) {
		if _, err := trust.VerifyCertificate(r.TLS.PeerCertificates[0], local.ID); err != nil {
			http.Error(w, "untrusted", http.StatusUnauthorized)
			return
		}
		_ = json.NewEncoder(w).Encode(hostwire.Binding{Server: srv.URL, FP: link.FP, DeviceID: local.ID, TenantID: tenant, Peer: peer.Document("edge")})
	})
	prefix := "/v1/relay/" + tenant
	mux.Handle("GET "+prefix+devicelink.LinkPath, http.StripPrefix(prefix, m.Handler(device.ServerRelay)))
	return m, link
}

func waitHosted(t *testing.T, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(8 * time.Second)
	for !condition() {
		if time.Now().After(deadline) {
			t.Fatal("hosted link did not reach the expected state")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func replaceHostedFile(t *testing.T, path string, raw []byte) {
	t.Helper()
	if err := os.WriteFile(path+".new", raw, 0600); err != nil {
		t.Fatal(err)
	}
	if err := atomicfile.Replace(path+".new", path); err != nil {
		t.Fatal(err)
	}
}

func TestHostedAgent(t *testing.T) {
	for _, tc := range []struct {
		name  string
		local bool
		grant string
	}{
		{"local", true, "tag:ingress"},
		{"device-network", false, "tag:*"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
			defer cancel()
			var configPath string
			var doc map[string]any
			n := startNodeWith(t, Options{Local: tc.local}, func(cfg map[string]any, root string) {
				configPath, doc = filepath.Join(root, "config.json"), cfg
				cfg["schema_version"] = 2
				cfg["mesh"] = map[string]any{"lan": map[string]bool{"enabled": false}}
				authz := cfg["agent"].(map[string]any)["authz"].(map[string]any)
				authz[tc.grant] = map[string]any{"tools": []string{"sys_info"}, "backends": []string{}}
			})
			local, err := device.LoadIdentity(ctx, n.stateDir)
			if err != nil {
				t.Fatal(err)
			}
			m, link := hostedTestServer(t, local)
			binding, err := hostclient.Bind(ctx, n.stateDir, link, "agent")
			if err != nil {
				t.Fatal(err)
			}
			waitHosted(t, func() bool { return m.Activity(local.ID).State == "online" })
			first := m.Activity(local.ID)
			if first.Path.Kind != device.ServerRelay || first.Outgoing {
				t.Fatal("expected a carrier dialed by the device")
			}
			trust, err := device.OpenTrust(n.stateDir)
			if err != nil || len(trust.Snapshot()) != 0 {
				t.Fatal("hosted grant affected ordinary pairing")
			}
			if _, err := m.Open(ctx, local.ID, ""); err == nil {
				t.Fatal("accepted a session lacking an OAuth client")
			}
			tr, err := m.Open(ctx, local.ID, "hosted-client")
			if err != nil {
				t.Fatal(err)
			}
			client := mcp.NewClient(&mcp.Implementation{Name: "hosted-test", Version: "1"}, nil)
			s, err := client.Connect(ctx, tr, &mcp.ClientSessionOptions{ProtocolVersion: "2025-11-25"})
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			call := func(name string, args map[string]any, denied bool) {
				t.Helper()
				result, err := s.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
				if err != nil || result.IsError != denied {
					t.Fatalf("%s denied=%t, got %v, %v", name, denied, result, err)
				}
				content, _ := json.Marshal(result.StructuredContent)
				if denied && (!strings.Contains(string(content), "unauthorized") || !strings.Contains(string(content), "tag:ingress")) {
					t.Fatalf("expected ingress authorization denial, got %s", content)
				}
				if !denied && !strings.Contains(string(content), "app-ctl-node") {
					t.Fatal("unexpected Agent identity")
				}
			}
			tools, err := s.ListTools(ctx, nil)
			if err != nil || !slices.ContainsFunc(tools.Tools, func(tool *mcp.Tool) bool { return tool.Name == "sys_info" }) || slices.ContainsFunc(tools.Tools, func(tool *mcp.Tool) bool { return tool.Name == "fs_list" }) {
				t.Fatal("catalogue did not reflect the local grant", err)
			}
			call("sys_info", map[string]any{}, false)
			call("fs_list", map[string]any{"path": "."}, true)
			if tc.local {
				m.DisablePath(device.ServerRelay)
				waitHosted(t, func() bool {
					a := m.Activity(local.ID)
					return a.State == "online" && a.Epoch > first.Epoch
				})
				call("sys_info", map[string]any{}, false)
			}
			// Removing the ingress grant leaves the broader peer grant in place.
			delete(doc["agent"].(map[string]any)["authz"].(map[string]any), tc.grant)
			raw, _ := json.Marshal(doc)
			replaceHostedFile(t, configPath, raw)
			call("sys_info", map[string]any{}, true)
			if !tc.local {
				path := filepath.Join(n.stateDir, "hosted", "binding.json")
				original, err := os.ReadFile(path)
				var fields map[string]json.RawMessage
				if err != nil || json.Unmarshal(original, &fields) != nil {
					t.Fatal("could not read hosted binding")
				}
				fields["enabled"] = json.RawMessage("false")
				disabled, _ := json.Marshal(fields)
				replaceHostedFile(t, path, disabled)
				waitHosted(t, func() bool { return tr.Session.Closed() && len(m.Links(local.ID)) == 0 })
				replaceHostedFile(t, path, original)
				waitHosted(t, func() bool { return m.Activity(local.ID).State == "online" })
			}
			if b, err := hostclient.Unbind(ctx, n.stateDir); err != nil || b.TenantID != binding.TenantID {
				t.Fatal("failed to unbind", err)
			}
			waitHosted(t, func() bool { return tr.Session.Closed() && len(m.Links(local.ID)) == 0 })
			if n.status().Hostname != "app-ctl-node" {
				t.Fatal("local node stopped during unbind")
			}
		})
	}
}
