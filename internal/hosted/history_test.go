package hosted

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/tzf1003/xmesh/internal/oauth"
	"github.com/tzf1003/xmesh/internal/saaswire"
)

func (f *resultFixture) read(t *testing.T, path string, cookie *http.Cookie, out any) int {
	t.Helper()
	r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, f.p.opts.Issuer+path, nil)
	if cookie != nil {
		r.AddCookie(cookie)
	}
	w := httptest.NewRecorder()
	f.p.ServeHTTP(w, r)
	if w.Code == 200 {
		if err := json.Unmarshal(w.Body.Bytes(), out); err != nil {
			t.Fatal(path, err)
		}
	}
	return w.Code
}

type dashboardReply struct {
	Devices     []deviceUsage   `json:"devices"`
	Calls       callStats       `json:"calls"`
	RecentCalls []callRow       `json:"recent_calls"`
	CI          runSummary      `json:"ci"`
	RecentRuns  []runRow        `json:"recent_runs"`
	Projects    []ciProjectView `json:"projects"`
}

// A real Agent reports its resources, and a tool call through the MCP surface
// reaches the owner's history with the tool it selected.
func TestDashboardShowsAgentReportsAndCalls(t *testing.T) {
	f, opt := newControlAgent(t)
	ten, err := f.p.getTenant(opt.Binding.TenantID)
	if err != nil {
		t.Fatal(err)
	}
	var view dashboardReply
	for stop := time.Now().Add(20 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		if code := f.read(t, "/v1/dashboard", f.owner, &view); code != 200 {
			t.Fatal("dashboard", code)
		}
		if len(view.Devices) == 1 && view.Devices[0].Metrics != nil && view.Devices[0].Online {
			break
		}
		if time.Now().After(stop) {
			t.Fatal("no resource report from the Agent")
		}
	}
	m := view.Devices[0].Metrics
	if m.MemTotal == 0 || m.Host.Cores == 0 || m.SampledAt.IsZero() {
		t.Fatalf("incomplete report: %+v", m)
	}
	if !slices.ContainsFunc(view.Devices[0].Spark, func(v *float64) bool { return v != nil }) {
		t.Fatal("the report did not enter the series")
	}

	client := viewClient(t, ten.newView(oauth.Token{ClientID: "claude", Family: "family", Scopes: f.p.opts.Scopes}))
	listNames(t, client)
	reply, err := client.CallTool(t.Context(), &mcp.CallToolParams{Name: "tools_call", Arguments: map[string]any{"device": "laptop", "tool": "sys_info", "arguments": map[string]any{}}})
	if err != nil || reply.IsError {
		t.Fatal("sys_info", err)
	}
	var calls struct{ Items []callRow }
	f.read(t, "/v1/calls", f.owner, &calls)
	if len(calls.Items) != 1 || calls.Items[0].Tool != "sys_info" || calls.Items[0].Client != "client" ||
		calls.Items[0].Device != opt.Binding.DeviceID || calls.Items[0].Name != "laptop" || calls.Items[0].Failed {
		t.Fatalf("history: %+v", calls.Items)
	}
	f.read(t, "/v1/dashboard?range=7d", f.owner, &view)
	if view.Calls.Total != 1 || len(view.Calls.Buckets) != 28 || view.Calls.Buckets[27].OK != 1 || len(view.RecentCalls) != 1 {
		t.Fatalf("statistics: %+v", view.Calls)
	}

	// The overview lists runner projects without a second request.
	f.p.control.observeCI(ten.id, opt.Binding.DeviceID, "laptop", runnerReport("one", "owner/project", "idle"))
	f.read(t, "/v1/dashboard", f.owner, &view)
	if len(view.Projects) != 1 || view.Projects[0].Target != "owner/project" || view.Projects[0].Total != 1 {
		t.Fatalf("projects: %+v", view.Projects)
	}

	var one struct {
		Metrics *saaswire.Metrics
		Calls   []callRow
	}
	if code := f.read(t, "/v1/devices/"+opt.Binding.DeviceID+"/history", f.owner, &one); code != 200 || one.Metrics == nil || len(one.Calls) != 1 {
		t.Fatal("device history", code)
	}
	if code := f.read(t, "/v1/devices/dev-unknown/history", f.owner, &one); code != 404 {
		t.Fatal("unknown device", code)
	}
}

