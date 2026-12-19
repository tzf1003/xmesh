package schemas_test

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/tzf1003/xmesh/docs/contracts/schemas"
	"github.com/tzf1003/xmesh/internal/device"
	"github.com/tzf1003/xmesh/internal/devicelink"
	"github.com/tzf1003/xmesh/internal/hosted"
	"github.com/tzf1003/xmesh/internal/hostwire"
)

// The fixture uses a fixed signing time so that the proof remains reproducible offline.
func Test_CTRBOOT01_ExampleProof(t *testing.T) {
	read := func(name string, dst any) {
		t.Helper()
		b, err := os.ReadFile(filepath.Join("examples", "bootstrap-"+name+".json"))
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(b, dst); err != nil {
			t.Fatal(err)
		}
	}
	var issued struct{ URL string }
	var request hostwire.Request
	var binding hostwire.Binding
	read("issued", &issued)
	read("redeem", &request)
	read("binding", &binding)
	link, err := hostwire.ParseLink(issued.URL)
	if err != nil || request.Token != link.Token || request.Verify(link.Server, time.Unix(request.Timestamp, 0)) != nil {
		t.Fatal("example link and signed request disagree")
	}
	if binding.Server != link.Server || binding.FP != link.FP || binding.DeviceID != request.Device.DeviceID || binding.Peer.Validate() != nil {
		t.Fatal("example binding does not match the exchange")
	}
}

