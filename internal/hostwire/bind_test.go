package hostwire

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tzf1003/xmesh/internal/device"
)

func bindingIdentity(t *testing.T) *device.Identity {
	t.Helper()
	id, err := device.NewIdentity()
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func TestBindLinkFormats(t *testing.T) {
	for _, origin := range []string{"https://edge.example.test", "https://127.0.0.1:9443", "https://[::1]:9443"} {
		link := Link{Server: origin, Token: NewToken(), FP: strings.Repeat("ab", 32)}
		decoded, err := base64.RawURLEncoding.Strict().DecodeString(strings.TrimPrefix(link.Token, "xmb1_"))
		if err != nil || len(decoded) != 32 || !strings.HasPrefix(link.Token, "xmb1_") {
			t.Fatal("expected a 32-byte base64url bootstrap token")
		}
		web := origin + "/bind#v=1&token=" + link.Token + "&fp=" + link.FP
		u, err := url.Parse(web)
		if err != nil || u.RequestURI() != "/bind" {
			t.Fatal("web handoff must keep the token in the fragment")
		}
		native := "xmesh://bind?v=1&server=" + url.QueryEscape(origin) + "&token=" + link.Token + "&fp=" + link.FP
		if link.URL() != native {
			t.Fatal("unexpected native binding URL encoding")
		}
		for _, raw := range []string{native, web} {
			got, err := ParseLink(raw)
			if err != nil || got != link {
				t.Fatalf("link round trip for %s: %v", origin, err)
			}
		}
	}
}

func TestBindLinkRejectsAmbiguousFields(t *testing.T) {
	link := Link{Server: "https://edge.example.test", Token: NewToken(), FP: strings.Repeat("ab", 32)}
	native := link.URL()
	web := link.Server + "/bind#v=1&token=" + link.Token + "&fp=" + link.FP
	for name, raw := range map[string]string{
		"native fragment":   native + "#ignored",
		"duplicate server":  native + "&server=" + url.QueryEscape(link.Server),
		"server path":       strings.Replace(native, "example.test", "example.test%2Fother", 1),
		"server scheme":     strings.Replace(native, "https%3A", "http%3A", 1),
		"web query":         strings.Replace(web, "#", "?", 1),
		"web mixed sources": strings.Replace(web, "#", "?v=1#", 1),
		"web override":      web + "&server=https%3A%2F%2Fother.test",
		"web userinfo":      strings.Replace(web, "https://", "https://user@", 1),
		"web path":          strings.Replace(web, "/bind#", "/bind/#", 1),
		"web scheme":        strings.Replace(web, "https://", "http://", 1),
		"oversized":         native + strings.Repeat("a", 2048),
	} {
		if _, err := ParseLink(raw); !errors.Is(err, ErrLink) {
			t.Errorf("%s: got %v, want ErrLink", name, err)
		}
	}
	for _, raw := range []string{native, web} {
		for name, bad := range map[string]string{
			"unknown field":     raw + "&extra=1",
			"duplicate token":   raw + "&token=" + link.Token,
			"duplicate pin":     raw + "&fp=" + link.FP,
			"duplicate version": raw + "&v=1",
			"wrong version":     strings.Replace(raw, "v=1", "v=2", 1),
			"missing pin":       strings.TrimSuffix(raw, "&fp="+link.FP),
			"non-hex pin":       strings.Replace(raw, link.FP, strings.Repeat("x", 64), 1),
			"short pin":         raw[:len(raw)-1],
			"bad token prefix":  strings.Replace(raw, "xmb1_", "xmb0_", 1),
			"bad token length":  strings.Replace(raw, link.Token, link.Token[:47], 1),
			"nonzero pad bits":  strings.Replace(raw, link.Token, link.Token[:47]+"B", 1),
		} {
			if _, err := ParseLink(bad); !errors.Is(err, ErrLink) {
				t.Errorf("%s: got %v, want ErrLink", name, err)
			}
		}
	}
}

func TestBindOriginsAgreeAcrossFormatsAndSigning(t *testing.T) {
	id := bindingIdentity(t)
	for _, host := range []string{"edge..test", "-edge.test", "edge-.test", "[edge.test]", "edge.test:0", "edge.test:65536", "edge.test:0443", "edge.test:", strings.Repeat("a", 64) + ".test"} {
		link := Link{Server: "https://" + host, Token: NewToken(), FP: strings.Repeat("a", 64)}
		web := link.Server + "/bind#v=1&token=" + link.Token + "&fp=" + link.FP
		for _, raw := range []string{link.URL(), web} {
			if _, err := ParseLink(raw); !errors.Is(err, ErrLink) {
				t.Errorf("accepted invalid binding authority %q", host)
			}
		}
		if _, err := NewRequest(link, id, "agent"); !errors.Is(err, ErrLink) {
			t.Errorf("signed request for invalid authority %q", host)
		}
	}
}

func TestBindProofCanonicalMessageAndClockSkew(t *testing.T) {
	id := bindingIdentity(t)
	link := Link{Server: "https://edge.example.test:9443", Token: NewToken(), FP: strings.Repeat("a", 64)}
	req, err := NewRequest(link, id, "laptop")
	if err != nil {
		t.Fatal(err)
	}
	nonce, err := hex.DecodeString(req.Nonce)
	if err != nil || len(nonce) != 24 {
		t.Fatal("expected a 24-byte nonce")
	}
	second, err := NewRequest(link, id, "laptop")
	if err != nil || second.Nonce == req.Nonce {
		t.Fatal("a retry needs a fresh nonce")
	}
	// Assemble the wire message independently so coordinated changes to the
	// signer and verifier cannot silently break the versioned protocol.
	message := fmt.Sprintf("xmesh-bind-v1\n%s\n%x\n%s\nlaptop\n%s\n%d", link.Server,
		sha256.Sum256([]byte(link.Token)), id.ID, req.Nonce, req.Timestamp)
	key := id.TLSCertificate().Leaf.PublicKey.(ed25519.PublicKey)
	if !ed25519.Verify(key, []byte(message), req.Proof) {
		t.Fatal("proof does not match the device key and canonical message")
	}
	now := time.Unix(req.Timestamp, 0)
	for _, delta := range []int64{-61, -60, 0, 60, 61} {
		err := req.Verify(link.Server, now.Add(time.Duration(delta)*time.Second))
		if delta >= -60 && delta <= 60 {
			if err != nil {
				t.Errorf("clock offset %ds: %v", delta, err)
			}
		} else if !errors.Is(err, ErrProof) {
			t.Errorf("clock offset %ds: got %v, want ErrProof", delta, err)
		}
	}
	if err := req.Verify("https://edge.example.test", now); !errors.Is(err, ErrProof) {
		t.Fatal("proof accepted for a different origin port")
	}
	other := bindingIdentity(t).Document(req.Device.Name)
	for name, change := range map[string]func(*Request){
		"token":     func(r *Request) { r.Token = NewToken() },
		"name":      func(r *Request) { r.Device.Name = "desktop" },
		"identity":  func(r *Request) { r.Device = other },
		"key":       func(r *Request) { r.Device.PublicKey = other.PublicKey },
		"nonce":     func(r *Request) { r.Nonce = second.Nonce },
		"timestamp": func(r *Request) { r.Timestamp++ },
		"signature": func(r *Request) { r.Proof = second.Proof },
	} {
		changed := req
		change(&changed)
		if err := changed.Verify(link.Server, now); !errors.Is(err, ErrProof) {
			t.Errorf("modified %s: got %v, want ErrProof", name, err)
		}
	}
}

func TestBindPinChecksCurrentLeafSPKI(t *testing.T) {
	leaf := bindingIdentity(t).TLSCertificate().Leaf
	other := bindingIdentity(t).TLSCertificate().Leaf
	link := Link{FP: fmt.Sprintf("%x", sha256.Sum256(leaf.RawSubjectPublicKeyInfo))}
	if Fingerprint(leaf) != link.FP {
		t.Fatal("pin must be SHA-256 of the subject public key info")
	}
	config := link.TLSConfig(nil)
	if config.VerifyConnection == nil || config.MinVersion != tls.VersionTLS13 {
		t.Fatal("missing TLS 1.3 pin verifier")
	}
	verify := func(chain ...*x509.Certificate) error {
		return config.VerifyConnection(tls.ConnectionState{PeerCertificates: chain})
	}
	if err := verify(leaf); err != nil {
		t.Fatal(err)
	}
	expired, future := *leaf, *leaf
	expired.NotAfter = time.Now().Add(-time.Hour)
	future.NotBefore = time.Now().Add(time.Hour)
	if verify() == nil || verify(other, leaf) == nil || verify(&expired) == nil || verify(&future) == nil {
		t.Fatal("expected a current matching leaf certificate at chain index zero")
	}
}

func TestRedeemValidatesReturnedBinding(t *testing.T) {
	local, peer := bindingIdentity(t), bindingIdentity(t)
	var redirects atomic.Int32
	var response atomic.Pointer[Binding]
	mux := http.NewServeMux()
	srv := httptest.NewUnstartedServer(mux)
	srv.TLS = &tls.Config{MinVersion: tls.VersionTLS13, ClientAuth: tls.RequireAnyClientCert}
	srv.StartTLS()
	defer srv.Close()
	link := Link{Server: srv.URL, Token: NewToken(), FP: Fingerprint(srv.Certificate())}
	mux.HandleFunc("POST /v1/bootstrap/redeem", func(w http.ResponseWriter, r *http.Request) {
		var req Request
		if r.URL.RawQuery != "" || r.Header.Get("Content-Type") != "application/json" ||
			len(r.TLS.PeerCertificates) != 1 || !r.TLS.PeerCertificates[0].Equal(local.TLSCertificate().Leaf) ||
			json.NewDecoder(r.Body).Decode(&req) != nil || req.Token != link.Token || req.Device.DeviceID != local.ID || req.Verify(link.Server, time.Now()) != nil {
			t.Error("invalid authenticated redemption request")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if b := response.Load(); b != nil {
			_ = json.NewEncoder(w).Encode(b)
		} else {
			http.Redirect(w, r, "/redirected", http.StatusTemporaryRedirect)
		}
	})
	mux.HandleFunc("/redirected", func(w http.ResponseWriter, r *http.Request) { redirects.Add(1) })
	valid := Binding{Server: link.Server, FP: link.FP, TenantID: "t-aaaaaaaaaaaa", DeviceID: local.ID, Peer: peer.Document("edge")}
	response.Store(&valid)
	got, err := Redeem(t.Context(), link, local, "agent")
	if err != nil || got.Peer.DeviceID != peer.ID || got.TenantID != valid.TenantID {
		t.Fatalf("valid binding: %v", err)
	}
	for name, change := range map[string]func(*Binding){
		"server":    func(b *Binding) { b.Server = "https://other.example.test" },
		"pin":       func(b *Binding) { b.FP = Fingerprint(peer.TLSCertificate().Leaf) },
		"device":    func(b *Binding) { b.DeviceID = peer.ID },
		"tenant":    func(b *Binding) { b.TenantID = "invalid" },
		"self peer": func(b *Binding) { b.Peer = local.Document("edge") },
		"peer key":  func(b *Binding) { b.Peer.PublicKey = nil },
	} {
		bad := valid
		change(&bad)
		response.Store(&bad)
		if _, err := Redeem(t.Context(), link, local, "agent"); !errors.Is(err, ErrLink) {
			t.Errorf("mismatched %s: got %v, want ErrLink", name, err)
		}
	}
	response.Store(nil)
	if _, err := Redeem(t.Context(), link, local, "agent"); err == nil || redirects.Load() != 0 {
		t.Fatal("redemption must stop at an HTTP redirect")
	}
}

func TestRedemptionErrorsAreClassifiedAndRedacted(t *testing.T) {
	id := bindingIdentity(t)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusConflict)
		if r.TLS.ServerName == DeviceSNI {
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "invalid_or_expired_link"})
		}
	}))
	defer srv.Close()
	link := Link{Server: srv.URL, Token: NewToken(), FP: Fingerprint(srv.Certificate())}
	if _, err := Redeem(t.Context(), link, id, "agent"); !errors.Is(err, ErrLink) {
		t.Fatalf("expired: %v", err)
	}
	link.FP = strings.Repeat("0", 64)
	if _, err := Redeem(t.Context(), link, id, "agent"); !errors.Is(err, ErrCertificate) {
		t.Fatalf("wrong key: %v", err)
	}
	for _, tc := range []struct{ err, want error }{{context.DeadlineExceeded, ErrTimeout}, {errors.New("private"), ErrNetwork}, {ErrCertificate, ErrCertificate}} {
		wrapped := fmt.Errorf("confidential: %w", tc.err)
		if got := connectionError(wrapped); got != tc.want {
			t.Fatalf("got %v, want %v", got, tc.want)
		}
	}
}
