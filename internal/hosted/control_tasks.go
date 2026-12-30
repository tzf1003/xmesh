package hosted

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/tzf1003/xmesh/internal/saaswire"
)

// A discovered runner belongs to a device grant. Changing the source or its
// revision does not change that identity. Keep history even after ci.remove.
const sameTakeover = `x.action='ci.takeover' AND x.tenant=j.tenant AND x.device=j.device
	AND x.generation=j.generation AND x.binding=j.binding`
const activeTakeover = `x.released=0 AND (x.state IN ('queued','running','unknown','succeeded')
	OR (x.state='failed' AND x.error='result_unknown'))`
const currentTakeover = `j.binding IS NOT NULL AND j.released=0 AND NOT EXISTS (
	SELECT 1 FROM jobs x WHERE ` + sameTakeover + `
	AND (x.rowid>j.rowid OR ((` + activeTakeover + `) AND (j.state!='queued' OR x.state!='queued'))))`

// The list and the conditional retry write use the same eligibility test.
// Source rotation can race with an in-flight attempt's failure.
const retryTakeover = `j.state='failed' AND j.payload IS NOT NULL AND j.error IN (
	'ci_busy','ci_not_allowed','ci_runner_unverified','ci_service_unavailable','ci_handoff_timeout','ci_provider_limited',
	'ci_unavailable','agent_busy','revision_conflict','readonly_device','upgrade_required',
	'authorization_required','quota_unavailable')
	AND EXISTS (SELECT 1 FROM catalog s WHERE s.tenant=j.tenant AND s.kind='ci' AND s.id=j.ref AND s.rev=j.rev)
	AND ` + currentTakeover

