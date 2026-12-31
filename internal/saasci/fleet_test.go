package saasci

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tzf1003/xmesh/internal/saaswire"
)

func TestInventoryProbeBudget(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var entries []external
	for n := range 32 {
		entries = append(entries, external{bindingView: bindingView{ID: fmt.Sprint(n)}})
	}
	var calls atomic.Int32
	out := probeInventory(ctx, entries, func(c context.Context, e external) string {
		if calls.Add(1) == 4 {
			cancel()
		}
		select {
		case <-c.Done():
		case <-time.After(3 * time.Second):
			t.Error("probes blocked")
		}
		return "unavailable"
	})
	if calls.Load() != 4 || len(out) != 32 {
		t.Fatal("unbounded inspection")
	}
	for n, b := range out {
		if b.ID != entries[n].ID || b.TakeoverState != "unavailable" {
			t.Fatal("order or state")
		}
	}
}
func fakeStart(_ context.Context, in request, dir string, emit func(string)) (*listener, error) {
	if in.Source.Secret != "" {
		return nil, errors.New("secret in listener")
	}
	done := make(chan struct{})
	return &listener{emit: emit, done: done, status: "online", cancel: sync.OnceFunc(func() { close(done) })}, nil
}
func sandbox(t *testing.T, handler http.HandlerFunc) *Manager {
	t.Helper()
	t.Setenv(allowEnv, "")
	t.Setenv(tokenEnv, "")
	t.Setenv("XMESH_SAAS_CI_RUNNER_DIRS", t.TempDir())
	if handler == nil {
		handler = func(w http.ResponseWriter, r *http.Request) {
			t.Error("unexpected provider request")
			w.WriteHeader(400)
		}
	}
	m := testManager(t, t.Context(), t.TempDir(), httptest.NewTestServer(t, handler))
	f := m.fleet
	f.start = fakeStart
	// This harness supplies its own worker and service ownership probes.
	f.classic = nil
	f.running = func(context.Context, string, bool) (bool, error) { return false, nil }
	f.service = func(context.Context, external, string) (handoff, error) { return handoff{}, ErrNotAllowed }
	f.holds = func(context.Context, external) bool { return false }
	f.prepare = func(context.Context, request, string, bool) error { return nil }
	return m
}
func sample(provider string) request {
	s := saaswire.CISource{ID: "s-" + provider, Name: "example", Provider: provider, Revision: 1, BaseURL: "https://ci.example", Secret: "private-value", AuthType: "registration_token"}
	in := request{ID: "t-" + provider, Name: "build-" + provider, Scope: "repo", Target: "team/build", Mode: "isolated", Concurrency: 1}
	switch provider {
	case "github":
		s.AuthType = "pat"
		s.BaseURL = "https://github.com"
	case "gitlab":
		s.AuthType = "api_token"
		in.Target = "42"
		in.Scope = "project"
	case "gitea":
		s.AuthType = "api_token"
	}
	in.Source = s
	return in
}
func manage(t *testing.T, m *Manager, action string, in any, code string) saaswire.CIResult {
	t.Helper()
	raw, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	out, got := m.Manage(t.Context(), saaswire.Command{Action: "ci." + action, Input: raw})
	if got != code {
		t.Fatalf("ci.%s = %q, want %q", action, got, code)
	}
	if got != "" {
		return saaswire.CIResult{}
	}
	data, _ := json.Marshal(out)
	if strings.Contains(string(data), "private-value") || strings.Contains(string(data), "\"secret\"") {
		t.Fatal("leaked source")
	}
	return out.(saaswire.CIResult)
}
func TestFleetLifecycle(t *testing.T) {
	m := sandbox(t, nil)
	f := m.fleet
	var calls int
	f.prepare = func(_ context.Context, in request, dir string, refresh bool) error {
		calls++
		if in.Source.Provider == "gitlab" && !refresh {
			return os.WriteFile(filepath.Join(dir, "config.toml"), []byte("[[runners]]\nurl=\"https://ci.example\"\ntoken=\"fake\"\n"), 0600)
		}
		if (!refresh) != (in.Source.Secret != "") {
			t.Fatal("unexpected credential lifetime")
		}
		return nil
	}
	for _, vendor := range []string{"github", "gitlab", "gitea", "forgejo"} {
		in := sample(vendor)
		if vendor != "forgejo" {
			in.Concurrency = 2
		}
		before := calls
		manage(t, m, "install", in, "")
		manage(t, m, "install", in, "")
		if calls-before != in.Concurrency {
			t.Fatal("duplicate registration")
		}
		old := in.Name
		in.Name = "other"
		manage(t, m, "install", in, "revision_conflict")
		in.Name = old
		id := map[string]string{"id": in.ID}
		i := f.items[in.ID]
		if i.state() != "online" || i.dir == "" {
			t.Fatal("start")
		}
		p := i.processes[0]
		p.Write([]byte("Running job: private-"))
		p.Write([]byte("value\n"))
		if !m.Busy() {
			t.Fatal("busy not reported")
		}
		manage(t, m, "remove", id, "ci_busy")
		manage(t, m, "drain", id, "")
		if i.state() != "draining" {
			t.Fatal("interrupted job")
		}
		p.Write([]byte("job private-value completed with result: Succeeded\n"))
		if i.state() != "paused" || m.Busy() {
			t.Fatal("drain failed")
		}
		for _, act := range []string{"resume", "restart", "repair", "upgrade", "pause"} {
			manage(t, m, act, id, "")
		}
	}
	result := manage(t, m, "jobs", struct{}{}, "")
	if len(result.Jobs) != 4 || result.Jobs[0].Status != "succeeded" || result.Jobs[0].FinishedAt == "" {
		t.Fatal("jobs")
	}
	data, err := os.ReadFile(filepath.Join(m.dir, fleetFile))
	if err != nil || strings.Contains(string(data), "private-value") {
		t.Fatal("private state")
	}
	if err = m.Close(); err != nil {
		t.Fatal(err)
	}
	next := testManager(t, t.Context(), filepath.Dir(m.dir), httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "DELETE" || r.URL.Path != "/api/v4/runners/managers" {
			t.Error("wrong endpoint")
		}
		w.WriteHeader(204)
	})))
	got := manage(t, next, "status", struct{}{}, "")
	if len(got.Runners) != 4 {
		t.Fatal("lost bindings")
	}
	for _, b := range got.Runners {
		if b.Status != "paused" {
			t.Fatal("restored paused runner")
		}
		id := map[string]string{"id": b.ID}
		manage(t, next, "unbind", id, "")
		manage(t, next, "remove", id, "")
	}
}
func TestFleetFailedSetup(t *testing.T) {
	m := sandbox(t, nil)
	f := m.fleet
	in := sample("github")
	in.Concurrency = 2
	f.prepare = func(_ context.Context, r request, _ string, _ bool) error {
		if strings.HasSuffix(r.Name, "2") {
			return ErrUnavailable
		}
		return nil
	}
	manage(t, m, "install", in, "ci_unavailable")
	if len(f.items) != 0 || realDir(f.path(in.ID)) {
		t.Fatal("partial binding")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, code := m.Manage(ctx, saaswire.Command{Action: "ci.list", Input: []byte("{}")}); code != "agent_unavailable" {
		t.Fatal(code)
	}
}
func TestExternalHandoff(t *testing.T) {
	for _, fail := range []bool{true, false} {
		t.Run(fmt.Sprint(fail), func(t *testing.T) {
			var phase atomic.Int32
			m := sandbox(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/repos/team/build/actions/runners/13" || r.Method != "GET" || r.Header.Get("Authorization") != "Bearer private-value" {
					t.Error("wrong registration lookup")
					w.WriteHeader(403)
					return
				}
				status := "online"
				if phase.Load() == 1 {
					status = "offline"
				}
				fmt.Fprintf(w, `{"id":13,"name":"runner-3","status":%q,"busy":false}`, status)
			})
			f := m.fleet
			for n := 1; n <= 5; n++ {
				dir := filepath.Join(f.roots[0], fmt.Sprint(n))
				if os.MkdirAll(filepath.Join(dir, "_work"), 0700) != nil {
					t.Fatal("mkdir")
				}
				for name, data := range map[string]string{".runner": fmt.Sprintf(`{"agentId":%d,"agentName":"runner-%d","gitHubUrl":"https://github.com/team/build","workFolder":"_work"}`, 10+n, n), ".service": "example", "_work/kept": "ok"} {
					if os.WriteFile(filepath.Join(dir, name), []byte(data), 0600) != nil {
						t.Fatal("fixture")
					}
				}
			}
			_ = os.Symlink(filepath.Join(f.roots[0], "3"), filepath.Join(f.roots[0], "alias"))
			list := manage(t, m, "discover", struct{}{}, "").External
			if len(list) != 5 {
				t.Fatal(len(list))
			}
			var id string
			for _, e := range list {
				if e.Name == "runner-3" {
					id = e.ID
				}
			}
			in := request{ID: id, Source: sample("github").Source, Mode: "host"}
			in.Source.Repo = "other/build"
			manage(t, m, "takeover", in, "ci_source_mismatch")
			in.Source.Repo = "team/build"
			dir, _ := filepath.EvalSymlinks(filepath.Join(f.roots[0], "3"))
			original, _ := os.ReadFile(filepath.Join(dir, ".runner"))
			var events []string
			f.service = func(ctx context.Context, e external, backup string) (handoff, error) {
				if e.dir != dir {
					t.Fatal("wrong directory")
				}
				events = append(events, "backup")
				return handoff{stop: func(context.Context) error { events = append(events, "stop"); phase.Store(1); return nil }, disable: func(context.Context) error {
					events = append(events, "disable")
					if fail {
						return ErrUnavailable
					}
					return nil
				}, restore: func() error { events = append(events, "restore"); return nil }}, nil
			}
			f.prepare = func(context.Context, request, string, bool) error { t.Fatal("registered again"); return nil }
			f.start = func(ctx context.Context, in request, path string, emit func(string)) (*listener, error) {
				if path != dir || phase.Load() != 1 {
					t.Fatal("invalid startup")
				}
				events = append(events, "start")
				phase.Store(2)
				p, err := fakeStart(ctx, in, path, emit)
				p.cancel = sync.OnceFunc(func() { events = append(events, "stop-new"); close(p.done) })
				return p, err
			}
			if fail {
				manage(t, m, "takeover", in, "ci_unavailable")
				if len(f.items) != 0 || !slices.Equal(events, []string{"backup", "stop", "start", "disable", "stop-new", "restore"}) {
					t.Fatal(events)
				}
			} else {
				manage(t, m, "takeover", in, "")
				manage(t, m, "takeover", in, "")
				res := manage(t, m, "list", struct{}{}, "")
				if len(res.External) != 4 || len(res.Runners) != 1 || !res.Runners[0].Adopted || !slices.Equal(events, []string{"backup", "stop", "start", "disable"}) {
					t.Fatal(events)
				}
				ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
				defer cancel()
				ext, _ := f.find(id)
				if f.claim(ctx, &instance{record: f.items[id].record}, ext) == nil {
					t.Fatal("duplicate owner")
				}
				manage(t, m, "remove", map[string]string{"id": id}, "")
			}
			current, _ := os.ReadFile(filepath.Join(dir, ".runner"))
			if string(current) != string(original) || !regular(filepath.Join(dir, "_work/kept"), 10) {
				t.Fatal("modified original")
			}
		})
	}
}
