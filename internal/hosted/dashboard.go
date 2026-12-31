package hosted

import (
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/tzf1003/xmesh/internal/saaswire"
)

// These reads serve the signed in owner's console only. OAuth clients have no
// route to them.
func (p *Platform) registerHistory(mux *http.ServeMux) {
	mux.HandleFunc("GET /v1/dashboard", p.history((*tenant).dashboard))
	mux.HandleFunc("GET /v1/devices/{id}/history", p.history((*tenant).deviceHistory))
	mux.HandleFunc("GET /v1/calls", p.history((*tenant).callHistory))
	mux.HandleFunc("GET /v1/ci/runs", p.history((*tenant).runHistory))
}

func (p *Platform) history(read func(*tenant, *http.Request) (any, int, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		a, ok := p.accounts.Current(r)
		if !ok {
			reject(w, 401, "login_required")
			return
		}
		t, err := p.getTenant(a.TenantID)
		if err != nil {
			reject(w, 503, "tenant_unavailable")
			return
		}
		data, status, err := read(t, r)
		switch {
		case err != nil:
			reject(w, 503, "storage_unavailable")
		case status != 0:
			reject(w, status, "unknown_device")
		default:
			respond(w, 200, data)
		}
	}
}

// names maps device IDs to what the console calls them, including removed ones.
type names struct {
	t     *tenant
	known map[string]string
}

func (t *tenant) names(devices []deviceView) names {
	n := names{t, map[string]string{}}
	for _, d := range devices {
		n.known[d.ID] = d.Name
		if d.Metadata != nil && d.Metadata.Name != "" {
			n.known[d.ID] = d.Metadata.Name
		}
	}
	return n
}

func (n names) of(id string) string {
	if id == "" {
		return ""
	}
	name, ok := n.known[id]
	if !ok {
		name, _ = n.t.runnerDevice(id)
		n.known[id] = name
	}
	return name
}

func (n names) calls(rows []callRow) []callRow {
	for i := range rows {
		rows[i].Name = n.of(rows[i].Device)
	}
	return rows
}

func (n names) runs(rows []runRow) []runRow {
	for i := range rows {
		rows[i].Name = n.of(rows[i].Device)
	}
	return rows
}

func (n names) events(rows []presenceEvent) []presenceEvent {
	for i := range rows {
		rows[i].Name = n.of(rows[i].Device)
	}
	return rows
}

type runSummary struct {
	OK        int   `json:"ok"`
	Failed    int   `json:"failed"`
	Cancelled int   `json:"cancelled"`
	Running   int   `json:"running"`
	Total     int   `json:"total"`
	Average   int64 `json:"avg_ms"`
	Previous  int64 `json:"previous_avg_ms"`
}

// summarize counts the runs since start and compares their duration with the
// equally long period before it.
func summarize(rows []runRow, start time.Time) runSummary {
	var s runSummary
	var sum, n, before, m int64
	for _, r := range rows {
		finished := r.Finished != nil
		if r.Started.Before(start) {
			if finished {
				before, m = before+r.MS, m+1
			}
			continue
		}
		s.Total++
		switch r.Status {
		case "succeeded":
			s.OK++
		case "failed":
			s.Failed++
		case "cancelled":
			s.Cancelled++
		case "running":
			s.Running++
		}
		if finished {
			sum, n = sum+r.MS, n+1
		}
	}
	if n > 0 {
		s.Average = sum / n
	}
	if m > 0 {
		s.Previous = before / m
	}
	return s
}

// Counts and averages cover every run of their periods, which retention bounds.
// Only the listed history is cut short.
const everyRun = -1 // SQLite reads a negative LIMIT as none

func rangeName(r *http.Request, fallback string) string {
	if name := r.URL.Query().Get("range"); ranges[name] != 0 {
		return name
	}
	return fallback
}

type deviceUsage struct {
	ID      string            `json:"device_id"`
	Online  bool              `json:"online"`
	Metrics *saaswire.Metrics `json:"metrics"`
	Spark   []*float64        `json:"spark"`
	Trend   series            `json:"trend"`
	Hours   []string          `json:"hours"`
	Days    []string          `json:"days"`
}

