package hosted

import (
	"bytes"
	"context"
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

	"github.com/tzf1003/xmesh/internal/saasagent"
	"github.com/tzf1003/xmesh/internal/saaswire"
)

// Read the same flushed frames that a browser receives. Submit a separate
// authenticated management request while the original chat is still pending.
type piStreamRecorder struct {
	*httptest.ResponseRecorder
	offset int
	frame  func([]byte)
}

func (s *piStreamRecorder) Flush() {
	s.ResponseRecorder.Flush()
	current := s.Body.Bytes()
	s.frame(current[s.offset:])
	s.offset = len(current)
}

func TestPiDeviceModePersistence(t *testing.T) {
	t.Setenv("XMESH_CONTROL_KEY_FILE", "")
	f := newResultFixture(t)
	c := f.p.control
	read := func(store *controlStore, tenant, device string) piMode {
		t.Helper()
		g, ok := f.tenant.trust.Find(device)
		if !ok {
			t.Fatal("missing registration")
		}
		mode, err := store.readPiMode(store.db, tenant, commandKey{device: device, generation: g.Generation})
		if err != nil {
			t.Fatal(err)
		}
		return mode
	}
	owner, device := f.tenant.id, f.device.ID
	initial := read(c, owner, device)
	if initial.Mode != "ask" {
		t.Fatal("unexpected initial mode")
	}
	change := func(mode, rev string) record {
		return record{"kind": "pi", "op": "pi_mode", "id": device, "request_id": newTraceID(), "data": piMode{mode, rev}}
	}
	f.controlOperation(t, change("other", initial.Revision), 400)
	f.controlOperation(t, change("full", ""), 400)
	body := string(asRaw(change("full", initial.Revision)))
	checkConnect(t, connectPost(f.p, "/v1/control", body, nil, f.p.opts.Issuer), 401, "")
	checkConnect(t, connectPost(f.p, "/v1/control", body, f.owner, "https://other.invalid"), 403, "")
	_, other := connectAccount(t, f.p, "other@example.test")
	checkConnect(t, connectPost(f.p, "/v1/control", body, other, f.p.opts.Issuer), 409, `{"error":"unknown_device"}`)
	f.controlOperation(t, change("full", initial.Revision), 200)
	full := read(c, owner, device)
	if full.Mode != "full" || full.Revision == initial.Revision {
		t.Fatal("full mode not persisted")
	}
	if out := f.controlOperation(t, change("ask", initial.Revision), 409); out["error"] != "pi_mode_changed" {
		t.Fatal("stale edit")
	}
	if read(c, "other", device).Mode != "ask" {
		t.Fatal("cross-account setting")
	}
	second := registryKey(t)
	f.enroll(t, second)
	if read(c, owner, second.ID).Mode != "ask" {
		t.Fatal("cross-device setting")
	}

	// Reopen a consistent snapshot using the same fixture's control key.
	dir := t.TempDir()
	if _, err := c.db.Exec("VACUUM INTO ?", filepath.Join(dir, "control.sqlite3")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("XMESH_CONTROL_KEY_FILE", filepath.Join(f.p.opts.Dir, "control.key"))
	reopened, err := openControl(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.db.Close()
	if read(reopened, owner, device) != full {
		t.Fatal("setting changed on restart")
	}
	var events int
	if err := reopened.db.QueryRow("SELECT count(*) FROM events WHERE tenant=? AND device=? AND action='pi.mode.full' AND state='succeeded'", owner, device).Scan(&events); err != nil || events != 1 {
		t.Fatal("mode audit", events, err)
	}

	f.controlOperation(t, change("ask", full.Revision), 200)
	ask := read(c, owner, device)
	if ask.Mode != "ask" || ask.Revision == initial.Revision {
		t.Fatal("switch back did not invalidate the original form")
	}
	f.controlOperation(t, change("full", ask.Revision), 200)
	if read(c, owner, device).Revision == full.Revision {
		t.Fatal("reused previous full mode revision")
	}
	checkConnect(t, f.post("/v1/revoke", f.body("", "", "")), 200, `{"ok":true}`)
	f.enroll(t, f.device)
	fresh := read(c, owner, device)
	if fresh.Mode != "ask" || fresh.Revision == initial.Revision {
		t.Fatal("new enrollment inherited mode or revision")
	}
	f.controlOperation(t, change("full", initial.Revision), 409)
}

func TestPiDeviceOwnerChannel(t *testing.T) {
	if os.Getenv("XMESH_PI_REQUIRE_BUNDLE") != "1" {
		t.Skip("build the embedded worker first")
	}
	f, o := startControlAgentWithGrants(t, nil, []string{"fs:write:laptop", "pty:other"}, func(o *saasagent.Options) { o.Terminal = true })
	setDeveloperAccess(t, f, o)
	device := o.Binding.DeviceID
	tenant, err := f.p.getTenant(o.Binding.TenantID)
	if err != nil {
		t.Fatal(err)
	}
	var usage []UsageEvent
	var blocked string
	var admitted int
	tenant.usage = func(e UsageEvent) { usage = append(usage, e) }
	tenant.admission = func(_ context.Context, c TenantContext, op string) error {
		if op != "call" {
			return nil
		}
		if c.DeviceID != device || c.TraceID == "" || c.TenantID != tenant.id {
			t.Error("incorrect tool admission identity")
		}
		if c.TraceID == blocked {
			return os.ErrPermission
		}
		admitted++
		return nil
	}
	manage := func(action string, input record) *httptest.ResponseRecorder {
		return f.post("/v1/agent", string(asRaw(record{"device_id": device, "action": action, "request_id": newTraceID(), "input": input})))
	}
	// A stop acknowledgement can precede release of the active profile slot.
	waitForStop := func(id string) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			w := manage("pi.stop", record{"request_id": id})
			if w.Code != 200 {
				t.Fatal("control channel lost")
			}
			if bytes.Contains(w.Body.Bytes(), []byte(`"stopped":false`)) {
				return
			}
			time.Sleep(15 * time.Millisecond)
		}
		t.Fatal("cancelled Pi task still active")
	}
	w := manage("pi.profiles", record{})
	var profile struct {
		Result struct {
			piMode
			Tools []string `json:"device_tools"`
		}
	}
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &profile) != nil || !slices.Contains(profile.Result.Tools, "fs_read") || !slices.Contains(profile.Result.Tools, "fs_write") || slices.Contains(profile.Result.Tools, "exec_run") {
		t.Fatalf("effective grants: %d %v", w.Code, profile.Result.Tools)
	}
	if profile.Result.Mode != "ask" || profile.Result.Revision == "" {
		t.Fatal("new enrollment must require approval")
	}
	changeMode := func(mode, revision string) string {
		t.Helper()
		out := f.controlOperation(t, record{"kind": "pi", "op": "pi_mode", "request_id": newTraceID(), "id": device, "data": piMode{mode, revision}}, 200)
		item := out["item"].(map[string]any)
		if item["device_mode"] != mode {
			t.Fatal("mode reply")
		}
		return item["mode_revision"].(string)
	}
	if err := os.WriteFile(filepath.Join(o.Workspace, "fixture"), []byte("from-device-7814"), 0600); err != nil {
		t.Fatal(err)
	}
	var hops atomic.Int32
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hops.Add(1)
		raw, _ := io.ReadAll(r.Body)
		var req struct {
			Tools    []struct{ Function struct{ Name string } }
			Messages []struct{ Role, Content string }
		}
		if json.Unmarshal(raw, &req) != nil || len(req.Messages) < 2 {
			t.Error("invalid model request")
			w.WriteHeader(400)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		prompt := req.Messages[1].Content
		last := req.Messages[len(req.Messages)-1]
		if len(req.Tools) == 0 {
			if prompt != "allow" || last.Role != "user" {
				t.Error("unexpected text-only turn")
			}
		} else if last.Role == "user" {
			names := []string{}
			for _, tool := range req.Tools {
				names = append(names, tool.Function.Name)
			}
			if slices.Contains(names, "exec_run") || !slices.Contains(names, "fs_read") || slices.Contains(names, "fs_write") != (prompt != "read") {
				t.Errorf("unexpected tools %v", names)
			}
			name, args := "fs_read", `{"path":"fixture"}`
			if prompt != "read" {
				name = "fs_write"
				args = `{"path":"` + prompt + `","content":"exact-confirmed-value"}`
			}
			fmt.Fprintf(w, `data: {"choices":[{"index":0,"delta":{"role":"assistant","tool_calls":[{"index":0,"id":"call","type":"function","function":{"name":"%s","arguments":%q}}]},"finish_reason":"tool_calls"}]}

data: [DONE]

`, name, args)
			return
		} else if last.Role != "tool" || prompt == "read" && !strings.Contains(last.Content, "from-device-7814") || prompt == "deny" && !strings.Contains(last.Content, "declined_by_owner") || (prompt == "allow" || prompt == "full") && strings.Contains(last.Content, "error") {
			t.Errorf("missing real device result for %q", prompt)
		}
		io.WriteString(w, `data: {"choices":[{"index":0,"delta":{"role":"assistant","content":"verified"},"finish_reason":"stop"}]}

data: [DONE]

`)
	}))
	defer gateway.Close()
	model := record{"name": "test", "provider": "deepseek", "protocol": saaswire.PiCompletions, "base_url": gateway.URL + "/v1", "models": []string{"flash"}, "default_model": "flash"}
	id := f.controlOperation(t, record{"op": "save", "kind": "pi", "data": model}, 200)["item"].(map[string]any)["id"]
	f.controlOperation(t, record{"op": "deploy", "kind": "pi", "id": id, "revision": 1, "devices": []string{device}, "input": record{"models": []string{"flash"}, "default_model": "flash"}}, 200)
	job := f.controlOperation(t, record{"op": "tasks", "id": id}, 200)["items"].([]any)[0].(map[string]any)
	f.waitTask(t, job["id"].(string), "succeeded")
	envelope := func(requestID string, input record) string {
		return string(asRaw(record{"device_id": device, "action": "pi.send", "request_id": requestID, "input": input}))
	}
	fake := envelope(newTraceID(), record{"profile_id": id, "profile_revision": 1, "text": "read", "device_mode": "ask", "device_tools": []string{"exec_run"}})
	if w := f.post("/v1/pi/chat", fake); w.Code != 400 {
		t.Fatalf("client-selected tools: %d", w.Code)
	}
	stale := envelope(newTraceID(), record{"profile_id": id, "profile_revision": 2, "text": "read", "device_mode": "read"})
	if w := f.post("/v1/pi/chat", stale); !strings.Contains(w.Body.String(), "revision_conflict") || hops.Load() != 0 {
		t.Fatal("stale profile reached gateway")
	}
	autoInput := record{"profile_id": id, "profile_revision": 1, "device_mode": "full", "mode_revision": profile.Result.Revision, "text": "full"}
	if w := f.post("/v1/pi/chat", envelope(newTraceID(), autoInput)); w.Code != 409 || !strings.Contains(w.Body.String(), "pi_mode_changed") || hops.Load() != 0 {
		t.Fatal("full mode without saved consent")
	}
	for _, prompt := range []string{"read", "deny", "allow", "blocked", "full"} {
		requestID := newTraceID()
		if prompt == "blocked" {
			blocked = requestID
		}
		mode := "ask"
		if prompt == "read" {
			mode = "read"
		}
		body := envelope(requestID, record{"profile_id": id, "profile_revision": 1, "device_mode": mode, "text": prompt})
		if prompt == "full" {
			autoInput["mode_revision"] = changeMode("full", profile.Result.Revision)
			body = envelope(requestID, autoInput)
		}
		req := httptest.NewRequestWithContext(t.Context(), "POST", f.p.opts.Issuer+"/v1/pi/chat", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", f.p.opts.Issuer)
		req.AddCookie(f.owner)
		var states []string
		recorder := &piStreamRecorder{ResponseRecorder: httptest.NewRecorder(), frame: func(data []byte) {
			var packet struct{ Tool *saaswire.PiToolEvent }
			if json.Unmarshal(data, &packet) != nil {
				t.Fatal("invalid event")
			}
			event := packet.Tool
			if event == nil {
				return
			}
			states = append(states, event.State)
			if event.State != "approval" {
				return
			}
			if _, err := os.Stat(filepath.Join(o.Workspace, prompt)); !os.IsNotExist(err) {
				t.Fatal("write before confirmation")
			}
			var args struct{ Path, Content string }
			if prompt == "read" || event.Name != "fs_write" || json.Unmarshal(event.Arguments, &args) != nil || args.Path != prompt || args.Content != "exact-confirmed-value" {
				t.Fatal("wrong confirmation")
			}
			if event.TimeoutMS <= 0 || event.CWD != o.Workspace {
				t.Fatal("missing time or directory for approval")
			}
			input := record{"request_id": requestID, "call_id": event.CallID, "allow": prompt != "deny"}
			if w := manage("pi.approve", input); w.Code != 200 {
				t.Fatalf("approval: %d %s", w.Code, w.Body)
			}
			if w := manage("pi.approve", input); w.Code == 200 || !strings.Contains(w.Body.String(), "pi_approval_expired") {
				t.Fatalf("approval replay: %d %s", w.Code, w.Body)
			}
		}}
		f.p.ServeHTTP(recorder, req)
		if prompt == "blocked" {
			if strings.Join(states, ",") != "approval" || !strings.Contains(recorder.Body.String(), "pi_tools_unavailable") {
				t.Fatalf("admission failure %s", recorder.Body)
			}
			waitForStop(requestID)
			if _, err := os.Stat(filepath.Join(o.Workspace, prompt)); !os.IsNotExist(err) {
				t.Fatal("write despite platform denial")
			}
			continue
		}
		want := map[string]string{"read": "running,done", "deny": "approval,denied", "allow": "approval,running,done", "full": "running,done"}[prompt]
		if recorder.Code != 200 || strings.Join(states, ",") != want || !bytes.Contains(recorder.Body.Bytes(), []byte(`"text":"verified"`)) || strings.Contains(recorder.Body.String(), "from-device-7814") {
			t.Fatalf("turn %s: %d %s", prompt, recorder.Code, recorder.Body)
		}
		if prompt != "read" {
			content, err := os.ReadFile(filepath.Join(o.Workspace, prompt))
			if prompt == "deny" && !os.IsNotExist(err) || prompt != "deny" && (err != nil || string(content) != "exact-confirmed-value") {
				t.Fatalf("wrong side effect for %s", prompt)
			}
		}
		if w := f.post("/v1/pi/chat", body); w.Code != 409 {
			t.Fatal("repeated send", w.Code)
		}
		if prompt == "allow" {
			var packet struct {
				Result struct {
					ID string `json:"session_id"`
				}
			}
			if json.Unmarshal(recorder.Body.Bytes()[recorder.offset:], &packet) != nil || packet.Result.ID == "" {
				t.Fatal("missing session")
			}
			input := record{"profile_id": id, "session_id": packet.Result.ID, "regenerate": true}
			regenerated := f.post("/v1/pi/chat", envelope(newTraceID(), input))
			if regenerated.Code != 200 || !strings.Contains(regenerated.Body.String(), `"calls":[{"name":"fs_write","state":"done"}]`) || strings.Contains(regenerated.Body.String(), `"tool":`) {
				t.Fatal("regeneration", regenerated.Body)
			}
			history := manage("pi.history", record{"session_id": packet.Result.ID})
			if !strings.Contains(history.Body.String(), `"calls":[{"name":"fs_write","state":"done"}]`) || strings.Contains(history.Body.String(), "exact-confirmed-value") {
				t.Fatal("device history", history.Body)
			}
		}
	}
	if admitted != 3 || len(usage) != admitted {
		t.Fatalf("admitted=%d usage=%d", admitted, len(usage))
	}
	for _, e := range usage {
		if e.DeviceID != device || e.Failed || e.ToolGroup != "fs" || e.RxBytes <= 0 || e.TxBytes <= 0 {
			t.Fatal("incorrect tool usage")
		}
	}
	// Another owner tab switches to ask while the model is planning a write.
	// The platform must refuse the permit, not just reject future messages.
	var switchedBack string
	tenant.admission = func(_ context.Context, _ TenantContext, op string) error {
		if op == "call" && switchedBack == "" {
			switchedBack = changeMode("ask", autoInput["mode_revision"].(string))
		}
		return nil
	}
	autoInput["text"] = "switched"
	switchedID := newTraceID()
	if w := f.post("/v1/pi/chat", envelope(switchedID, autoInput)); !strings.Contains(w.Body.String(), "pi_mode_changed") || strings.Contains(w.Body.String(), `"running"`) {
		t.Fatal("stale call admitted", w.Body)
	}
	waitForStop(switchedID)
	if _, err := os.Stat(filepath.Join(o.Workspace, "switched")); !os.IsNotExist(err) {
		t.Fatal("stale write reached disk")
	}
	if w := f.post("/v1/pi/chat", envelope(newTraceID(), autoInput)); w.Code != 409 || !strings.Contains(w.Body.String(), "pi_mode_changed") {
		t.Fatal("stale full send accepted")
	}
	// A switch while flushing the status to a slow browser must also win
	// before control.received is sent to the Agent.
	autoInput["mode_revision"] = changeMode("full", switchedBack)
	autoInput["text"] = "during-flush"
	requestID := newTraceID()
	req := httptest.NewRequestWithContext(t.Context(), "POST", f.p.opts.Issuer+"/v1/pi/chat", strings.NewReader(envelope(requestID, autoInput)))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", f.p.opts.Issuer)
	req.AddCookie(f.owner)
	flushed := false
	recorder := &piStreamRecorder{ResponseRecorder: httptest.NewRecorder(), frame: func(data []byte) {
		if bytes.Contains(data, []byte(`"running"`)) {
			changeMode("ask", autoInput["mode_revision"].(string))
			flushed = true
		}
	}}
	f.p.ServeHTTP(recorder, req)
	if !flushed || !strings.Contains(recorder.Body.String(), "pi_mode_changed") {
		t.Fatal("switch during flush", recorder.Body)
	}
	waitForStop(requestID)
	if _, err := os.Stat(filepath.Join(o.Workspace, "during-flush")); !os.IsNotExist(err) {
		t.Fatal("write after mode changed during flush")
	}
	if hops.Load() != 12 || len(usage) != admitted {
		t.Fatalf("unexpected model requests: %d", hops.Load())
	}
}
