package saasci

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
)

func writeClassicRegistration(t *testing.T, path string, id int) {
	t.Helper()
	if err := os.MkdirAll(path, 0700); err != nil {
		t.Fatal(err)
	}
	raw := fmt.Sprintf(`{"agentId":%d,"agentName":"xmesh-node-build-%d","gitHubUrl":"https://github.com/team/build","workFolder":"_work"}`, id, id)
	if err := os.WriteFile(filepath.Join(path, ".runner"), []byte("\xef\xbb\xbf"+raw), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestClassicUserRunnerDiscovery(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("APPDATA", filepath.Join(home, "AppData", "Roaming"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "custom config"))
	t.Setenv("XMESH_SAAS_CI_RUNNER_DIRS", "")
	t.Setenv(allowEnv, "")
	t.Setenv(tokenEnv, "")
	config, err := os.UserConfigDir()
	if err != nil {
		t.Fatal(err)
	}
	m := testManager(t, t.Context(), t.TempDir(), httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		t.Error("local discovery contacted the provider")
		w.WriteHeader(http.StatusForbidden)
	})))
	if got := manage(t, m, "list", struct{}{}, ""); len(got.External) != 0 {
		t.Fatal("unexpected initial runner")
	}
	node := filepath.Join(config, "xmesh", "node")
	ci := filepath.Join(node, "ci")
	for i := 1; i <= 3; i++ {
		writeClassicRegistration(t, filepath.Join(ci, "build", fmt.Sprint(i)), i)
	}
	writeClassicRegistration(t, filepath.Join(config, "xmesh", "second", "ci", "other", "1"), 4)
	writeClassicRegistration(t, filepath.Join(node, "workspace"), 5)
	writeClassicRegistration(t, filepath.Join(config, "xmesh", ".hidden", "ci"), 6)
	writeClassicRegistration(t, filepath.Join(ci, "build", "nested", "not-a-slot"), 7)
	if !slices.Contains(discoveryRoots(), ci) {
		t.Fatal("missing per-node CI root")
	}
	for _, op := range []string{"list", "discover", "discover"} {
		got := manage(t, m, op, struct{}{}, "")
		if len(got.Runners) != 0 || len(got.External) != 4 {
			t.Fatalf("%s returned %d managed and %d external", op, len(got.Runners), len(got.External))
		}
		var names []string
		for _, r := range got.External {
			if r.Managed || r.Adopted || r.Target != "team/build" || r.Status != "external" ||
				runtime.GOOS == "windows" && r.TakeoverState != "classic_source" {
				t.Fatal("unexpected ownership, platform state or repository")
			}
			names = append(names, r.Name)
		}
		slices.Sort(names)
		for i, name := range names {
			if name != fmt.Sprintf("xmesh-node-build-%d", i+1) {
				t.Fatal("wrong registration", name)
			}
		}
	}
	override := filepath.Join(home, "custom")
	writeClassicRegistration(t, override, 8)
	t.Setenv("XMESH_SAAS_CI_RUNNER_DIRS", override)
	if found := m.fleet.discover(); len(found) != 1 || found[0].agentID != 8 {
		t.Fatal("explicit discovery directory must override defaults")
	}
}

func TestUnmanagedWindowsPathRejectsTakeover(t *testing.T) {
	m := sandbox(t, nil)
	m.fleet.classic = &classicTakeover{}
	dir := m.fleet.roots[0]
	writeClassicRegistration(t, dir, 1)
	got := manage(t, m, "discover", struct{}{}, "")
	if len(got.External) != 1 || got.External[0].TakeoverState != "external_path" {
		t.Fatal("missing read-only state")
	}
	in := request{ID: got.External[0].ID, Source: sample("github").Source, Mode: "host"}
	manage(t, m, "takeover", in, "ci_not_allowed")
	ext, ok := m.fleet.find(in.ID)
	if !ok {
		t.Fatal("registration missing")
	}
	saved := &instance{record: record{Request: in, Adopted: true}}
	if err := m.fleet.claim(t.Context(), saved, ext); err != ErrNotAllowed || saved.lease != nil {
		t.Fatal("claimed registration during restore", err)
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 1 || entries[0].Name() != ".runner" || len(m.fleet.items) != 0 {
		t.Fatal("read-only registration changed", err)
	}
}

func TestClassicDiscoveryDirectoryScope(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XMESH_SAAS_CI_RUNNER_DIRS", "")
	for _, path := range []string{"AppData/Roaming", "Library/Application Support", ".config"} {
		t.Run(path, func(t *testing.T) {
			base := filepath.Join(t.TempDir(), filepath.FromSlash(path))
			root := filepath.Join(base, "xmesh")
			ci := filepath.Join(root, "node", "ci")
			writeClassicRegistration(t, filepath.Join(ci, "repo", "1"), 1)
			foreign := t.TempDir()
			writeClassicRegistration(t, filepath.Join(foreign, "ci"), 2)
			if err := os.MkdirAll(filepath.Join(root, "other"), 0700); err != nil {
				t.Fatal(err)
			}
			for _, dst := range []string{filepath.Join(root, "alias"), filepath.Join(root, "other", "ci")} {
				if err := os.Symlink(foreign, dst); err != nil && runtime.GOOS != "windows" {
					t.Fatal(err)
				}
			}
			roots := classicCIRoots(base)
			if !slices.Equal(roots, []string{ci}) {
				t.Fatal("unexpected classic roots", roots)
			}
			f := fleet{ctx: t.Context(), roots: append(roots, ci), dir: t.TempDir()}
			if got := f.discover(); len(got) != 1 || got[0].agentID != 1 {
				t.Fatal("duplicate or missing external registration")
			}
		})
	}
}
