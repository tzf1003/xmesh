package hostportal

import (
	"crypto/sha256"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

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
