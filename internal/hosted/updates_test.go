package hosted

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/tzf1003/xmesh/internal/saaswire"
)

const previousAgent = "v0.1.0-saas.9"
const releasedAgent = "v0.1.0-saas.10"

func updateReq(devices ...string) record {
	return record{"op": "deploy", "kind": "update", "id": releasedAgent, "request_id": newTraceID(), "devices": devices, "input": record{"include_offline": false}}
}

func updateFixture(t *testing.T) *resultFixture {
	f := newResultFixture(t)
	f.p.control.release = releasedAgent
	f.connectV2(t)
	return f
}

func (f *resultFixture) updateState(t *testing.T, id, phase string) map[string]any {
	t.Helper()
	var item map[string]any
	for range 300 {
		rows := f.controlOperation(t, record{"op": "updates", "id": id}, 200)["items"].([]any)
		if len(rows) == 1 {
			item = rows[0].(map[string]any)
			if item["phase"] == phase {
				return item
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("wanted %s, got %v", phase, item)
	return nil
}

func (f *resultFixture) updateStatus(t *testing.T, version, started, attempt, state string, guarded bool) {
	t.Helper()
	cmd := f.receive(t, "", "status")
	reply := record{"version": version, "device_id": f.device.ID, "started_at": started}
	if guarded {
		reply["capabilities"] = []string{"update.v2"}
	}
	if attempt != "" {
		reply["update_outcome"] = record{"attempt": attempt, "state": state}
	}
	f.replyV2(t, cmd, reply)
}

func (f *resultFixture) pollUpdate(t *testing.T, id string) {
	t.Helper()
	f.waitTask(t, id, "unknown")
	f.controlOperation(t, record{"op": "retry", "id": id, "request_id": newTraceID()}, 409)
	if _, err := f.p.control.db.Exec("UPDATE jobs SET check_after=0 WHERE id=?", id); err != nil {
		t.Fatal(err)
	}
	f.p.control.notify()
}

func TestCloudUpdateGuardAndRetry(t *testing.T) {
	f := updateFixture(t)
	req := updateReq(f.device.ID)
	a := f.controlOperation(t, req, 200)
	if string(asRaw(a)) != string(asRaw(f.controlOperation(t, req, 200))) {
		t.Fatal("duplicate command")
	}
	id := a["items"].([]any)[0].(map[string]any)["id"].(string)
	f.controlOperation(t, updateReq(f.device.ID), 409)
	for _, outcome := range []string{"rolled_back", "healthy"} {
		f.updateStatus(t, previousAgent, "first", "", "", true)
		cmd := f.receive(t, "", "update.apply")
		if cmd.Parse() != (saaswire.UpdateInput{Version: releasedAgent}) || (cmd.ID == id) != (outcome == "rolled_back") {
			t.Fatal("target or retry id")
		}
		if err := saaswire.Send(t.Context(), f.ws, saaswire.Reply{ID: cmd.ID, Delta: `{"phase":"downloading","percent":47}`}); err != nil {
			t.Fatal(err)
		}
		if f.updateState(t, id, "downloading")["percent"] != float64(47) {
			t.Fatal("progress missing")
		}
		f.replyV2(t, cmd, record{"verified": true, "current": previousAgent, "latest": releasedAgent, "restarting": true})
		f.receive(t, cmd.ID, "control.received")
		f.pollUpdate(t, id)
		f.updateStatus(t, releasedAgent, "first", cmd.ID, "healthy", true)
		f.pollUpdate(t, id)
		f.updateStatus(t, releasedAgent, "second", "old-attempt", "healthy", true)
		f.pollUpdate(t, id)
		actual := releasedAgent
		if outcome == "rolled_back" {
			actual = previousAgent
		}
		f.updateStatus(t, actual, "second", cmd.ID, outcome, true)
		if outcome == "rolled_back" {
			row := f.updateState(t, id, "rolled_back")
			if row["state"] != "failed" || row["error"] != "update_rolled_back" {
				t.Fatal(row)
			}
			f.controlOperation(t, record{"op": "retry", "kind": "update", "id": id, "request_id": newTraceID()}, 200)
		}
	}
	f.waitTask(t, id, "succeeded")
	audit := f.controlOperation(t, record{"op": "audit", "id": id}, 200)
	if len(audit["items"].([]any)) < 4 {
		t.Fatal("incomplete history")
	}
}

func TestUpdateProtectsWorkspaceAndLegacyTarget(t *testing.T) {
	f := updateFixture(t)
	use := f.tenant.maintenance.enter(f.device.ID, false)
	if use == nil || f.tenant.maintenance.enter(f.device.ID, true) != nil {
		t.Fatal("lease")
	}
	a := f.controlOperation(t, updateReq(f.device.ID), 200)
	id := a["items"].([]any)[0].(map[string]any)["id"].(string)
	f.updateState(t, id, "workspace_busy")
	use()
	if _, err := f.p.control.db.Exec("UPDATE jobs SET check_after=0"); err != nil {
		t.Fatal(err)
	}
	f.p.control.notify()
	f.updateStatus(t, previousAgent, "first", "", "", false)
	f.replyV2(t, f.receive(t, "", "update.check"), record{"verified": true, "current": previousAgent, "latest": "v0.1.0-saas.11"})
	if f.updateState(t, id, "failed")["error"] != "release_changed" {
		t.Fatal("legacy target drift")
	}
}

func TestUpdateLegacyReadbackAfterLostReply(t *testing.T) {
	f := updateFixture(t)
	a := f.controlOperation(t, updateReq(f.device.ID), 200)
	id := a["items"].([]any)[0].(map[string]any)["id"].(string)
	f.updateStatus(t, previousAgent, "first", "", "", false)
	f.replyV2(t, f.receive(t, "", "update.check"), record{"verified": true, "current": previousAgent, "latest": releasedAgent})
	cmd := f.receive(t, id, "update.apply")
	if string(cmd.Input) != "{}" {
		t.Fatal("v1 apply shape")
	}
	f.ws.CloseNow()
	f.waitTask(t, id, "unknown")
	f.connectV2(t)
	f.pollUpdate(t, id)
	f.updateStatus(t, releasedAgent, "second", "", "", false)
	f.waitTask(t, id, "succeeded")
}

func TestUpdateOwnerScopeAndOfflineCancellation(t *testing.T) {
	f := updateFixture(t)
	req := updateReq(f.device.ID)
	req["id"] = "latest"
	f.controlOperation(t, req, 409)
	req = updateReq(f.device.ID)
	req["input"] = record{"url": "https://unrelated.invalid"}
	f.controlOperation(t, req, 400)
	f.controlOperation(t, updateReq(f.device.ID, f.device.ID), 400)
	f.controlOperation(t, updateReq(f.device.ID, "unbound"), 409)
	_, other := connectAccount(t, f.p, "unrelated@example.test")
	if res := connectPost(f.p, "/v1/control", string(asRaw(updateReq(f.device.ID))), other, f.p.opts.Issuer); res.Code != 409 {
		t.Fatal(res.Code)
	}
	f.ws.CloseNow()
	for range 200 {
		f.tenant.enrollment.Lock()
		offline := f.tenant.agents[f.device.ID] == nil
		f.tenant.enrollment.Unlock()
		if offline {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	req = updateReq(f.device.ID)
	f.controlOperation(t, req, 409)
	req["input"] = record{"include_offline": true}
	a := f.controlOperation(t, req, 200)
	id := a["items"].([]any)[0].(map[string]any)["id"].(string)
	f.updateState(t, id, "offline")
	f.controlOperation(t, record{"op": "cancel", "kind": "update", "id": id}, 200)
	f.updateState(t, id, "cancelled")
	if r := connectPost(f.p, "/v1/control", `{"op":"updates"}`, other, f.p.opts.Issuer); strings.Contains(r.Body.String(), id) {
		t.Fatal("tenant isolation")
	}
}

func TestUpdateCanaryPauseAndRecovery(t *testing.T) {
	c, err := openControl(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer c.db.Close()
	c.release = releasedAgent
	tx, _ := c.db.Begin()
	r := controlRequest{Op: "deploy", Kind: "update", ID: releasedAgent, RequestID: newTraceID(), Devices: []string{"a", "b", "c", "d"}, Input: json.RawMessage(`{"include_offline":true}`)}
	rows, code := c.queueUpdates(tx, "tenant", r, map[string]uint64{"a": 1, "b": 1, "c": 1, "d": 1}, nil)
	if code != "" || tx.Commit() != nil {
		t.Fatal(code)
	}
	claim := func(i int, want bool) updateAttempt {
		t.Helper()
		item := rows[i]
		u, ok := c.claimUpdate(controlJob{tenant: "tenant", id: item["id"].(string), ref: item["ref"].(string), action: "update.apply", kind: "update", device: r.Devices[i]})
		if ok != want {
			t.Fatalf("claim %d wanted %v", i, want)
		}
		return u
	}
	first := claim(0, true)
	claim(1, false)
	c.endUpdate(first, "succeeded", "completed", "")
	second, third := claim(1, true), claim(2, true)
	claim(3, false)
	c.endUpdate(second, "failed", "failed", "update_failed")
	c.endUpdate(third, "succeeded", "completed", "")
	claim(3, false)
	tx, _ = c.db.BeginTx(context.Background(), nil)
	if code = c.changeUpdate(tx, "tenant", controlRequest{Op: "retry", ID: second.id, RequestID: newTraceID()}); code != "" || tx.Commit() != nil {
		t.Fatal(code)
	}
	retry := claim(1, true)
	if retry.cmd == second.cmd {
		t.Fatal("stale attempt")
	}
	claim(3, false)
	c.endUpdate(retry, "succeeded", "completed", "")
	claim(3, true)
}

func TestUpdateResumesChecksWithoutReplayingInstall(t *testing.T) {
	dir := t.TempDir()
	c, err := openControl(dir)
	if err != nil {
		t.Fatal(err)
	}
	c.release = releasedAgent
	tx, err := c.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	r := controlRequest{Op: "deploy", Kind: "update", ID: releasedAgent, RequestID: newTraceID(), Devices: []string{"a", "b", "c"}, Input: asRaw(record{"include_offline": true})}
	items, code := c.queueUpdates(tx, "owner", r, map[string]uint64{"a": 1, "b": 1, "c": 1}, nil)
	if code != "" || tx.Commit() != nil {
		t.Fatal(code)
	}
	if _, err = c.db.Exec(`UPDATE jobs SET state='running',phase=CASE device WHEN 'a' THEN 'checking' ELSE 'installing' END,
       verify_until=unixepoch()+300 WHERE device!='c'`); err != nil {
		t.Fatal(err)
	}
	if err = c.db.Close(); err != nil {
		t.Fatal(err)
	}
	c, err = openControl(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer c.db.Close()
	for i, want := range []string{"queued", "unknown", "queued"} {
		var got string
		if e := c.db.QueryRow("SELECT state FROM jobs WHERE id=?", items[i]["id"]).Scan(&got); e != nil || got != want {
			t.Fatal(i, got, e)
		}
	}
	if _, err = c.db.Exec(`UPDATE jobs SET verify_until=unixepoch()-1 WHERE device='b'`); err != nil {
		t.Fatal(err)
	}
	c.expireUpdates()
	var paused int
	if err = c.db.QueryRow(`SELECT COUNT(*) FROM jobs WHERE phase='paused'`).Scan(&paused); err != nil || paused != 2 {
		t.Fatal(err, paused)
	}
	if _, err = c.db.Exec("UPDATE jobs SET created=unixepoch()-86401 WHERE device='c'"); err != nil {
		t.Fatal(err)
	}
	c.expireUpdates()
	var phase string
	if err = c.db.QueryRow("SELECT phase FROM jobs WHERE device='c'").Scan(&phase); err != nil || phase != "expired" {
		t.Fatal(err, phase)
	}
}

func TestUpdateProgressRejectsArbitraryDeviceText(t *testing.T) {
	c, err := openControl(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer c.db.Close()
	emit := c.progressSink(updateAttempt{guarded: true})
	if emit(`{"phase":"downloading","percent":37}`) != nil {
		t.Fatal("first progress")
	}
	for _, bad := range []string{`{"phase":"downloading","percent":2}`, `{"phase":"downloading","percent":101}`, `{"phase":"completed","percent":100}`, `{"phase":"downloading","percent":58,"other":"text"}`} {
		if emit(bad) == nil {
			t.Fatal("unexpected progress")
		}
	}
}