func (t *tenant) dashboard(r *http.Request) (any, int, error) {
	now := time.Now().UTC()
	name := rangeName(r, "24h")
	devices := t.ownerDevices()
	latest, err := t.control.deviceMetrics(t.id, devices)
	if err != nil {
		return nil, 0, err
	}
	out := []deviceUsage{}
	for _, d := range devices {
		u := deviceUsage{ID: d.ID, Online: d.Online, Metrics: latest[d.ID]}
		spark, err := t.control.series(t.id, d.ID, newWindow("24h", now, 48))
		if err != nil {
			return nil, 0, err
		}
		u.Spark = spark.CPU
		if u.Trend, err = t.control.series(t.id, d.ID, newWindow(name, now, 60)); err != nil {
			return nil, 0, err
		}
		if u.Hours, err = t.control.uptime(t.id, d.ID, newWindow("24h", now, 24)); err != nil {
			return nil, 0, err
		}
		if u.Days, err = t.control.uptime(t.id, d.ID, newWindow("30d", now, 30)); err != nil {
			return nil, 0, err
		}
		out = append(out, u)
	}
	buckets := map[string]int{"24h": 24, "7d": 28, "14d": 14, "30d": 30}
	w := newWindow(name, now, buckets[name])
	calls, err := t.control.callStats(t.id, w)
	if err != nil {
		return nil, 0, err
	}
	recent, _, err := t.control.calls(t.id, callFilter{since: now.Add(-keepCalls), limit: 7})
	if err != nil {
		return nil, 0, err
	}
	runs, err := t.control.runs(t.id, "", w.Start, everyRun)
	if err != nil {
		return nil, 0, err
	}
	latestRuns, err := t.control.runs(t.id, "", now.Add(-keepRuns), 7)
	if err != nil {
		return nil, 0, err
	}
	events, err := t.control.presenceEvents(t.id, 8)
	if err != nil {
		return nil, 0, err
	}
	// An open Dashboard keeps the roster current, as the overview does.
	t.control.refreshCI(t)
	projects, _, err := t.control.ciProjects(r.Context(), t)
	if err != nil {
		return nil, 0, err
	}
	n := t.names(devices)
	return record{"range": name, "start": w.Start, "step_seconds": int(w.Step / time.Second), "now": now, "devices": out, "projects": projects,
		"calls": calls, "recent_calls": n.calls(recent), "ci": summarize(runs, w.Start), "recent_runs": n.runs(latestRuns), "events": n.events(events)}, 0, nil
}

func (t *tenant) deviceHistory(r *http.Request) (any, int, error) {
	id := r.PathValue("id")
	devices := t.ownerDevices()
	i := slices.IndexFunc(devices, func(d deviceView) bool { return d.ID == id })
	if i < 0 {
		return nil, 404, nil
	}
	now := time.Now().UTC()
	name := rangeName(r, "24h")
	latest, err := t.control.deviceMetrics(t.id, devices)
	if err != nil {
		return nil, 0, err
	}
	w := newWindow(name, now, 60)
	trend, err := t.control.series(t.id, id, w)
	if err != nil {
		return nil, 0, err
	}
	days, err := t.control.uptime(t.id, id, newWindow("30d", now, 30))
	if err != nil {
		return nil, 0, err
	}
	calls, _, err := t.control.calls(t.id, callFilter{device: id, since: now.Add(-keepCalls), limit: 20})
	if err != nil {
		return nil, 0, err
	}
	runs, err := t.control.runs(t.id, id, now.Add(-keepRuns), 20)
	if err != nil {
		return nil, 0, err
	}
	n := t.names(devices)
	return record{"range": name, "start": w.Start, "step_seconds": int(w.Step / time.Second), "now": now,
		"metrics": latest[id], "trend": trend, "days": days, "calls": n.calls(calls), "runs": n.runs(runs)}, 0, nil
}

func (t *tenant) callHistory(r *http.Request) (any, int, error) {
	q := r.URL.Query()
	now := time.Now().UTC()
	name := rangeName(r, "24h")
	before, _ := strconv.ParseInt(q.Get("before"), 10, 64)
	rows, next, err := t.control.calls(t.id, callFilter{device: q.Get("device"), tool: q.Get("tool"), failed: q.Get("result") == "failed",
		since: now.Add(-ranges[name]), before: max(0, before), limit: 50})
	if err != nil {
		return nil, 0, err
	}
	n := t.names(t.ownerDevices())
	return record{"items": n.calls(rows), "next": next}, 0, nil
}

type runSlot struct {
	At        int64 `json:"at"` // Unix seconds at the start of the quarter hour
	OK        int   `json:"ok"`
	Failed    int   `json:"failed"`
	Cancelled int   `json:"cancelled"`
	Other     int   `json:"other"`
}

// The console groups slots into the owner's local days. Time zones differ from
// UTC by whole quarter hours, so no slot straddles a local midnight.
func quarterHourly(rows []runRow, start time.Time) []runSlot {
	out := []runSlot{}
	index := map[int64]int{}
	for _, r := range rows {
		if r.Started.Before(start) {
			continue
		}
		at := r.Started.Unix() / 900 * 900
		i, ok := index[at]
		if !ok {
			i = len(out)
			index[at] = i
			out = append(out, runSlot{At: at})
		}
		switch r.Status {
		case "succeeded":
			out[i].OK++
		case "failed":
			out[i].Failed++
		case "cancelled":
			out[i].Cancelled++
		default:
			out[i].Other++
		}
	}
	return out
}

func (t *tenant) runHistory(r *http.Request) (any, int, error) {
	now := time.Now().UTC()
	name := rangeName(r, "14d")
	start := now.Add(-ranges[name])
	rows, err := t.control.runs(t.id, "", start.Add(-ranges[name]), everyRun)
	if err != nil {
		return nil, 0, err
	}
	n := t.names(t.ownerDevices())
	current := rows
	if i := slices.IndexFunc(rows, func(r runRow) bool { return r.Started.Before(start) }); i >= 0 {
		current = rows[:i]
	}
	return record{"range": name, "items": n.runs(current[:min(len(current), 300)]), "slots": quarterHourly(rows, start), "summary": summarize(rows, start)}, 0, nil
}