func TestHistoryBelongsToItsOwner(t *testing.T) {
	f := newResultFixture(t)
	f.p.control.recordCall(UsageEvent{TenantContext: TenantContext{TenantID: f.tenant.id, DeviceID: f.device.ID}, Tool: "exec_run", Client: "x\x00y"})
	_, other := connectAccount(t, f.p, "second@example.test")
	var calls struct{ Items []callRow }
	for _, path := range []string{"/v1/dashboard", "/v1/calls", "/v1/ci/runs"} {
		if code := f.read(t, path, nil, &calls); code != 401 {
			t.Fatal(path, "without a session", code)
		}
	}
	if f.read(t, "/v1/calls", other, &calls); len(calls.Items) != 0 {
		t.Fatal("another account read the history")
	}
	var one struct{}
	if code := f.read(t, "/v1/devices/"+f.device.ID+"/history", other, &one); code != 404 {
		t.Fatal("another account read a device", code)
	}
	if f.read(t, "/v1/calls", f.owner, &calls); len(calls.Items) != 1 || calls.Items[0].Client != "xy" {
		t.Fatalf("owner history: %+v", calls.Items)
	}
}

func job(id, status string, started time.Time, source string) saaswire.CIJob {
	j := saaswire.CIJob{ID: id, RunnerName: "runner-1", SourceID: source, Provider: "github", Target: "octo/app", Status: status,
		StartedAt: started.UTC().Format(time.RFC3339Nano), LogURL: "https://github.com/octo/app/actions"}
	if status != "running" {
		j.FinishedAt, j.DurationMS = started.Add(time.Minute).UTC().Format(time.RFC3339Nano), 60000
	}
	return j
}

func TestJobHistorySurvivesDeviceRestarts(t *testing.T) {
	f := newResultFixture(t)
	now := time.Now()
	c := f.p.control
	c.recordRuns(f.tenant.id, f.device.ID, []saaswire.CIJob{job("a", "running", now.Add(-time.Hour), ""), job("b", "failed", now.Add(-2*time.Hour), "")})
	// After a restart the device lists only its new job.
	c.recordRuns(f.tenant.id, f.device.ID, []saaswire.CIJob{job("c", "succeeded", now.Add(-time.Minute), "")})
	var out struct {
		Items   []runRow
		Slots   []runSlot
		Summary runSummary
	}
	if code := f.read(t, "/v1/ci/runs?range=7d", f.owner, &out); code != 200 {
		t.Fatal("runs", code)
	}
	states := []string{}
	for _, r := range out.Items {
		states = append(states, r.ID+":"+r.Status)
	}
	if got := strings.Join(states, " "); got != "c:succeeded a:unknown b:failed" {
		t.Fatal("runs", got)
	}
	if out.Summary.Total != 3 || out.Summary.OK != 1 || out.Summary.Failed != 1 || out.Summary.Average != 60000 || len(out.Slots) == 0 {
		t.Fatalf("summary: %+v", out.Summary)
	}
	// An omitted list says nothing. An empty one means the job is gone.
	c.recordRuns(f.tenant.id, f.device.ID, []saaswire.CIJob{job("d", "running", now.Add(-time.Second), "")})
	for _, step := range []struct {
		jobs []saaswire.CIJob
		want string
	}{{nil, "running"}, {[]saaswire.CIJob{}, "unknown"}} {
		c.recordRuns(f.tenant.id, f.device.ID, step.jobs)
		rows, err := c.runs(f.tenant.id, "", now.Add(-time.Hour), 1)
		if err != nil || len(rows) != 1 || rows[0].Status != step.want {
			t.Fatal("after", step.jobs, rows, err)
		}
	}
}

func TestRunSlotsKeepLocalDayBoundaries(t *testing.T) {
	// 18:45 UTC is already the next day in India, unlike 18:00.
	started := time.Date(2026, 1, 15, 18, 45, 30, 0, time.UTC)
	got := quarterHourly([]runRow{{Status: "succeeded", Started: started}}, started.Add(-time.Hour))
	if want := []runSlot{{At: started.Add(-30 * time.Second).Unix(), OK: 1}}; !slices.Equal(got, want) {
		t.Fatal(got)
	}
}

