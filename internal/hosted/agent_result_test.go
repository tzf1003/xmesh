package hosted

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/tzf1003/xmesh/internal/device"
	"github.com/tzf1003/xmesh/internal/hostwire"
	"github.com/tzf1003/xmesh/internal/saaswire"
)

const (
	submitPath = "/v1/agent"
	resultPath = "/v1/agent/result"
)

type resultFixture struct {
	p      *Platform
	tenant *tenant
	owner  *http.Cookie
	device *device.Identity
	client *http.Client
	ws     *websocket.Conn
}

func newResultFixture(t *testing.T) *resultFixture {
	t.Helper()
	t.Setenv("XMESH_UNLIMITED_TENANTS_FILE", "")
	srv, link := deviceTransportServer(t, true)
	p := srv.Config.Handler.(*Platform)
	owner, cookie := connectAccount(t, p, "owner@example.test")
	ten, err := p.getTenant(owner.TenantID)
	if err != nil {
		t.Fatal(err)
	}
	id := registryKey(t)
	f := &resultFixture{p: p, tenant: ten, owner: cookie, device: id, client: deviceTransportClient(t, srv, link.TLSConfig(id))}
	f.enroll(t, id)
	f.connect(t)
	return f
}

func (f *resultFixture) enroll(t *testing.T, id *device.Identity) {
	t.Helper()
	ten := f.tenant
	ten.enrollment.Lock()
	defer ten.enrollment.Unlock()
	raw, _, err := ten.reg.issue(ten.id)
	if err != nil {
		t.Fatal(err)
	}
	if err := ten.reg.redeem(ten.id, hostwire.TokenHash(raw), id.Document("test-"+id.ID[4:12]), 2); err != nil {
		t.Fatal(err)
	}
	if err := ten.reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func (f *resultFixture) connect(t *testing.T) {
	t.Helper()
	ten := f.tenant
	ten.enrollment.Lock()
	old := ten.agents[f.device.ID]
	ten.enrollment.Unlock()
	endpoint := "wss://" + f.p.authority + "/v1/relay/" + ten.id + "/agent"
	ws, _, err := websocket.Dial(t.Context(), endpoint, &websocket.DialOptions{HTTPClient: f.client, Subprotocols: []string{saaswire.Protocol}})
	if err != nil {
		t.Fatal("connecting the synthetic management channel")
	}
	f.ws = ws
	t.Cleanup(func() { ws.CloseNow() })
	waitAgentRegistration(t, ten, f.device.ID, old)
}

// The HTTP upgrade completes before the server publishes the authenticated
// channel. Synchronize on publication before submitting the first command.
func waitAgentRegistration(t *testing.T, ten *tenant, id string, old *agentChannel) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		ten.enrollment.Lock()
		ch := ten.agents[id]
		ten.enrollment.Unlock()
		if ch != nil && ch != old && ch.ctx.Err() == nil {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("channel never registered")
}

func (f *resultFixture) body(id, action, input string) string {
	body := `{"device_id":"` + f.device.ID + `"`
	if id != "" {
		body += `,"request_id":"` + id + `"`
	}
	if action != "" {
		body += `,"action":"` + action + `","input":` + input
	}
	return body + "}"
}

func (f *resultFixture) post(path, body string) *httptest.ResponseRecorder {
	return connectPost(f.p, path, body, f.owner, f.p.opts.Issuer)
}

func (f *resultFixture) submit(ctx context.Context, body string) <-chan *httptest.ResponseRecorder {
	r := httptest.NewRequestWithContext(ctx, http.MethodPost, f.p.opts.Issuer+submitPath, strings.NewReader(body))
	r.Header.Set("Origin", f.p.opts.Issuer)
	r.Header.Set("Content-Type", "application/json")
	r.AddCookie(f.owner)
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		w := httptest.NewRecorder()
		f.p.ServeHTTP(w, r)
		done <- w
	}()
	return done
}

func waitCommand(t *testing.T, done <-chan *httptest.ResponseRecorder, status int, want string) {
	t.Helper()
	select {
	case w := <-done:
		checkConnect(t, w, status, want)
	case <-time.After(4 * time.Second):
		t.Fatal("command did not return in time")
	}
}

func (f *resultFixture) receive(t *testing.T, id, action string) saaswire.Command {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	_, data, err := f.ws.Read(ctx)
	var cmd saaswire.Command
	if err != nil || !saaswire.Decode(data, &cmd) || cmd.Action != action || id != "" && cmd.ID != id || !commandIDPattern.MatchString(cmd.ID) {
		t.Fatal("unexpected or repeated device command")
	}
	return cmd
}

