package hosted

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"sync"

	"github.com/tzf1003/xmesh/internal/saasupdate"
	"github.com/tzf1003/xmesh/internal/saaswire"
)

// Hold a shared lease over an entire console workspace. In particular, the
// gap between two terminal reads or file chunks is not a safe restart point.
type maintenanceGate struct {
	mu   sync.Mutex
	uses map[string]int
}

func (g *maintenanceGate) enter(device string, exclusive bool) func() {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.uses == nil {
		g.uses = map[string]int{}
	}
	if g.uses[device] < 0 || exclusive && g.uses[device] != 0 {
		return nil
	}
	delta := 1
	if exclusive {
		delta = -1
	}
	g.uses[device] += delta
	return func() {
		g.mu.Lock()
		defer g.mu.Unlock()
		g.uses[device] -= delta
		if g.uses[device] == 0 {
			delete(g.uses, device)
		}
	}
}

func (c *controlStore) queueUpdates(tx *sql.Tx, tenant string, r controlRequest, generations map[string]uint64, online map[string]bool) ([]record, string) {
	var opts struct {
		Offline bool `json:"include_offline"`
	}
	if r.RequestID == "" || len(r.Data) != 0 || r.Revision != 0 || !saaswire.Decode(r.Input, &opts) || r.Takeover {
		return nil, "invalid_request"
	}
	if !saasupdate.ValidVersion(c.release) || r.ID != c.release {
		return nil, "release_changed"
	}
	batch := newTraceID()
	items := []record{}
	for _, id := range r.Devices {
		if !online[id] && !opts.Offline {
			return nil, "device_offline"
		}
		j := controlJob{tenant: tenant, id: newTraceID(), device: id, generation: generations[id], kind: "update", action: "update.apply", ref: batch, rev: 1}
		payload := c.box.Seal(nil, nil, asRaw(saaswire.UpdateInput{Version: c.release}), j.aad())
		phase := "waiting"
		if !online[id] {
			phase = "offline"
		}
		now := stamp()
		res, err := tx.Exec(`INSERT INTO jobs(tenant,id,device,generation,kind,ref,rev,name,action,state,payload,updated,created,phase)
            VALUES(?,?,?,?,'update',?,1,?,'update.apply','queued',?,?,unixepoch(),?) ON CONFLICT DO NOTHING`,
			tenant, j.id, id, j.generation, batch, c.release, payload, now, phase)
		if err != nil {
			return nil, "storage_unavailable"
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return nil, "update_pending"
		}
		if controlAudit(tx, tenant, j.id, j.action, id, "queued", "") != nil {
			return nil, "storage_unavailable"
		}
		items = append(items, record{"id": j.id, "device_id": id, "kind": "update", "action": j.action, "state": "queued", "phase": phase, "name": c.release, "ref": batch, "updated_at": now})
	}
	return items, ""
}

func (c *controlStore) changeUpdate(tx *sql.Tx, tenant string, r controlRequest) string {
	var device, target string
	if err := tx.QueryRow("SELECT device,name FROM jobs WHERE tenant=? AND id=? AND kind='update'", tenant, r.ID).Scan(&device, &target); err != nil {
		return "task_conflict"
	}
	state := "cancelled"
	var res sql.Result
	var err error
	if r.Op == "retry" {
		if target != c.release {
			return "release_changed"
		}
		if r.RequestID == "" {
			return "invalid_request"
		}
		state = "queued"
		// Only retry the newest failed attempt on this binding. The next
		// dispatch verifies ownership, generation and actual installed version.
		res, err = tx.Exec(`UPDATE jobs AS j SET state='queued',phase='waiting',percent=0,error='',updated=?,created=unixepoch(),
            attempt_id=?,check_after=0,verify_until=0,guarded=0,from_start='',from_version=''
            WHERE tenant=? AND id=? AND state='failed' AND payload IS NOT NULL AND NOT EXISTS(
            SELECT 1 FROM jobs n WHERE n.tenant=j.tenant AND n.device=j.device AND n.kind='update' AND n.rowid>j.rowid)`, stamp(), newTraceID(), tenant, r.ID)
	} else {
		res, err = tx.Exec(`UPDATE jobs SET state='cancelled',phase='cancelled',payload=NULL,updated=? WHERE tenant=? AND id=? AND state='queued'`, stamp(), tenant, r.ID)
	}
	if err != nil {
		return "storage_unavailable"
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return "task_conflict"
	}
	if controlAudit(tx, tenant, r.ID, r.Op, device, state, "") != nil {
		return "storage_unavailable"
	}
	return ""
}

