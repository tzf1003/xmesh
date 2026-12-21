package saas_test

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/tzf1003/xmesh/internal/hostportal"
)

// Use the real HTTP handler against the exported release before publication.
func TestPortalExport(t *testing.T) {
	dir := os.Getenv("XMESH_SAAS_PORTAL_TEST_DIR")
	if dir == "" {
		t.Skip("set XMESH_SAAS_PORTAL_TEST_DIR to the export-portal output")
	}
	h, err := hostportal.OpenSaaSDownloads(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	get := func(path string) []byte {
		t.Helper()
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		if w.Code != http.StatusOK {
			t.Fatalf("%s returned %d", path, w.Code)
		}
		return w.Body.Bytes()
	}
	var index struct {
		Version      string            `json:"version"`
		SHA256       map[string]string `json:"sha256"`
		Installers   map[string]string `json:"installers"`
		Verification map[string]string `json:"verification"`
	}
	if err := json.Unmarshal(get("/saas/manifest.json"), &index); err != nil || len(index.SHA256) == 0 {
		t.Fatal("invalid portal manifest", err)
	}
	for name, sum := range index.Installers {
		if fmt.Sprintf("%x", sha256.Sum256(get("/saas/"+index.Version+"/"+name))) != sum {
			t.Fatalf("installer digest mismatch: %s", name)
		}
	}
	for name, sum := range index.Verification {
		if fmt.Sprintf("%x", sha256.Sum256(get("/saas/"+index.Version+"/"+name))) != sum {
			t.Fatalf("signature metadata digest mismatch: %s", name)
		}
	}
	for target, sum := range index.SHA256 {
		path := "/saas/" + index.Version + "/xmesh-saas-" + target
		if strings.HasPrefix(target, "windows-") {
			path += ".exe"
		}
		if fmt.Sprintf("%x", sha256.Sum256(get(path))) != sum {
			t.Fatal("portal digest mismatch", target)
		}
	}
}
