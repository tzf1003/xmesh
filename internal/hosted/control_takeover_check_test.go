package hosted

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/tzf1003/xmesh/internal/saaswire"
)

// conformance: CON-SAAS-03
func TestControlTakeoverCheck(t *testing.T) {
	f := newResultFixture(t)
	f.connectV2(t)
	secret := rand.Text()
	source := f.takeoverSource(t, secret)
	const id = "external-bound-slot"
	r := record{"op": "takeover_check", "kind": "ci", "id": source, "revision": 1, "devices": []string{f.device.ID}}
	for _, bad := range []record{nil, {}, {"id": id, "source": nil}, {"id": id, "target": "other/repo"}, {"id": id, "mode": "host"}, {"id": "bad/id"}} {
		r["input"] = bad
		f.controlOperation(t, r, 400)
	}
	r["input"] = record{"id": id}
	r["revision"] = 2
	f.controlOperation(t, r, 409)
	r["revision"] = 1
	for _, meta := range []record{{"disabled": true}, {"expires_at": "2020-01-02T00:00:00Z"}} {
		meta["provider"], meta["auth_type"], meta["base_url"] = "github", "pat", "https://github.com"
		meta["secret"], meta["name"] = rand.Text(), "inactive"
		saved := f.controlOperation(t, record{"op": "save", "kind": "ci", "data": meta}, 200)
		r["id"] = saved["item"].(map[string]any)["id"]
		if code := f.controlOperation(t, r, 409)["error"]; code != "source_unavailable" {
			t.Fatal(code)
		}
	}
	r["id"] = source
	r["devices"] = []string{f.device.ID, f.device.ID}
	f.controlOperation(t, r, 400)
	r["devices"] = []string{f.device.ID}
	for _, tc := range []struct {
		code   string
		result record
		want   int
		reason string
	}{
		{"", record{"ok": true}, 200, ""},
		{"ci_source_forbidden", nil, 409, "ci_source_forbidden"},
		{"ci_registration_missing", nil, 409, "ci_registration_missing"},
		{"", record{"ok": true, "extra": secret}, 409, "ci_failed"},
		{"", record{"ok": false}, 409, "ci_failed"},
		{"", record{"ok": true, "extra": "unexpected"}, 409, "ci_failed"},
	} {
		body := string(asRaw(r))
		done := make(chan *httptest.ResponseRecorder, 1)
		go func() { done <- f.post("/v1/control", body) }()
		cmd := f.receive(t, "", "ci.takeover_check")
		client, ok := cmd.Parse().(saaswire.CIRequest)
		if !ok || client.ID != id || client.Source.ID != source || client.Source.Secret != secret || client.Source.Revision != 1 || !internalAction(cmd) {
			t.Fatal("incorrect device or source routing")
		}
		if tc.code != "" {
			if err := saaswire.Send(t.Context(), f.ws, saaswire.Reply{ID: cmd.ID, Error: tc.code}); err != nil {
				t.Fatal(err)
			}
		} else {
			f.replyV2(t, cmd, tc.result)
		}
		select {
		case w := <-done:
			var resp struct {
				Item  struct{ OK bool }
				Error string
			}
			if w.Code != tc.want || bytes.Contains(w.Body.Bytes(), []byte(secret)) || json.Unmarshal(w.Body.Bytes(), &resp) != nil || resp.Error != tc.reason || resp.Item.OK != (tc.want == 200) {
				t.Fatalf("preview response: HTTP %d, error %q, ok %t", w.Code, resp.Error, resp.Item.OK)
			}
		case <-time.After(4 * time.Second):
			t.Fatal("preview timed out")
		}
		var auditError string
		if err := f.p.control.db.QueryRow("SELECT error FROM events WHERE id=? AND action='ci.takeover_check'", cmd.ID).Scan(&auditError); err != nil || auditError != tc.reason {
			t.Fatalf("preview audit mismatch, got %q: %v", auditError, err)
		}
	}
	if rows := f.controlOperation(t, record{"op": "tasks"}, 200)["items"].([]any); len(rows) > 0 {
		t.Fatal("preview created a job")
	}
}

func TestTakeoverFailureReselectsSource(t *testing.T) {
	f := newResultFixture(t)
	f.connectV2(t)
	a, b := f.takeoverSource(t, rand.Text()), f.takeoverSource(t, rand.Text())
	for n, s := range []string{a, b} {
		job := f.controlOperation(t, f.takeoverRequest(s, "external-slot"), 200)["items"].([]any)[0].(map[string]any)
		id := job["id"].(string)
		cmd := f.receive(t, id, "ci.takeover")
		reason := []string{"ci_source_forbidden", "ci_provider_limited"}[n]
		reply := saaswire.Reply{ID: cmd.ID, Error: reason}.WithTakeoverDiagnostic()
		if err := saaswire.Send(t.Context(), f.ws, reply); err != nil {
			t.Fatal(err)
		}
		f.waitTask(t, id, "failed")
		task := f.takeoverTask(t, id, n == 1)
		if task["error"] != reason {
			t.Fatal("lost reason", task["error"])
		}
		if n == 0 {
			f.controlOperation(t, record{"op": "retry", "id": id, "request_id": newTraceID()}, 409)
		}
	}
}
