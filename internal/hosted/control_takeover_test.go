package hosted

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/tzf1003/xmesh/internal/saaswire"
)

func (f *resultFixture) takeoverSource(t *testing.T, secret string) string {
	t.Helper()
	source := record{"name": "GitHub", "auth_type": "pat", "provider": "github", "base_url": "https://github.com", "secret": secret}
	out := f.controlOperation(t, record{"op": "save", "kind": "ci", "data": source}, 200)
	return out["item"].(map[string]any)["id"].(string)
}

func (f *resultFixture) takeoverRequest(source, binding string) record {
	return record{"op": "deploy", "kind": "ci", "id": source, "revision": 1, "request_id": newTraceID(),
		"devices": []string{f.device.ID}, "takeover": true,
		"input": record{"id": binding, "mode": "host", "preserve_registration": true}}
}

func (f *resultFixture) takeoverTask(t *testing.T, id string, canRetry bool) record {
	t.Helper()
	w := f.post("/v1/tasks", string(asRaw(record{"id": id})))
	var result struct{ Items []record }
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &result) != nil || len(result.Items) != 1 {
		t.Fatalf("task %s: HTTP %d", id, w.Code)
	}
	task := result.Items[0]
	if task["id"] != id || task["action"] != "ci.takeover" || task["can_retry"] != canRetry {
		t.Fatalf("task %s: state=%v can_retry=%v, want %t", id, task["state"], task["can_retry"], canRetry)
	}
	return task
}

// conformance: CON-SAAS-03
func TestControlTakeoverLifecycle(t *testing.T) {
	f := newResultFixture(t)
	secret := rand.Text()
	a, b := f.takeoverSource(t, secret), f.takeoverSource(t, rand.Text())
	const binding = "external-123"
	first := f.takeoverRequest(a, binding)
	second := f.takeoverRequest(b, binding)
	second["input"].(record)["runner_name"] = "dev_mac-2.local"
	old := f.controlOperation(t, first, 200)["items"].([]any)[0].(map[string]any)["id"].(string)
	if task := f.takeoverTask(t, old, false); task["binding"] != binding || task["runner_name"] != nil {
		t.Fatal("missing legacy binding")
	}
	pending := func(r record) {
		t.Helper()
		if err := f.controlOperation(t, r, 409)["error"]; err != "ci_takeover_pending" {
			t.Fatal(err)
		}
	}
	pending(second)
	f.connectV2(t)
	cmd := f.receive(t, old, "ci.takeover")
	pending(second)
	fail := func(cmd saaswire.Command, code string) {
		t.Helper()
		if err := saaswire.Send(t.Context(), f.ws, saaswire.Reply{ID: cmd.ID, Error: code}); err != nil {
			t.Fatal(err)
		}
	}
	fail(cmd, "ci_not_allowed")
	f.waitTask(t, old, "failed")
	f.takeoverTask(t, old, true)
	result := f.controlOperation(t, second, 200)
	id := result["items"].([]any)[0].(map[string]any)["id"].(string)
	cmd = f.receive(t, id, "ci.takeover")
	in, ok := cmd.Parse().(saaswire.CIRequest)
	if !ok || in.ID != binding || in.Source.ID != b || in.Name != "" || bytes.Contains(cmd.Input, []byte("runner_name")) {
		t.Fatal("unexpected takeover wire input")
	}
	if bytes.Contains(asRaw(result), []byte(secret)) || !bytes.Equal(asRaw(result), asRaw(f.controlOperation(t, second, 200))) {
		t.Fatal("invalid request receipt")
	}
	for _, taskID := range []string{old, id} {
		task := f.takeoverTask(t, taskID, false)
		if task["runner_name"] != "dev_mac-2.local" || task["binding"] != binding || task["name"] != "GitHub" {
			t.Fatal("missing runner or source label")
		}
	}
	stale := record{"op": "retry", "id": old}
	f.controlOperation(t, stale, 409)
	fail(cmd, "ci_busy")
	f.waitTask(t, id, "failed")
	f.controlOperation(t, stale, 409)
	f.takeoverTask(t, old, false)
	f.takeoverTask(t, id, true)
	retry := record{"op": "retry", "id": id, "request_id": newTraceID()}
	f.controlOperation(t, retry, 200)
	next := f.receive(t, "", "ci.takeover")
	if next.ID == cmd.ID || !bytes.Equal(next.Input, cmd.Input) {
		t.Fatal("retry changed the target or reused an attempt")
	}
	f.controlOperation(t, retry, 200)
	f.replyV2(t, next, record{"ok": true})
	readback := func(status string) {
		t.Helper()
		f.replyV2(t, f.receive(t, "", "ci.list"), record{"runners": []record{{
			"id": binding, "source_id": b, "name": "device-name", "managed": true, "adopted": true, "status": status,
		}}})
	}
	readback("draining")
	f.waitTask(t, id, "unknown")
	f.recheckTask(t, id)
	readback("starting")
	f.waitTask(t, id, "unknown")
	first["request_id"] = newTraceID()
	pending(first)
	f.recheckTask(t, id)
	readback("online")
	f.waitTask(t, id, "succeeded")
	for _, taskID := range []string{old, id} {
		if f.takeoverTask(t, taskID, false)["runner_name"] != "device-name" {
			t.Fatal("missing verified runner name")
		}
	}
	pending(first)
	f.controlOperation(t, stale, 409)
	f.takeoverTask(t, old, false)
	remove := f.body(newTraceID(), "ci.unbind", string(asRaw(record{"id": binding})))
	done := f.submit(t.Context(), remove)
	f.replyV2(t, f.receive(t, "", "ci.remove"), record{"ok": true})
	if w := <-done; w.Code != 200 {
		t.Fatalf("remove: HTTP %d", w.Code)
	}
	if task := f.takeoverTask(t, id, false); task["binding"] != binding || task["state"] != "succeeded" {
		t.Fatal("lost task history on removal")
	}
	f.controlOperation(t, stale, 409)
	f.controlOperation(t, record{"op": "delete", "kind": "ci", "id": b, "revision": 1}, 200)
	f.controlOperation(t, first, 200)
	if cmd = f.receive(t, "", "ci.takeover"); cmd.ID == old || cmd.ID == id {
		t.Fatal("expected a new task after removal")
	}
	fail(cmd, "ci_busy")
	f.waitTask(t, cmd.ID, "failed")
	f.takeoverTask(t, cmd.ID, true)
}

