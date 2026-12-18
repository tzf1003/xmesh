package hostbilling

import (
	"encoding/json"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestBrowserBoundaryAndDisabledBilling(t *testing.T) {
	freeEnv(t)
	dir := t.TempDir()
	s := openStore(t, dir)
	for _, path := range []string{"checkout", "portal"} {
		post(t, s, "A", path, 503)
	}
	w := webhookResponse(s, nil, "")
	var failure map[string]string
	if w.Code != 503 || json.Unmarshal(w.Body.Bytes(), &failure) != nil || failure["error"] != "billing_disabled" {
		t.Fatalf("expected 503 billing_disabled, got %d %s", w.Code, w.Body)
	}
	t.Setenv("XMESH_STRIPE_SECRET_KEY", testKey)
	if _, err := Open(dir, issuer); err == nil {
		t.Fatal("accepted incomplete configuration")
	}
	f := newFixture(t)
	for _, invalid := range []string{"", "http://console.example.test", issuer + "/path", "https://foo@console.example.test"} {
		if _, err := Open(dir, invalid); err == nil {
			t.Fatal("accepted invalid issuer")
		}
	}
	for _, path := range []string{"checkout", "portal"} {
		post(t, f.s, "", path, 401)
		for _, tc := range []struct {
			origin, media, body string
			status              int
		}{
			{"", "application/json", "{}", 403},
			{"null", "application/json", "{}", 403},
			{issuer + ".other.test", "application/json", "{}", 403},
			{issuer, "text/plain", "{}", 415},
			{issuer, "application/json", `{"plan":"pro"}`, 400},
			{issuer, "application/json", `{"tenant_id":"B","customer":"cus_B"}`, 400},
			{issuer, "application/json", "null", 400},
			{issuer, "application/json", "{}{}", 400},
			{issuer, "application/json", "{}" + strings.Repeat(" ", 1024), 400},
		} {
			r := httptest.NewRequest("POST", issuer+"/v1/billing/"+path, strings.NewReader(tc.body))
			r.Header.Set("Origin", tc.origin)
			r.Header.Set("Content-Type", tc.media)
			w := httptest.NewRecorder()
			browser(f.s, "A").ServeHTTP(w, r)
			if w.Code != tc.status {
				t.Fatalf("%s expected %d, got %d", path, tc.status, w.Code)
			}
		}
	}
	f.assertPlan("A", "free")
}

func TestWebhookSignatureAndMode(t *testing.T) {
	f := newFixture(t)
	raw := []byte(`{"type":"invoice.created","id":"evt_1","livemode":false}`)
	now := f.now.Unix()
	good := signature(raw, now)
	for _, sign := range []string{"", "t=0,v1=nothex", signature(raw, now-301), signature(raw, now+301),
		signature(append(raw, ' '), now), strings.ReplaceAll(good, "v1=", "v0="), good + ",t=1"} {
		if w := webhookResponse(f.s, raw, sign); w.Code != 400 {
			t.Fatalf("invalid signature accepted: %d", w.Code)
		}
	}
	if w := webhookResponse(f.s, raw, good); w.Code != 200 {
		t.Fatalf("valid v1 during rotation: %d", w.Code)
	}
	for _, bad := range []string{`{"id":"evt_1","type":"invoice.created","livemode":true}`, `{}`, `{`, strings.Repeat(" ", 1<<20) + "{}"} {
		if w := webhookResponse(f.s, []byte(bad), signature([]byte(bad), now)); w.Code != 400 {
			t.Fatalf("invalid event accepted: %d", w.Code)
		}
	}
}

func TestWebhookBindingReplayAndRetry(t *testing.T) {
	f := newFixture(t)
	f.start("A")
	f.start("B")
	end := f.now.Add(24 * time.Hour).Unix()
	f.send("early", "customer.subscription.created", subscription("A"), 200)
	wrong := object{"id": "cs_B", "customer": "cus_B", "client_reference_id": tenantKey("B"), "mode": "payment", "payment_status": "unpaid"}
	for k, v := range wrong {
		obj := completed("A")
		obj[k] = v
		f.send("wrong_"+k, "checkout.session.completed", obj, 200)
	}
	f.assertPlan("A", "free")
	f.assertPlan("B", "free")
	// A matching checkout cannot bind a subscription owned by another customer.
	other := f.current("B", "active", testPrice, end)
	for _, field := range []string{"customer", "metadata", "id"} {
		sub := f.current("A", "active", testPrice, end)
		sub[field] = other[field]
		f.expect("subscriptions/sub_A", nil, 200, sub)
		f.send("pay", "checkout.session.completed", completed("A"), 502)
		f.assertPlan("A", "free")
	}
	f.expect("subscriptions/sub_A", nil, 503, object{"error": "private-detail"})
	f.send("pay", "checkout.session.completed", completed("A"), 502)
	f.reopen()
	f.expect("subscriptions/sub_A", nil, 200, f.current("A", "active", testPrice, end))
	f.send("pay", "checkout.session.completed", completed("A"), 200)
	f.reopen()
	f.send("pay", "checkout.session.completed", completed("A"), 200)
	if u := f.s.Snapshot("A"); u.Plan != "pro" || u.CheckoutEnabled || !u.PortalEnabled || u.DeviceLimit <= 2 || u.RequestLimit <= 10_000 {
		t.Fatalf("pro usage %+v", u)
	}
	f.assertPlan("B", "free")
	post(t, f.s, "A", "checkout", 409)
	for _, field := range []string{"customer", "metadata", "id"} {
		bad := subscription("A")
		bad[field] = subscription("B")[field]
		f.send("cancel_"+field, "customer.subscription.deleted", bad, 200)
		f.assertPlan("A", "pro")
	}
	f.send("cancel", "customer.subscription.deleted", subscription("A"), 200)
	f.reopen()
	f.send("delayed", "customer.subscription.updated", subscription("A"), 200)
	f.send("replayed", "checkout.session.completed", completed("A"), 200)
	if u := f.s.Snapshot("A"); u.Plan != "free" || !u.CheckoutEnabled || !u.PortalEnabled {
		t.Fatalf("after cancellation %+v", u)
	}
}

func TestLifecycleAndExpiry(t *testing.T) {
	f := newFixture(t)
	if err := f.s.Admit("A"); err != nil {
		t.Fatal(err)
	}
	if err := f.s.Record("A", 2, 3); err != nil {
		t.Fatal(err)
	}
	f.start("A")
	cs := completed("A")
	cs["payment_status"] = "unpaid"
	f.send("delayed", "checkout.session.completed", cs, 200)
	f.assertPlan("A", "free")
	end := f.now.Add(time.Hour).Unix()
	f.expect("subscriptions/sub_A", nil, 200, f.current("A", "active", testPrice, end))
	f.send("paid", "checkout.session.async_payment_succeeded", completed("A"), 200)
	f.assertPlan("A", "pro")
	f.now = time.Unix(end, 0)
	f.assertPlan("A", "free")
	end += 3600
	for _, tc := range []struct{ event, status, price, plan string }{
		{"renewal", "active", testPrice, "pro"},
		{"price", "active", "price_other", "free"},
		{"late", "past_due", testPrice, "free"},
		{"paid_again", "active", testPrice, "pro"},
		{"pause", "paused", testPrice, "free"},
		{"unpaid", "unpaid", testPrice, "free"},
	} {
		f.expect("subscriptions/sub_A", nil, 200, f.current("A", tc.status, tc.price, end))
		f.send(tc.event, "customer.subscription.updated", subscription("A"), 200)
		f.reopen()
		f.send(tc.event, "customer.subscription.updated", subscription("A"), 200)
		f.assertPlan("A", tc.plan)
	}
	sub := f.current("A", "active", testPrice, end)
	sub["cancel_at"] = f.now.Unix() + 1
	f.expect("subscriptions/sub_A", nil, 200, sub)
	f.send("scheduled", "customer.subscription.updated", subscription("A"), 200)
	f.assertPlan("A", "pro")
	f.now = f.now.Add(time.Second)
	f.assertPlan("A", "free")
	f.expect("subscriptions/sub_A", nil, 200, f.current("A", "canceled", testPrice, end))
	f.send("ended", "customer.subscription.updated", subscription("A"), 200)
	if u := f.s.Snapshot("A"); u.Requests != 1 || u.RxBytes != 2 || u.TxBytes != 3 || !u.CheckoutEnabled {
		t.Fatalf("usage lost across plan changes %+v", u)
	}
}

func TestConcurrentWebhookDelivery(t *testing.T) {
	f := newFixture(t)
	f.start("A")
	raw, err := json.Marshal(object{"id": "evt_pay", "type": "checkout.session.completed", "data": object{"object": completed("A")}})
	if err != nil {
		t.Fatal(err)
	}
	f.expect("subscriptions/sub_A", nil, 200, f.current("A", "active", testPrice, f.now.Unix()+3600))
	sign := signature(raw, f.now.Unix())
	results := make(chan int, 5)
	for range cap(results) {
		go func() { results <- webhookResponse(f.s, raw, sign).Code }()
	}
	for range cap(results) {
		if status := <-results; status != 200 {
			t.Errorf("webhook status %d", status)
		}
	}
	f.assertPlan("A", "pro")
}

func TestResubscribeAfterExpirationAndCancellation(t *testing.T) {
	f := newFixture(t)
	f.start("A")
	expired := session("A")
	expired["status"] = "expired"
	f.expect("checkout/sessions/cs_A", nil, 200, expired)
	f.newSession("A", "cs_second")
	f.send("expired", "checkout.session.expired", expired, 200)
	f.send("old_checkout", "checkout.session.completed", completed("A"), 200)
	f.assertPlan("A", "free")
	pay := func(id string) {
		cs := completed("A")
		cs["id"], cs["subscription"] = "cs_"+id, "sub_"+id
		sub := f.current("A", "active", testPrice, f.now.Unix()+3600)
		sub["id"] = "sub_" + id
		f.expect("subscriptions/sub_"+id, nil, 200, sub)
		f.send(id, "checkout.session.completed", cs, 200)
		f.assertPlan("A", "pro")
	}
	pay("second")
	old := subscription("A")
	old["id"] = "sub_second"
	f.send("end", "customer.subscription.deleted", old, 200)
	f.assertPlan("A", "free")
	f.newSession("A", "cs_third")
	pay("third")
	f.reopen()
	f.send("late_end", "customer.subscription.deleted", old, 200)
	f.send("late_change", "customer.subscription.updated", old, 200)
	f.assertPlan("A", "pro")
	freeEnv(t)
	u := openStore(t, f.dir).Snapshot("A")
	if u.Plan != "free" || u.PortalEnabled || u.CheckoutEnabled {
		t.Fatalf("billing disabled with previously active customer: %+v", u)
	}
}

func TestPlanChangesKeepSpentQuota(t *testing.T) {
	f := newFixture(t)
	free := f.s.Snapshot("A")
	c, path, err := f.s.month(tenantKey("A"), f.now)
	if err != nil {
		t.Fatal(err)
	}
	c.Requests = free.RequestLimit
	if err := writeJSON(path, c); err != nil {
		t.Fatal(err)
	}
	if err := f.s.Admit("A"); !errors.Is(err, ErrQuotaExceeded) {
		t.Fatalf("spent free quota: %v", err)
	}
	f.start("A")
	f.expect("subscriptions/sub_A", nil, 200, f.current("A", "active", testPrice, f.now.Unix()+3600))
	f.send("upgrade", "checkout.session.completed", completed("A"), 200)
	if err := f.s.Admit("A"); err != nil {
		t.Fatal(err)
	}
	f.send("cancel", "customer.subscription.deleted", subscription("A"), 200)
	if err := f.s.Record("A", 19, 23); err != nil {
		t.Fatal(err)
	}
	f.reopen()
	if err := f.s.Admit("A"); !errors.Is(err, ErrQuotaExceeded) {
		t.Fatalf("downgraded account over free quota: %v", err)
	}
	if u := f.s.Snapshot("A"); u.Requests != free.RequestLimit+1 || u.RxBytes != 19 || u.TxBytes != 23 {
		t.Fatalf("after downgrade %+v", u)
	}
	f.now = f.now.AddDate(0, 1, 0)
	if err := f.s.Admit("A"); err != nil || f.s.Snapshot("A").Requests != 1 {
		t.Fatalf("next month: %v", err)
	}
}