// conformance: CTR-HOSTED-01 CTR-BOOT-01 CTR-RELAY-01
func TestHostedWireSchemas(t *testing.T) {
	for _, key := range []string{
		"XMESH_SIGNUP_CODE", "XMESH_UNLIMITED_TENANTS_FILE",
		"XMESH_STRIPE_SECRET_KEY", "XMESH_STRIPE_WEBHOOK_SECRET", "XMESH_STRIPE_PRICE_ID",
	} {
		t.Setenv(key, "")
	}
	compiler := jsonschema.NewCompiler()
	for _, name := range []string{"bootstrap", "hosted", "relay"} {
		raw, err := schemas.Files.ReadFile(name + ".schema.json")
		if err != nil {
			t.Fatal(err)
		}
		var doc any
		if err := json.Unmarshal(raw, &doc); err != nil {
			t.Fatal(err)
		}
		if err := compiler.AddResource("urn:xmesh:schema:"+name+":1", doc); err != nil {
			t.Fatal(err)
		}
	}
	check := func(group, name string, raw []byte) {
		t.Helper()
		schema, err := compiler.Compile("urn:xmesh:schema:" + group + ":1#/$defs/" + name)
		if err != nil {
			t.Fatal(err)
		}
		var value any
		if err := json.Unmarshal(raw, &value); err != nil || schema.Validate(value) != nil {
			t.Fatalf("wire message does not match %s/%s", group, name)
		}
	}
	encode := func(v any) []byte {
		t.Helper()
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}

	// A single loopback listener serves ordinary HTTPS, device redemption and Upgrade.
	cert, err := device.NewIdentity()
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewUnstartedServer(nil)
	defer srv.Close()
	authority := srv.Listener.Addr().String()
	origin := "https://" + authority
	pin := hostwire.Fingerprint(cert.TLSCertificate().Leaf)
	p, err := hosted.Open(t.Context(), hosted.Options{Issuer: origin, Fingerprint: pin, Dir: filepath.Join(t.TempDir(), "platform")})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	srv.TLS = hosted.TLS(*cert.TLSCertificate())
	srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		devicePath := r.URL.Path == "/v1/bootstrap/redeem" || strings.HasPrefix(r.URL.Path, "/v1/relay/")
		if r.Host != authority || r.TLS.Version != tls.VersionTLS13 || devicePath != (r.TLS.ServerName == "device.xmesh.invalid") || devicePath != (len(r.TLS.PeerCertificates) == 1) {
			t.Errorf("wrong TLS branch or HTTP authority on %s", r.URL.Path)
		}
		p.ServeHTTP(w, r)
	})
	srv.StartTLS()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	client := func(cfg *tls.Config) *http.Client {
		c := &http.Client{Transport: &http.Transport{TLSClientConfig: cfg}}
		t.Cleanup(c.CloseIdleConnections)
		return c
	}
	browserTLS := (hostwire.Link{FP: pin}).TLSConfig(nil)
	browserTLS.GetClientCertificate = func(*tls.CertificateRequestInfo) (*tls.Certificate, error) {
		t.Error("browser was prompted for a client certificate")
		return &tls.Certificate{}, nil
	}
	browser := client(browserTLS)
	browser.Jar, err = cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	request := func(c *http.Client, path string, body []byte, status int) []byte {
		t.Helper()
		method := http.MethodGet
		if body != nil {
			method = http.MethodPost
		}
		r, err := http.NewRequestWithContext(ctx, method, origin+path, bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		if c == browser && body != nil {
			r.Header.Set("Origin", origin)
		}
		r.Header.Set("Content-Type", "application/json")
		resp, err := c.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, err := io.ReadAll(resp.Body)
		if err != nil || resp.StatusCode != status {
			t.Fatalf("%s: status %d, want %d, read error %v", path, resp.StatusCode, status, err)
		}
		return b
	}
	credentials := []byte(`{"email":"contract@example.test","password":"test-only-signup"}`)
	check("hosted", "Credentials", credentials)
	account := request(browser, "/v1/signup", credentials, 200)
	check("hosted", "Account", account)
	var owner struct {
		Tenant string `json:"tenant_id"`
	}
	if err := json.Unmarshal(account, &owner); err != nil {
		t.Fatal(err)
	}
	issued := request(browser, "/v1/bootstrap", []byte(`{}`), 201)
	check("bootstrap", "Issued", issued)
	var invite struct{ URL string }
	if err := json.Unmarshal(issued, &invite); err != nil {
		t.Fatal(err)
	}
	link, err := hostwire.ParseLink(invite.URL)
	if err != nil || link.Server != origin || link.FP != pin {
		t.Fatal("issued link does not identify the TLS listener")
	}
	id, err := device.NewIdentity()
	if err != nil {
		t.Fatal(err)
	}
	proof, err := hostwire.NewRequest(link, id, "lab-01")
	if err != nil {
		t.Fatal(err)
	}
	pay := encode(proof)
	check("bootstrap", "Redeem", pay)
	node := client(link.TLSConfig(id))
	bound := request(node, "/v1/bootstrap/redeem", pay, 200)
	check("bootstrap", "Binding", bound)
	var b hostwire.Binding
	if json.Unmarshal(bound, &b) != nil || b.TenantID != owner.Tenant || b.DeviceID != id.ID || b.Server != origin || b.FP != pin || b.Peer.Validate() != nil {
		t.Fatal("binding identity mismatch")
	}
	overview := request(browser, "/v1/overview", nil, 200)
	check("hosted", "Overview", overview)
	var info struct {
		MCP     string `json:"mcp_url"`
		Devices []struct {
			ID string `json:"device_id"`
		} `json:"devices"`
	}
	if json.Unmarshal(overview, &info) != nil || info.MCP != origin+"/t/"+owner.Tenant+"/mcp" || len(info.Devices) != 1 || info.Devices[0].ID != id.ID {
		t.Fatal("wrong tenant resource or device directory")
	}
	endpoint := "wss://" + authority + "/v1/relay/" + b.TenantID + devicelink.LinkPath
	check("relay", "Endpoint", encode(endpoint))
	conn, _, err := websocket.Dial(ctx, endpoint, &websocket.DialOptions{HTTPClient: node, Subprotocols: []string{"xmesh-link-v2"}})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.CloseNow()
	if conn.Subprotocol() != "xmesh-link-v2" {
		t.Fatal("unexpected WebSocket subprotocol")
	}
	hello := encode(map[string]string{"type": "hello", "device_id": id.ID, "connection_id": "test-connection", "boot_id": "test-boot"})
	check("relay", "Hello", hello)
	if err := conn.Write(ctx, websocket.MessageBinary, hello); err != nil {
		t.Fatal(err)
	}
	kind, answer, err := conn.Read(ctx)
	if err != nil || kind != websocket.MessageBinary {
		t.Fatalf("expected a binary hello: %v", err)
	}
	check("relay", "Hello", answer)
	var peer struct {
		ID string `json:"device_id"`
	}
	if json.Unmarshal(answer, &peer) != nil || peer.ID != b.Peer.DeviceID {
		t.Fatal("relay hello does not match the bound peer")
	}
}