func TestAgentResultRecovery(t *testing.T) {
	f := newResultFixture(t)
	id, input, output := newTraceID(), rand.Text(), rand.Text()
	body := f.body(id, "pi.chat", `{"text":"`+input+`"}`)
	query := f.body(id, "", "")
	checkConnect(t, f.post(resultPath, query), 200, `{"state":"unknown"}`)
	ctx, disconnect := context.WithCancel(t.Context())
	defer disconnect()
	done := f.submit(ctx, body)
	f.receive(t, id, "pi.chat")
	disconnect()
	checkConnect(t, f.post(resultPath, query), 200, `{"state":"running"}`)
	checkConnect(t, f.post(submitPath, f.body(id, "pi.reset", `{}`)), 409, `{"error":"request_id_conflict"}`)
	checkConnect(t, f.post(submitPath, f.body(id, "pi.chat", `{"text":"different"}`)), 409, `{"error":"request_id_conflict"}`)
	checkConnect(t, f.post(submitPath, f.body(newTraceID(), "pi.reset", `{}`)), 409, `{"error":"agent_busy"}`)
	var wg sync.WaitGroup
	for range 10 {
		wg.Go(func() {
			w := f.post(submitPath, body)
			if w.Code != 409 || strings.TrimSpace(w.Body.String()) != `{"error":"request_running"}` {
				t.Error("in-flight request submitted again")
			}
		})
	}
	wg.Wait()
	result := `{"text":"` + output + `"}`
	if err := saaswire.Send(t.Context(), f.ws, saaswire.Reply{ID: id, Result: json.RawMessage(result)}); err != nil {
		t.Fatal("sending result after HTTP cancellation")
	}
	want := `{"result":` + result + `}`
	waitCommand(t, done, 200, want)
	checkConnect(t, f.post(resultPath, query), 200, `{"state":"complete","result":`+result+`}`)
	waitCommand(t, f.submit(t.Context(), body), 200, want)
	checkConnect(t, f.post(submitPath, f.body(id, "pi.reset", `{}`)), 409, `{"error":"request_id_conflict"}`)
	if u := f.tenant.billing.Snapshot(f.tenant.id); u.Requests != 1 || u.TxBytes != int64(len(result)) {
		t.Fatal("unexpected billing for a recovered command")
	}
	// Windows enforces the platform's exclusive byte-range lock on reads.
	// Drain the fixture so that the persistence check includes the lock file.
	f.ws.CloseNow()
	f.p.Close()
	err := filepath.WalkDir(f.p.opts.Dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		raw, err := os.ReadFile(path)
		if bytes.Contains(raw, []byte(input)) || bytes.Contains(raw, []byte(output)) {
			t.Error("management payload persisted to disk")
		}
		return err
	})
	if err != nil {
		t.Fatal("checking temporary server state", err)
	}
}

func TestAgentResultDisconnect(t *testing.T) {
	f := newResultFixture(t)
	id := newTraceID()
	body := f.body(id, "service.restart", `{}`)
	done := f.submit(t.Context(), body)
	f.receive(t, id, "service.restart")
	f.ws.CloseNow()
	waitCommand(t, done, 409, `{"error":"agent_unavailable"}`)
	checkConnect(t, f.post(resultPath, f.body(id, "", "")), 200, `{"state":"unknown"}`)
	f.connect(t)
	waitCommand(t, f.submit(t.Context(), body), 409, `{"error":"result_unknown"}`)
	checkConnect(t, f.post(submitPath, f.body(id, "pi.reset", `{}`)), 409, `{"error":"request_id_conflict"}`)
	// Field order is not part of the operation. An untrusted diagnostic
	// must be sanitized before the first response and every later lookup.
	id = newTraceID()
	done = f.submit(t.Context(), f.body(id, "pi.configure", `{"model":"m","provider":"p"}`))
	f.receive(t, id, "pi.configure")
	if saaswire.Send(t.Context(), f.ws, saaswire.Reply{ID: id, Error: rand.Text(), Result: json.RawMessage(`{"ignored":true}`)}) != nil {
		t.Fatal("sending test error")
	}
	waitCommand(t, done, 409, `{"error":"agent_failed"}`)
	checkConnect(t, f.post(resultPath, f.body(id, "", "")), 200, `{"state":"complete","error":"agent_failed"}`)
	waitCommand(t, f.submit(t.Context(), f.body(id, "pi.configure", `{ "provider": "p", "model": "m" }`)), 409, `{"error":"agent_failed"}`)
	// A client from before request IDs still receives a server-generated ID.
	done = f.submit(t.Context(), f.body("", "pi.reset", `{}`))
	cmd := f.receive(t, "", "pi.reset")
	if saaswire.Send(t.Context(), f.ws, saaswire.Reply{ID: cmd.ID, Result: json.RawMessage(`{"ok":true}`)}) != nil {
		t.Fatal("sending legacy reply")
	}
	waitCommand(t, done, 200, `{"result":{"ok":true}}`)
}

