package hosted

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/tzf1003/xmesh/internal/saaswire"
)

// The roster records which devices each CI project should have. It is filled
// from runner reports the platform sees and from queued installations, so an
// offline or removed device stays listed until the owner drops it. A row with
// an empty provider only notes that the device has reported at least once.
// Everything here is public runner metadata. Credentials never reach it.
const ciFleetSchema = `
CREATE TABLE IF NOT EXISTS ci_fleet(tenant TEXT,device TEXT,provider TEXT,base_url TEXT,scope TEXT,target TEXT COLLATE NOCASE,
	source TEXT NOT NULL DEFAULT '',job TEXT NOT NULL DEFAULT '',device_name TEXT NOT NULL DEFAULT '',runners BLOB,seen TEXT,
	PRIMARY KEY(tenant,device,provider,base_url,scope,target));`

const (
	ciRefreshEvery = time.Minute
	ciReportLimit  = 256
)

type ciProject struct {
	Provider string `json:"provider"`
	BaseURL  string `json:"base_url"`
	Scope    string `json:"scope"`
	Target   string `json:"target"`
}

type ciRunner struct {
	ID     string   `json:"id"`
	Name   string   `json:"name"`
	Status string   `json:"status"`
	Mode   string   `json:"mode"`
	Labels []string `json:"labels,omitempty"`
}

type ciMember struct {
	Device string `json:"device_id"`
	Name   string `json:"name"`
	// ok, offline, removed, missing, unhealthy, pending, unconfirmed or failed.
	State   string     `json:"state"`
	Runners []ciRunner `json:"runners"`
	Seen    string     `json:"seen,omitempty"`
}

type ciProjectView struct {
	ciProject
	Source  string     `json:"source_id,omitempty"`
	Total   int        `json:"total"`
	OK      int        `json:"ok"`
	Alert   bool       `json:"alert"`
	Devices []ciMember `json:"devices"`
}

func healthyRunner(status string) bool {
	switch status {
	case "online", "idle", "busy", "running", "active":
		return true
	}
	return false
}

// installState describes a member without runners by its installation task.
func installState(job, otherwise string) string {
	switch job {
	case "queued", "running":
		return "pending"
	case "unknown":
		// The task ran, but no readback has found its runner.
		return "unconfirmed"
	case "failed":
		return "failed"
	}
	return otherwise
}

// A queued installation is expected, but nothing is wrong with it yet.
func alertingMember(state string) bool { return state != "ok" && state != "pending" }

// expectCI adds a device to a project when an installation is queued for it.
// A member without runners only gains the task, so that cancelling it keeps
// what the device reported before.
func expectCI(tx *sql.Tx, tenant, device, job, source string, p ciProject) error {
	_, err := tx.Exec(`INSERT INTO ci_fleet(tenant,device,provider,base_url,scope,target,source,job) VALUES(?,?,?,?,?,?,?,?)
		ON CONFLICT DO UPDATE SET job=excluded.job,source=excluded.source
		WHERE ci_fleet.seen IS NULL OR CAST(ci_fleet.runners AS TEXT)='[]'`,
		tenant, device, p.Provider, p.BaseURL, p.Scope, p.Target, source, job)
	return err
}

// runnerDevice names a bound device the way the console does, so the roster
// can still name it after it is removed.
func (t *tenant) runnerDevice(id string) (string, bool) {
	grant, ok := t.trust.Find(id)
	if !ok {
		return "", false
	}
	v := deviceView{ID: id, Name: grant.Alias, Generation: grant.Generation}
	if t.control != nil {
		t.control.readMetadata(t.id, &v)
	}
	return v.Name, true
}

