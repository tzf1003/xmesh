// Package hostportal serves the embedded xmesh console and device handoff page.
package hostportal

import (
	"embed"
	"net/http"
)

//go:embed static/*
var assets embed.FS

const policy = "default-src 'none'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'; " +
	"object-src 'none'; script-src 'self'; style-src 'self'; img-src 'self'; "

// Handler is the fallback route at /. API, OAuth and MCP routes belong to the parent mux.
func Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Cache-Control", "no-store")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Cross-Origin-Resource-Policy", "same-origin")
		h.Set("Content-Security-Policy", policy+"connect-src 'none'")

		var file string
		switch r.URL.Path {
		case "/":
			file = "static/index.html"
			h.Set("Content-Security-Policy", policy+"connect-src 'self'")
		case "/bind":
			file = "static/bind.html"
		case "/portal/portal.js", "/portal/bind.js", "/portal/launch.js", "/portal/agent.js",
			"/portal/control.js", "/portal/device.js", "/portal/config.js", "/portal/studio.js":
			// Windows can override extension types via its registry. Serve the
			// same module MIME type with nosniff on every host.
			h.Set("Content-Type", "text/javascript; charset=utf-8")
			fallthrough
		case "/portal/portal.css", "/portal/agent.css", "/portal/control.css", "/portal/studio.css",
			"/portal/mark.svg", "/portal/mesh.svg", "/portal/icons.svg":
			file = "static/" + r.URL.Path[len("/portal/"):]
		default:
			http.NotFound(w, r)
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			h.Set("Allow", "GET, HEAD")
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}
		http.ServeFileFS(w, r, assets, file)
	})
}
