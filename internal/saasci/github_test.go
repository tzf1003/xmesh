package saasci

import (
	"context"
	"crypto/rand"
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
)

// Every request, including downloads and redirects, stays in the test server's
// in-memory network. Use the same host selection as the production clients.
func testManager(t *testing.T, ctx context.Context, dir string, server *httptest.Server) *Manager {
	t.Helper()
	m, err := newManager(ctx, dir, server.Client().Transport, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := m.Close(); err != nil {
			t.Error(err)
		}
	})
	return m
}

func TestLocalPolicyPrecedesGitHub(t *testing.T) {
	t.Setenv(tokenEnv, rand.Text())
	t.Setenv(allowEnv, "Team/Build,team/.github")
	srv := httptest.NewTestServer(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("disallowed operation reached GitHub")
	}))
	m := testManager(t, t.Context(), t.TempDir(), srv)
	for _, input := range []string{
		"", "team", "team/", "/build", "team/*", "*/build", "team/Build-X", "other/build", "team/build/part",
		"../build", "team/.", "team/..", "team/%2e%2e", `team\build`, "team/build.git", "team/build?x", "team/build#ref",
		"https://github.com/team/build", "git@github.com:team/build", "team/build;echo", "team/build\n", " team/build",
		"team/$(id)", "team/build --help", "team/build\x00", "-team/build", "team-/build", "a--b/build", "teaK/build",
		strings.Repeat("a", 40) + "/build", "team/" + strings.Repeat("a", 101),
	} {
		if !errors.Is(m.Bind(t.Context(), input), ErrNotAllowed) || !errors.Is(m.Unbind(t.Context(), input), ErrNotAllowed) {
			t.Errorf("policy accepted %q", input)
		}
	}
	for _, invalid := range []string{"team/*", "https://github.com/team/build", "team/..", "team/build,", "team/build;echo", "team/build.git"} {
		if _, err := allowlist("team/build," + invalid); !errors.Is(err, ErrNotAllowed) {
			t.Error("partially accepted an invalid allowlist")
		}
	}
	if len(m.Status()) != 0 {
		t.Fatal("denied operation created a runner")
	}
}

const privateRepo = `{"id":42,"full_name":"Team/Build","private":true}`

func TestGitHubRejection(t *testing.T) {
	pat := rand.Text()
	t.Setenv(tokenEnv, pat)
	t.Setenv(allowEnv, "team/build")
	for _, tc := range []struct {
		name string
		code int
		body string
		want error
	}{
		{"public", 200, `{"id":42,"full_name":"team/build","private":false}`, ErrNotAllowed},
		{"renamed", 200, `{"id":42,"full_name":"other/build","private":true}`, ErrNotAllowed},
		{"archived", 200, `{"id":42,"full_name":"team/build","private":true,"archived":true}`, ErrNotAllowed},
		{"redirect", 307, "", errGitHub},
		{"credential refused", 401, pat, errGitHub},
		{"metadata malformed", 200, "{", errGitHub},
		{"registration refused", 200, privateRepo, errGitHub},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var requests atomic.Int32
			srv := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				if r.Host != "api.github.com" || r.Header.Get("Authorization") != "Bearer "+pat {
					t.Error("unexpected destination or authorization")
				}
				if r.Method == "GET" && r.URL.Path == "/repos/team/build" {
					w.Header().Set("Location", "https://api.github.com/repos/other/build")
					w.WriteHeader(tc.code)
					fmt.Fprint(w, tc.body)
					return
				}
				if tc.body != privateRepo || r.Method != "POST" || r.URL.Path != "/repos/team/build/actions/runners/registration-token" {
					t.Error("unexpected API call after refusal")
				}
				http.Error(w, pat, http.StatusForbidden)
			}))
			m := testManager(t, t.Context(), t.TempDir(), srv)
			err := m.Bind(t.Context(), "Team/Build")
			if !errors.Is(err, tc.want) || strings.Contains(err.Error(), pat) || len(m.Status()) != 0 {
				t.Fatal("GitHub refusal must yield a safe error and no runner")
			}
			if _, err := os.Stat(filepath.Join(m.dir, "bindings.json")); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("failed bind persisted state")
			}
			want := int32(1)
			if tc.body == privateRepo {
				want++
			}
			if requests.Load() != want {
				t.Fatalf("got %d requests, want %d", requests.Load(), want)
			}
		})
	}
}

func TestShutdownCancelsPendingBind(t *testing.T) {
	t.Setenv(tokenEnv, rand.Text())
	t.Setenv(allowEnv, "team/build")
	started := make(chan struct{})
	srv := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		<-r.Context().Done()
	}))
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	m := testManager(t, ctx, t.TempDir(), srv)
	result := make(chan error, 1)
	go func() { result <- m.Bind(t.Context(), "team/build") }()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("metadata request did not start")
	}
	queued, expire := context.WithTimeout(t.Context(), 30*time.Millisecond)
	defer expire()
	if !errors.Is(m.Unbind(queued, "team/build"), context.DeadlineExceeded) {
		t.Fatal("queued unbind did not respect its own deadline")
	}
	cancel()
	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) {
			t.Fatal("pending operation did not observe shutdown")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("shutdown did not cancel pending operation")
	}
	if m.Close() != nil || !errors.Is(m.Bind(t.Context(), "team/build"), context.Canceled) || len(m.Status()) != 0 {
		t.Fatal("inconsistent state after Close")
	}
}

func TestShutdownInterruptsInstall(t *testing.T) {
	t.Setenv(tokenEnv, rand.Text())
	t.Setenv(allowEnv, "team/build")
	started := make(chan struct{}, 1)
	srv := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/team/build":
			fmt.Fprint(w, privateRepo)
		case "/repos/team/build/actions/runners/registration-token":
			fmt.Fprint(w, `{"token":"temporary"}`)
		case "/repos/actions/runner/releases/latest":
			started <- struct{}{}
			select {
			case <-r.Context().Done():
			case <-time.After(5 * time.Second):
				t.Error("shutdown left a package request running")
			}
		default:
			t.Error("unexpected request")
		}
	}))
	m := testManager(t, t.Context(), t.TempDir(), srv)
	if err := m.Bind(t.Context(), "team/build"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("installation did not start")
	}
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestRejectUnsafeState(t *testing.T) {
	t.Setenv(tokenEnv, rand.Text())
	t.Setenv(allowEnv, "team/build")
	srv := httptest.NewTestServer(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("invalid saved state reached GitHub")
	}))
	dir := t.TempDir()
	m := testManager(t, t.Context(), dir, srv)
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
	for _, data := range []string{
		`{"team/build":{"id":"../unsafe","repo_id":42}}`,
		`{"team/build":{"id":"abcdefghijklmnopqrstuvwxyz","repo_id":42,"dir":"other"}}`,
		`{"team/build":{"id":"abcdefghijklmnopqrstuvwxyz","repo_id":42},"team/build":{}}`,
	} {
		if err := os.WriteFile(filepath.Join(m.dir, "bindings.json"), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		if got, err := newManager(t.Context(), dir, srv.Client().Transport, nil); got != nil || !errors.Is(err, errState) {
			t.Fatal("accepted untrusted state or leaked the directory lock")
		}
	}
}
