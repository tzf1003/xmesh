package hosted

import (
	"cmp"
	"database/sql"
	"encoding/json"
	"log/slog"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/tzf1003/xmesh/internal/saaswire"
)

// History is what the console charts: tool calls, CI jobs, resource samples and
// the times devices were reachable. Only names, sizes, durations and outcomes
// are kept. Arguments, results, command lines and job output never are.
const historySchema = `
CREATE TABLE IF NOT EXISTS calls(tenant TEXT,at INTEGER,device TEXT,tool TEXT,client TEXT,failed INTEGER,ms INTEGER,rx INTEGER,tx INTEGER);
CREATE INDEX IF NOT EXISTS calls_at ON calls(tenant,at);
CREATE TABLE IF NOT EXISTS device_state(tenant TEXT,device TEXT,generation INTEGER,data BLOB,PRIMARY KEY(tenant,device));
CREATE TABLE IF NOT EXISTS samples(tenant TEXT,device TEXT,slot INTEGER,n INTEGER,cpu REAL,mem REAL,disk REAL,rx REAL,tx REAL,PRIMARY KEY(tenant,device,slot));
CREATE TABLE IF NOT EXISTS presence(tenant TEXT,device TEXT,hour INTEGER,up INTEGER,n INTEGER,PRIMARY KEY(tenant,device,hour));
CREATE TABLE IF NOT EXISTS presence_events(tenant TEXT,device TEXT,at INTEGER,online INTEGER);
CREATE INDEX IF NOT EXISTS presence_events_at ON presence_events(tenant,at);
CREATE TABLE IF NOT EXISTS ci_runs(tenant TEXT,device TEXT,id TEXT,runner TEXT,runner_name TEXT,source TEXT,provider TEXT,target TEXT,status TEXT,
	started INTEGER,finished INTEGER,ms INTEGER,log_url TEXT,workflow TEXT NOT NULL DEFAULT '',number INTEGER NOT NULL DEFAULT 0,
	branch TEXT NOT NULL DEFAULT '',event TEXT NOT NULL DEFAULT '',looked INTEGER NOT NULL DEFAULT 0,PRIMARY KEY(tenant,device,id));
CREATE INDEX IF NOT EXISTS ci_runs_at ON ci_runs(tenant,started);`

const (
	sampleSlot     = 5 * time.Minute
	keepCalls      = 30 * 24 * time.Hour
	keepSamples    = 30 * 24 * time.Hour
	keepPresence   = 90 * 24 * time.Hour
	keepRuns       = 90 * 24 * time.Hour
	maxCallRows    = 50000 // per account, so a busy client cannot fill the disk
	sampleEvery    = time.Minute
	reconnectGrace = 3 * time.Minute // devices need a moment after a server restart
	reportEvery    = 10 * time.Second
)

var toolName = regexp.MustCompile(`^[A-Za-z0-9_.\-]{1,96}$`)

// printable bounds a value that a client or device chose.
func printable(s string, limit int) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsPrint(r) {
			return r
		}
		return -1
	}, strings.ToValidUTF8(s, ""))
	if runes := []rune(s); len(runes) > limit {
		s = string(runes[:limit])
	}
	return strings.TrimSpace(s)
}

// recordCall keeps one finished tool call. A failed write never fails the call.
func (c *controlStore) recordCall(e UsageEvent) {
	tool := e.Tool
	if tool != "" && !toolName.MatchString(tool) {
		tool = "unknown"
	}
	_, err := c.db.Exec(`INSERT INTO calls(tenant,at,device,tool,client,failed,ms,rx,tx) VALUES(?,?,?,?,?,?,?,?,?)`,
		e.TenantID, time.Now().UnixMilli(), e.DeviceID, tool, printable(e.Client, 64), e.Failed, e.Duration.Milliseconds(), e.RxBytes, e.TxBytes)
	if err != nil {
		slog.Warn("call history write failed", "tenant", e.TenantID)
	}
}

