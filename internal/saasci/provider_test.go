package saasci

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/tzf1003/xmesh/internal/saaswire"
)

func TestProviderTicket(t *testing.T) {
	for _, tc := range []struct{ vendor, host, path, header, auth string }{
		{"github", "api.github.com", "/repos/team/build/actions/runners/registration-token", "Authorization", "Bearer private-value"},
		{"gitlab", "ci.example", "/api/v4/user/runners", "PRIVATE-TOKEN", "private-value"},
		{"gitea", "ci.example", "/api/v1/repos/team/build/actions/runners/registration-token", "Authorization", "token private-value"},
		{"forgejo", "", "", "", ""},
	} {
		t.Run(tc.vendor, func(t *testing.T) {
			in := sample(tc.vendor)
			in.Labels = []string{"linux", "arm64"}
			m := sandbox(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Host != tc.host || r.URL.Path != tc.path || r.Method != "POST" || r.Header.Get(tc.header) != tc.auth {
					t.Errorf("wrong registration endpoint %s %s", r.Host, r.URL.Path)
				}
				if tc.vendor == "gitlab" && (r.FormValue("runner_type") != "project_type" || r.FormValue("project_id") != "42" || r.FormValue("tag_list") != "linux,arm64") {
					t.Error("gitlab registration form")
				}
				fmt.Fprint(w, `{"token":"issued"}`)
			})
			tok, err := m.fleet.ticket(t.Context(), in)
			want := "issued"
			if tc.vendor == "forgejo" {
				want = in.Source.Secret
			}
			if err != nil || tok != want {
				t.Fatal("ticket", err)
			}
			v := registration(in, tok, "_work")
			if strings.Contains(strings.Join(v.args, " "), tok) || !strings.Contains(strings.Join(v.env, " ")+v.input, tok) {
				t.Fatal("credential channel")
			}
			t.Setenv("XMESH_SAAS_CI_"+strings.ToUpper(tc.vendor)+"_IMAGE", "ci@sha256:"+strings.Repeat("b", 64))
			t.Setenv("CLOUD_SECRET", "forbidden")
			dir := t.TempDir()
			cmd, _, err := command(t.Context(), in, dir, v)
			if err != nil {
				t.Fatal(err)
			}
			args := strings.Join(cmd.Args, " ")
			if !strings.Contains(args, "--pull=never") || !strings.Contains(args, "--cap-drop=ALL") || strings.Count(args, "--mount") != 1 || strings.Contains(args, "docker.sock") || strings.Contains(args, tok) || strings.Contains(strings.Join(cmd.Env, " "), "forbidden") {
				t.Fatal("unsafe isolation")
			}
			in.Mode = "host"
			cmd, _, err = command(t.Context(), in, dir, daemon(in))
			if err != nil || cmd.Args[0] != program(in, dir) || strings.Contains(strings.Join(cmd.Env, " "), tok) {
				t.Fatal("listener environment")
			}
		})
	}
}
func TestRedirectAndScope(t *testing.T) {
	var redirect atomic.Bool
	m := sandbox(t, func(w http.ResponseWriter, r *http.Request) {
		if redirect.Load() {
			if r.Host != "api.github.com" {
				t.Error("redirect followed")
			}
			w.Header().Set("Location", "https://other.example")
			w.WriteHeader(307)
			return
		}
		switch r.URL.Path {
		case "/user/repos":
			fmt.Fprint(w, `[{"full_name":"o/public","private":false,"permissions":{"admin":true}},{"full_name":"o/private","private":true,"permissions":{"admin":true}},{"full_name":"o/view"},{"full_name":"../x","permissions":{"admin":true}}]`)
		case "/user/memberships/orgs":
			fmt.Fprint(w, `[{"role":"admin","organization":{"login":"org"}},{"role":"member","organization":{"login":"other"}}]`)
		default:
			t.Error("unexpected API")
		}
	})
	in := sample("github")
	want := []target{{"repo", "o/public"}, {"repo", "o/private"}, {"org", "org"}}
	for _, scope := range []string{"", "org"} {
		in.Source.Scope = scope
		if scope != "" {
			in.Source.Target = "org"
			want = want[2:]
		}
		out, code := m.fleet.targets(t.Context(), in.Source)
		if code != "" || !slices.Equal(out.(map[string]any)["targets"].([]target), want) {
			t.Fatal("target scope", code)
		}
	}
	redirect.Store(true)
	if _, err := m.fleet.ticket(t.Context(), in); !errors.Is(err, ErrNotAllowed) {
		t.Fatal("redirect")
	}
}
func TestGitLabOnlyDetachesOwnManager(t *testing.T) {
	var calls atomic.Int32
	m := sandbox(t, func(w http.ResponseWriter, r *http.Request) {
		var payload map[string]string
		if r.URL.Path != "/api/v4/runners/managers" || r.Method != "DELETE" || json.NewDecoder(r.Body).Decode(&payload) != nil || len(payload) != 2 || payload["token"] != "rotated" || !managerID.MatchString(payload["system_id"]) {
			t.Error("wrong manager operation")
		}
		if calls.Add(1) == 2 {
			w.WriteHeader(403)
			return
		}
		w.WriteHeader(204)
	})
	f := m.fleet
	in := sample("gitlab")
	in.Source.AuthType = "runner_token"
	in.Concurrency = 2
	f.prepare = func(_ context.Context, _ request, dir string, _ bool) error {
		return os.WriteFile(filepath.Join(dir, "config.toml"), []byte("[[runners]]\nurl='https://ci.example'\ntoken='rotated'\n"), 0600)
	}
	manage(t, m, "install", in, "")
	id := map[string]string{"id": in.ID}
	i := f.items[in.ID]
	if i.ManagerIDs[0] == i.ManagerIDs[1] {
		t.Fatal("shared identity")
	}
	path := filepath.Join(i.slot(0), ".runner_system_id")
	if os.WriteFile(path, []byte("other"), 0600) != nil {
		t.Fatal("fixture")
	}
	manage(t, m, "remove", id, "ci_not_allowed")
	if calls.Load() != 0 {
		t.Fatal("unverified ID")
	}
	if os.WriteFile(path, []byte(i.ManagerIDs[0]), 0600) != nil {
		t.Fatal("fixture")
	}
	manage(t, m, "remove", id, "ci_not_allowed")
	if !i.Paused || i.Detached != 1 {
		t.Fatal("retry state")
	}
	manage(t, m, "resume", id, "ci_not_allowed")
	manage(t, m, "remove", id, "")
	if calls.Load() != 3 || realDir(i.dir) {
		t.Fatal("partial retry")
	}
}
func TestPrepareRestart(t *testing.T) {
	m := sandbox(t, nil)
	in := sample("github")
	in.Concurrency = 2
	manage(t, m, "install", in, "")
	i := m.fleet.items[in.ID]
	p := i.processes[1]
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if !errors.Is(m.PrepareRestart(ctx), context.Canceled) {
		t.Fatal("cancelled restart")
	}
	m.fleet.gate <- struct{}{}
	busy := m.Busy()
	err := m.PrepareRestart(t.Context())
	<-m.fleet.gate
	if !busy || !errors.Is(err, ErrBusy) {
		t.Fatal("in-flight restart")
	}
	p.Write([]byte("Running job: build\n"))
	if !errors.Is(m.PrepareRestart(t.Context()), ErrBusy) {
		t.Fatal("interrupted busy")
	}
	for _, slot := range i.processes {
		select {
		case <-slot.done:
			t.Fatal("interrupted listener")
		default:
		}
	}
	p.Write([]byte("Job build completed with result: succeeded\n"))
	if err := m.PrepareRestart(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := m.PrepareRestart(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, slot := range i.processes {
		select {
		case <-slot.done:
		default:
			t.Fatal("listener still running")
		}
	}
	manage(t, m, "pause", map[string]string{"id": in.ID}, "ci_busy")
	m.CancelRestart()
	if i.Paused || i.processes[1] == p || i.state() != "online" {
		t.Fatal("failed restart recovery")
	}
	manage(t, m, "pause", map[string]string{"id": in.ID}, "")
	if err := m.PrepareRestart(t.Context()); err != nil {
		t.Fatal(err)
	}
	m.CancelRestart()
	if i.state() != "paused" {
		t.Fatal("pause lost")
	}
}
func TestDockerRequired(t *testing.T) {
	in := sample("github")
	t.Setenv("XMESH_SAAS_CI_GITHUB_IMAGE", "vendor:latest")
	if !errors.Is(preflight(in), ErrUnavailable) {
		t.Fatal("mutable image")
	}
	if _, _, err := command(t.Context(), in, t.TempDir(), daemon(in)); !errors.Is(err, ErrUnavailable) {
		t.Fatal("implicit fallback")
	}
	m := sandbox(t, nil)
	raw, _ := json.Marshal(in)
	if _, code := m.Manage(t.Context(), saaswire.Command{Action: "ci.validate", Input: raw}); code != "ci_unavailable" {
		t.Fatal(code)
	}
}