// External runner discovery accepts the same names as a CI installation.
var runnerDisplayName = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,63}$`)
var githubCredential = regexp.MustCompile(`(?i)(github_pat_|gh[pousr]_)[a-z0-9_]{16,}`)

func records(tx *sql.Tx, tenant string, r controlRequest) ([]record, error) {
	q := `SELECT id,device,kind,name,rev,action,state,error,updated,ref,COALESCE(binding,''),
		CASE WHEN j.action='ci.takeover' THEN COALESCE(j.runner_name,
			(SELECT x.runner_name FROM jobs x WHERE ` + sameTakeover + `
				AND x.runner_name IS NOT NULL ORDER BY x.rowid DESC LIMIT 1),'') ELSE '' END,
		CASE WHEN j.action='ci.takeover' THEN (` + retryTakeover + `)
             WHEN j.kind='update' THEN j.state='failed' AND j.payload IS NOT NULL AND NOT EXISTS
               (SELECT 1 FROM jobs n WHERE n.tenant=j.tenant AND n.device=j.device AND n.kind='update' AND n.rowid>j.rowid)
             ELSE 0 END,
        phase,percent,from_version,guarded
        FROM jobs j WHERE tenant=?1 AND (?2='' OR id=?2 OR ref=?2)`
	if r.Op == "updates" {
		q += ` AND kind='update' AND NOT EXISTS(SELECT 1 FROM jobs n WHERE n.tenant=j.tenant AND n.device=j.device AND n.kind='update' AND n.rowid>j.rowid)`
	}
	q += " ORDER BY rowid DESC LIMIT 500"
	if r.Op == "audit" {
		q = `SELECT id,device,'','',0,action,state,error,updated,'','','',0,'',0,'',0 FROM events
			WHERE tenant=?1 AND (?2='' OR id=?2) ORDER BY rowid DESC LIMIT 500`
	}
	rows, err := tx.Query(q, tenant, r.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []record{}
	for rows.Next() {
		var id, device, kind, name, action, state, code, updated, ref, binding, runnerName string
		var phase, previous string
		var percent int
		var canRetry, guarded bool
		var rev uint64
		if err = rows.Scan(&id, &device, &kind, &name, &rev, &action, &state, &code, &updated, &ref, &binding, &runnerName, &canRetry, &phase, &percent, &previous, &guarded); err != nil {
			return nil, err
		}
		item := record{"id": id, "device_id": device, "kind": kind, "name": name, "revision": rev, "action": action, "state": state, "error": code, "updated_at": updated, "ref": ref}
		if kind == "update" {
			item["can_retry"] = canRetry
			item["phase"], item["percent"], item["previous"], item["guarded"] = phase, percent, previous, guarded
		}
		if r.Op == "tasks" && action == "ci.takeover" {
			item["binding"], item["can_retry"] = binding, canRetry
			if runnerName != "" {
				item["runner_name"] = runnerName
			}
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

type controlJob struct {
	tenant, id, device, kind, ref, action string
	generation, rev                       uint64
	payload                               []byte
	verifyOnly                            bool
}

func (j controlJob) aad() []byte {
	return []byte(fmt.Sprintf("jobs/%s/%s/%s/%d/%s/%s/%d/%s", j.tenant, j.id, j.device, j.generation, j.kind, j.ref, j.rev, j.action))
}
func (c *controlStore) queue(tx *sql.Tx, tenant string, r controlRequest, data record, generations map[string]uint64) ([]record, string) {
	const invalid = "invalid_request"
	const fail = "storage_unavailable"
	items := []record{}
	if len(r.Input) == 0 {
		r.Input = asRaw(record{})
	}
	for device, generation := range generations {
		j := controlJob{tenant: tenant, id: newTraceID(), device: device, kind: r.Kind, ref: r.ID, rev: r.Revision, generation: generation}
		var input json.RawMessage
		var runnerName string
		if r.Op == "revoke" && r.Kind != "pi" {
			return nil, invalid
		}
		switch r.Kind {
		case "pi":
			j.action = "pi.deploy"
			var opts struct {
				Models  []string `json:"models"`
				Default string   `json:"default_model"`
			}
			if !saaswire.Decode(r.Input, &opts) {
				return nil, invalid
			}
			var p saaswire.PiProfile
			if !saaswire.Decode(asRaw(data), &p) {
				return nil, invalid
			}
			if len(opts.Models) > 0 {
				for _, m := range opts.Models {
					if !slices.Contains(p.Models, m) {
						return nil, invalid
					}
				}
				p.Models = opts.Models
			}
			if opts.Default != "" {
				idx := slices.Index(p.Models, opts.Default)
				if idx < 0 {
					return nil, invalid
				}
				p.DefaultModel = opts.Default
			}
			if !slices.Contains(p.Models, p.DefaultModel) {
				p.DefaultModel = p.Models[0]
			}
			for k := range p.ModelNames {
				if !slices.Contains(p.Models, k) {
					delete(p.ModelNames, k)
				}
			}
			if !p.Valid() {
				return nil, invalid
			}
			input = asRaw(p)
			if r.Op == "revoke" {
				j.action = "pi.remove"
				input = asRaw(saaswire.PiRemove{ProfileID: r.ID, Revision: r.Revision})
			}
		case "template":
			j.action = "config.apply"
			input = asRaw(data["config"])
		case "ci":
			if !usableSource(data) {
				return nil, "source_unavailable"
			}
			j.action = "ci.install"
			var opts record
			if !saaswire.Decode(r.Input, &opts) || opts == nil || opts["source"] != nil {
				return nil, invalid
			}
			if data["auth_type"] == "registration_token" {
				var used int
				if len(generations) != 1 || tx.QueryRow("SELECT count(*) FROM jobs WHERE tenant=? AND ref=? AND rev=? AND state NOT IN ('cancelled','failed')", tenant, r.ID, r.Revision).Scan(&used) != nil || used != 0 {
					return nil, "credential_required"
				}
			}
			if r.Takeover || opts["takeover"] == true {
				if len(generations) != 1 {
					return nil, invalid
				}
				j.action = "ci.takeover"
				if value, supplied := opts["runner_name"]; supplied {
					runnerName, _ = value.(string)
					if !runnerDisplayName.MatchString(runnerName) {
						return nil, invalid
					}
					delete(opts, "runner_name")
				}
			} else {
				opts["id"] = j.id
			}
			delete(opts, "takeover")
			opts["source"] = data
			input = asRaw(opts)
		default:
			return nil, invalid
		}
		// The clear profile is validated above. Only its sealed envelope is valid on the wire.
		var parsed any
		if j.action != "pi.deploy" {
			parsed = (saaswire.Command{ID: j.id, Action: j.action, Input: input}).Parse()
			if parsed == nil {
				return nil, invalid
			}
		}
		if r.Kind != "ci" {
			if _, e := tx.Exec(`UPDATE jobs SET state='cancelled',error='superseded',payload=NULL,updated=? WHERE tenant=? AND device=? AND kind=? AND (ref=? OR kind='template') AND state='queued'`, stamp(), tenant, device, r.Kind, r.ID); e != nil {
				return nil, fail
			}
		}
		var binding any
		if r.Kind == "ci" {
			ci, ok := parsed.(saaswire.CIRequest)
			if !ok {
				return nil, invalid
			}
			binding = ci.ID
			if j.action == "ci.takeover" {
				// Both fields are public and may be persisted in plaintext receipts.
				secret := ci.Source.Secret
				if strings.Contains(ci.ID, secret) || strings.Contains(runnerName, secret) ||
					githubCredential.MatchString(ci.ID) || githubCredential.MatchString(runnerName) {
					return nil, invalid
				}
				var pending bool
				if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM jobs x WHERE x.action='ci.takeover'
					AND x.tenant=? AND x.device=? AND x.generation=? AND x.binding=? AND `+activeTakeover+`)`,
					tenant, device, generation, ci.ID).Scan(&pending); err != nil {
					return nil, fail
				}
				if pending {
					return nil, "ci_takeover_pending"
				}
			}
		}
		payload := c.box.Seal(nil, nil, input, j.aad())
		now := stamp()
		if _, err := tx.Exec(`INSERT INTO jobs(tenant,id,device,generation,kind,ref,rev,name,action,state,payload,updated,created,binding,runner_name) VALUES(?,?,?,?,?,?,?,?,?,'queued',?,?,?,?,NULLIF(?,''))`, tenant, j.id, device, generation, r.Kind, r.ID, r.Revision, data["name"], j.action, payload, now, time.Now().Unix(), binding, runnerName); err != nil {
			return nil, fail
		}
		if ci, ok := parsed.(saaswire.CIRequest); ok && j.action == "ci.install" {
			if expectCI(tx, tenant, device, j.id, r.ID, ciProject{ci.Source.Provider, ci.Source.BaseURL, ci.Scope, ci.Target}) != nil {
				return nil, fail
			}
		}
		if controlAudit(tx, tenant, j.id, j.action, device, "queued", "") != nil {
			return nil, fail
		}
		item := record{"id": j.id, "kind": r.Kind, "device_id": device, "state": "queued", "name": data["name"], "revision": r.Revision, "updated_at": now}
		if j.action == "ci.takeover" {
			item["action"], item["binding"], item["can_retry"] = j.action, binding, false
			if runnerName != "" {
				item["runner_name"] = runnerName
			}
		}
		items = append(items, item)
	}
	return items, ""
}
func (c *controlStore) syncPi(tx *sql.Tx, tenant string, r controlRequest, data record, revoke bool) string {
	rows, err := tx.Query(`SELECT device,generation,id,rev,payload FROM jobs j WHERE tenant=? AND ref=? AND action='pi.deploy' AND state IN ('queued','running','succeeded','unknown') AND NOT EXISTS (SELECT 1 FROM jobs n WHERE n.tenant=j.tenant AND n.ref=j.ref AND n.device=j.device AND n.rowid>j.rowid AND n.state IN ('queued','running','succeeded','unknown'))`, tenant, r.ID)
	if err != nil {
		return "storage_unavailable"
	}
	defer rows.Close()
	type assignment struct {
		device       string
		gen          uint64
		models       []string
		defaultModel string
	}
	var targets []assignment
	for rows.Next() {
		j := controlJob{tenant: tenant, kind: "pi", ref: r.ID, action: "pi.deploy"}
		if rows.Scan(&j.device, &j.generation, &j.id, &j.rev, &j.payload) != nil {
			return "storage_unavailable"
		}
		raw, e := c.box.Open(nil, nil, j.payload, j.aad())
		var p saaswire.PiProfile
		if e != nil || !saaswire.Decode(raw, &p) {
			return "storage_unavailable"
		}
		targets = append(targets, assignment{j.device, j.generation, p.Models, p.DefaultModel})
	}
	if rows.Err() != nil {
		return "storage_unavailable"
	}
	rows.Close()
	var p saaswire.PiProfile
	if !saaswire.Decode(asRaw(data), &p) {
		return "invalid_request"
	}
	for _, target := range targets {
		r.Op = "deploy"
		models := slices.DeleteFunc(target.models, func(m string) bool { return !slices.Contains(p.Models, m) })
		input := record{"models": models}
		if revoke || len(models) == 0 {
			r.Op = "revoke"
		} else if slices.Contains(models, target.defaultModel) {
			input["default_model"] = target.defaultModel
		}
		r.Input = asRaw(input)
		if _, code := c.queue(tx, tenant, r, data, map[string]uint64{target.device: target.gen}); code != "" {
			return code
		}
	}
	return ""
}