// recordMetrics keeps the latest report of a device and folds it into the
// current five minute slot.
func (c *controlStore) recordMetrics(tenant, device string, generation uint64, m saaswire.Metrics) {
	jobs := m.Jobs
	m.Jobs = nil
	err := func() error {
		tx, err := c.db.Begin()
		if err != nil {
			return err
		}
		defer tx.Rollback()
		if _, err = tx.Exec(`INSERT INTO device_state(tenant,device,generation,data) VALUES(?,?,?,?)
			ON CONFLICT DO UPDATE SET generation=excluded.generation,data=excluded.data`, tenant, device, generation, []byte(asRaw(m))); err != nil {
			return err
		}
		mem := 0.0
		if m.MemTotal > 0 {
			mem = float64(m.MemUsed) / float64(m.MemTotal) * 100
		}
		if _, err = tx.Exec(`INSERT INTO samples(tenant,device,slot,n,cpu,mem,disk,rx,tx) VALUES(?,?,?,1,?,?,?,?,?)
			ON CONFLICT DO UPDATE SET n=n+1,cpu=cpu+excluded.cpu,mem=mem+excluded.mem,disk=disk+excluded.disk,rx=rx+excluded.rx,tx=tx+excluded.tx`,
			tenant, device, m.SampledAt.Unix()/int64(sampleSlot/time.Second), m.CPU, mem, fullestDisk(m.Disks), float64(m.NetRx), float64(m.NetTx)); err != nil {
			return err
		}
		return tx.Commit()
	}()
	if err != nil {
		slog.Warn("metrics write failed", "tenant", tenant, "device", device)
	}
	c.recordRuns(tenant, device, jobs)
}

func diskPercent(d saaswire.MetricDisk) float64 {
	if d.Total == 0 {
		return 0
	}
	return float64(d.Used) / float64(d.Total) * 100
}

func fullestDisk(disks []saaswire.MetricDisk) float64 {
	worst := 0.0
	for _, d := range disks {
		worst = max(worst, diskPercent(d))
	}
	return worst
}

var runStates = []string{"running", "succeeded", "failed", "cancelled", "completed"}

// recordRuns merges a device's job list. The device keeps it in memory, so a
// running job that dropped out of the list will never report its result. A
// roster read takes a while and may arrive after a newer report, so "running"
// never replaces a finished result.
func (c *controlStore) recordRuns(tenant, device string, jobs []saaswire.CIJob) {
	if jobs == nil || len(jobs) > saaswire.MaxMetricJobs {
		return
	}
	err := func() error {
		tx, err := c.db.Begin()
		if err != nil {
			return err
		}
		defer tx.Rollback()
		listed := make([]string, 0, len(jobs))
		for _, j := range jobs {
			started, err := time.Parse(time.RFC3339Nano, j.StartedAt)
			if err != nil || j.ID == "" || len(j.ID) > 128 || !slices.Contains(runStates, j.Status) {
				continue
			}
			var finished int64
			if at, err := time.Parse(time.RFC3339Nano, j.FinishedAt); err == nil {
				finished = at.UnixMilli()
			}
			listed = append(listed, j.ID)
			logURL := ""
			if strings.HasPrefix(j.LogURL, "https://") {
				logURL = printable(j.LogURL, 512)
			}
			if _, err = tx.Exec(`INSERT INTO ci_runs(tenant,device,id,runner,runner_name,source,provider,target,status,started,finished,ms,log_url)
				VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT DO UPDATE SET status=excluded.status,finished=excluded.finished,ms=excluded.ms
				WHERE ci_runs.status IN ('running','unknown') OR excluded.status!='running'`,
				tenant, device, j.ID, printable(j.RunnerID, 128), printable(j.RunnerName, 128), printable(j.SourceID, 128),
				printable(j.Provider, 32), printable(j.Target, 200), j.Status, started.UnixMilli(), finished, max(0, j.DurationMS), logURL); err != nil {
				return err
			}
		}
		// Skip a list whose every entry was unreadable.
		if len(listed) > 0 || len(jobs) == 0 {
			if _, err = tx.Exec(`UPDATE ci_runs SET status='unknown' WHERE tenant=? AND device=? AND status='running'
				AND id NOT IN (SELECT value FROM json_each(?))`, tenant, device, string(asRaw(listed))); err != nil {
				return err
			}
		}
		return tx.Commit()
	}()
	if err != nil {
		slog.Warn("job history write failed", "tenant", tenant, "device", device)
	}
}

