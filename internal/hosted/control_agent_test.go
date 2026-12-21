package hosted

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/tzf1003/xmesh/internal/hostclient"
	"github.com/tzf1003/xmesh/internal/hostwire"
	"github.com/tzf1003/xmesh/internal/saasagent"
	"github.com/tzf1003/xmesh/internal/saaswire"
	"github.com/zalando/go-keyring"
)

// Use the real Agent command cache, local settings and Pi catalog. All network
// endpoints, state and credentials belong to this test.
func newControlAgent(t *testing.T) (*resultFixture, saasagent.Options) {
	return startControlAgent(t, nil, nil)
}

func startControlAgent(t *testing.T, scopes []string, configure func(*saasagent.Options), expectedExit ...error) (*resultFixture, saasagent.Options) {
	t.Helper()
	return startControlAgentWithGrants(t, scopes, nil, configure, expectedExit...)
}

func startControlAgentWithGrants(t *testing.T, scopes, grants []string, configure func(*saasagent.Options), expectedExit ...error) (*resultFixture, saasagent.Options) {
	t.Helper()
	keyring.MockInit()
	t.Cleanup(keyring.MockInit)
	t.Setenv("HOME", t.TempDir())
	for _, k := range []string{"XMESH_CONTROL_KEY_FILE", "XMESH_SIGNUP_CODE", "XMESH_UNLIMITED_TENANTS_FILE", "XMESH_STRIPE_SECRET_KEY", "XMESH_STRIPE_WEBHOOK_SECRET", "XMESH_STRIPE_PRICE_ID", "XMESH_SAAS_CI_ALLOWED_REPOS", "XMESH_SAAS_CI_GITHUB_TOKEN"} {
		t.Setenv(k, "")
	}
	cert := registryKey(t).TLSCertificate()
	srv := httptest.NewUnstartedServer(nil)
	t.Cleanup(srv.Close)
	p, err := Open(t.Context(), Options{Dir: t.TempDir(), Issuer: "https://" + srv.Listener.Addr().String(), Fingerprint: hostwire.Fingerprint(cert.Leaf), Scopes: scopes, SaaSWorkspaceGrants: grants})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.Close)
	srv.Config.Handler = p
	srv.TLS = TLS(*cert)
	srv.StartTLS()
	_, cookie := connectAccount(t, p, "control@example.test")
	f := &resultFixture{p: p, owner: cookie}
	w := f.post("/v1/bootstrap", "{}")
	var invite bootstrapInvite
	if w.Code != 201 || json.Unmarshal(w.Body.Bytes(), &invite) != nil {
		t.Fatal("bootstrap failed")
	}
	link, err := hostwire.ParseLink(invite.URL)
	if err != nil {
		t.Fatal(err)
	}
	dir := func() string {
		path, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		return path
	}
	opt := saasagent.Options{State: dir(), Workspace: dir(), Name: "laptop", Version: "test", ReadOnly: true, Route: hostwire.Route{Kind: "relay"}, Output: io.Discard}
	if configure != nil {
		configure(&opt)
	}
	opt.Binding, err = hostclient.Bind(t.Context(), opt.State, link, opt.Name)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- saasagent.Run(t.Context(), opt) }()
	t.Cleanup(func() {
		select {
		case err := <-done:
			if err != nil && err != t.Context().Err() && !slices.Contains(expectedExit, err) {
				t.Errorf("Agent exited: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Error("Agent shutdown timed out")
		}
	})
	return f, opt
}

func TestControlImmediateRetry(t *testing.T) {
	f, opt := newControlAgent(t)
	cfg := saaswire.Config{Revision: 1, Directory: "project", Access: "readonly", RetentionDays: 30}
	saved := f.controlOperation(t, record{"op": "save", "kind": "template", "data": record{"name": "work", "config": cfg}}, 200)
	deploy := record{"op": "deploy", "kind": "template", "id": saved["item"].(map[string]any)["id"], "revision": 1, "devices": []string{opt.Binding.DeviceID}, "request_id": newTraceID()}
	job := f.controlOperation(t, deploy, 200)["items"].([]any)[0].(map[string]any)["id"].(string)
	f.waitTask(t, job, "failed")
	task := f.controlOperation(t, record{"op": "tasks", "id": job}, 200)["items"].([]any)[0].(map[string]any)
	if code := task["error"]; code != "invalid_config" {
		t.Fatalf("missing directory returned %v", code)
	}
	if err := os.Mkdir(filepath.Join(opt.Workspace, cfg.Directory), 0700); err != nil {
		t.Fatal(err)
	}
	retry := record{"op": "retry", "id": job, "request_id": newTraceID()}
	answer := f.controlOperation(t, retry, 200)
	if item := answer["item"].(map[string]any); item["id"] != job || item["state"] != "queued" {
		t.Fatal("retry did not requeue the original task")
	}
	f.waitTask(t, job, "succeeded")
	if again := f.controlOperation(t, retry, 200); !bytes.Equal(asRaw(again), asRaw(answer)) {
		t.Fatal("retry receipt changed")
	}
	retry["id"] = newTraceID()
	if got := f.controlOperation(t, retry, 409)["error"]; got != "request_id_conflict" {
		t.Fatalf("reused retry request ID returned %v", got)
	}
	f.controlOperation(t, record{"op": "retry", "id": job}, 409)
	w := f.post("/v1/agent", string(asRaw(record{"action": "status", "device_id": opt.Binding.DeviceID, "input": record{}})))
	var status struct {
		Result struct{ Config saaswire.Config }
	}
	cfg.Revision++
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &status) != nil || !sameConfig(status.Result.Config, cfg) {
		t.Fatal("unexpected active configuration after retry")
	}
	var attempt string
	if err := f.p.control.db.QueryRow("SELECT attempt_id FROM jobs WHERE tenant=? AND id=?", opt.Binding.TenantID, job).Scan(&attempt); err != nil {
		t.Fatal(err)
	}
	paths, err := filepath.Glob(filepath.Join(opt.State, opt.Binding.TenantID, "audit", "*.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	var applies []string
	for _, path := range paths {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		for line := range bytes.Lines(raw) {
			var event struct {
				Tool  string
				Trace string `json:"trace_id"`
			}
			if json.Unmarshal(line, &event) == nil && event.Tool == "agent.config.apply.requested" {
				applies = append(applies, event.Trace)
			}
		}
	}
	if attempt == job || !slices.Equal(applies, []string{job, attempt}) {
		t.Fatalf("expected one apply per attempt, got %d total", len(applies))
	}
}

func TestControlPiDeviceDefault(t *testing.T) {
	f, opt := newControlAgent(t)
	rotated := rand.Text()
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct{ Model string }
		if r.Method != "POST" || r.URL.Path != "/v1/chat/completions" || r.Header.Get("Authorization") != "Bearer "+rotated ||
			json.NewDecoder(r.Body).Decode(&body) != nil || body.Model != "two" {
			t.Error("chat did not use the rotated credential and device default")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, `data: {"id":"test","object":"chat.completion.chunk","model":"two","choices":[{"index":0,"delta":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}

data: [DONE]

`)
	}))
	defer gateway.Close()
	models := []string{"one", "two"}
	profile := record{"name": "test", "provider": "custom", "protocol": saaswire.PiCompletions, "base_url": gateway.URL + "/v1", "models": []string{"one", "two", "three"}, "default_model": "one", "secret": rand.Text()}
	save := record{"op": "save", "kind": "pi", "data": profile}
	id := f.controlOperation(t, save, 200)["item"].(map[string]any)["id"]
	deploy := record{"op": "deploy", "kind": "pi", "id": id, "revision": 1, "devices": []string{opt.Binding.DeviceID}, "input": record{"models": models, "default_model": "two"}}
	f.controlOperation(t, deploy, 200)
	check := func(rev int, want []string, def string) {
		t.Helper()
		job := f.controlOperation(t, record{"op": "tasks", "id": id}, 200)["items"].([]any)[0].(map[string]any)
		if job["revision"] != float64(rev) {
			t.Fatalf("missing revision %d", rev)
		}
		f.waitTask(t, job["id"].(string), "succeeded")
		w := f.post("/v1/agent", string(asRaw(record{"action": "pi.profiles", "device_id": opt.Binding.DeviceID, "input": record{}, "request_id": newTraceID()})))
		var out struct {
			Result struct{ Profiles []saaswire.PiProfile }
		}
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &out) != nil || out.Result.Profiles == nil {
			t.Fatal("profile readback failed")
		}
		ps := out.Result.Profiles
		if len(want) == 0 {
			if len(ps) != 0 || job["action"] != "pi.remove" {
				t.Fatal("empty assignment not revoked")
			}
			return
		}
		if len(ps) != 1 || ps[0].ID != id || ps[0].Revision != uint64(rev) || !slices.Equal(ps[0].Models, want) || ps[0].DefaultModel != def || ps[0].Secret != "" {
			t.Fatalf("wrong device assignment at revision %d, want %v default %q", rev, want, def)
		}
	}
	check(1, models, "two")
	save["id"], save["revision"], profile["secret"] = id, 1, rotated
	f.controlOperation(t, save, 200)
	check(2, models, "two")
	// Release builds include the worker. Exercise the actual model selection
	// with no explicit model, in addition to the source-only readback checks.
	if os.Getenv("XMESH_PI_REQUIRE_BUNDLE") == "1" {
		chat := record{"action": "pi.send", "request_id": newTraceID(), "device_id": opt.Binding.DeviceID, "input": record{"profile_id": id, "text": "test"}}
		w := f.post("/v1/pi/chat", string(asRaw(chat)))
		if w.Code != 200 || !bytes.Contains(w.Body.Bytes(), []byte(`"delta":"ok"`)) || !bytes.Contains(w.Body.Bytes(), []byte(`"text":"ok"`)) {
			t.Fatal("missing streamed response using the rotated profile")
		}
	}
	if got := f.controlOperation(t, save, 409)["error"]; got != "revision_conflict" {
		t.Fatalf("stale save returned %v", got)
	}
	save["revision"], profile["models"], profile["default_model"] = 2, []string{"three", "one"}, "three"
	f.controlOperation(t, save, 200)
	check(3, []string{"one"}, "one")
	save["revision"], profile["models"] = 3, []string{"three"}
	f.controlOperation(t, save, 200)
	check(4, nil, "")
	save["revision"], profile["models"] = 4, []string{"one", "two", "three"}
	f.controlOperation(t, save, 200)
	check(4, nil, "") // Restoring the catalog must not grant a revoked assignment.
}