func TestStaleJobListKeepsFinishedResults(t *testing.T) {
	f := newResultFixture(t)
	c, started := f.p.control, time.Now().Add(-time.Minute)
	running := job("a", "running", started, "")
	c.recordRuns(f.tenant.id, f.device.ID, []saaswire.CIJob{running})
	c.recordRuns(f.tenant.id, f.device.ID, []saaswire.CIJob{job("a", "succeeded", started, "")})
	c.recordRuns(f.tenant.id, f.device.ID, []saaswire.CIJob{running})
	rows, err := c.runs(f.tenant.id, "", started.Add(-time.Minute), 2)
	if err != nil || len(rows) != 1 || rows[0].Status != "succeeded" || rows[0].MS != 60000 || rows[0].Finished == nil {
		t.Fatal(rows, err)
	}
}

func TestPresenceMarksOutages(t *testing.T) {
	f := newResultFixture(t)
	c, id := f.p.control, f.device.ID
	now := time.Now().UTC()
	for hoursAgo, up := range map[int][2]int{1: {60, 60}, 25: {40, 60}, 49: {0, 90}} {
		if _, err := c.db.Exec(`INSERT INTO presence(tenant,device,hour,up,n) VALUES(?,?,?,?,?)`, f.tenant.id, id, now.Add(-time.Duration(hoursAgo)*time.Hour).Unix()/3600, up[0], up[1]); err != nil {
			t.Fatal(err)
		}
	}
	got, err := c.uptime(f.tenant.id, id, newWindow("7d", now.Add(time.Hour), 7))
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"", "", "", "", "down", "partial", "up"}; !slices.Equal(got, want) {
		t.Fatal(got)
	}

	f.tenant.lastOnline = map[string]bool{id: true}
	c.samplePresence(f.tenant, now) // the fixture's device has no tool link
	c.samplePresence(f.tenant, now)
	events, err := c.presenceEvents(f.tenant.id, 10)
	if err != nil || len(events) != 1 || events[0].Online {
		t.Fatalf("one change expected: %+v %v", events, err)
	}
}

func TestOldHistoryIsRemoved(t *testing.T) {
	f := newResultFixture(t)
	c := f.p.control
	c.recordCall(UsageEvent{TenantContext: TenantContext{TenantID: f.tenant.id}, Tool: "devices_list"})
	c.recordRuns(f.tenant.id, f.device.ID, []saaswire.CIJob{job("old", "succeeded", time.Now(), "")})
	c.prune(time.Now().Add(keepRuns + time.Hour))
	for _, table := range []string{"calls", "ci_runs"} {
		var n int
		if err := c.db.QueryRow("SELECT COUNT(*) FROM " + table).Scan(&n); err != nil || n != 0 {
			t.Fatal(table, n, err)
		}
	}
}

// The stored source credential names the workflow behind a runner's job.
func TestJobsTakeWorkflowNamesFromGitHub(t *testing.T) {
	f := newResultFixture(t)
	const secret = "ghp_0123456789abcdef0123456789abcdef0123"
	source := f.takeoverSource(t, secret)
	started := time.Now().Add(-10 * time.Minute).UTC().Truncate(time.Second)
	api := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.Header.Get("Authorization") != "Bearer "+secret {
			w.WriteHeader(401)
			return
		}
		switch r.URL.Path {
		case "/repos/octo/app/actions/runs":
			respond(w, 200, record{"workflow_runs": []record{{"id": 7, "name": "CI", "run_number": 42, "head_branch": "main", "event": "push",
				// The job waited its turn: the run is still queued and unchanged since it began.
				"status": "queued", "created_at": started.Add(-303 * time.Second), "updated_at": started.Add(-278 * time.Second)}}})
		case "/repos/octo/app/actions/runs/7/jobs":
			respond(w, 200, record{"jobs": []record{{"runner_name": "runner-1", "started_at": started.Add(20 * time.Second)}}})
		default:
			w.WriteHeader(404)
		}
	}))
	defer api.Close()
	c := f.p.control
	c.githubAPI, c.githubClient = api.URL, api.Client()
	c.recordRuns(f.tenant.id, f.device.ID, []saaswire.CIJob{job("a", "succeeded", started, source)})
	pending, err := c.unnamedRuns(f.tenant.id)
	if err != nil || len(pending) != 1 {
		t.Fatal("pending", pending, err)
	}
	c.nameRuns(t.Context(), f.tenant.id, pending)
	runs, err := c.runs(f.tenant.id, "", started.Add(-time.Hour), 10)
	if err != nil || len(runs) != 1 || runs[0].Workflow != "CI" || runs[0].Number != 42 || runs[0].Branch != "main" || runs[0].Event != "push" {
		t.Fatalf("named: %+v %v", runs, err)
	}
	if again, _ := c.unnamedRuns(f.tenant.id); len(again) != 0 {
		t.Fatal("a named job was looked up again")
	}
}

