//go:build !windows

package saasci

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tzf1003/xmesh/internal/ci"
)

// Exercise the actual archive verifier, config script, listener and removal
// script. Fail the process if it received credentials intended for another step.
const checkEnvironment = `#!/bin/sh
set -eu
test -z "${XMESH_SAAS_CI_GITHUB_TOKEN+x}${XMESH_SAAS_CI_ALLOWED_REPOS+x}${GH_TOKEN+x}${GITHUB_TOKEN+x}"
`

const fakeConfig = checkEnvironment + `
if [ "$1" = remove ]; then
  test "$#" = 1 && test "$ACTIONS_RUNNER_INPUT_TOKEN" = remove_ticket || exit 1
  test -f .runner
  rm .runner
  touch ../../../removed
  exit 0
fi
test "$#" = 10
test "$ACTIONS_RUNNER_INPUT_TOKEN" = register_ticket
test "$1 $2 $3 $4" = "--unattended --url https://github.com/team/build --name"
test "$6 $7 $8 $9 ${10}" = "--labels xmesh,xmesh-saas --work _work --replace"
printf '{"agentName":"%s","gitHubUrl":"%s"}' "$5" "$3" > .runner
echo configured >> ../../../configured
`

const fakeListener = checkEnvironment + `
test -z "${ACTIONS_RUNNER_INPUT_TOKEN+x}"
test -f .runner
trap 'exit 0' TERM INT
echo 'Listening for Jobs'
echo 'Running job: private-job-detail'
echo 'Job private-job-detail completed with result: Succeeded'
while :; do sleep 0.05; done
`

func runnerArchive(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for name, body := range map[string]string{"config.sh": fakeConfig, "run.sh": fakeListener} {
		if err := tw.WriteHeader(&tar.Header{Name: name, Size: int64(len(body)), Mode: 0700}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

type runnerStub struct {
	server                              *httptest.Server
	repoID                              atomic.Int64
	checks, registers, removes, fetches atomic.Int32
}

func stubRunner(t *testing.T) *runnerStub {
	t.Helper()
	pat := rand.Text()
	t.Setenv(tokenEnv, pat)
	t.Setenv(allowEnv, "Team/Build, other/dev")
	t.Setenv("GH_TOKEN", rand.Text())
	t.Setenv("GITHUB_TOKEN", rand.Text())
	t.Setenv("ACTIONS_RUNNER_INPUT_TOKEN", rand.Text())
	data := runnerArchive(t)
	platform, ok := ci.Platform()
	if !ok {
		t.Skip("runner unavailable on this platform")
	}
	s := &runnerStub{}
	s.repoID.Store(42)
	s.server = httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RawQuery != "" || r.TLS == nil {
			t.Error("unexpected query or transport")
		}
		auth := r.Header.Get("Authorization")
		switch r.Method + " " + r.Host + r.URL.Path {
		case "GET api.github.com/repos/actions/runner/releases/latest":
			if auth != "" {
				t.Error("credential on release lookup")
			}
			fmt.Fprintf(w, `{"tag_name":"v2.0.0","body":"<!-- BEGIN SHA %s -->%x<!-- END SHA -->","assets":[{"name":"actions-runner-%s-2.0.0.tar.gz","browser_download_url":"https://github.com/actions/runner/test-archive"}]}`, platform, sha256.Sum256(data), platform)
		case "GET github.com/actions/runner/test-archive":
			if auth != "" {
				t.Error("credential on release download")
			}
			s.fetches.Add(1)
			w.Write(data)
		default:
			if r.Host != "api.github.com" || auth != "Bearer "+pat {
				t.Error("unexpected repository authorization")
			}
			switch r.Method + " " + r.URL.Path {
			case "GET /repos/team/build":
				s.checks.Add(1)
				fmt.Fprintf(w, `{"id":%d,"full_name":"Team/Build","private":true}`, s.repoID.Load())
			case "POST /repos/team/build/actions/runners/registration-token":
				s.registers.Add(1)
				w.WriteHeader(http.StatusCreated)
				fmt.Fprint(w, `{"token":"register_ticket"}`)
			case "POST /repos/team/build/actions/runners/remove-token":
				s.removes.Add(1)
				w.WriteHeader(http.StatusCreated)
				fmt.Fprint(w, `{"token":"remove_ticket"}`)
			default:
				t.Error("unexpected GitHub request")
				w.WriteHeader(http.StatusNotFound)
			}
		}
	}))
	return s
}

func waitFor(t *testing.T, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if condition() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("runner did not reach expected state")
}

