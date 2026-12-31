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
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tzf1003/xmesh/internal/saaswire"
)

// A device-owned turn keeps working with no browser attached and across a
// relay reconnect, admits and meters each call once, and leaves no content on
// the platform.
func TestPiDeviceTurns(t *testing.T) {
	if os.Getenv("XMESH_PI_REQUIRE_BUNDLE") != "1" {
		t.Skip("build the embedded worker first")
	}
	f, o := startControlAgentWithGrants(t, nil, []string{"fs:write:laptop"}, nil)
	setDeveloperAccess(t, f, o)
	device := o.Binding.DeviceID
	tenant, err := f.p.getTenant(o.Binding.TenantID)
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var usage []UsageEvent
	var onAdmit func()
	tenant.usage = func(e UsageEvent) { mu.Lock(); usage = append(usage, e); mu.Unlock() }
	tenant.admission = func(_ context.Context, _ TenantContext, op string) error {
		mu.Lock()
		hook := onAdmit
		mu.Unlock()
		if op == "call" && hook != nil {
			hook()
		}
		return nil
	}
	metered := func() int { mu.Lock(); defer mu.Unlock(); return len(usage) }

	// The prompt names the file to write. "held" prompts wait before the call.
	hold := make(chan struct{})
	var hops atomic.Int32
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hops.Add(1)
		raw, _ := io.ReadAll(r.Body)
		var req struct {
			Messages []struct{ Role, Content string }
		}
		if json.Unmarshal(raw, &req) != nil {
			w.WriteHeader(400)
			return
		}
		prompt := ""
		for _, m := range req.Messages {
			if m.Role == "user" {
				prompt = m.Content
			}
		}
		w.Header().Set("Content-Type", "text/event-stream")
		if req.Messages[len(req.Messages)-1].Role == "tool" {
			io.WriteString(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"reply-secret-done\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
			return
		}
		fmt.Fprintf(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"reply-secret-before \"}}]}\n\n")
		w.(http.Flusher).Flush()
		if strings.HasPrefix(prompt, "held") {
			<-hold
		}
		args := fmt.Sprintf(`{"path":%q,"content":"argument-secret"}`, prompt)
		fmt.Fprintf(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"call\",\"type\":\"function\",\"function\":{\"name\":\"fs_write\",\"arguments\":%q}}]},\"finish_reason\":\"tool_calls\"}]}\n\ndata: [DONE]\n\n", args)
	}))
	defer gateway.Close()
	model := record{"name": "test", "provider": "deepseek", "protocol": saaswire.PiCompletions, "base_url": gateway.URL + "/v1", "models": []string{"flash"}, "default_model": "flash"}
	id := f.controlOperation(t, record{"op": "save", "kind": "pi", "data": model}, 200)["item"].(map[string]any)["id"]
	f.controlOperation(t, record{"op": "deploy", "kind": "pi", "id": id, "revision": 1, "devices": []string{device}, "input": record{"models": []string{"flash"}, "default_model": "flash"}}, 200)
	job := f.controlOperation(t, record{"op": "tasks", "id": id}, 200)["items"].([]any)[0].(map[string]any)
	f.waitTask(t, job["id"].(string), "succeeded")

	manage := func(action string, input record) *httptest.ResponseRecorder {
		return f.post("/v1/agent", string(asRaw(record{"device_id": device, "action": action, "request_id": newTraceID(), "input": input})))
	}
	var profiles struct {
		Result struct {
			piMode
			Live bool `json:"live_turns"`
		}
	}
	if w := manage("pi.profiles", record{}); w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &profiles) != nil || !profiles.Result.Live {
		t.Fatal("turns not offered", w.Body)
	}
	revision := profiles.Result.Revision
	changeMode := func(mode string) {
		out := f.controlOperation(t, record{"kind": "pi", "op": "pi_mode", "request_id": newTraceID(), "id": device, "data": piMode{mode, revision}}, 200)
		revision = out["item"].(map[string]any)["mode_revision"].(string)
	}
	start := func(text, mode, session string) (string, string) {
		t.Helper()
		turn := newTraceID()
		input := record{"profile_id": id, "profile_revision": 1, "device_mode": mode, "text": text}
		if mode == "full" {
			input["mode_revision"] = revision
		}
		if session != "" {
			input["session_id"] = session
		}
		body := string(asRaw(record{"device_id": device, "action": "pi.start", "request_id": turn, "input": input}))
		w := f.post("/v1/pi/chat", body)
		var out struct {
			Result struct {
				Turn    string `json:"turn_id"`
				Session struct{ ID string }
			}
		}
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &out) != nil || out.Result.Turn != turn {
			t.Fatalf("start: %d %s", w.Code, w.Body)
		}
		// Submitting again never starts a second turn.
		if again := f.post("/v1/pi/chat", body); again.Code != 200 || strings.Contains(again.Body.String(), "turn_id") {
			t.Fatalf("repeated start: %d %s", again.Code, again.Body)
		}
		return turn, out.Result.Session.ID
	}
	type packet struct {
		Event  *saaswire.PiEvent
		Result *struct{ State string }
		Error  string
	}
	watch := func(turn string, on func(saaswire.PiEvent)) (string, []saaswire.PiEvent) {
		t.Helper()
		var events []saaswire.PiEvent
		body := string(asRaw(record{"device_id": device, "action": "pi.watch", "input": record{"turn_id": turn}}))
		req := httptest.NewRequestWithContext(t.Context(), "POST", f.p.opts.Issuer+"/v1/pi/watch", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", f.p.opts.Issuer)
		req.AddCookie(f.owner)
		recorder := &piStreamRecorder{ResponseRecorder: httptest.NewRecorder(), frame: func(data []byte) {
			var p packet
			if len(bytes.TrimSpace(data)) == 0 || json.Unmarshal(data, &p) != nil || p.Event == nil {
				return
			}
			events = append(events, *p.Event)
			if on != nil {
				on(*p.Event)
			}
		}}
		f.p.ServeHTTP(recorder, req)
		lines := bytes.Split(bytes.TrimSpace(recorder.Body.Bytes()), []byte("\n"))
		var last packet
		if recorder.Code != 200 || json.Unmarshal(lines[len(lines)-1], &last) != nil || last.Result == nil {
			t.Fatalf("watch: %d %s", recorder.Code, recorder.Body)
		}
		return last.Result.State, events
	}
	finished := func(session, state string) string {
		t.Helper()
		for deadline := time.Now().Add(15 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
			w := manage("pi.history", record{"session_id": session})
			if strings.Contains(w.Body.String(), `"state":"`+state+`"`) && !strings.Contains(w.Body.String(), `"turn":`) {
				return w.Body.String()
			}
		}
		t.Fatal("turn did not finish as", state, manage("pi.history", record{"session_id": session}).Body)
		return ""
	}
	wrote := func(name string) bool {
		data, err := os.ReadFile(filepath.Join(o.Workspace, name))
		return err == nil && string(data) == "argument-secret"
	}

	// Full access: nobody watches and the call still runs.
	changeMode("full")
	_, session := start("unattended", "full", "")
	finished(session, "ok")
	for deadline := time.Now().Add(5 * time.Second); metered() != 1 && time.Now().Before(deadline); {
		time.Sleep(10 * time.Millisecond)
	}
	if !wrote("unattended") || metered() != 1 {
		t.Fatal("unattended call", metered())
	}

	// The relay drops while the model is working. The call runs and is metered
	// once after the device reconnects.
	turn, _ := start("held-reconnect", "full", session)
	tenant.enrollment.Lock()
	tenant.agents[device].cancel()
	tenant.enrollment.Unlock()
	hold <- struct{}{}
	finished(session, "ok")
	for deadline := time.Now().Add(10 * time.Second); metered() != 2 && time.Now().Before(deadline); {
		time.Sleep(20 * time.Millisecond)
	}
	if !wrote("held-reconnect") || metered() != 2 {
		t.Fatal("call across reconnect", metered())
	}
	state, events := watch(turn, nil)
	var text string
	var tools []string
	for _, e := range events {
		text += e.Text
		if e.Tool != nil {
			tools = append(tools, e.Tool.State)
		}
	}
	if state != "ok" || text != "reply-secret-before reply-secret-done" || strings.Join(tools, ",") != "running,done" {
		t.Fatal("replay", state, text, tools)
	}

	// Switching back to ask stops a full turn before its next call.
	mu.Lock()
	onAdmit = func() {
		mu.Lock()
		onAdmit = nil
		mu.Unlock()
		changeMode("ask")
	}
	mu.Unlock()
	start("switched", "full", session)
	if body := finished(session, "failed"); !strings.Contains(body, "pi_mode_changed") {
		t.Fatal("switch ignored", body)
	}
	if wrote("switched") || metered() != 2 {
		t.Fatal("call after switching back")
	}

	// Ask mode: the watcher confirms.
	turn, _ = start("confirmed", "ask", session)
	state, _ = watch(turn, func(e saaswire.PiEvent) {
		if e.Tool != nil && e.Tool.State == "approval" {
			if w := manage("pi.approve", record{"request_id": turn, "call_id": e.Tool.CallID, "allow": true}); w.Code != 200 {
				t.Fatal("approve", w.Body)
			}
		}
	})
	if state != "ok" || !wrote("confirmed") {
		t.Fatal("confirmed turn", state)
	}

	// Neither the database nor its journal holds conversation content.
	for _, name := range []string{"control.sqlite3", "control.sqlite3-wal"} {
		data, err := os.ReadFile(filepath.Join(f.p.opts.Dir, name))
		if err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		for _, secret := range []string{"reply-secret", "argument-secret", "held-reconnect"} {
			if bytes.Contains(data, []byte(secret)) {
				t.Fatal("platform stored content in", name)
			}
		}
	}
}
