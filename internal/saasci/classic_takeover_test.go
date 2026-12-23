package saasci

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

func TestClassicTakeoverAdmission(t *testing.T) {
	node := t.TempDir()
	dir := filepath.Join(node, "ci", "build", "1")
	for _, tc := range []struct {
		name, state string
		processes   classicProcesses
		pid         int
		err         error
	}{
		{"idle", "classic_ready", classicProcesses{}, 0, nil},
		{"running", "windows_active", classicProcesses{listeners: []int{7}}, 0, errRunnerUnverified},
		{"job", "busy", classicProcesses{worker: true}, 0, ErrBusy},
		{"service", "windows_service", classicProcesses{service: true}, 0, errRunnerUnverified},
		{"unreadable", "unavailable", classicProcesses{}, 0, errServiceUnavailable},
		{"foreign", "classic_source", classicProcesses{}, 0, errRunnerUnverified},
		{"unsafe", "unverified", classicProcesses{}, 0, errRunnerUnverified},
		{"started", "classic_ready", classicProcesses{listeners: []int{8}, worker: true}, 8, nil},
		{"prior-version", "unverified", classicProcesses{listeners: []int{8}, prior: true}, 8, errRunnerUnverified},
		{"lost", "unverified", classicProcesses{}, 8, errRunnerUnverified},
		{"replaced", "unverified", classicProcesses{listeners: []int{9}}, 8, errRunnerUnverified},
		{"duplicate", "unverified", classicProcesses{listeners: []int{8, 9}}, 8, errRunnerUnverified},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := classicTakeover{protects: func(_ context.Context, got string) bool { return got == node && tc.name != "foreign" },
				private: func(path string, directory bool) bool {
					return tc.name != "unsafe" || filepath.Base(path) != "Runner.Listener.exe"
				},
				processes: func(context.Context, string) (classicProcesses, error) {
					if tc.name == "unreadable" {
						return classicProcesses{}, ErrUnavailable
					}
					return tc.processes, nil
				}}
			state, err := c.probe(t.Context(), external{dir: dir}, tc.pid)
			if state != tc.state || err != tc.err {
				t.Fatalf("got %s %v", state, err)
			}
		})
	}
	for _, suffix := range []string{"ci/build/00", "ci/build/0", "ci/build/-1", "ci/build/01", "ci/build/1/sub", "project/build/1", "ci/.hidden/1"} {
		if _, ok := classicNode(filepath.Join(node, suffix)); ok {
			t.Error("accepted", suffix)
		}
	}
}