// Short jobs on one runner start close together. Only a clear match is named.
func TestNearbyJobsAreNotConfused(t *testing.T) {
	f := newResultFixture(t)
	source := f.takeoverSource(t, "ghp_0123456789abcdef0123456789abcdef0123")
	base := time.Now().Add(-30 * time.Minute).UTC().Truncate(time.Second)
	// Run 2 is listed first, as the newest. Each job id is its run number.
	starts := map[string]time.Duration{"1": 0, "2": 40 * time.Second, "3": 10 * time.Minute, "4": 10*time.Minute + 8*time.Second}
	api := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/repos/octo/app/actions/runs" {
			runs := []record{}
			for _, id := range []int{4, 3, 2, 1} {
				runs = append(runs, record{"id": id, "name": "CI", "run_number": id, "created_at": base.Add(-time.Minute), "updated_at": base.Add(20 * time.Minute)})
			}
			respond(w, 200, record{"workflow_runs": runs})
			return
		}
		id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/repos/octo/app/actions/runs/"), "/jobs")
		respond(w, 200, record{"jobs": []record{{"runner_name": "runner-1", "started_at": base.Add(starts[id])}}})
	}))
	defer api.Close()
	c := f.p.control
	c.githubAPI, c.githubClient = api.URL, api.Client()
	c.recordRuns(f.tenant.id, f.device.ID, []saaswire.CIJob{
		job("clear", "succeeded", base.Add(2*time.Second), source), job("doubtful", "succeeded", base.Add(10*time.Minute+3*time.Second), source)})
	pending, err := c.unnamedRuns(f.tenant.id)
	if err != nil || len(pending) != 2 {
		t.Fatal("pending", pending, err)
	}
	c.nameRuns(t.Context(), f.tenant.id, pending)
	runs, err := c.runs(f.tenant.id, "", base.Add(-time.Hour), 10)
	if err != nil || len(runs) != 2 || runs[0].ID != "doubtful" || runs[0].Number != 0 || runs[1].Number != 1 {
		t.Fatalf("named: %+v %v", runs, err)
	}
}

func TestCallsCompareOnlyWithAFullPreviousPeriod(t *testing.T) {
	f := newResultFixture(t)
	c := f.p.control
	now := time.Now().UTC()
	add := func(age time.Duration) {
		t.Helper()
		if _, err := c.db.Exec(`INSERT INTO calls(tenant,at,device,tool,client,failed,ms,rx,tx) VALUES(?,?,'','fs_read','',0,1,0,0)`,
			f.tenant.id, now.Add(-age).UnixMilli()); err != nil {
			t.Fatal(err)
		}
	}
	previous := func() int {
		t.Helper()
		stats, err := c.callStats(f.tenant.id, newWindow("24h", now, 24))
		if err != nil || stats.Total != 1 {
			t.Fatal(stats, err)
		}
		return stats.Previous
	}
	add(time.Hour)
	add(30 * time.Hour)
	if got := previous(); got != 0 {
		t.Fatal("compared with a partial period", got)
	}
	add(49 * time.Hour)
	if got := previous(); got != 1 {
		t.Fatal("previous", got)
	}
}

func TestCIFiguresCoverEveryRun(t *testing.T) {
	f := newResultFixture(t)
	const runs = 5100
	if _, err := f.p.control.db.Exec(`WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i<?)
		INSERT INTO ci_runs(tenant,device,id,runner,runner_name,source,provider,target,status,started,finished,ms,log_url)
		SELECT ?,?,'run-'||i,'','','','github','octo/app','succeeded',?-i*1000,?-i*1000+500,500,'' FROM n`,
		runs, f.tenant.id, f.device.ID, time.Now().UnixMilli(), time.Now().UnixMilli()); err != nil {
		t.Fatal(err)
	}
	var out struct {
		Items   []runRow
		Summary runSummary
	}
	if code := f.read(t, "/v1/ci/runs?range=7d", f.owner, &out); code != 200 || out.Summary.Total != runs || len(out.Items) != 300 {
		t.Fatal(code, out.Summary.Total, len(out.Items))
	}
}
