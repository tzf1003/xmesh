package hosted

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/tzf1003/xmesh/internal/saaswire"
)

func (f *resultFixture) roster(t *testing.T) []ciProjectView {
	t.Helper()
	var out struct{ Items []ciProjectView }
	if err := json.Unmarshal(asRaw(f.controlOperation(t, record{"op": "projects", "kind": "ci"}, 200)), &out); err != nil {
		t.Fatal(err)
	}
	return out.Items
}

func (f *resultFixture) overviewAlerts(t *testing.T) int {
	t.Helper()
	r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, f.p.opts.Issuer+"/v1/overview", nil)
	r.AddCookie(f.owner)
	w := httptest.NewRecorder()
	f.p.ServeHTTP(w, r)
	var out struct {
		Alerts *int `json:"ci_alerts"`
	}
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &out) != nil || out.Alerts == nil {
		t.Fatal("overview", w.Code)
	}
	return *out.Alerts
}

// receiveAction skips background runner reads until the wanted command arrives.
func (f *resultFixture) receiveAction(t *testing.T, action string) saaswire.Command {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	for {
		_, data, err := f.ws.Read(ctx)
		var cmd saaswire.Command
		if err != nil || !saaswire.Decode(data, &cmd) || cmd.Action != action && cmd.Action != "ci.status" {
			t.Fatal("unexpected device command", cmd.Action, err)
		}
		if cmd.Action == action {
			return cmd
		}
	}
}

func wantMember(t *testing.T, projects []ciProjectView, state string, alert bool) ciMember {
	t.Helper()
	if len(projects) != 1 || len(projects[0].Devices) != 1 || projects[0].Devices[0].State != state || projects[0].Alert != alert {
		t.Fatalf("want one %s member with alert=%v, got %+v", state, alert, projects)
	}
	return projects[0].Devices[0]
}

func runnerReport(id, target, status string) []byte {
	return asRaw(record{"runners": []record{{"id": id, "name": "build-" + id, "managed": true, "provider": "github",
		"base_url": "https://github.com", "scope": "repo", "target": target, "status": status, "source_id": "source"}}})
}

// The device of this fixture has no live link, so the platform sees it offline.
func TestCIRosterKeepsExpectedDevices(t *testing.T) {
	f := newResultFixture(t)
	f.connectV2(t)
	in := record{"provider": "gitlab", "base_url": "https://gitlab.example.test", "auth_type": "api_token", "name": "build", "secret": rand.Text()}
	ref := f.controlOperation(t, record{"op": "save", "kind": "ci", "data": in}, 200)["item"].(map[string]any)["id"]
	deploy := record{"op": "deploy", "kind": "ci", "id": ref, "revision": 1, "input": record{"name": "worker", "target": "17", "scope": "project", "mode": "isolated"}, "devices": []string{f.device.ID}, "request_id": newTraceID()}
	id := f.controlOperation(t, deploy, 200)["items"].([]any)[0].(map[string]any)["id"].(string)
	cmd := f.receive(t, id, "ci.install")

	// The queued installation is expected before the device reports anything.
	projects := f.roster(t)
	wantMember(t, projects, "pending", false)
	if p := projects[0]; p.Provider != "gitlab" || p.Target != "17" || p.Source != ref || p.Total != 1 || p.OK != 0 {
		t.Fatalf("unexpected project %+v", p)
	}
	if n := f.overviewAlerts(t); n != 0 {
		t.Fatal("pending installation alerted", n)
	}

	f.replyV2(t, cmd, record{"ok": true})
	f.replyV2(t, f.receiveAction(t, "ci.list"), record{"runners": []record{{"id": id, "name": "worker", "source_id": ref, "managed": true,
		"provider": "gitlab", "base_url": "https://gitlab.example.test", "scope": "project", "target": "17", "status": "online"}}})
	f.waitTask(t, id, "succeeded")
	m := wantMember(t, f.roster(t), "offline", true)
	if len(m.Runners) != 1 || m.Runners[0].ID != id || m.Seen == "" {
		t.Fatalf("unexpected member %+v", m)
	}
	if n := f.overviewAlerts(t); n != 1 {
		t.Fatal("offline device did not alert", n)
	}

	// Unbinding the instance through the console ends the expectation.
	rid := newTraceID()
	done := f.submit(t.Context(), f.body(rid, "ci.remove", string(asRaw(record{"id": id}))))
	// The overview above may also have asked for a fresh report.
	remove := f.receiveAction(t, "ci.remove")
	f.replyV2(t, remove, record{"runners": []record{}})
	if w := <-done; w.Code != 200 {
		t.Fatal(w.Code)
	}
	if projects := f.roster(t); len(projects) != 0 {
		t.Fatalf("removed instance still expected %+v", projects)
	}
}