type updateAttempt struct {
	controlJob
	cmd, target, from, start string
	guarded                  bool
}

// A successful first reboot opens two concurrent slots in this batch.
// SQLite serializes this admission with failure, pause and retry.
func (c *controlStore) claimUpdate(j controlJob) (updateAttempt, bool) {
	u := updateAttempt{controlJob: j}
	fields := `COALESCE(attempt_id,id),name,from_version,from_start,guarded`
	var err error
	if j.verifyOnly {
		err = c.db.QueryRow(`UPDATE jobs SET check_after=unixepoch()+2 WHERE tenant=? AND id=? AND state='unknown' AND check_after<=unixepoch() RETURNING `+fields, j.tenant, j.id).Scan(&u.cmd, &u.target, &u.from, &u.start, &u.guarded)
	} else {
		err = c.db.QueryRow(`UPDATE jobs SET state='running',phase='checking',updated=?3
            WHERE tenant=?1 AND id=?2 AND state='queued' AND phase!='paused' AND check_after<=unixepoch()
            AND (SELECT COUNT(*) FROM jobs WHERE tenant=?1 AND kind='update' AND ref=?4 AND state IN ('running','unknown'))
                < 1+EXISTS(SELECT 1 FROM jobs WHERE tenant=?1 AND kind='update' AND ref=?4 AND state='succeeded')
            RETURNING `+fields, j.tenant, j.id, stamp(), j.ref).Scan(&u.cmd, &u.target, &u.from, &u.start, &u.guarded)
	}
	return u, err == nil
}

func (c *controlStore) endUpdate(u updateAttempt, state, phase, code string) {
	tx, err := c.db.Begin()
	if err != nil {
		return
	}
	defer tx.Rollback()
	res, err := tx.Exec(`UPDATE jobs SET state=?,phase=?,error=?,updated=?,check_after=0,percent=CASE WHEN ?='succeeded' THEN 100 ELSE percent END
        WHERE tenant=? AND id=? AND COALESCE(attempt_id,id)=? AND state IN ('running','unknown','queued')`, state, phase, code, stamp(), state, u.tenant, u.id, u.cmd)
	if err != nil {
		return
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return
	}
	if state == "failed" {
		if _, err = tx.Exec(`UPDATE jobs SET phase='paused',updated=? WHERE tenant=? AND kind='update' AND ref=? AND state='queued'`, stamp(), u.tenant, u.ref); err != nil {
			return
		}
	}
	if state == "succeeded" {
		// Do not resume peers until every failed or retried attempt is resolved.
		if _, err = tx.Exec(`UPDATE jobs SET phase='waiting',updated=?3,check_after=0 WHERE tenant=?1 AND ref=?2 AND kind='update' AND phase='paused'
            AND state='queued' AND NOT EXISTS(SELECT 1 FROM jobs WHERE tenant=?1 AND ref=?2 AND kind='update' AND
            (state='failed' OR (state IN ('queued','running','unknown') AND attempt_id IS NOT NULL AND phase!='paused')))`, u.tenant, u.ref, stamp()); err != nil {
			return
		}
	}
	if controlAudit(tx, u.tenant, u.id, u.action, u.device, state, code) == nil && tx.Commit() == nil {
		c.notify()
	}
}

