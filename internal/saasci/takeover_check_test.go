package saasci

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/tzf1003/xmesh/internal/saaswire"
)

func checkCandidate(t *testing.T, m *Manager, id string, s saaswire.CISource, want string) {
	t.Helper()
	raw, err := json.Marshal(request{ID: id, Source: s})
	if err != nil {
		t.Fatal(err)
	}
	result, code := m.Manage(t.Context(), saaswire.Command{Action: "ci.takeover_check", Input: raw})
	if code != want || code != "" && saaswire.ErrorCode(code) != code {
		t.Fatalf("check returned %q, want %q", code, want)
	}
	out, _ := json.Marshal(result)
	if code == "" && string(out) != `{"ok":true}` || code != "" && result != nil {
		t.Fatal("unexpected check response")
	}
}

// conformance: CON-SAAS-03
func TestTakeoverSourceCheck(t *testing.T) {
	const good = `{"id":1,"name":"xmesh-node-build-1","status":"offline","busy":false}`
	for _, tc := range []struct {
		name               string
		status, collection int
		body, want         string
	}{
		{"idle", 200, 0, good, ""},
		{"unauthorized", 401, 0, "", "ci_source_unauthorized"},
		{"forbidden", 403, 0, "", "ci_source_forbidden"},
		{"hidden", 404, 404, "", "ci_source_forbidden"},
		{"missing", 404, 200, `{"total_count":1,"runners":[{"id":21}]}`, "ci_registration_missing"},
		{"empty", 404, 200, `{"total_count":0,"runners":[]}`, "ci_registration_missing"},
		{"invalid collection", 404, 200, `{}`, "ci_unavailable"},
		{"inconsistent collection", 404, 200, `{"total_count":1,"runners":[{"id":1}]}`, "ci_unavailable"},
		{"limited", 429, 0, "", "ci_provider_limited"},
		{"secondary limit", 403, 0, "", "ci_provider_limited"},
		{"collection limited", 404, 429, "", "ci_provider_limited"},
		{"unavailable", 502, 0, "", "ci_unavailable"},
		{"other ID", 200, 0, `{"id":2,"name":"xmesh-node-build-1","status":"offline","busy":false}`, "ci_runner_mismatch"},
		{"other name", 200, 0, `{"id":1,"name":"other","status":"offline","busy":false}`, "ci_runner_mismatch"},
		{"busy", 200, 0, `{"id":1,"name":"xmesh-node-build-1","status":"online","busy":true}`, "ci_busy"},
		{"no busy flag", 200, 0, `{"id":1,"name":"xmesh-node-build-1","status":"offline"}`, "ci_runner_unverified"},
		{"other session", 200, 0, `{"id":1,"name":"xmesh-node-build-1","status":"online","busy":false}`, "ci_runner_unverified"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := sample("github").Source
			s.Repo = "Team/Build"
			var reads atomic.Int32
			m := sandbox(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Host != "api.github.com" || r.Method != "GET" || r.Header.Get("Authorization") != "Bearer "+s.Secret {
					t.Error("unexpected origin, method or source")
				}
				status := tc.status
				path := "/repos/team/build/actions/runners/1"
				if n := reads.Add(1); n > 1 {
					if n != 2 || tc.collection == 0 {
						t.Error("unexpected extra request")
						w.WriteHeader(500)
						return
					}
					status = tc.collection
					path = "/repos/team/build/actions/runners?per_page=1"
				}
				if r.URL.RequestURI() != path {
					t.Error("wrong runner endpoint")
				}
				if tc.name == "secondary limit" {
					w.Header().Set("Retry-After", "45")
				}
				w.WriteHeader(status)
				if status == 200 {
					fmt.Fprint(w, tc.body)
				} else {
					fmt.Fprint(w, s.Secret)
				}
			})
			f := m.fleet
			f.service = func(_ context.Context, _ external, backup string) (handoff, error) {
				if backup != "" {
					t.Fatal("preview wrote a service backup")
				}
				return handoff{state: "stopped"}, nil
			}
			dir := filepath.Join(f.roots[0], "1")
			writeClassicRegistration(t, dir, 1)
			id := f.discover()[0].ID
			wrong := s
			wrong.Repo = "team/other"
			checkCandidate(t, m, id, wrong, "ci_source_mismatch")
			checkCandidate(t, m, "external-unknown", s, "ci_runner_unverified")
			if reads.Load() != 0 {
				t.Fatal("queried an unmatched repository")
			}
			checkCandidate(t, m, id, s, tc.want)
			if reads.Load() != 1 && tc.collection == 0 || reads.Load() != 2 && tc.collection != 0 {
				t.Fatal("unexpected read count")
			}
			files, err := os.ReadDir(dir)
			if err != nil || len(files) != 1 || files[0].Name() != ".runner" || len(f.items) > 0 || !absent(filepath.Join(m.dir, fleetFile)) {
				t.Fatal("preview changed state")
			}
		})
	}
}

func TestTakeoverPreviewSharesAdmission(t *testing.T) {
	m := sandbox(t, nil)
	f := m.fleet
	writeClassicRegistration(t, filepath.Join(f.roots[0], "1"), 1)
	ext := f.discover()[0]
	in := request{ID: ext.ID, Source: sample("github").Source, Mode: "host"}
	in.Source.Repo = "Team/Build"
	in.Source.Target = "Team/Build"
	in.Source.Scope = "repo"
	normalized := takeoverRequest(in, ext)
	if normalized.Source.Target != ext.Repo || normalized.Source.Repo != ext.Repo || normalized.Target != ext.Repo {
		t.Fatal("saved scope must match the registration on older agents")
	}
	other := normalized
	other.Source.Secret = ""
	other.ID = "other"
	other.Target = "TEAM/BUILD"
	f.items[other.ID] = &instance{record: record{Request: other}}
	defer clear(f.items)
	reject := func(code string) {
		t.Helper()
		checkCandidate(t, m, ext.ID, in.Source, code)
		manage(t, m, "takeover", in, code)
	}
	reject("revision_conflict")
	other.Name = "other"
	other.Source.Revision++
	f.items[other.ID].Request = other
	reject("revision_conflict")
	for n := len(f.items); n < 48; n++ {
		f.items[fmt.Sprint(n)] = &instance{}
	}
	reject("agent_busy")
}

func TestTakeoverRechecksAfterPreview(t *testing.T) {
	var busy atomic.Bool
	m := sandbox(t, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"id":1,"name":"xmesh-node-build-1","status":"offline","busy":%t}`, busy.Load())
	})
	m.fleet.service = func(context.Context, external, string) (handoff, error) { return handoff{state: "stopped"}, nil }
	dir := filepath.Join(m.fleet.roots[0], "1")
	writeClassicRegistration(t, dir, 1)
	id := m.fleet.discover()[0].ID
	s := sample("github").Source
	checkCandidate(t, m, id, s, "")
	busy.Store(true)
	manage(t, m, "takeover", request{ID: id, Source: s, Mode: "host"}, "ci_busy")
	if !absent(filepath.Join(dir, ".xmesh-manager.lock")) || len(m.fleet.items) != 0 {
		t.Fatal("busy runner claimed")
	}
}