// forgetDevice drops the last report of a removed device. Recorded history
// ages out with the rest.
func (c *controlStore) forgetDevice(tenant, device string) {
	if _, err := c.db.Exec(`DELETE FROM device_state WHERE tenant=? AND device=?`, tenant, device); err != nil {
		slog.Warn("device report cleanup failed", "tenant", tenant, "device", device)
	}
}

// deviceMetrics returns the last report of each device under its current grant.
func (c *controlStore) deviceMetrics(tenant string, devices []deviceView) (map[string]*saaswire.Metrics, error) {
	rows, err := c.db.Query(`SELECT device,generation,data FROM device_state WHERE tenant=?`, tenant)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]*saaswire.Metrics{}
	for rows.Next() {
		var id string
		var generation uint64
		var raw []byte
		if err = rows.Scan(&id, &generation, &raw); err != nil {
			return nil, err
		}
		i := slices.IndexFunc(devices, func(d deviceView) bool { return d.ID == id && d.Generation == generation })
		var m saaswire.Metrics
		if i >= 0 && json.Unmarshal(raw, &m) == nil {
			out[id] = &m
		}
	}
	return out, rows.Err()
}

// window is a rolling range split into equal buckets that end now.
type window struct {
	Name  string
	Start time.Time
	Step  time.Duration
	N     int
}

func (w window) end() time.Time { return w.Start.Add(w.Step * time.Duration(w.N)) }

func (w window) bucket(at time.Time) (int, bool) {
	if at.Before(w.Start) {
		return 0, false
	}
	i := int(at.Sub(w.Start) / w.Step)
	return min(i, w.N-1), i <= w.N
}

var ranges = map[string]time.Duration{"24h": 24 * time.Hour, "7d": 7 * 24 * time.Hour, "14d": 14 * 24 * time.Hour, "30d": 30 * 24 * time.Hour}

func newWindow(name string, now time.Time, buckets int) window {
	span, ok := ranges[name]
	if !ok {
		name, span = "24h", ranges["24h"]
	}
	step := span / time.Duration(buckets)
	return window{name, now.Add(-span), step, buckets}
}

// series holds one point per bucket. A bucket without samples stays null, so a
// chart shows a gap rather than a false zero.
type series struct {
	CPU  []*float64 `json:"cpu"`
	Mem  []*float64 `json:"mem"`
	Disk []*float64 `json:"disk"`
	Rx   []*float64 `json:"rx"`
	Tx   []*float64 `json:"tx"`
}

