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

func checkBindJSONFailure(t *testing.T, raw []byte, err error, code string) {
	t.Helper()
	var result map[string]any
	if err == nil || err.Error() == "" || json.Unmarshal(raw, &result) != nil || len(result) != 3 ||
		result["ok"] != false || result["code"] != code || result["error"] != err.Error() {
		t.Fatalf("expected a JSON failure with code %s and the CLI diagnostic", code)
	}
}

func TestBindCLIRequiresConsentAndRedactsErrors(t *testing.T) {
	token := hostwire.NewToken()
	link := hostwire.Link{Server: "https://example.test", FP: strings.Repeat("1", 64), Token: token}
	for _, tc := range []struct {
		args  []string
		input string
		code  string
	}{
		{[]string{link.URL()}, "n\n", "bind_failed"},
		{[]string{"--stdin"}, link.URL(), "bind_failed"},
		{[]string{"--stdin", "--yes"}, link.URL() + "\n" + link.URL(), "bind_link"},
		{[]string{"--stdin", "--yes"}, strings.Repeat(token, 100), "bind_link"},
		{[]string{"--yes=" + token}, "", "bind_failed"},
		{[]string{"--resume", link.URL()}, "", "bind_failed"},
		{[]string{"--yes", link.URL() + "&unexpected=" + token}, "", "bind_link"},
	} {
		dir := t.TempDir()
		var out, prompt bytes.Buffer
		args := append([]string{"--state-dir", dir, "--json"}, tc.args...)
		err := bindCommand("bind", args, strings.NewReader(tc.input), &out, &prompt)
		checkBindJSONFailure(t, out.Bytes(), err, tc.code)
		if strings.Contains(out.String()+prompt.String()+err.Error(), token) {
			t.Fatal("expected a redacted binding error")
		}
		if _, err := os.Stat(filepath.Join(dir, "identity-v2")); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("created an identity before validation and confirmation")
		}
	}
}

func TestBindCLIPlatformFailures(t *testing.T) {
	for _, tc := range []struct {
		code string
		want error
	}{
		{"bind_rejected", hostwire.ErrRejected},
		{"bind_link", hostwire.ErrLink},
		{"bind_certificate", hostwire.ErrCertificate},
		{"bind_network", hostwire.ErrNetwork},
	} {
		t.Run(tc.code, func(t *testing.T) {
			token := hostwire.NewToken()
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch tc.want {
				case hostwire.ErrNetwork:
					panic(http.ErrAbortHandler)
				case hostwire.ErrCertificate:
					t.Error("redemption reached a server with a mismatched pin")
				case hostwire.ErrLink:
					w.WriteHeader(http.StatusConflict)
					_ = json.NewEncoder(w).Encode(map[string]string{"error": "invalid_or_expired_link"})
				default:
					w.WriteHeader(http.StatusConflict)
					_ = json.NewEncoder(w).Encode(map[string]string{"error": token, "code": "bind_timeout"})
				}
			}))
			defer srv.Close()
			link := hostwire.Link{Server: srv.URL, Token: token, FP: hostwire.Fingerprint(srv.Certificate())}
			if tc.want == hostwire.ErrCertificate {
				link.FP = strings.Repeat("0", 64)
			}
			args := []string{"--state-dir", t.TempDir(), "--stdin", "--yes"}
			for _, machine := range []bool{false, true} {
				if machine {
					args = append(args, "--json")
				}
				var out, prompt bytes.Buffer
				err := bindCommand("bind", args, strings.NewReader(link.URL()), &out, &prompt)
				if err != tc.want || prompt.Len() != 0 || (!machine && out.Len() != 0) {
					t.Fatal("expected only the local diagnostic")
				}
				if machine {
					checkBindJSONFailure(t, out.Bytes(), err, tc.code)
				}
			}
		})
	}
}

func TestBindAndUnbindCLIStateFailures(t *testing.T) {
	dir := t.TempDir()
	var out, prompt bytes.Buffer
	err := bindCommand("bind", []string{"--state-dir", dir, "--resume", "--json"}, nil, &out, &prompt)
	checkBindJSONFailure(t, out.Bytes(), err, "bind_state")
	// A directory in place of the relay lock simulates a local filesystem error.
	if err := os.MkdirAll(filepath.Join(dir, "hosted", "relay.lock"), 0700); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	err = bindCommand("unbind", []string{"--state-dir", dir, "--json"}, nil, &out, &prompt)
	checkBindJSONFailure(t, out.Bytes(), err, "bind_state")
	if prompt.Len() != 0 || strings.Contains(err.Error(), dir) || !strings.Contains(err.Error(), "已移除") {
		t.Fatal("expected a local diagnostic about the removed binding")
	}
}