func TestControlTakeoverDisplayName(t *testing.T) {
	f := newResultFixture(t)
	secret := rand.Text()
	source := f.takeoverSource(t, secret)
	r := f.takeoverRequest(source, "external-a")
	input := r["input"].(record)
	for _, bad := range []any{"", 1, nil, true, "bad\nname", "../bad", "-name", "two words", strings.Repeat("x", 65), "prefix_" + secret, "ghp_" + rand.Text()} {
		input["runner_name"] = bad
		if out := f.controlOperation(t, r, 400); out["error"] != "invalid_request" || bytes.Contains(asRaw(out), []byte(secret)) {
			t.Fatal("unexpected validation response")
		}
	}
	input["runner_name"] = strings.Repeat("x", 64)
	input["id"] = secret
	f.controlOperation(t, r, 400)
	input["id"] = "external-a"
	r["takeover"] = false
	input["takeover"] = true
	f.controlOperation(t, r, 200)
	r["request_id"] = newTraceID()
	input["id"] = "external-b"
	f.controlOperation(t, r, 200)
	for _, op := range []string{"tasks", "audit"} {
		out := f.controlOperation(t, record{"op": op}, 200)
		if bytes.Contains(asRaw(out), []byte(secret)) || op == "tasks" && len(out["items"].([]any)) != 2 {
			t.Fatal("unexpected public records")
		}
	}
	raw, err := os.ReadFile(filepath.Join(f.p.opts.Dir, "control.sqlite3"))
	if err != nil || bytes.Contains(raw, []byte(secret)) {
		t.Fatal("expected sealed source and task payloads")
	}
}

func TestControlTakeoverErrorRecovery(t *testing.T) {
	f := newResultFixture(t)
	f.connectV2(t)
	ref := f.takeoverSource(t, rand.Text())
	req := f.takeoverRequest(ref, "external-test")
	id := f.controlOperation(t, req, 200)["items"].([]any)[0].(map[string]any)["id"].(string)
	retry := record{"op": "retry", "id": id}
	receiveError := func(code string, canRetry bool) {
		t.Helper()
		cmd := f.receive(t, "", "ci.takeover")
		if err := saaswire.Send(t.Context(), f.ws, saaswire.Reply{ID: cmd.ID, Error: code}); err != nil {
			t.Fatal(err)
		}
		f.waitTask(t, id, "failed")
		if f.takeoverTask(t, id, canRetry)["error"] != code {
			t.Fatalf("lost takeover error %s", code)
		}
	}
	for _, code := range []string{"ci_runner_unverified", "ci_service_unavailable", "ci_handoff_timeout"} {
		receiveError(code, true)
		f.controlOperation(t, retry, 200)
	}
	receiveError("ci_failed", false)
	f.controlOperation(t, retry, 409)

	// The source changes between dispatch and acknowledgement.
	id = f.controlOperation(t, f.takeoverRequest(ref, "external-other"), 200)["items"].([]any)[0].(map[string]any)["id"].(string)
	f.waitTask(t, id, "running")
	f.controlOperation(t, record{"op": "save", "kind": "ci", "id": ref, "revision": 1, "data": record{
		"name": "GitHub", "auth_type": "pat", "provider": "github", "base_url": "https://github.com", "secret": rand.Text(),
	}}, 200)
	receiveError("ci_busy", false)
	f.controlOperation(t, record{"op": "retry", "id": id}, 409)
}

