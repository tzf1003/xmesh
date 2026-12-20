package hosted

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"github.com/coder/websocket"
	"github.com/tzf1003/xmesh/internal/saaswire"
	"golang.org/x/crypto/nacl/box"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func (f *resultFixture) connectV2(t *testing.T) {
	t.Helper()
	f.ws.CloseNow()
	u := "wss://" + f.p.authority + "/v1/relay/" + f.tenant.id + "/agent"
	ws, _, err := websocket.Dial(t.Context(), u, &websocket.DialOptions{HTTPClient: f.client, Subprotocols: []string{saaswire.ProtocolV2}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ws.CloseNow() })
	f.ws = ws
	for range 300 {
		f.tenant.enrollment.Lock()
		ch := f.tenant.agents[f.device.ID]
		f.tenant.enrollment.Unlock()
		if ch != nil && ch.mux != nil {
			return
		}
		time.Sleep(time.Millisecond * 10)
	}
	t.Fatal("v2 not connected")
}
func (f *resultFixture) replyV2(t *testing.T, cmd saaswire.Command, v any) {
	t.Helper()
	if err := saaswire.Send(t.Context(), f.ws, saaswire.Reply{ID: cmd.ID, Result: asRaw(v)}); err != nil {
		t.Fatal(err)
	}
}

