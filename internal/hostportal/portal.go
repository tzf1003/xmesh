// Package hostportal serves the embedded xmesh console and device handoff page.
package hostportal

import (
	"bytes"
	"crypto/rand"
	"embed"
	"net/http"
)

//go:embed static/*
var assets embed.FS

const policy = "default-src 'none'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'; " +
	"object-src 'none'; script-src 'self'; style-src 'self'; img-src 'self' blob:; "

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
		case "/bind":
			file = "static/bind.html"
		case "/portal/portal.js", "/portal/updates.js", "/portal/bind.js", "/portal/launch.js", "/portal/agent.js",
			"/portal/control.js", "/portal/device.js", "/portal/config.js", "/portal/studio.js", "/portal/transcript.js",
			"/portal/workspace.js", "/portal/kit.js", "/portal/tools.js", "/portal/files.js",
			"/portal/terminal.js", "/portal/xterm.js", "/portal/fit.js",
			"/portal/charts.js", "/portal/dashboard.js", "/portal/history.js", "/portal/monitor.js", "/portal/attach.js",
			"/portal/pdfread.js", "/portal/devicefiles.js", "/portal/socket.js":
			// Windows can override extension types via its registry. Serve the
			// same module MIME type with nosniff on every host.
			h.Set("Content-Type", "text/javascript; charset=utf-8")
			fallthrough
		case "/portal/portal.css", "/portal/updates.css", "/portal/agent.css", "/portal/control.css", "/portal/studio.css",
			"/portal/workspace.css", "/portal/xterm.css", "/portal/dashboard.css",
			"/portal/mark.svg", "/portal/mesh.svg", "/portal/icons.svg":
			file = "static/" + r.URL.Path[len("/portal/"):]
		// The PDF reader is stored compressed and only loaded for a PDF.
		case "/portal/pdf/pdf.mjs", "/portal/pdf/pdf.worker.mjs",
			"/portal/pdf/jbig2_nowasm_fallback.js", "/portal/pdf/openjpeg_nowasm_fallback.js":
			h.Set("Content-Type", "text/javascript; charset=utf-8")
			h.Set("Content-Encoding", "gzip")
			file = "static/" + r.URL.Path[len("/portal/"):] + ".gz"
		case "/portal/pdf/cmaps.bin":
			h.Set("Content-Type", "application/octet-stream")
			h.Set("Content-Encoding", "gzip")
			file = "static/pdf/cmaps.bin.gz"
		default:
			http.NotFound(w, r)
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			h.Set("Allow", "GET, HEAD")
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if file == "static/index.html" {
			// xterm generates styles for the cell grid and colors at runtime.
			nonce := rand.Text()
			h.Set("Content-Security-Policy", policy+"connect-src 'self'; style-src-elem 'self' 'nonce-"+nonce+"'")
			h.Set("Content-Type", "text/html; charset=utf-8")
			if r.Method == http.MethodGet {
				body, _ := assets.ReadFile(file)
				_, _ = w.Write(bytes.Replace(body, []byte("__STYLE_NONCE__"), []byte(nonce), 1))
			}
			return
		}
		http.ServeFileFS(w, r, assets, file)
	})
}