func waitIdle(t *testing.T, m *Manager) Runner {
	t.Helper()
	waitFor(t, func() bool {
		view := m.core.Bindings()
		return len(view) == 1 && len(view[0].Instances) == 1 && view[0].Instances[0].LastResult != nil && view[0].Instances[0].State == "idle"
	})
	return m.Status()[0]
}

// conformance: CTR-CTL-15
func TestRunnerRegistrationAndRemoval(t *testing.T) {
	s := stubRunner(t)
	dir := t.TempDir()
	m := testManager(t, t.Context(), dir, s.server)
	for _, repo := range []string{"TEAM/build", "team/BUILD"} {
		if err := m.Bind(t.Context(), repo); err != nil {
			t.Fatal(err)
		}
	}
	runner := waitIdle(t, m)
	if runner.Repo != "team/build" || runner.Status != "idle" || !strings.HasPrefix(runner.Name, "xmesh-saas-") || s.registers.Load() != 1 || s.fetches.Load() != 1 {
		t.Fatal("expected one idle instance and one installation")
	}
	data, err := json.Marshal(m.Status())
	var summary []map[string]string
	if err != nil || json.Unmarshal(data, &summary) != nil || len(summary) != 1 || len(summary[0]) != 3 || summary[0]["status"] != "idle" || summary[0]["repo"] != runner.Repo || summary[0]["name"] != runner.Name {
		t.Fatal("status must expose only the runner identity and lifecycle state")
	}
	instanceDir := m.core.Bindings()[0].Dir
	raw, err := os.ReadFile(filepath.Join(instanceDir, "1", ".runner"))
	if err != nil || string(raw) != `{"agentName":"`+runner.Name+`","gitHubUrl":"https://github.com/team/build"}` {
		t.Fatal("registered identity does not match status")
	}
	state, err := os.ReadFile(filepath.Join(m.dir, "bindings.json"))
	if err != nil || bytes.Contains(state, []byte(os.Getenv(tokenEnv))) || bytes.Contains(state, []byte("register_ticket")) {
		t.Fatal("expected private binding metadata only")
	}
	for range 2 {
		if err := m.Unbind(t.Context(), "team/Build"); err != nil {
			t.Fatal(err)
		}
	}
	waitFor(t, func() bool { return len(m.Status()) == 0 })
	if _, err := os.Stat(filepath.Join(m.dir, "removed")); err != nil || s.removes.Load() != 1 {
		t.Fatal("runner did not consume its removal token")
	}
	if _, err := os.Stat(instanceDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("runner directory survived unbind")
	}
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
	m = testManager(t, t.Context(), dir, s.server)
	if len(m.Status()) != 0 {
		t.Fatal("unbound instance returned on restart")
	}
}

func TestRestoreRechecksDevicePolicyAndRepositoryID(t *testing.T) {
	s := stubRunner(t)
	dir := t.TempDir()
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	m := testManager(t, ctx, dir, s.server)
	if err := m.Bind(ctx, "team/build"); err != nil {
		t.Fatal(err)
	}
	first := waitIdle(t, m)
	stop()
	waitFor(t, func() bool {
		select {
		case <-m.done:
			return true
		default:
			return false
		}
	})
	pat := os.Getenv(tokenEnv)
	t.Setenv(tokenEnv, "")
	m = testManager(t, t.Context(), dir, s.server)
	if len(m.Status()) != 0 || m.Close() != nil {
		t.Fatal("missing credential should leave stored bindings dormant")
	}
	t.Setenv(tokenEnv, pat)
	t.Setenv(allowEnv, "other/dev")
	m = testManager(t, t.Context(), dir, s.server)
	if len(m.Status()) != 0 || m.Close() != nil || s.checks.Load() != 1 {
		t.Fatal("disallowed binding reached GitHub on startup")
	}
	t.Setenv(allowEnv, "team/build")
	s.repoID.Store(77)
	m = testManager(t, t.Context(), dir, s.server)
	if !errors.Is(m.Bind(t.Context(), "team/build"), ErrNotAllowed) || m.Close() != nil || s.registers.Load() != 1 {
		t.Fatal("a replacement repository reused an existing registration")
	}
	s.repoID.Store(42)
	m = testManager(t, t.Context(), dir, s.server)
	if waitIdle(t, m) != first || s.fetches.Load() != 1 || s.removes.Load() != 0 {
		t.Fatal("expected the existing registration and cached package")
	}
	if marker, err := os.ReadFile(filepath.Join(m.dir, "configured")); err != nil || string(marker) != "configured\n" {
		t.Fatal("runner registered more than once")
	}
}
