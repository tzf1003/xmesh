package hostbilling

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

const (
	testKey     = "sk_test_local"
	testSigning = "whsec_local"
	testPrice   = "price_local"
	testEmail   = "owner@example.test"
	checkoutURL = "https://checkout.stripe.com/c/pay/local"
	portalURL   = "https://billing.stripe.com/p/session/local"
)

type object = map[string]any

type localTransport func(*http.Request) (*http.Response, error)

func (f localTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type exchange struct {
	path   string
	form   url.Values
	status int
	body   []byte
}

type fixture struct {
	t         *testing.T
	dir       string
	now       time.Time
	expected  chan exchange
	transport localTransport
	s         *Store
}

// The package's only outbound transport in these tests rewrites the Stripe
// origin to a loopback TLS server before any connection or name resolution.
func newFixture(t *testing.T) *fixture {
	t.Helper()
	t.Setenv("XMESH_STRIPE_SECRET_KEY", testKey)
	t.Setenv("XMESH_STRIPE_WEBHOOK_SECRET", testSigning)
	t.Setenv("XMESH_STRIPE_PRICE_ID", testPrice)
	f := &fixture{t: t, dir: t.TempDir(), now: time.Date(2027, 1, 2, 0, 0, 0, 0, time.UTC), expected: make(chan exchange, 8)}
	server := httptest.NewTLSServer(http.HandlerFunc(f.serveStripe))
	t.Cleanup(func() {
		server.Close()
		if len(f.expected) != 0 {
			t.Errorf("missing %d Stripe calls", len(f.expected))
		}
	})
	loopback := strings.TrimPrefix(server.URL, "https://")
	f.transport = func(r *http.Request) (*http.Response, error) {
		if r.URL.Scheme != "https" || r.URL.Host != "api.stripe.com" {
			t.Error("unexpected API origin")
			return nil, errStripe
		}
		local := r.Clone(r.Context())
		local.Host, local.URL.Host = loopback, loopback
		return server.Client().Transport.RoundTrip(local)
	}
	f.reopen()
	return f
}

func (f *fixture) reopen() {
	f.s = openStore(f.t, f.dir)
	f.s.stripe.http.Transport = f.transport
	f.s.now = func() time.Time { return f.now }
}

func (f *fixture) expect(path string, form url.Values, status int, response any) {
	f.t.Helper()
	data, err := json.Marshal(response)
	if err != nil {
		f.t.Fatal(err)
	}
	f.expected <- exchange{"/v1/" + path, form, status, data}
}

func (f *fixture) serveStripe(w http.ResponseWriter, r *http.Request) {
	var want exchange
	select {
	case want = <-f.expected:
	default:
		f.t.Errorf("unexpected Stripe call %s %s", r.Method, r.URL.Path)
		w.WriteHeader(500)
		return
	}
	key, password, ok := r.BasicAuth()
	if !ok || key != testKey || password != "" || r.Header.Get("Stripe-Version") == "" || r.URL.RequestURI() != want.path {
		f.t.Errorf("wrong Stripe request or headers for %s", want.path)
	}
	if want.form == nil {
		if r.Method != "GET" {
			f.t.Errorf("expected GET %s", want.path)
		}
	} else {
		if r.Method != "POST" || r.Header.Get("Content-Type") != "application/x-www-form-urlencoded" ||
			r.ParseForm() != nil || !reflect.DeepEqual(r.PostForm, want.form) {
			f.t.Errorf("wrong Stripe form for %s, got %v", want.path, r.PostForm)
		}
		if want.path != "/v1/billing_portal/sessions" && r.Header.Get("Idempotency-Key") == "" {
			f.t.Errorf("missing idempotency key for %s", want.path)
		}
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(want.status)
	w.Write(want.body)
}

func browser(s *Store, id string) *http.ServeMux {
	mux := http.NewServeMux()
	s.Register(mux, func(*http.Request) (string, string, bool) { return id, testEmail, id != "" })
	return mux
}

func post(t *testing.T, s *Store, id, action string, status int) string {
	t.Helper()
	r := httptest.NewRequest("POST", issuer+"/v1/billing/"+action, strings.NewReader(`{}`))
	r.Header.Set("Origin", issuer)
	r.Header.Set("Content-Type", "application/json; charset=utf-8")
	w := httptest.NewRecorder()
	browser(s, id).ServeHTTP(w, r)
	var msg map[string]string
	if w.Code != status || w.Header().Get("Cache-Control") != "no-store" || json.Unmarshal(w.Body.Bytes(), &msg) != nil || len(msg) != 1 {
		t.Fatalf("%s response %d %s, expected %d", action, w.Code, w.Body, status)
	}
	if status != 200 && (msg["error"] == "" || strings.Contains(w.Body.String(), "private-detail")) {
		t.Fatal("unsafe error response")
	}
	return msg["url"]
}

func session(id string) object {
	return object{"id": "cs_" + id, "mode": "subscription", "customer": "cus_" + id,
		"client_reference_id": tenantKey(id), "url": checkoutURL, "status": "open"}
}

func (f *fixture) start(id string) {
	f.t.Helper()
	key := tenantKey(id)
	f.expect("customers", url.Values{"metadata[tenant_id]": {key}, "email": {testEmail}}, 200,
		object{"id": "cus_" + id, "metadata": object{"tenant_id": key}})
	f.newSession(id, "cs_"+id)
}

func (f *fixture) newSession(id, sessionID string) {
	f.t.Helper()
	key := tenantKey(id)
	cs := session(id)
	cs["id"] = sessionID
	f.expect("checkout/sessions", url.Values{
		"mode": {"subscription"}, "customer": {"cus_" + id}, "client_reference_id": {key},
		"line_items[0][price]": {testPrice}, "line_items[0][quantity]": {"1"},
		"subscription_data[metadata][tenant_id]": {key}, "success_url": {issuer + "/"}, "cancel_url": {issuer + "/"},
	}, 200, cs)
	if post(f.t, f.s, id, "checkout", 200) != checkoutURL {
		f.t.Fatal("missing Checkout URL")
	}
}

func completed(id string) object {
	cs := session(id)
	cs["status"], cs["payment_status"], cs["subscription"] = "complete", "paid", "sub_"+id
	return cs
}

func subscription(id string) object {
	return object{"id": "sub_" + id, "customer": "cus_" + id, "metadata": object{"tenant_id": tenantKey(id)}}
}

func (f *fixture) current(id, status, price string, end int64) object {
	sub := subscription(id)
	sub["status"] = status
	sub["items"] = object{"data": []object{{"price": object{"id": price}, "current_period_end": end}}}
	return sub
}

func signature(raw []byte, sec int64) string {
	mac := hmac.New(sha256.New, []byte(testSigning))
	fmt.Fprintf(mac, "%d.%s", sec, raw)
	return fmt.Sprintf("t=%d,v1=bad,v1=%x", sec, mac.Sum(nil))
}

func webhookResponse(s *Store, raw []byte, sign string) *httptest.ResponseRecorder {
	mux := http.NewServeMux()
	s.Register(mux, func(*http.Request) (string, string, bool) { panic("webhook used browser session") })
	r := httptest.NewRequest("POST", issuer+"/v1/billing/webhook", strings.NewReader(string(raw)))
	r.Header.Set("Stripe-Signature", sign)
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, r)
	return w
}

func (f *fixture) send(id, kind string, obj object, status int) {
	f.t.Helper()
	raw, err := json.Marshal(object{"id": "evt_" + id, "type": kind, "livemode": false, "data": object{"object": obj}})
	if err != nil {
		f.t.Fatal(err)
	}
	w := webhookResponse(f.s, raw, signature(raw, f.now.Unix()))
	if w.Code != status || strings.Contains(w.Body.String(), "private-detail") {
		f.t.Fatalf("%s response %d %s, expected %d", id, w.Code, w.Body, status)
	}
}

func (f *fixture) assertPlan(id, plan string) {
	f.t.Helper()
	if u := f.s.Snapshot(id); u.Plan != plan {
		f.t.Fatalf("tenant %s expected %s, got %+v", id, plan, u)
	}
}

func TestCheckoutAndPortalContract(t *testing.T) {
	f := newFixture(t)
	if u := f.s.Snapshot("A"); !u.CheckoutEnabled || u.PortalEnabled || u.Plan != "free" {
		t.Fatalf("new tenant %+v", u)
	}
	post(t, f.s, "A", "portal", 409)
	f.start("A")
	f.reopen()
	f.expect("checkout/sessions/cs_A", nil, 200, session("A"))
	if post(t, f.s, "A", "checkout", 200) != checkoutURL {
		t.Fatal("failed to resume checkout")
	}
	f.assertPlan("A", "free")
	post(t, f.s, "B", "portal", 409)
	f.start("B")
	for _, id := range []string{"A", "B"} {
		form := url.Values{"customer": {"cus_" + id}, "return_url": {issuer + "/"}}
		f.expect("billing_portal/sessions", form, 200, object{"url": portalURL, "customer": "cus_" + id})
		if post(t, f.s, id, "portal", 200) != portalURL {
			t.Fatal("missing portal URL")
		}
	}
	form := url.Values{"customer": {"cus_A"}, "return_url": {issuer + "/"}}
	f.expect("billing_portal/sessions", form, 200, object{"url": portalURL, "customer": "cus_B"})
	post(t, f.s, "A", "portal", 502)
	f.expect("billing_portal/sessions", form, 200, object{"url": "https://other.example.test/", "customer": "cus_A"})
	post(t, f.s, "A", "portal", 502)
	f.expect("billing_portal/sessions", form, 500, object{"error": "private-detail"})
	post(t, f.s, "A", "portal", 502)
	files, err := filepath.Glob(filepath.Join(f.s.dir, "*.json"))
	if err != nil || len(files) != 2 {
		t.Fatalf("expected two tenant bindings: %v, %v", files, err)
	}
	for _, path := range files {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		for _, private := range []string{testEmail, testSigning, testKey, checkoutURL, portalURL} {
			if strings.Contains(string(data), private) {
				t.Fatal("private Stripe data in state")
			}
		}
	}
}
