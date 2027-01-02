package hostportal

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
)

func TestPortal(t *testing.T) {
	h := Handler()
	for path, mime := range map[string]string{
		"/": "text/html", "/bind": "text/html", "/portal/portal.css": "text/css",
		"/portal/portal.js": "text/javascript", "/portal/bind.js": "text/javascript", "/portal/launch.js": "text/javascript",
		"/portal/control.js": "text/javascript", "/portal/device.js": "text/javascript", "/portal/config.js": "text/javascript", "/portal/control.css": "text/css",
		"/portal/studio.js": "text/javascript", "/portal/studio.css": "text/css", "/portal/attach.js": "text/javascript",
		"/portal/pdfread.js": "text/javascript", "/portal/devicefiles.js": "text/javascript", "/portal/socket.js": "text/javascript",
		"/portal/pdf/pdf.mjs": "text/javascript", "/portal/pdf/pdf.worker.mjs": "text/javascript", "/portal/pdf/cmaps.bin": "application/octet-stream",
		"/portal/pdf/jbig2_nowasm_fallback.js": "text/javascript", "/portal/pdf/openjpeg_nowasm_fallback.js": "text/javascript",
		"/portal/workspace.js": "text/javascript", "/portal/kit.js": "text/javascript", "/portal/workspace.css": "text/css",
		"/portal/tools.js": "text/javascript", "/portal/files.js": "text/javascript", "/portal/terminal.js": "text/javascript",
		"/portal/xterm.js": "text/javascript", "/portal/xterm.css": "text/css", "/portal/fit.js": "text/javascript",
		"/portal/updates.js": "text/javascript", "/portal/updates.css": "text/css",
		"/portal/agent.js": "text/javascript", "/portal/agent.css": "text/css",
		"/portal/mark.svg": "image/svg+xml", "/portal/mesh.svg": "image/svg+xml", "/portal/icons.svg": "image/svg+xml",
	} {
		t.Run(path, func(t *testing.T) {
			for _, method := range []string{http.MethodGet, http.MethodHead} {
				w := httptest.NewRecorder()
				h.ServeHTTP(w, httptest.NewRequest(method, path, nil))
				if w.Code != http.StatusOK || !strings.HasPrefix(w.Header().Get("Content-Type"), mime) {
					t.Fatalf("%s %s: %d %s", method, path, w.Code, w.Header().Get("Content-Type"))
				}
				if (w.Body.Len() > 0) != (method == http.MethodGet) {
					t.Fatalf("unexpected body length for %s: %d", method, w.Body.Len())
				}
				for k, want := range map[string]string{
					"Cache-Control": "no-store", "Referrer-Policy": "no-referrer", "X-Frame-Options": "DENY",
					"X-Content-Type-Options": "nosniff", "Cross-Origin-Resource-Policy": "same-origin",
				} {
					if got := w.Header().Get(k); got != want {
						t.Errorf("%s = %q, want %q", k, got, want)
					}
				}
				if mime != "text/html" {
					continue
				}
				csp := w.Header().Get("Content-Security-Policy")
				connect := "connect-src 'none'"
				if path == "/" {
					connect = "connect-src 'self'"
				}
				for _, directive := range []string{"default-src 'none'", "script-src 'self'", "style-src 'self'", "frame-ancestors 'none'", "base-uri 'none'", "form-action 'none'", connect} {
					if !strings.Contains("; "+csp+";", "; "+directive+";") {
						t.Errorf("missing directive %q in %q", directive, csp)
					}
				}
				if regexp.MustCompile(`(?i)<style\b|\s(?:style|on\w+)\s*=|<script[^>]*>\s*[^<\s]|(?:href|src)="(?:https?:)?//`).Match(w.Body.Bytes()) {
					t.Error("expected local CSS and scripts only")
				}
				if path == "/bind" && bytes.Contains(w.Body.Bytes(), []byte("/portal/portal.js")) {
					t.Error("handoff page must be independent of the authenticated console")
				}
			}
		})
	}
}

func TestTerminalStyleNonce(t *testing.T) {
	h := Handler()
	var previous string
	for range 2 {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/", nil))
		policy := w.Header().Get("Content-Security-Policy")
		m := regexp.MustCompile(`style-src-elem 'self' 'nonce-([^']+)'`).FindStringSubmatch(policy)
		if len(m) != 2 || m[1] == previous || !strings.Contains(w.Body.String(), `name="xmesh-style-nonce" content="`+m[1]+`"`) ||
			strings.Contains(policy, "unsafe-inline") || strings.Contains(w.Body.String(), "__STYLE_NONCE__") {
			t.Fatal("expected a distinct style nonce bound to the document")
		}
		previous = m[1]
	}
}

func TestPortalRouteBoundary(t *testing.T) {
	mux := http.NewServeMux()
	mux.Handle("/", Handler())
	mux.HandleFunc("GET /v1/me", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusUnauthorized) })
	for _, tc := range []struct {
		method, path string
		code         int
	}{
		{"GET", "/v1/me", 401}, {"GET", "/v1/overview", 404}, {"GET", "/t/t-abcdef/mcp", 404},
		{"GET", "/oauth/authorize", 404}, {"GET", "/portal/", 404}, {"GET", "/static/index.html", 404},
		{"GET", "/portal/portal.go", 404}, {"GET", "/portal/portal.test.mjs", 404}, {"GET", "/bind/", 404},
		{"POST", "/bind", 405}, {"POST", "/", 405}, {"PUT", "/portal/portal.js", 405},
	} {
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest(tc.method, tc.path, nil))
		if w.Code != tc.code || (tc.code == 405 && w.Header().Get("Allow") != "GET, HEAD") {
			t.Errorf("%s %s: %d, Allow %q", tc.method, tc.path, w.Code, w.Header().Get("Allow"))
		}
	}
}
