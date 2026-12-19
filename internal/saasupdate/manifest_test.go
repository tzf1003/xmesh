package saasupdate

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const release = "v0.1.0-saas.1"

func asset(name, content string) Asset {
	return Asset{name, int64(len(content)), fmt.Sprintf("%x", sha256.Sum256([]byte(content)))}
}

func put(t *testing.T, name string, data []byte) {
	t.Helper()
	if err := os.WriteFile(name, data, 0600); err != nil {
		t.Fatal(err)
	}
}

func publisher(t *testing.T) (string, func([]byte, string) []byte) {
	t.Helper()
	if _, err := exec.LookPath("ssh-keygen"); err != nil {
		t.Skip("OpenSSH required for interoperability test")
	}
	key := filepath.Join(t.TempDir(), "publisher")
	if err := exec.Command("ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-f", key).Run(); err != nil {
		t.Fatal(err)
	}
	pub, err := os.ReadFile(key + ".pub")
	if err != nil {
		t.Fatal(err)
	}
	return strings.Fields(string(pub))[1], func(data []byte, ns string) []byte {
		t.Helper()
		cmd := exec.Command("ssh-keygen", "-Y", "sign", "-f", key, "-n", ns)
		cmd.Stdin = bytes.NewReader(data)
		out, err := cmd.Output()
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
}

func metadata(t *testing.T) []byte {
	t.Helper()
	m := Manifest{1, "xmesh-saas", "saas", release, "saas-" + release,
		map[string]Asset{platform: asset(clientName(release, platform), "client")}, map[string]Asset{},
		map[string]Asset{"install-saas.sh": asset("install-saas.sh", "bash"), "install-saas.ps1": asset("install-saas.ps1", "ps1")}}
	data, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestPublisherAndManifest(t *testing.T) {
	key, sign := publisher(t)
	other, otherSign := publisher(t)
	raw := metadata(t)
	sig := sign(raw, namespace)
	m, err := VerifyManifest(raw, sig, key)
	if err != nil || m.Version != release {
		t.Fatal(m, err)
	}
	if _, err := m.client("linux-386"); err == nil {
		t.Fatal("missing platform accepted")
	}
	for _, tc := range []struct {
		data, sig []byte
		key       string
	}{
		{raw, sig, ""}, {raw, sig, other}, {raw, nil, key}, {raw, otherSign(raw, namespace), key},
		{raw, sign(raw, "different"), key}, {append(raw, ' '), sig, key}, {raw, append(sig, 'x'), key},
		{make([]byte, maxManifest+1), sig, key}, {raw, make([]byte, maxSignature+1), key},
	} {
		if _, err := VerifyManifest(tc.data, tc.sig, tc.key); !errors.Is(err, errSignature) {
			t.Fatalf("signature error = %v", err)
		}
	}
	for _, pair := range [][2]string{{`"schema_version":1`, `"schema_version":1,"schema_version":1`},
		{`"channel":"saas"`, `"channel":"stable"`}, {`"product"`, `"publisher":"key","product"`},
		{"saas-" + release, release}, {clientName(release, platform), "../xmesh"},
		{`"` + platform + `"`, `"linux-386"`}, {`"size":6`, `"size":0`}} {
		data := bytes.Replace(raw, []byte(pair[0]), []byte(pair[1]), 1)
		if _, err := VerifyManifest(data, sign(data, namespace), key); !errors.Is(err, errManifest) {
			t.Fatalf("%s: %v", pair[0], err)
		}
	}
}

func TestVersionAndDiscovery(t *testing.T) {
	for _, bad := range []string{"saas-" + release, "v1.2.3", "v1.2.3-rc.1", "v01.0.0-saas.1", "v1.2.3-saas.01", release + "/..", release + strings.Repeat("9", 80)} {
		if validVersion(bad) {
			t.Fatal(bad)
		}
	}
	if compare("v0.10.0-saas.1", "v0.9.9-saas.10") <= 0 || compare(release, release) != 0 {
		t.Fatal("numeric comparison failed")
	}
	s, err := newSource("", githubRoot)
	if err != nil {
		t.Fatal(err)
	}
	var pages int
	s.http.Transport = roundTrip(func(req *http.Request) (*http.Response, error) {
		pages++
		if req.URL.String() != fmt.Sprintf("%s?per_page=100&page=%d", githubAPI, pages) {
			t.Fatal(req.URL)
		}
		page := `[{"tag_name":"saas-v0.1.0-saas.10","prerelease":true},
			{"tag_name":"saas-v0.1.0-saas.11","draft":true,"prerelease":true},
			{"tag_name":"saas-v0.1.0-saas.12"},{"tag_name":"v2.0.0-rc.2","prerelease":true}]`
		if pages == 1 {
			page = `[` + strings.Repeat(`{},`, 99) + `{"tag_name":"saas-v0.1.0-saas.2","prerelease":true}]`
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(page))}, nil
	})
	if v, err := s.newest(t.Context()); err != nil || v != "v0.1.0-saas.10" || pages != 2 {
		t.Fatal(v, err)
	}
}

type roundTrip func(*http.Request) (*http.Response, error)

func (fn roundTrip) RoundTrip(req *http.Request) (*http.Response, error) { return fn(req) }

func TestSignedSourcesAndCheck(t *testing.T) {
	key, sign := publisher(t)
	data := metadata(t)
	sig := sign(data, namespace)
	dir := t.TempDir()
	put(t, filepath.Join(dir, manifestFile), data)
	put(t, filepath.Join(dir, manifestFile+".sig"), sig)
	prev := publisherKey
	t.Cleanup(func() { publisherKey = prev })
	publisherKey = ""
	args := []string{"--offline", dir, "--check"}
	if Run(t.Context(), release, args, io.Discard) == nil {
		t.Fatal("missing trust root accepted")
	}
	publisherKey = key
	var out bytes.Buffer
	if err := Run(t.Context(), release, args, &out); err != nil || !strings.Contains(out.String(), platform) {
		t.Fatal(err, out.String())
	}
	if err := Run(t.Context(), "v0.1.0-saas.2", args, io.Discard); !errors.Is(err, errRollback) {
		t.Fatal(err)
	}
	for _, extra := range [][]string{{"--version", "v0.1.0-saas.2"}, {"--base-url", githubRoot}, {"--install"}, {"--version", "latest"}, {"--public-key", key}} {
		if Run(t.Context(), release, append(args, extra...), io.Discard) == nil {
			t.Fatal(extra)
		}
	}
	for _, url := range []string{"http://example.org", "https://user@example.org", "https://example.org/path?key=value"} {
		if _, err := newSource("", url); err == nil {
			t.Fatal(url)
		}
	}
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/" + manifestFile, "/saas-" + release + "/" + manifestFile:
			w.Write(data)
		case "/" + manifestFile + ".sig", "/saas-" + release + "/" + manifestFile + ".sig":
			w.Write(sig)
		case "/redirect":
			http.Redirect(w, r, "http://example.invalid/", http.StatusFound)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	s, err := newSource("", server.URL+"/")
	if err != nil {
		t.Fatal(err)
	}
	s.http.Transport = server.Client().Transport
	for _, pin := range []string{"", release} {
		if m, err := s.resolve(t.Context(), pin, key); err != nil || m.Version != release {
			t.Fatal(err)
		}
	}
	if _, err := s.read(t.Context(), server.URL+"/redirect", 1); err == nil {
		t.Fatal("HTTP redirect accepted")
	}
	if _, err := s.read(t.Context(), server.URL+"/"+manifestFile, 1); err == nil {
		t.Fatal("oversized data accepted")
	}
}