// Each device has a FIFO. A slow or disconnected device cannot block another
// device. The dispatcher is joined before the platform releases its state lock.
func (c *controlStore) run(p *Platform) {
	var active sync.Map
	var workers sync.WaitGroup
	defer workers.Wait()
	slots := make(chan struct{}, 16)
	tick := time.NewTicker(2 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-p.ctx.Done():
			return
		case <-tick.C:
		case <-c.wake:
		}
		c.expireUpdates()
		_, _ = c.db.Exec(`UPDATE jobs SET state='failed',error='expired',payload=NULL,updated=? WHERE state='queued' AND kind!='update' AND action!='pi.remove' AND created<?`, stamp(), time.Now().Add(-7*24*time.Hour).Unix())
		rows, err := c.db.QueryContext(p.ctx, `SELECT tenant,id,device,generation,kind,ref,rev,action,payload,state='unknown' FROM jobs j WHERE (state='unknown' AND check_after<=unixepoch() AND payload IS NOT NULL AND NOT EXISTS (SELECT 1 FROM jobs newer WHERE newer.tenant=j.tenant AND newer.device=j.device AND newer.kind=j.kind AND (newer.ref=j.ref OR j.kind='template') AND newer.rowid>j.rowid AND j.kind!='ci')) OR state='queued' AND (j.kind!='update' OR j.phase!='paused' AND j.check_after<=unixepoch()) AND NOT EXISTS (SELECT 1 FROM jobs n WHERE n.tenant=j.tenant AND n.device=j.device AND (n.state IN ('queued','running') AND n.phase!='paused' OR n.state='unknown' AND n.kind='update') AND n.rowid<j.rowid) ORDER BY state='unknown', rowid`)
		if err != nil {
			continue
		}
		var batch []controlJob
		for rows.Next() {
			var j controlJob
			if rows.Scan(&j.tenant, &j.id, &j.device, &j.generation, &j.kind, &j.ref, &j.rev, &j.action, &j.payload, &j.verifyOnly) == nil {
				batch = append(batch, j)
			}
		}
		rows.Close()
		for _, j := range batch {
			p.mu.Lock()
			t := p.tenants[j.tenant]
			p.mu.Unlock()
			if t == nil {
				continue
			}
			key := j.tenant + "/" + j.device
			if _, ok := active.LoadOrStore(key, true); ok {
				continue
			}
			select {
			case slots <- struct{}{}:
				workers.Go(func() { defer active.Delete(key); defer func() { <-slots }(); c.dispatchJob(p.ctx, t, j) })
			default:
				active.Delete(key)
			}
		}
	}
}
func (c *controlStore) dispatchJob(ctx context.Context, t *tenant, j controlJob) {
	if j.kind == "update" {
		c.dispatchUpdate(ctx, t, j)
		return
	}
	key := commandKey{j.device, j.generation, j.id}
	t.enrollment.Lock()
	active := t.currentCommandLocked(key)
	ch := t.agents[j.device]
	t.enrollment.Unlock()
	if active && (ch == nil || ch.ctx.Err() != nil) {
		return
	}
	if active && ch.mux == nil {
		return
	} // wait for a compatible Agent
	if active && (!t.inPlan(j.device) || !t.admit(ctx, TenantContext{TenantID: t.id, DeviceID: j.device, TraceID: j.id}, "agent."+j.action)) {
		return
	}
	if active {
		if !ch.reserve() {
			return
		}
		defer ch.release()
	}
	var commandID string
	if j.verifyOnly {
		err := c.db.QueryRowContext(ctx, `UPDATE jobs SET check_after=unixepoch()+60 WHERE tenant=? AND id=? AND state='unknown' AND released=0 AND check_after<=unixepoch()
			RETURNING COALESCE(attempt_id,id)`, t.id, j.id).Scan(&commandID)
		if err != nil {
			return
		}
	} else {
		// Claim the persisted attempt atomically. The job ID still identifies
		// the task, its encrypted payload and any CI binding across retries.
		err := c.db.QueryRowContext(ctx, `UPDATE jobs SET state='running',updated=? WHERE tenant=? AND id=? AND state='queued'
			RETURNING COALESCE(attempt_id,id)`, stamp(), t.id, j.id).Scan(&commandID)
		if err != nil {
			return
		}
	}
	var verifiedRunner string
	finish := func(state, code string, receipt []byte) {
		tx, e := c.db.Begin()
		if e != nil {
			return
		}
		defer tx.Rollback()
		if state == "succeeded" && j.action == "pi.deploy" {
			raw, e := c.box.Open(nil, nil, j.payload, j.aad())
			var p saaswire.PiProfile
			if e != nil || json.Unmarshal(raw, &p) != nil {
				return
			}
			p.Secret = ""
			if _, e = tx.Exec("UPDATE jobs SET payload=? WHERE tenant=? AND id=?", c.box.Seal(nil, nil, asRaw(p), j.aad()), t.id, j.id); e != nil {
				return
			}
		} else if state == "succeeded" && j.kind == "ci" {
			if _, e = tx.Exec("UPDATE jobs SET payload=NULL,runner_name=COALESCE(NULLIF(?,''),runner_name) WHERE tenant=? AND id=?", verifiedRunner, t.id, j.id); e != nil {
				return
			}
		}
		if len(receipt) > 0 {
			receipt = c.box.Seal(nil, nil, receipt, append(j.aad(), "/receipt"...))
		}
		result, e := tx.Exec(`UPDATE jobs SET state=?,error=?,receipt=?,updated=?,check_after=unixepoch()+10 WHERE tenant=? AND id=? AND released=0`, state, code, receipt, stamp(), t.id, j.id)
		if e != nil {
			return
		}
		if n, err := result.RowsAffected(); err != nil || n != 1 {
			return
		}
		if controlAudit(tx, t.id, j.id, j.action, j.device, state, code) == nil {
			_ = tx.Commit()
		}
		c.notify()
	}
	if !active || ch.generation != j.generation {
		finish("failed", "unknown_device", nil)
		return
	}
	raw, err := c.box.Open(nil, nil, j.payload, j.aad())
	if err != nil {
		finish("failed", "invalid_request", nil)
		return
	}
	if !j.verifyOnly && j.kind == "ci" {
		var input struct {
			Source record `json:"source"`
		}
		if json.Unmarshal(raw, &input) != nil || !usableSource(input.Source) {
			finish("failed", "source_unavailable", nil)
			return
		}
	}
	var expected saaswire.Config
	readConfig := func() (saaswire.Config, bool, bool) {
		// A full status can wait for the service manager or for a runner
		// registration. Older v2 Agents reject the new field explicitly.
		reply := t.exchange(ctx, j.device, ch, saaswire.Command{ID: newTraceID(), Action: "status", Input: asRaw(saaswire.StatusInput{ConfigOnly: true})})
		if reply.Error == "invalid_request" {
			reply = t.exchange(ctx, j.device, ch, saaswire.Command{ID: newTraceID(), Action: "status", Input: asRaw(record{})})
		}
		var s struct {
			Config     saaswire.Config `json:"config"`
			RolledBack string          `json:"rolled_back_attempt"`
		}
		ok := reply.Error == "" && json.Unmarshal(reply.Result, &s) == nil && s.Config.Valid()
		return s.Config, ok, ok && commandID != "" && s.RolledBack == commandID
	}
	if j.verifyOnly {
		// A missing acknowledgement is not permission to repeat an operation.
		if j.kind == "template" {
			actual, ok, rolledBack := readConfig()
			if !ok || !saaswire.Decode(raw, &expected) {
				return
			}
			if rolledBack && actual.Revision+1 == expected.Revision {
				finish("failed", "config_rolled_back", asRaw(actual))
				return
			}
			if !sameConfig(expected, actual) {
				return
			}
			finish("succeeded", "", asRaw(actual))
		} else if t.verifyDeployment(ctx, j, ch, raw, &verifiedRunner) {
			finish("succeeded", "", asRaw(record{"revision": j.rev, "action": j.action}))
		}
		return
	}
	cmd := saaswire.Command{ID: commandID, Action: j.action, Input: raw}
	if j.kind == "template" {
		current, ok, _ := readConfig()
		if !ok {
			finish("failed", "agent_unavailable", nil)
			return
		}
		if !saaswire.Decode(raw, &expected) {
			finish("failed", "invalid_config", nil)
			return
		}
		if commandID != j.id && sameConfig(expected, current) {
			finish("succeeded", "", asRaw(current))
			return
		}
		expected.Revision = current.Revision
		cmd.Input = asRaw(expected)
		desired := expected
		if !sameConfig(current, desired) {
			desired.Revision++
		}
		if _, err = c.db.ExecContext(ctx, `UPDATE jobs SET payload=? WHERE tenant=? AND id=?`, c.box.Seal(nil, nil, asRaw(desired), j.aad()), t.id, j.id); err != nil {
			finish("failed", "storage_unavailable", nil)
			return
		}
	} else if j.action == "pi.deploy" {
		var key struct {
			PublicKey []byte `json:"public_key"`
		}
		var profile saaswire.PiProfile
		reply := t.exchange(ctx, j.device, ch, saaswire.Command{ID: newTraceID(), Action: "pi.public_key", Input: asRaw(record{})})
		if reply.Error != "" || json.Unmarshal(reply.Result, &key) != nil || !saaswire.Decode(raw, &profile) {
			finish("failed", "pi_unavailable", nil)
			return
		}
		sealed, e := saaswire.SealPi(profile, key.PublicKey)
		if e != nil {
			finish("failed", "pi_unavailable", nil)
			return
		}
		cmd.Input = asRaw(sealed)
	}
	if cmd.Parse() == nil {
		finish("failed", "invalid_request", nil)
		return
	}
	reply := t.exchange(ctx, j.device, ch, cmd)
	if reply.Error != "" {
		state, code := "failed", saaswire.ErrorCode(reply.Error)
		if j.action == "ci.takeover" {
			code = reply.TakeoverError()
		}
		// The acknowledgement, final audit entry or Pi credential cleanup
		// can fail after the write commits. Resolve these by readback only.
		switch code {
		case "agent_unavailable", "agent_failed", "audit_unavailable", "pi_failed":
			state = "unknown"
		}
		finish(state, code, nil)
		return
	}
	if j.kind == "template" {
		var plan struct {
			Revision uint64 `json:"revision"`
			Restart  bool   `json:"restart_required"`
		}
		if json.Unmarshal(reply.Result, &plan) != nil || plan.Revision < expected.Revision || plan.Revision > expected.Revision+1 {
			finish("unknown", "verification_failed", nil)
			return
		}
		expected.Revision = plan.Revision
		if plan.Restart {
			resp := t.exchange(ctx, j.device, ch, saaswire.Command{ID: newTraceID(), Action: "service.relaunch", Input: asRaw(record{})})
			if resp.Error != "" && resp.Error != "agent_unavailable" {
				// config.apply already staged the revision. Do not submit it again.
				finish("unknown", saaswire.ErrorCode(resp.Error), nil)
				return
			}
			next := t.awaitAgent(ctx, key, ch)
			if next == nil {
				finish("unknown", "verification_failed", nil)
				return
			}
			ch = next
			defer ch.release()
		}
		actual, ok, rolledBack := readConfig()
		if rolledBack && actual.Revision+1 == expected.Revision {
			finish("failed", "config_rolled_back", asRaw(actual))
			return
		}
		if !ok || !sameConfig(expected, actual) {
			finish("unknown", "verification_failed", nil)
			return
		}
		finish("succeeded", "", asRaw(actual))
		return
	}
	if !t.verifyDeployment(ctx, j, ch, raw, &verifiedRunner) {
		finish("unknown", "verification_failed", nil)
		return
	}
	finish("succeeded", "", asRaw(record{"revision": j.rev, "action": j.action}))
}

