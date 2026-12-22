package hostportal

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeSaaSExport(t *testing.T, root, version string) string {
	t.Helper()
	dir := filepath.Join(root, version)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	write := func(name, content string) string {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
		return fmt.Sprintf("%x", sha256.Sum256([]byte(content)))
	}
	asset := func(name string) string { return write(name, version+"/"+name) }
	raw, err := json.Marshal(map[string]any{
		"version": version, "takeover": true, "github_fallback": true,
		"sha256": map[string]string{
			"linux-amd64": asset("xmesh-saas-linux-amd64"), "windows-arm64": asset("xmesh-saas-windows-arm64.exe"),
		},
		"installers": map[string]string{
			"install-saas.sh": asset("install-saas.sh"), "install-saas.ps1": asset("install-saas.ps1"),
		},
		"verification": map[string]string{
			"saas-manifest.json": asset("saas-manifest.json"), "saas-manifest.json.sig": asset("saas-manifest.json.sig"),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	write("unlisted", "private")
	if err := os.WriteFile(filepath.Join(root, "manifest.json"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestSaaSArchivedDownloads(t *testing.T) {
	root := t.TempDir()
	const current, previous, old = "v0.1.0-saas.23", "v0.1.0-saas.22", "v0.1.0-saas.16"
	manifest := writeSaaSExport(t, root, current)
	for _, version := range []string{old, previous} {
		writeSaaSExport(t, filepath.Join(root, "archive", version), version)
	}
	d, err := OpenSaaSDownloads(root)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	check := func(path string, status int, body string) {
		t.Helper()
		w := httptest.NewRecorder()
		d.ServeHTTP(w, httptest.NewRequest("GET", "/saas/"+path, nil))
		if w.Code != status || status == 200 && w.Body.String() != body {
			t.Fatalf("%s: %d %q", path, w.Code, w.Body.String())
		}
	}
	if d.Version() != current {
		t.Fatal("archive changed the update target")
	}
	check("manifest.json", 200, manifest)
	for _, v := range []string{old, previous, current} {
		for _, name := range []string{"install-saas.sh", "install-saas.ps1", "saas-manifest.json", "saas-manifest.json.sig", "xmesh-saas-linux-amd64", "xmesh-saas-windows-arm64.exe"} {
			check(v+"/"+name, 200, v+"/"+name)
		}
	}
	for _, path := range []string{"archive/" + old + "/manifest.json", old + "/manifest.json", old + "/unlisted", old + "/install-saas.sh?x", "v0.1.0-saas.99/install-saas.sh"} {
		check(path, 404, "")
	}
}

func TestSaaSArchiveIntegrity(t *testing.T) {
	const current, old = "v0.1.0-saas.23", "v0.1.0-saas.16"
	for _, scenario := range []string{"duplicate", "mismatched version", "modified installer", "missing signature", "linked directory"} {
		t.Run(scenario, func(t *testing.T) {
			root := t.TempDir()
			writeSaaSExport(t, root, current)
			archive := filepath.Join(root, "archive", old)
			var err error
			switch scenario {
			case "duplicate":
				writeSaaSExport(t, filepath.Join(root, "archive", current), current)
			case "mismatched version":
				writeSaaSExport(t, archive, "v0.1.0-saas.15")
			case "modified installer":
				writeSaaSExport(t, archive, old)
				err = os.WriteFile(filepath.Join(archive, old, "install-saas.sh"), []byte("changed"), 0600)
			case "missing signature":
				writeSaaSExport(t, archive, old)
				err = os.Remove(filepath.Join(archive, old, "saas-manifest.json.sig"))
			case "linked directory":
				writeSaaSExport(t, filepath.Join(root, "archive", "other"), old)
				if err := os.Symlink("other", archive); err != nil {
					t.Skipf("symlinks unavailable: %v", err)
				}
			}
			if err != nil {
				t.Fatal(err)
			}
			if d, err := OpenSaaSDownloads(root); err == nil {
				d.Close()
				t.Fatal("accepted an invalid release")
			}
		})
	}
}

func TestClientDownloads(t *testing.T) {
	root := t.TempDir()
	ver := "0.1.0-beta.1"
	if err := os.Mkdir(filepath.Join(root, ver), 0700); err != nil {
		t.Fatal(err)
	}
	asset := ver + "/xmesh-linux-amd64"
	data := "example release"
	manifest := fmt.Sprintf(`{"version":%q,"sha256":{"linux-amd64":"%x"}}`, ver, sha256.Sum256([]byte(data)))
	write := func(name, s string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, name), []byte(s), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(asset, data)
	write("other", "private")
	write("manifest.json", manifest)
	d, err := OpenDownloads(root)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	for _, tc := range []struct {
		method, path, part string
		status             int
		want               string
	}{
		{"GET", "manifest.json", "", 200, manifest}, {"GET", asset, "", 200, data},
		{"GET", asset, "bytes=2-4", 206, data[2:5]}, {"HEAD", asset, "", 200, ""},
		{"POST", asset, "", 405, ""}, {"GET", "other", "", 404, ""},
		{"GET", asset + "?extra", "", 404, ""}, {"GET", ver + "/", "", 404, ""},
	} {
		r := httptest.NewRequest(tc.method, "/client/"+tc.path, nil)
		if tc.part != "" {
			r.Header.Set("Range", tc.part)
		}
		w := httptest.NewRecorder()
		d.ServeHTTP(w, r)
		if w.Code != tc.status || w.Code < 400 && w.Body.String() != tc.want {
			t.Errorf("%s %s: %d %q", tc.method, tc.path, w.Code, w.Body.String())
		}
		if tc.path == "manifest.json" && w.Header().Get("Cache-Control") != "no-store" {
			t.Error("manifest must revalidate")
		}
	}
	for _, invalid := range []string{strings.Replace(manifest, ver, "../", 1), strings.Replace(manifest, "linux-amd64", "other", 1), manifest + manifest, strings.Replace(manifest, "sha256", "sha1", 1), strings.Replace(manifest, "linux-amd64", "windows-amd64", 1)} {
		write("manifest.json", invalid)
		if got, err := OpenDownloads(root); err == nil {
			got.Close()
			t.Error("invalid release accepted")
		}
	}
	write("manifest.json", manifest)
	if err := os.Rename(filepath.Join(root, asset), filepath.Join(root, "old")); err != nil {
		t.Fatal(err)
	}
	write(asset, "changed")
	if got, err := OpenDownloads(root); err == nil {
		got.Close()
		t.Error("changed release accepted")
	}
	w := httptest.NewRecorder()
	d.ServeHTTP(w, httptest.NewRequest("GET", "/client/"+asset, nil))
	if w.Body.String() != data {
		t.Error("released file changed across atomic switch")
	}
}
