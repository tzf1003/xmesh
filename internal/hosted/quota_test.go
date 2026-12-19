package hosted

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/tzf1003/xmesh/internal/hostbilling"
	"github.com/tzf1003/xmesh/internal/hostwire"
)

func TestUnlimitedEnrollmentAndDowngrade(t *testing.T) {
	for _, key := range []string{"XMESH_SIGNUP_CODE", "XMESH_STRIPE_SECRET_KEY", "XMESH_STRIPE_WEBHOOK_SECRET", "XMESH_STRIPE_PRICE_ID", "XMESH_UNLIMITED_TENANTS_FILE"} {
		t.Setenv(key, "")
	}
	srv := httptest.NewUnstartedServer(nil)
	defer srv.Close()
	cert := registryKey(t).TLSCertificate()
	opts := Options{Dir: t.TempDir(), Issuer: "https://" + srv.Listener.Addr().String(), Fingerprint: hostwire.Fingerprint(cert.Leaf)}
	open := func() *Platform {
		p, err := Open(t.Context(), opts)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	initial := open()
	owner, cookie := connectAccount(t, initial, "owner@example.test")
	other, _ := connectAccount(t, initial, "other@example.test")
	initial.Close()
	file := filepath.Join(t.TempDir(), "grants")
	if err := os.WriteFile(file, []byte(owner.TenantID+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("XMESH_UNLIMITED_TENANTS_FILE", file)
	p := open()
	defer func() {
		if p != nil {
			p.Close()
		}
	}()
	p.EnableDeviceWebSocket(*cert)
	srv.Config.Handler = p
	srv.StartTLS()
	if p.usage.Snapshot(other.TenantID).Plan != "free" {
		t.Fatal("grant affected another tenant")
	}
	const count = 21
	for i := range count {
		out := connectPost(p, "/v1/bootstrap", `{}`, cookie, opts.Issuer)
		checkConnect(t, out, 201, "")
		var invite bootstrapInvite
		if err := json.Unmarshal(out.Body.Bytes(), &invite); err != nil {
			t.Fatal(err)
		}
		link, err := hostwire.ParseLink(invite.URL)
		if err != nil {
			t.Fatal(err)
		}
		id := registryKey(t)
		req, err := hostwire.NewRequest(link, id, fmt.Sprintf("host-%02d", i))
		if err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal(req)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := deviceTransportClient(t, srv, link.TLSConfig(id)).Post(srv.URL+"/v1/bootstrap/redeem", "application/json", bytes.NewReader(raw))
		if err != nil {
			t.Fatal(err)
		}
		var binding hostwire.Binding
		err = json.NewDecoder(resp.Body).Decode(&binding)
		resp.Body.Close()
		if err != nil || resp.StatusCode != http.StatusOK || binding.TenantID != owner.TenantID || binding.DeviceID != id.ID {
			t.Fatalf("device %d enrollment: HTTP %d, %v", i+1, resp.StatusCode, err)
		}
	}
	checkConnect(t, startConnect(t, p).approve(p, cookie), 200, `{"ok":true}`)
	check := func(p *Platform, plan string, eligible int) {
		t.Helper()
		r := httptest.NewRequest("GET", opts.Issuer+"/v1/overview", nil)
		r.AddCookie(cookie)
		w := httptest.NewRecorder()
		p.ServeHTTP(w, r)
		checkConnect(t, w, 200, "")
		var info struct {
			Usage   hostbilling.Usage
			Devices []deviceView
		}
		if err := json.Unmarshal(w.Body.Bytes(), &info); err != nil || info.Usage.Plan != plan || len(info.Devices) != count || info.Usage.DeviceLimit.Eligible(len(info.Devices)) != eligible {
			t.Fatalf("%s overview: usage %+v, %d devices, error %v", plan, info.Usage, len(info.Devices), err)
		}
		tenant, err := p.getTenant(owner.TenantID)
		if err != nil {
			t.Fatal(err)
		}
		for i, reg := range tenant.reg.list(tenant.id) {
			if tenant.inPlan(reg.Document.DeviceID) != (i < eligible) {
				t.Fatalf("%s device %d eligibility mismatch", plan, i+1)
			}
		}
		if tenant.inPlan("unknown") {
			t.Fatal("unregistered device eligible")
		}
		t.Logf("%s: %d registered, %d eligible", plan, len(info.Devices), eligible)
	}
	check(p, "unlimited", count)
	srv.Close()
	// Return the state lock before opening the same data with the grant removed.
	p.Close()
	p = nil
	t.Setenv("XMESH_UNLIMITED_TENANTS_FILE", "")
	restored := open()
	defer restored.Close()
	check(restored, "free", 2)
	checkConnect(t, connectPost(restored, "/v1/bootstrap", `{}`, cookie, opts.Issuer), 409, `{"error":"device_limit"}`)
}