func TestControlTakeoverConcurrentRequests(t *testing.T) {
	f := newResultFixture(t)
	refs := []string{f.takeoverSource(t, rand.Text()), f.takeoverSource(t, rand.Text())}
	const binding = "external-build"
	race := func(retryID string) string {
		t.Helper()
		const count = 12
		var wg sync.WaitGroup
		start := make(chan struct{})
		outcomes := make(chan string, count)
		for i := range count {
			req := f.takeoverRequest(refs[i%2], binding)
			if retryID != "" && i%2 == 0 {
				req = record{"op": "retry", "id": retryID, "request_id": newTraceID()}
			}
			wg.Go(func() {
				<-start
				w := f.post("/v1/control", string(asRaw(req)))
				var out struct {
					Error string
					Items []struct{ ID string }
					Item  struct{ ID string }
				}
				if json.Unmarshal(w.Body.Bytes(), &out) != nil {
					t.Error("invalid response")
				} else if w.Code == 200 && len(out.Items) == 1 {
					outcomes <- out.Items[0].ID
				} else if w.Code == 200 && out.Item.ID == retryID && retryID != "" {
					outcomes <- out.Item.ID
				} else if w.Code != 409 || (out.Error != "ci_takeover_pending" && out.Error != "task_conflict") {
					t.Errorf("unexpected conflict: HTTP %d, %s", w.Code, out.Error)
				}
			})
		}
		close(start)
		wg.Wait()
		close(outcomes)
		if len(outcomes) != 1 {
			t.Fatalf("got %d accepted requests", len(outcomes))
		}
		return <-outcomes
	}
	id := race("")
	if _, err := f.p.control.db.Exec(`UPDATE jobs SET state='failed',error='ci_busy' WHERE id=?`, id); err != nil {
		t.Fatal(err)
	}
	queued := race(id)
	var n int
	if err := f.p.control.db.QueryRow(`SELECT count(*) FROM jobs WHERE state='queued'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("got %d queued jobs, err=%v", n, err)
	}
	f.controlOperation(t, record{"op": "cancel", "id": queued}, 200)
	f.controlOperation(t, f.takeoverRequest(refs[1], binding), 200)
}

func TestControlTakeoverReceiptRollback(t *testing.T) {
	f := newResultFixture(t)
	ref := f.takeoverSource(t, rand.Text())
	r := f.takeoverRequest(ref, "external-1")
	db := f.p.control.db
	rejectReceipt := func(req record) {
		t.Helper()
		if _, err := db.Exec(`CREATE TRIGGER refuse_receipt BEFORE INSERT ON receipts BEGIN SELECT RAISE(ABORT,'receipt'); END`); err != nil {
			t.Fatal(err)
		}
		f.controlOperation(t, req, 503)
		if _, err := db.Exec("DROP TRIGGER refuse_receipt"); err != nil {
			t.Fatal(err)
		}
	}
	rejectReceipt(r)
	var n int
	if err := db.QueryRow(`SELECT (SELECT count(*) FROM jobs)+(SELECT count(*) FROM events WHERE action='ci.takeover')`).Scan(&n); err != nil || n != 0 {
		t.Fatal("failed receipt left jobs or events")
	}
	id := f.controlOperation(t, r, 200)["items"].([]any)[0].(map[string]any)["id"].(string)
	if _, err := db.Exec(`UPDATE jobs SET state='failed',error='ci_busy' WHERE id=?`, id); err != nil {
		t.Fatal(err)
	}
	retry := record{"op": "retry", "id": id, "request_id": newTraceID()}
	rejectReceipt(retry)
	f.takeoverTask(t, id, true)
	if err := db.QueryRow(`SELECT (SELECT count(*) FROM jobs WHERE attempt_id IS NOT NULL)+(SELECT count(*) FROM events WHERE action='retry')`).Scan(&n); err != nil || n != 0 {
		t.Fatal("failed retry persisted an attempt or audit entry")
	}
	f.controlOperation(t, retry, 200)
}

func TestControlTakeoverReleaseDuringReadback(t *testing.T) {
	f := newResultFixture(t)
	f.connectV2(t)
	ref := f.takeoverSource(t, rand.Text())
	const binding = "external-release"
	r := f.takeoverRequest(ref, binding)
	id := f.controlOperation(t, r, 200)["items"].([]any)[0].(map[string]any)["id"].(string)
	f.replyV2(t, f.receive(t, id, "ci.takeover"), record{"ok": true})
	f.replyV2(t, f.receive(t, "", "ci.list"), record{"runners": []record{}})
	f.recheckTask(t, id)
	verify := f.receive(t, "", "ci.list")
	remove := func(status int) {
		t.Helper()
		done := f.submit(t.Context(), f.body(newTraceID(), "ci.remove", string(asRaw(record{"id": binding}))))
		f.replyV2(t, f.receive(t, "", "ci.remove"), record{"ok": true})
		if w := <-done; w.Code != status {
			t.Fatalf("remove: HTTP %d", w.Code)
		}
	}
	db := f.p.control.db
	if _, err := db.Exec(`CREATE TRIGGER refuse_release BEFORE UPDATE OF released ON jobs BEGIN SELECT RAISE(ABORT,'release'); END`); err != nil {
		t.Fatal(err)
	}
	remove(409)
	r["request_id"] = newTraceID()
	if code := f.controlOperation(t, r, 409)["error"]; code != "ci_takeover_pending" {
		t.Fatal("failed release allowed another takeover")
	}
	if _, err := db.Exec("DROP TRIGGER refuse_release"); err != nil {
		t.Fatal(err)
	}
	remove(200)
	f.controlOperation(t, r, 200)
	f.replyV2(t, verify, record{"runners": []record{{
		"id": binding, "source_id": ref, "managed": true, "adopted": true, "status": "online",
	}}})
	next := f.receive(t, "", "ci.takeover")
	if next.ID == id || f.takeoverTask(t, id, false)["state"] != "cancelled" {
		t.Fatal("late readback restored a released task")
	}
	if err := saaswire.Send(t.Context(), f.ws, saaswire.Reply{ID: next.ID, Error: "ci_busy"}); err != nil {
		t.Fatal(err)
	}
	f.waitTask(t, next.ID, "failed")
	f.takeoverTask(t, next.ID, true)
}

func TestControlTakeoverMigration(t *testing.T) {
	t.Setenv("XMESH_CONTROL_KEY_FILE", "")
	dir := t.TempDir()
	c, err := openControl(dir)
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.db.Exec(`ALTER TABLE jobs DROP COLUMN runner_name;
		ALTER TABLE jobs DROP COLUMN released;
		ALTER TABLE jobs DROP COLUMN attempt_id;
		INSERT INTO jobs(tenant,device,generation,id,ref,rev,kind,name,action,state,error,payload,binding,updated) VALUES
		('a','d',1,'old','one',1,'ci','CI','ci.takeover','failed','ci_busy',x'01','r',''),
		('a','d',1,'first','one',1,'ci','CI','ci.takeover','queued','',x'01','r',''),
		('a','d',1,'second','two',1,'ci','CI','ci.takeover','queued','',x'01','r',''),
		('a','d',1,'interrupted','one',1,'ci','CI','ci.takeover','running','',x'01','s',''),
		('a','d',1,'third','two',1,'ci','CI','ci.takeover','queued','',x'01','s',''),
		('a','d',2,'renewed','two',1,'ci','CI','ci.takeover','queued','',x'01','s',''),
		('b','d',1,'other','two',1,'ci','CI','ci.takeover','queued','',x'01','s',''),
		('a','e',1,'another','two',1,'ci','CI','ci.takeover','queued','',x'01','s','')`)
	c.db.Close()
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		c, err = openControl(dir)
		if err != nil {
			t.Fatal(err)
		}
		for id, want := range map[string]string{"old": "failed", "first": "cancelled", "second": "queued", "interrupted": "unknown",
			"third": "cancelled", "renewed": "queued", "other": "queued", "another": "queued"} {
			var state string
			var cleared bool
			err := c.db.QueryRow("SELECT state,payload IS NULL FROM jobs WHERE id=?", id).Scan(&state, &cleared)
			if err != nil || state != want || cleared != (want == "cancelled") {
				t.Fatalf("job %s: state=%s cleared=%t err=%v", id, state, cleared, err)
			}
		}
		if _, err := c.db.Exec(`UPDATE jobs SET runner_name='other-scope' WHERE id IN ('other','another','renewed')`); err != nil {
			t.Fatal(err)
		}
		out, code := c.execute(t.Context(), &tenant{id: "a"}, controlRequest{Op: "tasks", ID: "interrupted"})
		if code != "" || out["items"].([]record)[0]["runner_name"] != nil || out["items"].([]record)[0]["binding"] != "s" {
			t.Fatal("display name crossed a device, generation or tenant")
		}
		if _, code := c.execute(t.Context(), &tenant{id: "a"}, controlRequest{Op: "retry", ID: "old"}); code != "task_conflict" {
			t.Fatal("superseded legacy task was retried")
		}
		c.db.Close()
	}
}
