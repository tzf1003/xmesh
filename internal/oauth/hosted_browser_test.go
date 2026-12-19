package oauth

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"testing"
	"time"
)

// Exercise the public form action and cookie path through a real browser. Both
// tenants share a browser and HTTPS origin, with a separate login tab for each.
func TestHostedBrowserConsent(t *testing.T) {
	browser := os.Getenv("XMESH_TEST_BROWSER")
	if browser == "" {
		t.Skip("set XMESH_TEST_BROWSER to a Chromium binary")
	}
	mux := http.NewServeMux()
	srv := httptest.NewTLSServer(mux)
	t.Cleanup(srv.Close)
	hits := make(chan url.Values, 2)
	callbackServer := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// A favicon request can arrive between the two consent redirects.
		if r.URL.Path != "/callback" {
			http.NotFound(w, r)
			return
		}
		hits <- r.URL.Query()
		w.WriteHeader(200)
	}))
	t.Cleanup(callbackServer.Close)
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	pin := sha256.Sum256(srv.Certificate().RawSubjectPublicKeyInfo)
	chrome := startChrome(t, browser, base64.StdEncoding.EncodeToString(pin[:]))
	callback := callbackServer.URL + "/callback"
	var tabs []string
	var issuers []string
	for _, prefix := range []string{"/t/t-01", "/t/t-02"} {
		o := hostedOptions(t, prefix, "one@example.test")
		o.Issuer = srv.URL
		h := serveHosted(t, o)
		mux.Handle(prefix+"/", h.handler)
		reg, _ := json.Marshal(map[string]any{"client_name": "CLI", "redirect_uris": []string{callback}})
		status, body := postIssuer(t, srv.Client(), h.Issuer()+"/oauth/register", "application/json", reg)
		var registered Client
		if status != 201 || json.Unmarshal(body, &registered) != nil || registered.ID == "" {
			t.Fatalf("browser client registration failed (%d)", status)
		}
		q := hostedQuery(registered.ID, random())
		q.Set("redirect_uri", callback)
		q.Set("resource", h.Issuer()+"/mcp")
		var target struct{ TargetID string }
		page := h.Issuer() + "/oauth/authorize?" + q.Encode()
		if err := chrome.callInto(ctx, "", "Target.createTarget", map[string]any{"url": page}, &target); err != nil {
			t.Fatal(err)
		}
		var tab struct{ SessionID string }
		if err := chrome.callInto(ctx, "", "Target.attachToTarget", map[string]any{"targetId": target.TargetID, "flatten": true}, &tab); err != nil {
			t.Fatal(err)
		}
		if err := pollUntil(ctx, "hosted consent", func() (bool, error) {
			v, err := chrome.eval(ctx, tab.SessionID, `document.querySelector('#scopes')?.textContent`)
			return v == hostedDefaults, err
		}); err != nil {
			t.Fatal(err)
		}
		tabs = append(tabs, tab.SessionID)
		issuers = append(issuers, h.Issuer())
	}
	// Loading the second form must leave the first tab's CSRF cookie intact.
	for i, tab := range tabs {
		ok, err := chrome.eval(ctx, tab, `(() => {
			const form = document.forms[0];
			form.elements.email.value = 'one@example.test';
			form.elements.password.value = 'test password';
			if (form.elements.consent.checked || form.checkValidity()) return false;
			form.elements.consent.click();
			form.requestSubmit();
			return true;
		})()`)
		if err != nil || ok != true {
			t.Fatal("browser consent failed", err)
		}
		select {
		case hit := <-hits:
			if hit.Get("iss") != issuers[i] || hit.Get("state") != "cli state" || hit.Get("code") == "" {
				t.Fatal("wrong issuer or missing callback fields")
			}
		case <-ctx.Done():
			t.Fatal("timed out waiting for hosted callback")
		}
	}
}
