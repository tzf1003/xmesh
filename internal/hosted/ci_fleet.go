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
	source TEXT NOT NULL DEFAULT '',device_name TEXT NOT NULL DEFAULT '',runners BLOB,seen TEXT,unread INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY(tenant,device,provider,base_url,scope,target));
CREATE TABLE IF NOT EXISTS ci_installs(tenant TEXT,job TEXT,device TEXT,provider TEXT,base_url TEXT,scope TEXT,target TEXT COLLATE NOCASE,
	PRIMARY KEY(tenant,job));
CREATE INDEX IF NOT EXISTS ci_install_project ON ci_installs(tenant,device,provider,base_url,scope,target);`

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
	// ok, offline, removed, unread, missing, unhealthy, pending, unconfirmed or failed.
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

// Ranks of a member's installation tasks. The lowest one speaks for it, so a
// task still under way outranks a failed one. Cancelled tasks do not count.
const (
	installPending     = 1
	installUnconfirmed = 2 // The task ran, but no readback has found its runner.
	installFailed      = 3
	installDone        = 4
)

const installRank = `SELECT COALESCE(MIN(CASE j.state WHEN 'queued' THEN 1 WHEN 'running' THEN 1
	WHEN 'unknown' THEN 2 WHEN 'failed' THEN 3 WHEN 'succeeded' THEN 4 END),0)
	FROM ci_installs i JOIN jobs j ON j.tenant=i.tenant AND j.id=i.job
	WHERE i.tenant=f.tenant AND i.device=f.device AND i.provider=f.provider AND i.base_url=f.base_url
	AND i.scope=f.scope AND i.target=f.target`

// A queued installation is expected, but nothing is wrong with it yet.
func alertingMember(state string) bool { return state != "ok" && state != "pending" }

// expectCI adds a device to a project when an installation is queued for it.
// Earlier reports and tasks stay, so cancelling this one only undoes itself.
func expectCI(tx *sql.Tx, tenant, device, job, source string, p ciProject) error {
	if _, err := tx.Exec(`INSERT INTO ci_fleet(tenant,device,provider,base_url,scope,target,source) VALUES(?,?,?,?,?,?,?)
		ON CONFLICT DO UPDATE SET source=excluded.source WHERE ci_fleet.seen IS NULL`,
		tenant, device, p.Provider, p.BaseURL, p.Scope, p.Target, source); err != nil {
		return err
	}
	_, err := tx.Exec(`INSERT INTO ci_installs(tenant,job,device,provider,base_url,scope,target) VALUES(?,?,?,?,?,?,?)`,
		tenant, job, device, p.Provider, p.BaseURL, p.Scope, p.Target)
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
		Jobs    []saaswire.CIJob      `json:"jobs"`
	}
	if json.Unmarshal(raw, &report) != nil || report.Runners == nil || len(*report.Runners) > ciReportLimit {
		return
	}
	c.recordRuns(tenant, device, report.Jobs)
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
		if _, err = tx.Exec(`UPDATE ci_fleet SET runners='[]',unread=0,seen=?,device_name=? WHERE tenant=? AND device=? AND seen IS NOT NULL`,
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
				VALUES(?,?,?,?,?,?,?,?,?,?) ON CONFLICT DO UPDATE SET source=excluded.source,device_name=excluded.device_name,
				runners=excluded.runners,unread=0,seen=excluded.seen`,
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

// unreadCI notes that a device answered without its runners, so that their last
// state no longer counts as current. A busy device says nothing either way, and
// an installation under way holds back reads until it finishes.
func (c *controlStore) unreadCI(tenant, device, code string) {
	switch code {
	case "", "agent_busy", "ci_busy":
		return
	}
	if _, err := c.db.Exec(`UPDATE ci_fleet SET unread=1 WHERE tenant=?1 AND device=?2 AND provider!=''
		AND NOT EXISTS(SELECT 1 FROM jobs WHERE tenant=?1 AND device=?2 AND kind='ci' AND state='running')`, tenant, device); err != nil {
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
		if _, err = tx.Exec(`DELETE FROM ci_installs WHERE tenant=? AND job=?`, tenant, id); err != nil {
			return err
		}
		rows, err := tx.Query(`SELECT rowid,runners,(`+installRank+`) FROM ci_fleet f WHERE tenant=? AND device=? AND provider!=''`, tenant, device)
		if err != nil {
			return err
		}
		defer rows.Close()
		drop, keep := []int64{}, map[int64][]ciRunner{}
		for rows.Next() {
			var row int64
			var install int
			var blob []byte
			if err = rows.Scan(&row, &blob, &install); err != nil {
				return err
			}
			var runners []ciRunner
			if len(blob) > 0 && json.Unmarshal(blob, &runners) != nil {
				return errors.New("invalid roster row")
			}
			rest := slices.DeleteFunc(slices.Clone(runners), func(r ciRunner) bool { return r.ID == id })
			switch {
			case len(rest) == len(runners):
			// Another installation for this project is still to come.
			case len(rest) == 0 && install != installPending && install != installUnconfirmed:
				drop = append(drop, row)
			default:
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
	rows, err := c.db.QueryContext(ctx, `SELECT device,provider,base_url,scope,target,source,device_name,runners,COALESCE(seen,''),unread,(`+installRank+`)
		FROM ci_fleet f WHERE tenant=? ORDER BY rowid`, t.id)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	reported := []string{}
	index := map[ciProject]int{}
	out := []ciProjectView{}
	for rows.Next() {
		var p ciProject
		var id, source, name, seen string
		var unread bool
		var install int
		var blob []byte
		if err = rows.Scan(&id, &p.Provider, &p.BaseURL, &p.Scope, &p.Target, &source, &name, &blob, &seen, &unread, &install); err != nil {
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
		if seen == "" && install == 0 {
			continue
		}
		underway := map[int]string{installPending: "pending", installUnconfirmed: "unconfirmed"}
		switch {
		case !bound:
			m.State = "removed"
		case seen == "":
			m.State = cmp.Or(underway[install], map[int]string{installFailed: "failed", installDone: "missing"}[install])
		case !d.Online:
			m.State = "offline"
		case unread:
			m.State = "unread"
		case len(m.Runners) == 0:
			m.State = cmp.Or(underway[install], "missing")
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
	if _, err = tx.Exec(`DELETE FROM ci_installs WHERE tenant=? AND device=? AND provider=? AND base_url=? AND scope=? AND target=?`,
		t.id, r.Devices[0], p.Provider, p.BaseURL, p.Scope, p.Target); err != nil {
		return nil, fail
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
			name, ok := t.runnerDevice(id)
			switch {
			case !ok || t.ctx.Err() != nil:
			case reply.Error == "":
				c.observeCI(t.id, id, name, reply.Result)
			default:
				c.unreadCI(t.id, id, reply.Error)
			}
		})
	}
}