func TestAgentResultAuthorization(t *testing.T) {
	f := newResultFixture(t)
	id := newTraceID()
	q := f.body(id, "", "")
	body := f.body(id, "pi.reset", `{}`)
	for _, malformed := range []string{`null`, `""`, `123`, `"` + strings.Repeat("A", 32) + `"`, `"` + id[1:] + `"`, `"` + id + `0"`} {
		for path, raw := range map[string]string{submitPath: body, resultPath: q} {
			checkConnect(t, f.post(path, strings.Replace(raw, `"`+id+`"`, malformed, 1)), 400, `{"error":"invalid_request"}`)
		}
	}
	checkConnect(t, f.post(submitPath, f.body(id, "status", `{}`)), 400, "")
	checkConnect(t, f.post(resultPath, body), 400, "")
	checkConnect(t, f.post(resultPath, f.body("", "", "")), 400, "")
	checkConnect(t, f.post(resultPath+"?x=1", q), 400, "")
	checkConnect(t, f.post(resultPath, strings.Replace(q, `{`, `{"request_id":"`+id+`",`, 1)), 400, "")
	checkConnect(t, connectPost(f.p, resultPath, q, nil, f.p.opts.Issuer), 401, "")
	checkConnect(t, connectPost(f.p, resultPath, q, f.owner, "https://other.invalid"), 403, "")
	checkConnect(t, connectPost(f.p, resultPath, q, f.owner, f.p.opts.Issuer, f.p.opts.Issuer), 400, "")
	done := f.submit(t.Context(), body)
	f.receive(t, id, "pi.reset")
	if saaswire.Send(t.Context(), f.ws, saaswire.Reply{ID: id, Result: json.RawMessage(`{"ok":true}`)}) != nil {
		t.Fatal("sending authorized reply")
	}
	waitCommand(t, done, 200, `{"result":{"ok":true}}`)
	_, other := connectAccount(t, f.p, "other@example.test")
	checkConnect(t, connectPost(f.p, resultPath, q, other, f.p.opts.Issuer), 404, `{"error":"unknown_device"}`)
	second := registryKey(t)
	f.enroll(t, second)
	checkConnect(t, f.post(resultPath, strings.Replace(q, f.device.ID, second.ID, 1)), 200, `{"state":"unknown"}`)
	checkConnect(t, f.post("/v1/revoke", f.body("", "", "")), 200, `{"ok":true}`)
	checkConnect(t, f.post(resultPath, q), 404, `{"error":"unknown_device"}`)
	f.enroll(t, f.device)
	checkConnect(t, f.post(resultPath, q), 200, `{"state":"unknown"}`)
	checkConnect(t, f.post(submitPath, body), 409, `{"error":"agent_unavailable"}`)
}

func TestAgentResultRevokeInFlight(t *testing.T) {
	f := newResultFixture(t)
	id := newTraceID()
	body := f.body(id, "service.restart", `{}`)
	done := f.submit(t.Context(), body)
	f.receive(t, id, "service.restart")
	checkConnect(t, f.post("/v1/revoke", f.body("", "", "")), 200, `{"ok":true}`)
	waitCommand(t, done, 404, `{"error":"unknown_device"}`)
	f.enroll(t, f.device)
	f.connect(t)
	checkConnect(t, f.post(resultPath, f.body(id, "", "")), 200, `{"state":"unknown"}`)
	done = f.submit(t.Context(), body)
	f.receive(t, id, "service.restart")
	if saaswire.Send(t.Context(), f.ws, saaswire.Reply{ID: id, Error: "apply_failed"}) != nil {
		t.Fatal("sending new grant's reply")
	}
	waitCommand(t, done, 409, `{"error":"apply_failed"}`)
	f.ws.CloseNow()
	checkConnect(t, f.post(resultPath, f.body(id, "", "")), 200, `{"state":"complete","error":"apply_failed"}`)
	waitCommand(t, f.submit(t.Context(), body), 409, `{"error":"apply_failed"}`)
}

func TestAgentResultCapacity(t *testing.T) {
	now := time.Now()
	if commandTTL < 120*time.Second {
		t.Fatal("short recovery window")
	}
	m := make(commandResults)
	for range commandLimit {
		m[commandKey{id: newTraceID()}] = commandEntry{expires: now.Add(commandTTL)}
	}
	if m.hasRoom(now.Add(119*time.Second)) || len(m) != commandLimit {
		t.Fatal("evicted live results")
	}
	if !m.hasRoom(now.Add(commandTTL)) || len(m) != 0 {
		t.Fatal("expired entries remained")
	}
	for range commandBytes / saaswire.MaxMessage {
		m[commandKey{id: newTraceID()}] = commandEntry{value: commandOutcome{State: "running"}}
	}
	if m.hasRoom(now.Add(2 * commandTTL)) {
		t.Fatal("in-flight reply budget exceeded")
	}
}