func (t *tenant) awaitAgent(ctx context.Context, key commandKey, old *agentChannel) *agentChannel {
	ctx, stop := context.WithTimeout(ctx, 75*time.Second)
	defer stop()
	tick := time.NewTicker(300 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-tick.C:
			t.enrollment.Lock()
			next := t.agents[key.device]
			ok := t.currentCommandLocked(key)
			t.enrollment.Unlock()
			if !ok {
				return nil
			}
			if next != nil && next != old && next.mux != nil && next.generation == key.generation && next.ctx.Err() == nil && next.reserve() {
				return next
			}
		}
	}
}
func (t *tenant) verifyDeployment(ctx context.Context, j controlJob, ch *agentChannel, raw []byte, verifiedRunner *string) bool {
	action := "pi.profiles"
	if j.kind == "ci" {
		action = "ci.list"
	}
	reply := t.exchange(ctx, j.device, ch, saaswire.Command{ID: newTraceID(), Action: action, Input: asRaw(record{})})
	if reply.Error != "" {
		return false
	}
	if j.kind == "ci" {
		if name, ok := t.runnerDevice(j.device); ok && t.control != nil {
			t.control.observeCI(t.id, j.device, name, reply.Result)
		}
		var in saaswire.CIRequest
		var res saaswire.CIResult
		if json.Unmarshal(raw, &in) != nil || json.Unmarshal(reply.Result, &res) != nil {
			return false
		}
		for _, b := range res.Runners {
			if b.ID == in.ID && b.SourceID == j.ref {
				if j.action == "ci.takeover" {
					// Rollback reservations also appear in the managed list.
					if !b.Managed || !b.Adopted || (b.Status != "busy" && b.Status != "online") || (b.Revision != 0 && b.Revision != j.rev) {
						continue
					}
					// The device can supply the name missing from older tasks.
					// Never copy credentials into plaintext display metadata.
					if runnerDisplayName.MatchString(b.Name) && !githubCredential.MatchString(b.Name) && !strings.Contains(b.Name, in.Source.Secret) {
						*verifiedRunner = b.Name
					}
				}
				return true
			}
		}
		return false
	}
	var out struct {
		Profiles []saaswire.PiProfile `json:"profiles"`
	}
	if json.Unmarshal(reply.Result, &out) != nil || out.Profiles == nil {
		return false
	}
	for _, p := range out.Profiles {
		if p.ID == j.ref {
			var want saaswire.PiProfile
			return j.action == "pi.deploy" && p.Revision == j.rev && json.Unmarshal(raw, &want) == nil && slices.Equal(p.Models, want.Models) && p.DefaultModel == want.DefaultModel
		}
	}
	return j.action == "pi.remove"
}

func sameConfig(a, b saaswire.Config) bool {
	a.DisabledTools = append([]string(nil), a.DisabledTools...)
	b.DisabledTools = append([]string(nil), b.DisabledTools...)
	slices.Sort(a.DisabledTools)
	slices.Sort(b.DisabledTools)
	return reflect.DeepEqual(a, b)
}