func (c *controlStore) expireUpdates() {
	rows, err := c.db.Query(`SELECT tenant,id,device,ref,COALESCE(attempt_id,id),state FROM jobs WHERE kind='update' AND
        ((state='queued' AND created<unixepoch()-86400) OR (state='unknown' AND verify_until<unixepoch()))`)
	if err != nil {
		return
	}
	var expired []updateAttempt
	for rows.Next() {
		u := updateAttempt{}
		var state string
		if rows.Scan(&u.tenant, &u.id, &u.device, &u.ref, &u.cmd, &state) == nil {
			u.action = "update.apply"
			u.verifyOnly = state == "unknown"
			expired = append(expired, u)
		}
	}
	rows.Close()
	for _, u := range expired {
		if u.verifyOnly {
			c.endUpdate(u, "failed", "unconfirmed", "update_unconfirmed")
		} else {
			c.endUpdate(u, "failed", "expired", "expired")
		}
	}
}

type updateStatus struct {
	Device       string           `json:"device_id"`
	Version      string           `json:"version"`
	Started      string           `json:"started_at"`
	Capabilities []string         `json:"capabilities"`
	Pending      *json.RawMessage `json:"pending_config"`
	Runners      []struct {
		Status string `json:"status"`
	} `json:"runners"`
	Outcome *saasupdate.Outcome `json:"update_outcome"`
}

func (c *controlStore) confirmUpdate(u updateAttempt, s updateStatus) {
	if s.Started == u.start || u.start == "" {
		return
	}
	if u.guarded {
		if s.Outcome == nil || s.Outcome.Attempt != u.cmd || s.Outcome.State == "starting" {
			return
		}
		if s.Outcome.State == "rolled_back" && s.Version == u.from {
			c.endUpdate(u, "failed", "rolled_back", "update_rolled_back")
			return
		}
		if s.Outcome.State != "healthy" {
			return
		}
	}
	if s.Version == u.target {
		c.endUpdate(u, "succeeded", "completed", "")
	} else {
		c.endUpdate(u, "failed", "mismatch", "version_mismatch")
	}
}

func (c *controlStore) waitUpdate(u updateAttempt, phase string) {
	_, _ = c.db.Exec(`UPDATE jobs SET state='queued',phase=?1,check_after=unixepoch()+5,attempt_id=CASE WHEN ?1 IN ('agent_busy','ci_busy') THEN ?6 ELSE attempt_id END,updated=?2 WHERE tenant=?3 AND id=?4 AND state='running' AND COALESCE(attempt_id,id)=?5`, phase, stamp(), u.tenant, u.id, u.cmd, newTraceID())
}