// observeCI records one device's runner report. Replies without a runner list,
// such as source probes, are ignored.
func (c *controlStore) observeCI(tenant, device, name string, raw []byte) {
	var report struct {
		Runners *[]saaswire.CIBinding `json:"runners"`
	}
	if json.Unmarshal(raw, &report) != nil || report.Runners == nil || len(*report.Runners) > ciReportLimit {
		return
	}
	// Keys are folded the way the table compares them.
	groups := map[ciProject][]ciRunner{}
	projects := map[ciProject]ciProject{}
	sources := map[ciProject]string{}
	for _, b := range *report.Runners {
		p := ciProject{b.Provider, b.BaseURL, b.Scope, cmp.Or(b.Target, b.Repo)}
		if !b.Managed || p.Provider == "" || p.BaseURL == "" {
			continue
		}
		key := p
		key.Target = strings.ToLower(key.Target)
		if _, ok := projects[key]; !ok {
			projects[key] = p
		}
		label := b.Name
		if githubCredential.MatchString(label) {
			label = ""
		}
		groups[key] = append(groups[key], ciRunner{b.ID, label, b.Status, b.Mode, b.Labels})
		sources[key] = cmp.Or(b.SourceID, b.Source.ID, sources[key])
	}
	err := func() error {
		tx, err := c.db.Begin()
		if err != nil {
			return err
		}
		defer tx.Rollback()
		now := stamp()
		// A project this report no longer mentions has lost its runners. Rows
		// never reported keep waiting for their installation.
		if _, err = tx.Exec(`UPDATE ci_fleet SET runners='[]',seen=?,device_name=? WHERE tenant=? AND device=? AND seen IS NOT NULL`,
			now, name, tenant, device); err != nil {
			return err
		}
		if _, err = tx.Exec(`INSERT INTO ci_fleet(tenant,device,provider,base_url,scope,target,device_name,seen) VALUES(?,?,'','','','',?,?)
			ON CONFLICT DO UPDATE SET seen=excluded.seen,device_name=excluded.device_name`, tenant, device, name, now); err != nil {
			return err
		}
		for key, runners := range groups {
			p := projects[key]
			if _, err = tx.Exec(`INSERT INTO ci_fleet(tenant,device,provider,base_url,scope,target,source,device_name,runners,seen)
				VALUES(?,?,?,?,?,?,?,?,?,?) ON CONFLICT DO UPDATE SET source=excluded.source,device_name=excluded.device_name,job='',
				runners=excluded.runners,seen=excluded.seen`,
				tenant, device, p.Provider, p.BaseURL, p.Scope, p.Target, sources[key], name, []byte(asRaw(runners)), now); err != nil {
				return err
			}
		}
		return tx.Commit()
	}()
	if err != nil {
		slog.Warn("runner roster write failed", "tenant", tenant, "device", device)
	}
}

// removedCI drops an instance the owner unbound. The device leaves a project
// once none of that project's instances remain.
func (c *controlStore) removedCI(tenant, device, id string) {
	err := func() error {
		tx, err := c.db.Begin()
		if err != nil {
			return err
		}
		defer tx.Rollback()
		rows, err := tx.Query(`SELECT rowid,job,runners FROM ci_fleet WHERE tenant=? AND device=? AND provider!=''`, tenant, device)
		if err != nil {
			return err
		}
		defer rows.Close()
		drop, keep := []int64{}, map[int64][]ciRunner{}
		for rows.Next() {
			var row int64
			var job string
			var blob []byte
			if err = rows.Scan(&row, &job, &blob); err != nil {
				return err
			}
			var runners []ciRunner
			if len(blob) > 0 && json.Unmarshal(blob, &runners) != nil {
				return errors.New("invalid roster row")
			}
			rest := slices.DeleteFunc(slices.Clone(runners), func(r ciRunner) bool { return r.ID == id })
			switch {
			case len(rest) == 0 && (len(runners) > 0 || job == id):
				drop = append(drop, row)
			case len(rest) != len(runners):
				keep[row] = rest
			}
		}
		if err = rows.Err(); err != nil {
			return err
		}
		rows.Close()
		for _, row := range drop {
			if _, err = tx.Exec(`DELETE FROM ci_fleet WHERE rowid=?`, row); err != nil {
				return err
			}
		}
		for row, runners := range keep {
			if _, err = tx.Exec(`UPDATE ci_fleet SET runners=? WHERE rowid=?`, []byte(asRaw(runners)), row); err != nil {
				return err
			}
		}
		return tx.Commit()
	}()
	if err != nil {
		slog.Warn("runner roster write failed", "tenant", tenant, "device", device)
	}
}

// ciProjects compares the roster with the devices that are bound and online now.
// It also returns the devices that have reported their runners at least once.
func (c *controlStore) ciProjects(ctx context.Context, t *tenant) ([]ciProjectView, []string, error) {
	// Read device state before taking the single SQLite connection.
	devices := map[string]deviceView{}
	for _, d := range t.ownerDevices() {
		devices[d.ID] = d
	}
	rows, err := c.db.QueryContext(ctx, `SELECT f.device,f.provider,f.base_url,f.scope,f.target,f.source,f.device_name,f.runners,COALESCE(f.seen,''),COALESCE(j.state,'')
		FROM ci_fleet f LEFT JOIN jobs j ON j.tenant=f.tenant AND j.id=f.job WHERE f.tenant=? ORDER BY f.rowid`, t.id)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	reported := []string{}
	index := map[ciProject]int{}
	out := []ciProjectView{}
	for rows.Next() {
		var p ciProject
		var id, source, name, seen, job string
		var blob []byte
		if err = rows.Scan(&id, &p.Provider, &p.BaseURL, &p.Scope, &p.Target, &source, &name, &blob, &seen, &job); err != nil {
			return nil, nil, err
		}
		if p.Provider == "" {
			reported = append(reported, id)
			continue
		}
		m := ciMember{Device: id, Name: name, Runners: []ciRunner{}, Seen: seen}
		if len(blob) > 0 {
			if err = json.Unmarshal(blob, &m.Runners); err != nil {
				return nil, nil, err
			}
		}
		d, bound := devices[id]
		if bound {
			m.Name = d.Name
		}
		// An installation that was cancelled before the device ever reported
		// it leaves nothing to expect.
		if seen == "" && (job == "" || job == "cancelled") {
			continue
		}
		switch {
		case !bound:
			m.State = "removed"
		case seen == "":
			m.State = installState(job, "pending")
		case !d.Online:
			m.State = "offline"
		case len(m.Runners) == 0:
			m.State = installState(job, "missing")
		case slices.ContainsFunc(m.Runners, func(r ciRunner) bool { return !healthyRunner(r.Status) }):
			m.State = "unhealthy"
		default:
			m.State = "ok"
		}
		key := p
		key.Target = strings.ToLower(key.Target)
		i, ok := index[key]
		if !ok {
			i = len(out)
			index[key] = i
			out = append(out, ciProjectView{ciProject: p, Devices: []ciMember{}})
		}
		view := &out[i]
		view.Source = cmp.Or(source, view.Source)
		view.Devices = append(view.Devices, m)
		view.Total++
		if m.State == "ok" {
			view.OK++
		}
		view.Alert = view.Alert || alertingMember(m.State)
	}
	if err = rows.Err(); err != nil {
		return nil, nil, err
	}
	for i := range out {
		slices.SortFunc(out[i].Devices, func(a, b ciMember) int { return cmp.Or(cmp.Compare(a.Name, b.Name), cmp.Compare(a.Device, b.Device)) })
	}
	slices.SortStableFunc(out, func(a, b ciProjectView) int {
		if a.Alert != b.Alert {
			if a.Alert {
				return -1
			}
			return 1
		}
		return cmp.Compare(strings.ToLower(a.Target), strings.ToLower(b.Target))
	})
	return out, reported, nil
}