// conformance: CON-SAAS-01
func TestControlOfflineAndRotation(t *testing.T) {
	f := newResultFixture(t)
	f.ws.CloseNow()
	_, other := connectAccount(t, f.p, "second@example.test")
	const path = "/v1/control"
	secret := rand.Text()
	first := secret
	post := func(req record, want int) record {
		t.Helper()
		w := f.post(path, string(asRaw(req)))
		var data record
		if w.Code != want || json.Unmarshal(w.Body.Bytes(), &data) != nil || strings.Contains(w.Body.String(), secret) {
			t.Fatalf("%s: got %d want %d, code %v", req["op"], w.Code, want, data["error"])
		}
		return data
	}
	profile := record{"provider": "openai", "protocol": saaswire.PiCompletions, "base_url": "https://models.example.test/v1", "name": "test", "models": []string{"one", "two"}, "secret": secret, "default_model": "one", "model_names": record{"one": "One", "two": "Two"}}
	save := record{"op": "save", "kind": "pi", "data": profile}
	id := post(save, 200)["item"].(map[string]any)["id"].(string)
	list := `{"op":"list","kind":"pi"}`
	checkConnect(t, connectPost(f.p, path, list, other, f.p.opts.Issuer), 200, `{"items":[]}`)
	if w := connectPost(f.p, path, list, f.owner, "https://wrong.example.test"); w.Code != 403 {
		t.Fatal(w.Code)
	}
	job := record{"op": "deploy", "kind": "pi", "id": id, "revision": 1, "devices": []string{f.device.ID}, "input": record{"models": []string{"two"}}, "request_id": newTraceID()}
	a := post(job, 200)
	b := post(job, 200)
	if !bytes.Equal(asRaw(a), asRaw(b)) {
		t.Fatal("duplicate job")
	}
	job["input"] = record{}
	post(job, 409)
	pub, priv, err := box.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	receive := func(rev uint64) {
		t.Helper()
		f.replyV2(t, f.receive(t, "", "pi.public_key"), record{"public_key": pub[:]})
		cmd := f.receive(t, "", "pi.deploy")
		sealed, ok := cmd.Parse().(saaswire.PiSealed)
		if !ok {
			t.Fatal("expected sealed profile")
		}
		raw, ok := box.OpenAnonymous(nil, sealed.Sealed, pub, priv)
		var p saaswire.PiProfile
		if !ok || !saaswire.Decode(raw, &p) || p.Secret != secret || p.ID != id || p.Revision != rev || len(p.Models) != 1 || p.DefaultModel != "two" || len(p.ModelNames) != 1 {
			t.Fatal("wrong assignment")
		}
		p.Secret = ""
		f.replyV2(t, cmd, record{"ok": true})
		// An acknowledgement cannot substitute for an exact assignment.
		wrong := p
		if rev == 1 {
			wrong.Models = []string{"one", "two"}
		} else {
			wrong.DefaultModel = "one"
		}
		f.replyV2(t, f.receive(t, "", "pi.profiles"), record{"profiles": []saaswire.PiProfile{wrong}})
		f.recheckTask(t, cmd.ID)
		f.replyV2(t, f.receive(t, "", "pi.profiles"), record{"profiles": []saaswire.PiProfile{p}})
		f.waitTask(t, cmd.ID, "succeeded")
	}
	f.connectV2(t)
	receive(1)
	save["id"] = id
	save["revision"] = 1
	secret = rand.Text()
	profile["secret"] = secret
	post(save, 200)
	receive(2)
	post(save, 409)
	post(record{"op": "delete", "kind": "pi", "id": id, "revision": 2}, 200)
	remove := f.receive(t, "", "pi.remove")
	f.replyV2(t, remove, record{"ok": true})
	f.replyV2(t, f.receive(t, "", "pi.profiles"), record{"profiles": []record{{"id": id}}})
	f.recheckTask(t, remove.ID)
	f.replyV2(t, f.receive(t, "", "pi.profiles"), record{"profiles": []string{}})
	f.waitTask(t, remove.ID, "succeeded")
	post(record{"op": "tasks"}, 200)
	post(record{"op": "audit"}, 200)
	raw, err := os.ReadFile(filepath.Join(f.p.opts.Dir, "control.sqlite3"))
	if err != nil || bytes.Contains(raw, []byte(first)) || bytes.Contains(raw, []byte(secret)) {
		t.Fatal("unexpected plaintext")
	}
}
func TestControlMultiplexCancel(t *testing.T) {
	f := newResultFixture(t)
	f.connectV2(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	id := newTraceID()
	req := httptest.NewRequestWithContext(ctx, "POST", f.p.opts.Issuer+"/v1/pi/chat", strings.NewReader(f.body(id, "pi.send", `{"profile_id":"profile","model":"model","text":"sample"}`)))
	req.Header.Set("Origin", f.p.opts.Issuer)
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(f.owner)
	w := httptest.NewRecorder()
	done := make(chan struct{})
	go func() { defer close(done); f.p.ServeHTTP(w, req) }()
	f.receive(t, id, "pi.send")
	if err := saaswire.Send(ctx, f.ws, saaswire.Reply{ID: id, Delta: "hello"}); err != nil {
		t.Fatal(err)
	}
	check := func() {
		d := f.submit(t.Context(), f.body("", "status", "{}"))
		f.replyV2(t, f.receive(t, "", "status"), record{"ok": true})
		waitCommand(t, d, 200, `{"result":{"ok":true}}`)
	}
	check()
	cancel()
	f.receive(t, id, "control.cancel")
	<-done
	if !strings.Contains(w.Body.String(), `"delta":"hello"`) {
		t.Fatal("missing delta")
	}
	check()
}
func TestControlDurability(t *testing.T) {
	t.Setenv("XMESH_CONTROL_KEY_FILE", "")
	dir := t.TempDir()
	c, e := openControl(dir)
	if e != nil {
		t.Fatal(e)
	}
	// Simulate a pre-attempt-ID database with an in-flight and a failed job.
	if _, e = c.db.Exec(`ALTER TABLE jobs DROP COLUMN attempt_id;
		INSERT INTO jobs(tenant,id,state) VALUES('a','b','running');
		INSERT INTO jobs(tenant,id,state,action,kind,error,payload) VALUES('a','c','failed','config.apply','template','invalid_config',x'01')`); e != nil {
		t.Fatal(e)
	}
	c.db.Close()
	c, e = openControl(dir)
	if e != nil {
		t.Fatal(e)
	}
	var state string
	if c.db.QueryRow(`SELECT state FROM jobs WHERE id='b' AND attempt_id IS NULL`).Scan(&state) != nil || state != "unknown" {
		t.Fatal("replayed pending operation")
	}
	req := controlRequest{Op: "retry", ID: "c", RequestID: newTraceID()}
	retry := func() string {
		t.Helper()
		if _, code := c.execute(t.Context(), &tenant{id: "a"}, req); code != "" {
			t.Fatal(code)
		}
		var attempt string
		if err := c.db.QueryRow(`SELECT attempt_id FROM jobs WHERE id='c' AND state='queued'`).Scan(&attempt); err != nil || !commandIDPattern.MatchString(attempt) {
			t.Fatal("missing persisted retry attempt")
		}
		return attempt
	}
	attempt := retry()
	c.db.Close()
	c, e = openControl(dir)
	if e != nil {
		t.Fatal(e)
	}
	if retry() != attempt {
		t.Fatal("replaying a retry receipt after restart changed the attempt")
	}
	c.db.Close()
	if e = os.WriteFile(filepath.Join(dir, "control.key"), make([]byte, 32), 0600); e != nil {
		t.Fatal(e)
	}
	if next, e := openControl(dir); e == nil {
		next.db.Close()
		t.Fatal("accepted wrong key")
	}
}

func (f *resultFixture) controlOperation(t *testing.T, r record, status int) record {
	t.Helper()
	w := f.post("/v1/control", string(asRaw(r)))
	var out record
	if w.Code != status || json.Unmarshal(w.Body.Bytes(), &out) != nil {
		t.Fatalf("%v status %d, want %d", r["op"], w.Code, status)
	}
	return out
}
func (f *resultFixture) waitTask(t *testing.T, id, want string) {
	t.Helper()
	for range 500 {
		a := f.controlOperation(t, record{"op": "tasks", "id": id}, 200)["items"].([]any)
		if len(a) == 1 && a[0].(map[string]any)["state"] == want {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("task did not reach %s", want)
}

// Advance the verification deadline without waiting for the periodic retry.
func (f *resultFixture) recheckTask(t *testing.T, id string) {
	t.Helper()
	f.waitTask(t, id, "unknown")
	f.controlOperation(t, record{"op": "retry", "id": id}, 409)
	if _, err := f.p.control.db.Exec(`UPDATE jobs SET check_after=0 WHERE id=?`, id); err != nil {
		t.Fatal(err)
	}
	f.p.control.notify()
}

// conformance: CON-SAAS-02
func TestControlConfigRecovery(t *testing.T) {
	f := newResultFixture(t)
	f.connectV2(t)
	settings := saaswire.Config{Revision: 1, Directory: ".", Access: "readonly", RetentionDays: 11, DisabledTools: []string{"fs.write", "fs.delete"}}
	out := f.controlOperation(t, record{"op": "save", "kind": "template", "data": record{"name": "Laptop", "config": settings}}, 200)
	r := record{"op": "deploy", "kind": "template", "id": out["item"].(map[string]any)["id"], "revision": 1, "devices": []string{f.device.ID}, "request_id": newTraceID()}
	id := f.controlOperation(t, r, 200)["items"].([]any)[0].(map[string]any)["id"].(string)
	current := settings
	current.Revision = 5
	current.RetentionDays = 12
	// Existing v2 Agents reject new status fields. Only retry a read,
	// using the legacy empty input and a fresh command identifier.
	read := f.receive(t, "", "status")
	if string(read.Input) != `{"config_only":true}` {
		t.Fatal("template requested the full device inventory")
	}
	if err := saaswire.Send(t.Context(), f.ws, saaswire.Reply{ID: read.ID, Error: "invalid_request"}); err != nil {
		t.Fatal(err)
	}
	legacy := f.receive(t, "", "status")
	if string(legacy.Input) != "{}" || legacy.ID == read.ID {
		t.Fatal("missing compatible status read")
	}
	f.replyV2(t, legacy, record{"config": current})
	cmd := f.receive(t, id, "config.apply")
	if cmd.Parse().(saaswire.Config).Revision != 5 {
		t.Fatal("missing base version")
	}
	if err := saaswire.Send(t.Context(), f.ws, saaswire.Reply{ID: cmd.ID, Error: "invalid_config"}); err != nil {
		t.Fatal(err)
	}
	f.waitTask(t, id, "failed")
	f.controlOperation(t, record{"op": "retry", "id": id}, 200)
	f.replyV2(t, f.receive(t, "", "status"), record{"config": current})
	second := f.receive(t, "", "config.apply")
	if second.ID == cmd.ID || !bytes.Equal(second.Input, cmd.Input) {
		t.Fatal("retry must preserve the input but use a fresh command ID")
	}
	// Simulate a dropped retry acknowledgement. Recovery must only query.
	f.ws.CloseNow()
	f.recheckTask(t, id)
	f.connectV2(t)
	f.p.control.notify()
	settings.Revision = 6
	readback := f.receive(t, "", "status")
	if string(readback.Input) != `{"config_only":true}` {
		t.Fatal("recovery requested the full device inventory")
	}
	f.replyV2(t, readback, record{"config": settings})
	f.waitTask(t, id, "succeeded")
	f.controlOperation(t, record{"op": "retry", "id": id}, 409)
}

func TestControlPostApplyRecovery(t *testing.T) {
	for _, stage := range []string{"audit", "relaunch", "already_applied"} {
		t.Run(stage, func(t *testing.T) {
			f := newResultFixture(t)
			f.connectV2(t)
			cfg := saaswire.Config{Revision: 1, Directory: ".", Access: "readonly", RetentionDays: 30}
			next := cfg
			next.ConnectorPort = 8765
			out := f.controlOperation(t, record{"op": "save", "kind": "template", "data": record{"name": "port", "config": next}}, 200)
			task := f.controlOperation(t, record{"op": "deploy", "kind": "template", "id": out["item"].(map[string]any)["id"], "revision": 1, "devices": []string{f.device.ID}}, 200)
			id := task["items"].([]any)[0].(map[string]any)["id"].(string)
			f.replyV2(t, f.receive(t, "", "status"), record{"config": cfg})
			cmd := f.receive(t, id, "config.apply")
			next.Revision++
			code := "audit_unavailable"
			switch stage {
			case "already_applied":
				code = "revision_conflict"
			case "relaunch":
				f.replyV2(t, cmd, record{"revision": next.Revision, "restart_required": true})
				cmd = f.receive(t, "", "service.relaunch")
				code = "agent_busy"
			}
			if err := saaswire.Send(t.Context(), f.ws, saaswire.Reply{ID: cmd.ID, Error: code}); err != nil {
				t.Fatal(err)
			}
			if stage == "already_applied" {
				f.waitTask(t, id, "failed")
				f.controlOperation(t, record{"op": "retry", "id": id}, 200)
			} else {
				f.recheckTask(t, id)
			}
			f.replyV2(t, f.receive(t, "", "status"), record{"config": next})
			f.waitTask(t, id, "succeeded")
		})
	}
}

// conformance: CON-SAAS-03
func TestControlCILifecycle(t *testing.T) {
	f := newResultFixture(t)
	f.connectV2(t)
	secret := rand.Text()
	in := record{"provider": "gitlab", "base_url": "https://gitlab.example.test", "auth_type": "api_token", "name": "build", "secret": secret}
	out := f.controlOperation(t, record{"op": "save", "kind": "ci", "data": in}, 200)
	if bytes.Contains(asRaw(out), []byte(secret)) {
		t.Fatal("credential in response")
	}
	ref := out["item"].(map[string]any)["id"]
	r := record{"op": "deploy", "kind": "ci", "id": ref, "revision": 1, "input": record{"name": "worker", "target": "17", "scope": "project", "mode": "isolated"}, "devices": []string{f.device.ID}, "request_id": newTraceID()}
	id := f.controlOperation(t, r, 200)["items"].([]any)[0].(map[string]any)["id"].(string)
	cmd := f.receive(t, id, "ci.install")
	ci := cmd.Parse().(saaswire.CIRequest)
	if ci.Source.Secret != secret || ci.Source.ID != ref || ci.ID != id {
		t.Fatal("binding identity")
	}
	f.replyV2(t, cmd, record{"ok": true})
	f.replyV2(t, f.receive(t, "", "ci.list"), record{"runners": []record{{"id": id, "source_id": ref, "managed": true, "status": "online"}}})
	f.waitTask(t, id, "succeeded")
	remove := record{"op": "delete", "kind": "ci", "id": ref, "revision": 1}
	f.controlOperation(t, remove, 409)
	rid := newTraceID()
	body := f.body(rid, "ci.remove", string(asRaw(record{"id": id})))
	done := f.submit(t.Context(), body)
	f.replyV2(t, f.receive(t, rid, "ci.remove"), record{"ok": true})
	if w := <-done; w.Code != 200 {
		t.Fatal(w.Code)
	}
	f.tenant.enrollment.Lock()
	f.tenant.results = nil
	f.tenant.enrollment.Unlock()
	done = f.submit(t.Context(), body)
	select {
	case w := <-done:
		if w.Code != 200 {
			t.Fatal(w.Code)
		}
	case <-time.After(time.Second):
		t.Fatal("removal replayed")
	}
	f.controlOperation(t, remove, 200)
}

func TestControlInactiveCI(t *testing.T) {
	f := newResultFixture(t)
	for _, meta := range []record{{"disabled": true}, {"expires_at": "2020-01-02T00:00:00Z"}} {
		meta["provider"] = "gitlab"
		meta["base_url"] = "https://gitlab.example.test"
		meta["auth_type"] = "api_token"
		meta["name"] = "build"
		meta["secret"] = rand.Text()
		out := f.controlOperation(t, record{"op": "save", "kind": "ci", "data": meta}, 200)
		ref := out["item"].(map[string]any)["id"]
		r := record{"op": "deploy", "kind": "ci", "id": ref, "revision": 1, "input": record{"name": "worker", "target": "17", "scope": "project", "mode": "isolated"}, "devices": []string{f.device.ID}, "request_id": newTraceID()}
		if result := f.controlOperation(t, r, 409); result["error"] != "source_unavailable" {
			t.Fatal(result["error"])
		}
	}
}
