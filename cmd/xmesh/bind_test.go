package main

import (
	"bytes"
	"crypto/tls"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tzf1003/xmesh/internal/device"
	"github.com/tzf1003/xmesh/internal/hostwire"
)

func TestBindCLI(t *testing.T) {
	dir := t.TempDir()
	local, err := device.LoadIdentity(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	peer, err := device.NewIdentity()
	if err != nil {
		t.Fatal(err)
	}
	const tenant = "t-123456789abc"
	fp := hostwire.Fingerprint(peer.TLSCertificate().Leaf)
	token := hostwire.NewToken()
	names := make(chan string, 2)
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req hostwire.Request
		origin := "https://" + r.Host
		if r.Method != http.MethodPost || r.URL.RequestURI() != "/v1/bootstrap/redeem" || len(r.TLS.PeerCertificates) != 1 ||
			!r.TLS.PeerCertificates[0].Equal(local.TLSCertificate().Leaf) || json.NewDecoder(r.Body).Decode(&req) != nil ||
			req.Verify(origin, time.Now()) != nil || req.Device.DeviceID != local.ID || req.Token != token {
			t.Error("unexpected bootstrap request or device proof")
			http.Error(w, token, http.StatusForbidden)
			return
		}
		names <- req.Device.Name
		_ = json.NewEncoder(w).Encode(hostwire.Binding{Server: origin, FP: fp, TenantID: tenant, DeviceID: local.ID, Peer: peer.Document("edge")})
	}))
	srv.TLS = &tls.Config{ClientAuth: tls.RequireAnyClientCert, Certificates: []tls.Certificate{*peer.TLSCertificate()}}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	link := hostwire.Link{Server: srv.URL, Token: token, FP: fp}
	if err := os.WriteFile(filepath.Join(dir, "xmesh.yaml"), []byte(`{"schema_version":2,"node":{"name":"existing-node","roles":["agent"]},"mesh":{"lan":{"enabled":false}},"agent":{"cwd_policy":{"allow":["."]}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	call := func(op string, args []string, input string) string {
		t.Helper()
		var out, prompt bytes.Buffer
		err := bindCommand(op, append(args, "--state-dir", dir, "--json"), strings.NewReader(input), &out, &prompt)
		var result map[string]any
		if err != nil || json.Unmarshal(out.Bytes(), &result) != nil || len(result) != 3 || result["ok"] != true || result["device_id"] != local.ID || result["tenant_id"] != tenant {
			t.Fatalf("%s did not return the expected JSON result", op)
		}
		if strings.Contains(prompt.String()+out.String(), token) {
			t.Fatal("binding secret in CLI output")
		}
		return prompt.String()
	}
	if call("bind", []string{"--stdin", "--yes"}, link.URL()) != "" || <-names != "existing-node" {
		t.Fatal("desktop invocation did not use the configured node")
	}
	call("bind", []string{"--resume"}, "")
	call("unbind", nil, "")
	prompt := call("bind", []string{link.URL(), "--name", "Build Mac.local"}, "yes\n")
	if !strings.Contains(prompt, srv.URL) || !strings.Contains(prompt, fp) || !strings.Contains(prompt, "tag:ingress") || <-names != "Build-Mac-local" {
		t.Fatal("expected an origin, pin, permission preview and a valid device name")
	}
	call("unbind", nil, "")
	if len(names) != 0 {
		t.Fatal("unexpected redemption")
	}
}

func TestBindCLIRequiresConsentAndRedactsErrors(t *testing.T) {
	token := hostwire.NewToken()
	link := hostwire.Link{Server: "https://example.test", FP: strings.Repeat("1", 64), Token: token}
	for _, tc := range []struct {
		args  []string
		input string
	}{
		{[]string{link.URL()}, "n\n"},
		{[]string{"--stdin"}, link.URL()},
		{[]string{"--stdin", "--yes"}, link.URL() + "\n" + link.URL()},
		{[]string{"--stdin", "--yes"}, strings.Repeat(token, 100)},
		{[]string{"--yes=" + token}, ""},
		{[]string{"--resume", link.URL()}, ""},
		{[]string{"--yes", link.URL() + "&unexpected=" + token}, ""},
	} {
		dir := t.TempDir()
		var out, prompt bytes.Buffer
		err := bindCommand("bind", append(tc.args, "--state-dir", dir, "--json"), strings.NewReader(tc.input), &out, &prompt)
		var result map[string]any
		if err == nil || json.Unmarshal(out.Bytes(), &result) != nil || result["ok"] != false || strings.Contains(out.String()+prompt.String()+err.Error(), token) {
			t.Fatal("expected a redacted binding error")
		}
		if _, err := os.Stat(filepath.Join(dir, "identity-v2")); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("created an identity before validation and confirmation")
		}
	}
}