// ciAlerts counts the projects that are missing a device or have a faulty one.
func (c *controlStore) ciAlerts(ctx context.Context, t *tenant) (int, error) {
	projects, _, err := c.ciProjects(ctx, t)
	n := 0
	for _, p := range projects {
		if p.Alert {
			n++
		}
	}
	return n, err
}

// ciRoster serves the owner's project view and lets them drop a device that no
// longer belongs to a project.
func (c *controlStore) ciRoster(ctx context.Context, t *tenant, r controlRequest) (record, string) {
	const fail = "storage_unavailable"
	if r.Op == "projects" {
		projects, reported, err := c.ciProjects(ctx, t)
		if err != nil {
			return nil, fail
		}
		return record{"items": projects, "reported": reported}, ""
	}
	var p ciProject
	if len(r.Devices) != 1 || r.Devices[0] == "" || !saaswire.Decode(r.Data, &p) || p.Provider == "" {
		return nil, "invalid_request"
	}
	tx, err := c.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fail
	}
	defer tx.Rollback()
	result, err := tx.Exec(`DELETE FROM ci_fleet WHERE tenant=? AND device=? AND provider=? AND base_url=? AND scope=? AND target=?`,
		t.id, r.Devices[0], p.Provider, p.BaseURL, p.Scope, p.Target)
	if err != nil {
		return nil, fail
	}
	if n, _ := result.RowsAffected(); n != 1 {
		return nil, "not_found"
	}
	if controlAudit(tx, t.id, "", "ci.forget", r.Devices[0], "succeeded", "") != nil || tx.Commit() != nil {
		return nil, fail
	}
	return record{"item": record{"device_id": r.Devices[0]}}, ""
}

// refreshCI re-reads the runners of online devices in the roster, at most once a
// minute each, while the owner has the console open. It does not wait.
func (c *controlStore) refreshCI(t *tenant) {
	if t.ctx.Err() != nil {
		return
	}
	rows, err := c.db.Query(`SELECT DISTINCT device FROM ci_fleet WHERE tenant=? AND provider!=''`, t.id)
	if err != nil {
		return
	}
	var devices []string
	for rows.Next() {
		var id string
		if rows.Scan(&id) == nil {
			devices = append(devices, id)
		}
	}
	rows.Close()
	for _, id := range devices {
		t.enrollment.Lock()
		ch := t.agents[id]
		// Older Agents handle one command at a time. Leave their channel free.
		due := ch != nil && ch.mux != nil && ch.ctx.Err() == nil && time.Since(t.ciRead[id]) >= ciRefreshEvery
		if due {
			if t.ciRead == nil {
				t.ciRead = map[string]time.Time{}
			}
			t.ciRead[id] = time.Now()
		}
		t.enrollment.Unlock()
		if !due || !t.inPlan(id) {
			continue
		}
		c.wg.Go(func() {
			trace := newTraceID()
			if !t.admit(t.ctx, TenantContext{TenantID: t.id, DeviceID: id, TraceID: trace}, "agent.ci.status") || !ch.reserve() {
				return
			}
			defer ch.release()
			reply := t.exchange(t.ctx, id, ch, saaswire.Command{ID: trace, Action: "ci.status", Input: asRaw(record{})})
			if name, ok := t.runnerDevice(id); ok && reply.Error == "" {
				c.observeCI(t.id, id, name, reply.Result)
			}
		})
	}
}