func TestClassicTakeoverTransaction(t *testing.T) {
	for _, scenario := range []string{"success", "late-worker", "late-service", "provider-busy", "other-session", "changed-owner", "changed-registration", "lost-source", "unexpected-child", "provider-failure"} {
		t.Run(scenario, func(t *testing.T) {
			var requests, starts, owner atomic.Int32
			var worker, lost atomic.Bool
			var dir string
			m := sandbox(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "GET" || r.URL.Path != "/repos/team/build/actions/runners/1" {
					t.Error("unexpected provider operation")
					w.WriteHeader(400)
					return
				}
				query := requests.Add(1)
				if query == 2 {
					switch scenario {
					case "late-worker":
						worker.Store(true)
					case "late-service":
						if err := os.WriteFile(filepath.Join(dir, ".service"), []byte("other"), 0600); err != nil {
							t.Error(err)
						}
					case "changed-registration":
						if err := os.WriteFile(filepath.Join(dir, ".runner"), []byte("{}"), 0600); err != nil {
							t.Error(err)
						}
					}
				}
				status := "offline"
				if owner.Load() != 0 || scenario == "other-session" {
					status = "online"
				}
				if owner.Load() != 0 {
					switch scenario {
					case "lost-source":
						lost.Store(true)
					case "changed-owner":
						owner.Store(55)
					case "provider-failure":
						w.WriteHeader(403)
						return
					}
				}
				fmt.Fprintf(w, `{"id":1,"name":"xmesh-node-build-1","status":%q,"busy":%t}`, status, scenario == "provider-busy")
			})
			f := m.fleet
			// Discovery resolves the configured root, including Windows short
			// names in TEMP. Keep simulated process paths in that same form.
			node, err := filepath.EvalSymlinks(f.roots[0])
			if err != nil {
				t.Fatal(err)
			}
			root := filepath.Join(node, "ci")
			f.roots = []string{root}
			dir = filepath.Join(root, "build", "1")
			other := filepath.Join(root, "build", "2")
			writeClassicRegistration(t, dir, 1)
			writeClassicRegistration(t, other, 2)
			original, err := os.ReadFile(filepath.Join(dir, ".runner"))
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(filepath.Join(dir, "_work"), 0700); err != nil {
				t.Fatal(err)
			}
			cache := filepath.Join(dir, "_work", "cache")
			if err := os.WriteFile(cache, []byte("original"), 0600); err != nil {
				t.Fatal(err)
			}
			f.classic = &classicTakeover{
				protects: func(_ context.Context, got string) bool { return !lost.Load() && got == node },
				private:  func(string, bool) bool { return true },
				processes: func(_ context.Context, d string) (classicProcesses, error) {
					p := classicProcesses{worker: worker.Load()}
					if d == other {
						p.listeners = []int{22}
					} else if pid := owner.Load(); pid != 0 {
						p.listeners = []int{int(pid)}
					}
					return p, nil
				},
			}
			f.running = func(context.Context, string, bool) (bool, error) { return worker.Load(), nil }
			f.service = func(context.Context, external, string) (handoff, error) { return handoff{state: "stopped"}, nil }
			f.prepare = func(context.Context, request, string, bool) error {
				t.Fatal("reconfigured existing registration")
				return nil
			}
			f.start = func(ctx context.Context, in request, path string, emit func(string)) (*listener, error) {
				if path != dir || in.Source.Secret != "" || in.Name != "xmesh-node-build-1" || !owner.CompareAndSwap(0, 42) {
					t.Fatal("invalid listener launch")
				}
				starts.Add(1)
				p, err := fakeStart(ctx, in, path, emit)
				if scenario != "unexpected-child" {
					p.pid = 42
				}
				closeListener := p.cancel
				p.cancel = sync.OnceFunc(func() { owner.CompareAndSwap(42, 0); closeListener() })
				return p, err
			}
			list := manage(t, m, "discover", struct{}{}, "").External
			if len(list) != 2 || requests.Load() != 0 || !absent(filepath.Join(dir, ".xmesh-manager.lock")) {
				t.Fatal("discovery had side effects")
			}
			var id string
			for _, b := range list {
				if b.TakeoverState == "classic_ready" && b.Name == "xmesh-node-build-1" {
					id = b.ID
				}
				if b.Name == "xmesh-node-build-2" && b.TakeoverState != "windows_active" {
					t.Fatalf("sibling state = %q, want windows_active", b.TakeoverState)
				}
			}
			if id == "" {
				t.Fatal("missing eligible slot")
			}
			in := request{ID: id, Mode: "host", Source: sample("github").Source}
			want := map[string]string{"late-worker": "ci_busy", "late-service": "ci_runner_unverified", "provider-busy": "ci_busy", "other-session": "ci_runner_unverified", "changed-owner": "ci_runner_unverified", "changed-registration": "ci_runner_unverified", "lost-source": "ci_runner_unverified", "unexpected-child": "ci_runner_unverified", "provider-failure": "ci_source_forbidden"}[scenario]
			res := manage(t, m, "takeover", in, want)
			if want != "" {
				if len(f.items) != 0 || !absent(filepath.Join(f.dir, fleetFile)) {
					t.Fatal("failed adoption became durable")
				}
				if scenario == "changed-owner" {
					if owner.Load() != 55 {
						t.Fatal("foreign listener stopped")
					}
				} else if owner.Load() != 0 {
					t.Fatal("leaked listener")
				}
				switch scenario {
				case "late-worker", "late-service", "other-session", "provider-busy", "changed-registration":
					if starts.Load() != 0 {
						t.Fatal("unsafe launch")
					}
				default:
					if starts.Load() != 1 {
						t.Fatal("did not exercise rollback")
					}
				}
			} else {
				if len(res.Runners) != 1 || !res.Runners[0].Adopted || res.Runners[0].Status != "online" || !res.Runners[0].Autostart {
					t.Fatal("unexpected result")
				}
				manage(t, m, "takeover", in, "")
				if requests.Load() != 3 || starts.Load() != 1 {
					t.Fatal("duplicate takeover")
				}
				data, err := os.ReadFile(filepath.Join(f.dir, fleetFile))
				if err != nil || strings.Contains(string(data), in.Source.Secret) || strings.Contains(string(data), filepath.Base(node)+"/ci") {
					t.Fatal("unsafe record", err)
				}
				args := map[string]string{"id": id}
				for _, op := range []string{"pause", "resume", "repair", "restart", "unbind"} {
					manage(t, m, op, args, "")
				}
				if len(f.items) != 0 || owner.Load() != 0 || starts.Load() != 4 {
					t.Fatal("lifecycle")
				}
			}
			if raw, err := os.ReadFile(cache); err != nil || string(raw) != "original" {
				t.Fatal("cache changed")
			}
			if raw, err := os.ReadFile(filepath.Join(dir, ".runner")); scenario != "changed-registration" && (err != nil || !reflect.DeepEqual(original, raw)) {
				t.Fatal("registration changed")
			}
			if !absent(filepath.Join(other, ".xmesh-manager.lock")) {
				t.Fatal("claimed sibling")
			}
		})
	}
}