func TestCIRosterRemovedDeviceAndCancelledTask(t *testing.T) {
	f := newResultFixture(t)
	f.ws.CloseNow()
	in := record{"provider": "gitlab", "base_url": "https://gitlab.example.test", "auth_type": "api_token", "name": "build", "secret": rand.Text()}
	ref := f.controlOperation(t, record{"op": "save", "kind": "ci", "data": in}, 200)["item"].(map[string]any)["id"]
	deploy := record{"op": "deploy", "kind": "ci", "id": ref, "revision": 1, "input": record{"name": "worker", "target": "17", "scope": "project", "mode": "isolated"}, "devices": []string{f.device.ID}, "request_id": newTraceID()}
	id := f.controlOperation(t, deploy, 200)["items"].([]any)[0].(map[string]any)["id"].(string)
	wantMember(t, f.roster(t), "pending", false)
	f.controlOperation(t, record{"op": "cancel", "id": id}, 200)
	if projects := f.roster(t); len(projects) != 0 {
		t.Fatalf("cancelled installation still expected %+v", projects)
	}

	f.p.control.observeCI(f.tenant.id, f.device.ID, "laptop", runnerReport("one", "owner/project", "idle"))
	if w := f.post("/v1/revoke", string(asRaw(record{"device_id": f.device.ID}))); w.Code != 200 {
		t.Fatal("revoke", w.Code)
	}
	projects := f.roster(t)
	if m := wantMember(t, projects, "removed", true); m.Name != "laptop" {
		t.Fatalf("removed device lost its name %+v", m)
	}
	forget := record{"op": "forget", "kind": "ci", "devices": []string{f.device.ID}, "data": projects[0].ciProject}
	f.controlOperation(t, forget, 200)
	if projects := f.roster(t); len(projects) != 0 {
		t.Fatalf("forgotten device still listed %+v", projects)
	}
	if got := f.controlOperation(t, forget, 409)["error"]; got != "not_found" {
		t.Fatal(got)
	}
	f.controlOperation(t, record{"op": "forget", "kind": "ci", "data": record{}}, 400)
	f.controlOperation(t, record{"op": "projects", "kind": "pi"}, 400)
}

func TestCIRosterOnlineDevice(t *testing.T) {
	f, opt := newControlAgent(t)
	tenant, err := f.p.getTenant(opt.Binding.TenantID)
	if err != nil {
		t.Fatal(err)
	}
	f.tenant = tenant
	id := opt.Binding.DeviceID
	ready := func() bool {
		tenant.enrollment.Lock()
		defer tenant.enrollment.Unlock()
		ch := tenant.agents[id]
		return ch != nil && ch.mux != nil && tenant.links.Activity(id).State == "online"
	}
	for deadline := time.Now().Add(10 * time.Second); !ready(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("device did not come online")
		}
	}
	observe := func(report []byte) { f.p.control.observeCI(tenant.id, id, "laptop", report) }

	observe(runnerReport("one", "Owner/Project", "idle"))
	wantMember(t, f.roster(t), "ok", false)
	// Repository names differ only in case.
	observe(runnerReport("one", "owner/project", "failed"))
	wantMember(t, f.roster(t), "unhealthy", true)
	// Replies without a runner list say nothing about the instances.
	observe([]byte(`{"ok":true}`))
	wantMember(t, f.roster(t), "unhealthy", true)
	observe([]byte(`{"runners":[]}`))
	wantMember(t, f.roster(t), "missing", true)
	observe(runnerReport("one", "owner/project", "online"))
	wantMember(t, f.roster(t), "ok", false)

	// Opening the console asks the device again. This Agent has no instances.
	f.overviewAlerts(t)
	for deadline := time.Now().Add(10 * time.Second); f.roster(t)[0].Devices[0].State != "missing"; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("background read did not update the roster")
		}
	}
	if n := f.overviewAlerts(t); n != 1 {
		t.Fatal(n)
	}
}

// A lost acknowledgement leaves the task unknown for as long as readback does
// not find the runner. That must not pass as an installation still under way.
func TestCIRosterAlertsOnUnconfirmedInstallation(t *testing.T) {
	f := newResultFixture(t)
	f.connectV2(t)
	in := record{"provider": "gitlab", "base_url": "https://gitlab.example.test", "auth_type": "api_token", "name": "build", "secret": rand.Text()}
	ref := f.controlOperation(t, record{"op": "save", "kind": "ci", "data": in}, 200)["item"].(map[string]any)["id"]
	deploy := record{"op": "deploy", "kind": "ci", "id": ref, "revision": 1, "input": record{"name": "worker", "target": "17", "scope": "project", "mode": "isolated"}, "devices": []string{f.device.ID}, "request_id": newTraceID()}
	id := f.controlOperation(t, deploy, 200)["items"].([]any)[0].(map[string]any)["id"].(string)
	cmd := f.receive(t, id, "ci.install")
	if err := saaswire.Send(t.Context(), f.ws, saaswire.Reply{ID: cmd.ID, Error: "agent_unavailable"}); err != nil {
		t.Fatal(err)
	}
	f.waitTask(t, id, "unknown")
	wantMember(t, f.roster(t), "unconfirmed", true)
	// A readback without the instance leaves the question open.
	f.p.control.observeCI(f.tenant.id, f.device.ID, "laptop", []byte(`{"runners":[]}`))
	wantMember(t, f.roster(t), "unconfirmed", true)
}

