//go:build windows || darwin

package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tzf1003/xmesh/internal/hosted"
	"github.com/tzf1003/xmesh/internal/hostwire"
	"github.com/tzf1003/xmesh/internal/saasagent"
	"github.com/tzf1003/xmesh/internal/saasdaemon"
)

// Opt in only on a test login. Use the real user manager and a fresh loopback
// issuer. No desktop credentials, external accounts or MCP grant are needed.
func TestNativeSaaSLoginService(t *testing.T) {
	exe := os.Getenv("XMESH_TEST_SAAS_LOGIN_BINARY")
	if exe == "" {
		t.Skip("set XMESH_TEST_SAAS_LOGIN_BINARY on a test login")
	}
	if !filepath.IsAbs(exe) {
		t.Fatal("expected an absolute Agent path")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Second)
	defer cancel()
	example := httptest.NewTLSServer(http.NotFoundHandler())
	cert := example.TLS.Certificates[0]
	fp := hostwire.Fingerprint(example.Certificate())
	example.Close()
	srv := httptest.NewUnstartedServer(nil)
	origin := "https://" + srv.Listener.Addr().String()
	root, err := os.UserConfigDir()
	if err != nil {
		t.Fatal(err)
	}
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(origin))
	state := filepath.Join(root, "xmesh-saas", fmt.Sprintf("%x", sum[:16]))
	for _, path := range []string{state, state + ".lock"} {
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Fatal("test origin already used")
		}
	}
	probe := time.Now()
	if running, err := saasdaemon.Running(ctx, origin, state); err != nil || running {
		t.Fatal("service manager preflight", err)
	}
	t.Logf("initial service lookup %v", time.Since(probe))
	probe = time.Now()
	info, err := saasdaemon.Startup(ctx, origin, state, nil)
	t.Logf("initial startup lookup %v", time.Since(probe))
	if err != nil || info["supported"] != false {
		t.Fatal("preexisting task", err)
	}
	if os.Getenv("XMESH_TEST_SAAS_QUERY_ONLY") == "1" {
		t.Log("native service query passed; session has no interactive user token")
		return
	}
	p, err := hosted.Open(ctx, hosted.Options{Dir: t.TempDir(), Issuer: origin, Fingerprint: fp, Scopes: []string{"devices:read", "fs:read:*"}})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	p.EnableDeviceWebSocket(cert)
	srv.Config.Handler = p
	srv.TLS = hosted.TLS(cert)
	srv.StartTLS()
	defer srv.Close()
	client := srv.Client()
	client.Jar, _ = cookiejar.New(nil)
	client.Timeout = 10 * time.Second
	post := func(endpoint string, value any) map[string]any {
		t.Helper()
		data, _ := json.Marshal(value)
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, origin+endpoint, bytes.NewReader(data))
		if err != nil {
			t.Fatal("request")
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", origin)
		res, err := client.Do(req)
		if err != nil {
			t.Fatal("loopback request", endpoint)
		}
		defer res.Body.Close()
		var result map[string]any
		if res.StatusCode/100 != 2 || json.NewDecoder(res.Body).Decode(&result) != nil {
			t.Fatal(endpoint, res.StatusCode)
		}
		return result
	}
	post("/v1/signup", map[string]string{"email": "login@example.test", "pass" + "word": rand.Text()})
	invite, ok := post("/v1/bootstrap", struct{}{})["url"].(string)
	if !ok {
		t.Fatal("missing bootstrap")
	}
	work := t.TempDir()
	defer func() {
		cleanup, stop := context.WithTimeout(context.Background(), 32*time.Second)
		defer stop()
		if err := saasdaemon.Disable(cleanup, origin, state); err != nil {
			t.Error("remove login service", err)
			return
		}
		if info, err := saasdaemon.Startup(cleanup, origin, state, nil); err != nil || info["supported"] != false {
			t.Error("login registration retained", err)
			return
		}
		for {
			err := os.RemoveAll(state)
			if err == nil {
				err = os.Remove(state + ".lock")
			}
			if err == nil || os.IsNotExist(err) {
				break
			}
			if cleanup.Err() != nil {
				t.Error("test state retained", err)
				return
			}
			time.Sleep(200 * time.Millisecond)
		}
		t.Log("native login registration and test issuer removed")
	}()
	runAgent := func(first bool) {
		t.Helper()
		args := []string{"connect", "--server", origin, "--background", "--route", "relay", "--readonly", "--workspace", work}
		if first {
			args = append(args, "--bind-stdin")
		}
		cmd := exec.CommandContext(ctx, exe, args...)
		if first {
			cmd.Stdin = strings.NewReader(invite + "\ny\n")
		}
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		if err := cmd.Run(); err != nil {
			t.Fatal("background agent", err, stderr.String())
		}
		if running, err := saasdaemon.Running(ctx, origin, state); err != nil || !running {
			t.Fatal("service not running", err)
		}
		var st saasagent.ConnectorStatus
		if err := saasdaemon.CallIPC(ctx, state, "connector.status", &st); err != nil || st.Running || st.State != "disabled" {
			t.Fatal("MCP readiness", err)
		}
	}
	runAgent(true)
	initial, err := readConsent(state, origin)
	if err != nil || initial.ReadOnly || !initial.Terminal || !initial.DeviceFiles || !saasagent.IsReadOnly(state, initial.Tenant) {
		t.Fatal("registration", err)
	}
	// Wait for the same issuer to have an active management channel.
	waitOnline := func() {
		t.Helper()
		for {
			var r struct{ Online bool }
			b, err := os.ReadFile(filepath.Join(state, "runtime.json"))
			if err == nil && json.Unmarshal(b, &r) == nil && r.Online {
				return
			}
			select {
			case <-ctx.Done():
				t.Fatal("service failed to connect")
			case <-time.After(150 * time.Millisecond):
			}
		}
	}
	waitOnline()
	for _, enabled := range []bool{false, true} {
		v := post("/v1/agent", map[string]any{"device_id": initial.Device, "action": "service.startup", "input": map[string]bool{"enabled": enabled}, "request_id": fmt.Sprintf("%x", randBytes(t))})
		result, _ := v["result"].(map[string]any)
		if result["enabled"] != enabled || result["supported"] != true {
			t.Fatal("toggle", enabled)
		}
	}
	if err := saasdaemon.Disable(ctx, origin, state); err != nil {
		t.Fatal("first stop", err)
	}
	if err := os.Remove(filepath.Join(state, "runtime.json")); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	runAgent(false)
	waitOnline()
	restored, err := readConsent(state, origin)
	if err != nil || restored != initial {
		t.Fatal("identity or consent changed", err)
	}
	t.Log("native user service start, IPC, cloud startup off/on, stop, reinstall and grant preservation verified")
}

func randBytes(t *testing.T) []byte {
	t.Helper()
	data := make([]byte, 16)
	if _, err := rand.Read(data); err != nil {
		t.Fatal(err)
	}
	return data
}