func (c *controlStore) series(tenant, device string, w window) (series, error) {
	sums := make([][5]float64, w.N)
	counts := make([]float64, w.N)
	slot := int64(sampleSlot / time.Second)
	rows, err := c.db.Query(`SELECT slot,n,cpu,mem,disk,rx,tx FROM samples WHERE tenant=? AND device=? AND slot>=?`, tenant, device, w.Start.Unix()/slot)
	if err != nil {
		return series{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var at, n int64
		var v [5]float64
		if err = rows.Scan(&at, &n, &v[0], &v[1], &v[2], &v[3], &v[4]); err != nil {
			return series{}, err
		}
		// A slot is placed by its middle.
		if i, ok := w.bucket(time.Unix(at*slot+slot/2, 0)); ok {
			for k := range v {
				sums[i][k] += v[k]
			}
			counts[i] += float64(n)
		}
	}
	var out series
	for k, column := range []*[]*float64{&out.CPU, &out.Mem, &out.Disk, &out.Rx, &out.Tx} {
		*column = make([]*float64, w.N)
		for i := range w.N {
			if counts[i] > 0 {
				v := float64(int64(sums[i][k]/counts[i]*10+0.5)) / 10
				(*column)[i] = &v
			}
		}
	}
	return out, rows.Err()
}

// uptime marks each bucket: "up" when the device answered throughout, "partial"
// after a short outage, "down" after more than an hour and "" without samples.
func (c *controlStore) uptime(tenant, device string, w window) ([]string, error) {
	rows, err := c.db.Query(`SELECT hour,up,n FROM presence WHERE tenant=? AND device=? AND hour>=?`, tenant, device, w.Start.Unix()/3600)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	up, seen := make([]int, w.N), make([]int, w.N)
	for rows.Next() {
		var hour int64
		var u, n int
		if err = rows.Scan(&hour, &u, &n); err != nil {
			return nil, err
		}
		if i, ok := w.bucket(time.Unix(hour*3600+1800, 0)); ok {
			up[i] += u
			seen[i] += n
		}
	}
	out := make([]string, w.N)
	for i := range out {
		missed := time.Duration(seen[i]-up[i]) * sampleEvery
		switch {
		case seen[i] == 0:
		case missed <= sampleEvery:
			out[i] = "up"
		case missed <= time.Hour && up[i] > 0:
			out[i] = "partial"
		default:
			out[i] = "down"
		}
	}
	return out, rows.Err()
}

type callRow struct {
	At     time.Time `json:"at"`
	Device string    `json:"device_id,omitempty"`
	Name   string    `json:"device,omitempty"`
	Tool   string    `json:"tool"`
	Client string    `json:"client"`
	Failed bool      `json:"failed"`
	MS     int64     `json:"ms"`
	Rx     int64     `json:"rx"`
	Tx     int64     `json:"tx"`
}

type callFilter struct {
	device, tool string
	failed       bool
	since        time.Time
	before       int64 // rowid, for the next page
	limit        int
}

func (c *controlStore) calls(tenant string, f callFilter) ([]callRow, int64, error) {
	rows, err := c.db.Query(`SELECT rowid,at,device,tool,client,failed,ms,rx,tx FROM calls
		WHERE tenant=?1 AND at>=?2 AND (?3='' OR device=?3) AND (?4=0 OR failed=1) AND (?5=0 OR rowid<?5) AND (?6='' OR tool=?6)
		ORDER BY rowid DESC LIMIT ?7`, tenant, f.since.UnixMilli(), f.device, f.failed, f.before, f.tool, f.limit+1)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out, ids := []callRow{}, []int64{}
	for rows.Next() {
		var r callRow
		var id, at int64
		if err = rows.Scan(&id, &at, &r.Device, &r.Tool, &r.Client, &r.Failed, &r.MS, &r.Rx, &r.Tx); err != nil {
			return nil, 0, err
		}
		r.At = time.UnixMilli(at).UTC()
		out, ids = append(out, r), append(ids, id)
	}
	var next int64
	if len(out) > f.limit {
		out, next = out[:f.limit], ids[f.limit-1]
	}
	return out, next, rows.Err()
}

type callBucket struct {
	OK     int `json:"ok"`
	Failed int `json:"failed"`
}

type toolCount struct {
	Name  string `json:"name"`
	Count int    `json:"count"`
}

type callStats struct {
	Total    int          `json:"total"`
	Previous int          `json:"previous"`
	Failed   int          `json:"failed"`
	Average  int64        `json:"avg_ms"`
	P95      int64        `json:"p95_ms"`
	Buckets  []callBucket `json:"buckets"`
	Tools    []toolCount  `json:"tools"`
}

func (c *controlStore) callStats(tenant string, w window) (callStats, error) {
	span := w.end().Sub(w.Start)
	out := callStats{Buckets: make([]callBucket, w.N), Tools: []toolCount{}}
	// A partial previous period, whether pruned or not yet recorded, would make
	// the change look far larger than it is.
	var first sql.NullInt64
	if err := c.db.QueryRow(`SELECT MIN(at) FROM calls WHERE tenant=?`, tenant).Scan(&first); err != nil {
		return out, err
	}
	covered := first.Valid && first.Int64 <= w.Start.Add(-span).UnixMilli()
	rows, err := c.db.Query(`SELECT at,tool,failed,ms FROM calls WHERE tenant=? AND at>=?`, tenant, w.Start.Add(-span).UnixMilli())
	if err != nil {
		return out, err
	}
	defer rows.Close()
	tools := map[string]int{}
	durations := []int64{}
	var total int64
	for rows.Next() {
		var at, ms int64
		var tool string
		var failed bool
		if err = rows.Scan(&at, &tool, &failed, &ms); err != nil {
			return out, err
		}
		i, ok := w.bucket(time.UnixMilli(at))
		if !ok {
			out.Previous++
			continue
		}
		out.Total++
		total += ms
		durations = append(durations, ms)
		tools[tool]++
		if failed {
			out.Failed++
			out.Buckets[i].Failed++
		} else {
			out.Buckets[i].OK++
		}
	}
	if !covered {
		out.Previous = 0
	}
	if len(durations) > 0 {
		slices.Sort(durations)
		out.Average = total / int64(len(durations))
		out.P95 = durations[(len(durations)*95+99)/100-1]
	}
	for name, n := range tools {
		out.Tools = append(out.Tools, toolCount{name, n})
	}
	slices.SortFunc(out.Tools, func(a, b toolCount) int { return cmp.Or(cmp.Compare(b.Count, a.Count), cmp.Compare(a.Name, b.Name)) })
	out.Tools = out.Tools[:min(len(out.Tools), 7)]
	return out, rows.Err()
}

type runRow struct {
	ID       string     `json:"id"`
	Device   string     `json:"device_id"`
	Name     string     `json:"device"`
	Runner   string     `json:"runner"`
	Provider string     `json:"provider"`
	Target   string     `json:"target"`
	Status   string     `json:"status"`
	Started  time.Time  `json:"started_at"`
	Finished *time.Time `json:"finished_at,omitempty"`
	MS       int64      `json:"ms"`
	LogURL   string     `json:"log_url,omitempty"`
	Workflow string     `json:"workflow,omitempty"`
	Number   int64      `json:"number,omitempty"`
	Branch   string     `json:"branch,omitempty"`
	Event    string     `json:"event,omitempty"`
}

// A job cannot legitimately run longer than this, so an older one that never
// reported a result is shown as unknown.
const longestRun = 5 * 24 * time.Hour

// runs lists jobs newest first. An empty limit of rows is not an error.
func (c *controlStore) runs(tenant, device string, since time.Time, limit int) ([]runRow, error) {
	rows, err := c.db.Query(`SELECT id,device,runner_name,provider,target,status,started,finished,ms,log_url,workflow,number,branch,event
		FROM ci_runs WHERE tenant=?1 AND started>=?2 AND (?3='' OR device=?3) ORDER BY started DESC LIMIT ?4`, tenant, since.UnixMilli(), device, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []runRow{}
	for rows.Next() {
		var r runRow
		var started, finished int64
		if err = rows.Scan(&r.ID, &r.Device, &r.Runner, &r.Provider, &r.Target, &r.Status, &started, &finished, &r.MS, &r.LogURL, &r.Workflow, &r.Number, &r.Branch, &r.Event); err != nil {
			return nil, err
		}
		r.Started = time.UnixMilli(started).UTC()
		if finished > 0 {
			at := time.UnixMilli(finished).UTC()
			r.Finished = &at
		} else if r.Status == "running" && time.Since(r.Started) > longestRun {
			r.Status = "unknown"
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

type presenceEvent struct {
	At     time.Time `json:"at"`
	Device string    `json:"device_id"`
	Name   string    `json:"device"`
	Online bool      `json:"online"`
}

func (c *controlStore) presenceEvents(tenant string, limit int) ([]presenceEvent, error) {
	rows, err := c.db.Query(`SELECT at,device,online FROM presence_events WHERE tenant=? ORDER BY rowid DESC LIMIT ?`, tenant, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []presenceEvent{}
	for rows.Next() {
		var e presenceEvent
		var at int64
		if err = rows.Scan(&at, &e.Device, &e.Online); err != nil {
			return nil, err
		}
		e.At = time.UnixMilli(at).UTC()
		out = append(out, e)
	}
	return out, rows.Err()
}

// samplePresence counts one observation per device and notes changes.
func (c *controlStore) samplePresence(t *tenant, now time.Time) {
	devices := t.devices() // read before taking the single SQLite connection
	err := func() error {
		tx, err := c.db.Begin()
		if err != nil {
			return err
		}
		defer tx.Rollback()
		for _, d := range devices {
			up := 0
			if d.Online {
				up = 1
			}
			if _, err = tx.Exec(`INSERT INTO presence(tenant,device,hour,up,n) VALUES(?,?,?,?,1)
				ON CONFLICT DO UPDATE SET up=up+excluded.up,n=n+1`, t.id, d.ID, now.Unix()/3600, up); err != nil {
				return err
			}
			if was, known := t.lastOnline[d.ID]; known && was != d.Online {
				if _, err = tx.Exec(`INSERT INTO presence_events(tenant,device,at,online) VALUES(?,?,?,?)`, t.id, d.ID, now.UnixMilli(), d.Online); err != nil {
					return err
				}
			}
		}
		return tx.Commit()
	}()
	if err != nil {
		slog.Warn("presence write failed", "tenant", t.id)
		return
	}
	if t.lastOnline == nil {
		t.lastOnline = map[string]bool{}
	}
	for _, d := range devices {
		t.lastOnline[d.ID] = d.Online
	}
}

func (c *controlStore) prune(now time.Time) {
	for _, q := range []struct {
		query string
		limit int64
	}{
		{`DELETE FROM calls WHERE at<?`, now.Add(-keepCalls).UnixMilli()},
		{`DELETE FROM samples WHERE slot<?`, now.Add(-keepSamples).Unix() / int64(sampleSlot/time.Second)},
		{`DELETE FROM presence WHERE hour<?`, now.Add(-keepPresence).Unix() / 3600},
		{`DELETE FROM presence_events WHERE at<?`, now.Add(-keepCalls).UnixMilli()},
		{`DELETE FROM ci_runs WHERE started<?`, now.Add(-keepRuns).UnixMilli()},
		{`DELETE FROM calls WHERE rowid IN (SELECT rowid FROM (SELECT rowid,ROW_NUMBER() OVER (PARTITION BY tenant ORDER BY rowid DESC) AS n FROM calls) WHERE n>?)`, maxCallRows},
	} {
		if _, err := c.db.Exec(q.query, q.limit); err != nil && err != sql.ErrNoRows {
			slog.Warn("history cleanup failed")
		}
	}
}

// observe samples presence every minute and trims old history every hour.
func (p *Platform) observe() {
	tick := time.NewTicker(sampleEvery)
	defer tick.Stop()
	var pruned time.Time
	for {
		select {
		case <-p.ctx.Done():
			return
		case now := <-tick.C:
			p.mu.Lock()
			tenants := make([]*tenant, 0, len(p.tenants))
			for _, t := range p.tenants {
				tenants = append(tenants, t)
			}
			p.mu.Unlock()
			for _, t := range tenants {
				if p.ctx.Err() == nil && now.Sub(t.loaded) >= reconnectGrace {
					p.control.samplePresence(t, now)
					p.control.lookupRuns(t)
				}
			}
			if now.Sub(pruned) >= time.Hour {
				pruned = now
				p.control.prune(now)
			}
		}
	}
}