func (c *controlStore) dispatchUpdate(ctx context.Context, t *tenant, j controlJob) {
	t.enrollment.Lock()
	active := t.currentCommandLocked(commandKey{j.device, j.generation, j.id})
	ch := t.agents[j.device]
	t.enrollment.Unlock()
	if active && (ch == nil || ch.ctx.Err() != nil || ch.mux == nil) {
		if !j.verifyOnly {
			_, _ = c.db.Exec(`UPDATE jobs SET phase='offline',updated=? WHERE tenant=? AND id=? AND state='queued' AND phase NOT IN ('offline','paused')`, stamp(), j.tenant, j.id)
		}
		return
	}
	if active {
		if !t.inPlan(j.device) || !t.admit(ctx, TenantContext{TenantID: t.id, DeviceID: j.device, TraceID: j.id}, "agent."+j.action) || !ch.reserve() {
			return
		}
		defer ch.release()
	}
	u, ok := c.claimUpdate(j)
	if !ok {
		return
	}
	fail := func(code string) { c.endUpdate(u, "failed", "failed", code) }
	if !active || ch.generation != j.generation {
		fail("unknown_device")
		return
	}
	if !j.verifyOnly {
		release := t.maintenance.enter(j.device, true)
		if release == nil {
			c.waitUpdate(u, "workspace_busy")
			return
		}
		defer release()
	}
	read := func(action string) saaswire.Reply {
		return t.exchange(ctx, j.device, ch, saaswire.Command{ID: newTraceID(), Action: action, Input: asRaw(record{})})
	}
	r := read("status")
	var s updateStatus
	if r.Error != "" || json.Unmarshal(r.Result, &s) != nil || s.Device != j.device || !saasupdate.ValidVersion(s.Version) || s.Started == "" {
		if !j.verifyOnly {
			if r.Error == "agent_unavailable" || r.Error == "agent_busy" {
				c.waitUpdate(u, "waiting")
			} else {
				fail("upgrade_required")
			}
		}
		return
	}
	if j.verifyOnly {
		c.confirmUpdate(u, s)
		return
	}
	raw, err := c.box.Open(nil, nil, j.payload, j.aad())
	var in saaswire.UpdateInput
	if err != nil || !saaswire.Decode(raw, &in) || in.Version != u.target || c.release != in.Version {
		fail("release_changed")
		return
	}
	if s.Version == u.target {
		if s.Outcome != nil && s.Outcome.State == "starting" {
			c.waitUpdate(u, "waiting")
			return
		}
		c.endUpdate(u, "succeeded", "current", "")
		return
	}
	if !saasupdate.Newer(u.target, s.Version) {
		fail("version_mismatch")
		return
	}
	if s.Pending != nil {
		fail("restart_required")
		return
	}
	for _, v := range s.Runners {
		if v.Status == "busy" || v.Status == "running" || v.Status == "draining" {
			c.waitUpdate(u, "ci_busy")
			return
		}
	}
	u.guarded = slices.Contains(s.Capabilities, "update.v2")
	if !u.guarded {
		// Older Agents support only an empty apply input. Require a signed
		// discovery of the exact mirror release immediately before applying.
		r := read("update.check")
		var info struct {
			Verified        bool
			Current, Latest string
		}
		if r.Error != "" || json.Unmarshal(r.Result, &info) != nil || !info.Verified {
			fail("update_check_failed")
			return
		}
		if info.Current != s.Version || info.Latest != u.target {
			fail("release_changed")
			return
		}
		raw = asRaw(record{})
	}
	u.from, u.start = s.Version, s.Started
	res, err := c.db.Exec(`UPDATE jobs SET phase='preparing',from_version=?,from_start=?,guarded=?,verify_until=unixepoch()+540,updated=?
        WHERE tenant=? AND id=? AND state='running' AND COALESCE(attempt_id,id)=?`, u.from, u.start, u.guarded, stamp(), u.tenant, u.id, u.cmd)
	if err != nil {
		return
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return
	}
	cmd := saaswire.Command{ID: u.cmd, Action: "update.apply", Input: raw}
	sink := c.progressSink(u)
	reply := t.streamExchange(ctx, j.device, ch, cmd, func(frame saaswire.Reply) error { return sink(frame.Delta) })
	switch reply.Error {
	case "agent_busy", "ci_busy":
		c.waitUpdate(u, reply.Error)
		return
	case "", "agent_unavailable", "audit_unavailable":
		// Transport loss can follow a successful replacement. Never replay it.
		_, _ = c.db.Exec(`UPDATE jobs SET state='unknown',phase='reconnecting',check_after=unixepoch()+1,
            verify_until=unixepoch()+150,updated=? WHERE tenant=? AND id=? AND state='running' AND COALESCE(attempt_id,id)=?`, stamp(), u.tenant, u.id, u.cmd)
	default:
		fail(saaswire.ErrorCode(reply.Error))
	}
}

func (c *controlStore) progressSink(u updateAttempt) func(string) error {
	last, events := -1, 0
	return func(raw string) error {
		var v saaswire.UpdateProgress
		events++
		if !u.guarded || len(raw) > 128 || events > 110 || !saaswire.Decode([]byte(raw), &v) || v.Percent < 0 || v.Percent > 100 {
			return errors.New("invalid progress")
		}
		n := v.Percent
		switch v.Phase {
		case "downloading":
		case "verifying":
			n = 101
		case "installing":
			n = 102
		default:
			return errors.New("invalid stage")
		}
		if n <= last {
			return errors.New("out of order progress")
		}
		last = n
		_, err := c.db.Exec(`UPDATE jobs SET phase=?,percent=?,updated=? WHERE tenant=? AND id=? AND state='running' AND COALESCE(attempt_id,id)=?`, v.Phase, v.Percent, stamp(), u.tenant, u.id, u.cmd)
		return err
	}
}
