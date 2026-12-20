package hosted

import (
	"context"
	"encoding/base64"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/tzf1003/xmesh/internal/saaswire"
)

// OAuth codes can only be exchanged with the verifier held by the Agent.
// The rendezvous is scoped to this tenant instance and binding generation.
// All map accesses run under t.enrollment, including revocation checks.
type connectorPending struct {
	device     string
	generation uint64
	until      time.Time
	code       string
}

var connectorTenants sync.Map // *tenant -> map[state]*connectorPending
func (t *tenant) connectorRequests(now time.Time) map[string]*connectorPending {
	value, loaded := connectorTenants.LoadOrStore(t, make(map[string]*connectorPending))
	if !loaded {
		context.AfterFunc(t.ctx, func() { connectorTenants.Delete(t) })
	}
	entries := value.(map[string]*connectorPending)
	for state, v := range entries {
		if !v.until.After(now) {
			delete(entries, state)
		}
	}
	return entries
}
func connectorNonce(s string) bool {
	raw, err := base64.RawURLEncoding.Strict().DecodeString(s)
	return len(s) == 43 && err == nil && len(raw) == 32
}
func (t *tenant) connectorBinding(id string) (uint64, bool) {
	grant, ok := t.trust.Find(id)
	return grant.Generation, ok && t.reg.active(t.id, id) && t.ctx.Err() == nil
}
func (p *Platform) connectorDevice(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	tenantID := r.PathValue("tenant")
	if r.TLS == nil || r.Method != "POST" || tenantID == "" || !saaswire.IsConnectorDevicePath(r.URL.Path, tenantID) || r.URL.RawPath != "" || r.URL.ForceQuery || r.Header.Get("Upgrade") != "" {
		reject(w, 400, "invalid_request")
		return
	}
	t, id := p.privatePeer(r)
	if t == nil {
		reject(w, 401, "device_identity_required")
		return
	}
	var in saaswire.ConnectorRequest
	media, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 512))
	if media != "application/json" || err != nil || !saaswire.Decode(raw, &in) || !connectorNonce(in.State) {
		reject(w, 400, "invalid_request")
		return
	}
	t.enrollment.Lock()
	defer t.enrollment.Unlock()
	generation, ok := t.connectorBinding(id)
	verified, err := t.trust.VerifyCertificate(r.TLS.PeerCertificates[0], "")
	if !ok || err != nil || verified.Generation != generation {
		reject(w, 403, "device_identity_required")
		return
	}
	now := time.Now().UTC()
	entries := t.connectorRequests(now)
	pending := entries[in.State]
	if strings.HasSuffix(r.URL.Path, "/start") {
		if pending != nil {
			reject(w, 409, "invalid_request")
			return
		}
		for key, old := range entries {
			if old.device == id {
				delete(entries, key)
			}
		}
		if len(entries) >= 256 {
			reject(w, 429, "agent_busy")
			return
		}
		pending = &connectorPending{device: id, generation: generation, until: now.Add(5 * time.Minute)}
		entries[in.State] = pending
	} else if pending == nil || pending.device != id || pending.generation != generation {
		reject(w, 410, "authorization_expired")
		return
	}
	if pending.code != "" {
		delete(entries, in.State)
		respond(w, 200, saaswire.ConnectorGrant{State: "approved", Code: pending.code})
		return
	}
	respond(w, 200, saaswire.ConnectorGrant{State: "authorizing", ExpiresAt: &pending.until})
}
func (p *Platform) connectorCallback(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'")
	id := r.PathValue("tenant")
	q, err := url.ParseQuery(r.URL.RawQuery)
	if r.Method != "GET" || r.URL.RawPath != "" || err != nil || len(q) != 3 || len(q["iss"]) != 1 || len(q["state"]) != 1 || len(q["code"]) != 1 || q.Get("iss") != p.opts.Issuer+"/t/"+id || !connectorNonce(q.Get("state")) || !connectorNonce(q.Get("code")) {
		reject(w, 400, "invalid_request")
		return
	}
	t, err := p.getTenant(id)
	if err != nil {
		reject(w, 410, "authorization_expired")
		return
	}
	t.enrollment.Lock()
	defer t.enrollment.Unlock()
	now := time.Now().UTC()
	v := t.connectorRequests(now)[q.Get("state")]
	if v == nil || v.code != "" {
		reject(w, 410, "authorization_expired")
		return
	}
	generation, ok := t.connectorBinding(v.device)
	if !ok || generation != v.generation {
		reject(w, 410, "authorization_expired")
		return
	}
	v.code = q.Get("code")
	if deadline := now.Add(time.Minute); deadline.Before(v.until) {
		v.until = deadline
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = io.WriteString(w, "授权确认已提交。请返回控制台查看设备激活结果。")
}