// Cancelling a replacement installation leaves the membership it was meant to repair.
func TestCIRosterCancelledReplacementKeepsMember(t *testing.T) {
	f := newResultFixture(t)
	f.ws.CloseNow()
	in := record{"provider": "gitlab", "base_url": "https://gitlab.example.test", "auth_type": "api_token", "name": "build", "secret": rand.Text()}
	ref := f.controlOperation(t, record{"op": "save", "kind": "ci", "data": in}, 200)["item"].(map[string]any)["id"]
	f.p.control.observeCI(f.tenant.id, f.device.ID, "laptop", asRaw(record{"runners": []record{{"id": "one", "managed": true,
		"provider": "gitlab", "base_url": "https://gitlab.example.test", "scope": "project", "target": "17", "status": "online"}}}))
	f.p.control.observeCI(f.tenant.id, f.device.ID, "laptop", []byte(`{"runners":[]}`))
	deploy := record{"op": "deploy", "kind": "ci", "id": ref, "revision": 1, "input": record{"name": "worker", "target": "17", "scope": "project", "mode": "isolated"}, "devices": []string{f.device.ID}, "request_id": newTraceID()}
	id := f.controlOperation(t, deploy, 200)["items"].([]any)[0].(map[string]any)["id"].(string)
	// A device that was already a member is still offline while the task waits.
	wantMember(t, f.roster(t), "offline", true)
	f.controlOperation(t, record{"op": "cancel", "id": id}, 200)
	if m := wantMember(t, f.roster(t), "offline", true); m.Seen == "" {
		t.Fatalf("lost the earlier report %+v", m)
	}
}

// Cancelling one of several queued installations leaves the others expected.
func TestCIRosterTracksEveryQueuedInstallation(t *testing.T) {
	f := newResultFixture(t)
	f.ws.CloseNow()
	in := record{"provider": "gitlab", "base_url": "https://gitlab.example.test", "auth_type": "api_token", "name": "build", "secret": rand.Text()}
	ref := f.controlOperation(t, record{"op": "save", "kind": "ci", "data": in}, 200)["item"].(map[string]any)["id"]
	var ids []string
	for _, name := range []string{"first", "second"} {
		deploy := record{"op": "deploy", "kind": "ci", "id": ref, "revision": 1, "input": record{"name": name, "target": "17", "scope": "project", "mode": "isolated"}, "devices": []string{f.device.ID}, "request_id": newTraceID()}
		ids = append(ids, f.controlOperation(t, deploy, 200)["items"].([]any)[0].(map[string]any)["id"].(string))
	}
	f.controlOperation(t, record{"op": "cancel", "id": ids[1]}, 200)
	wantMember(t, f.roster(t), "pending", false)
	if _, err := f.p.control.db.Exec(`UPDATE jobs SET state='failed',error='ci_failed' WHERE id=?`, ids[0]); err != nil {
		t.Fatal(err)
	}
	wantMember(t, f.roster(t), "failed", true)
}

// An Agent that answers but cannot read its runners must not keep looking healthy.
func TestDashboardRefreshesTheRunnerRoster(t *testing.T) {
	f := newResultFixture(t)
	f.connectV2(t)
	f.p.control.observeCI(f.tenant.id, f.device.ID, "laptop", runnerReport("one", "owner/project", "idle"))
	if code := f.read(t, "/v1/dashboard", f.owner, &struct{}{}); code != 200 {
		t.Fatal("dashboard", code)
	}
	f.receive(t, "", "ci.status")
}

func TestCIRosterRecordsFailedBackgroundRead(t *testing.T) {
	f := newResultFixture(t)
	f.connectV2(t)
	f.p.control.observeCI(f.tenant.id, f.device.ID, "laptop", runnerReport("one", "owner/project", "idle"))
	f.overviewAlerts(t)
	cmd := f.receive(t, "", "ci.status")
	if err := saaswire.Send(t.Context(), f.ws, saaswire.Reply{ID: cmd.ID, Error: "ci_unavailable"}); err != nil {
		t.Fatal(err)
	}
	unread := func() (n int) {
		if err := f.p.control.db.QueryRow(`SELECT COUNT(*) FROM ci_fleet WHERE provider!='' AND unread=1`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	for deadline := time.Now().Add(4 * time.Second); unread() != 1; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("failed read left the runner looking current")
		}
	}
}
