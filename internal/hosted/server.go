// Package hosted assembles a single-host SaaS control plane and MCP relay.
package hosted

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
	"github.com/tzf1003/xmesh/internal/device"
	"github.com/tzf1003/xmesh/internal/devicelink"
	"github.com/tzf1003/xmesh/internal/filelock"
	"github.com/tzf1003/xmesh/internal/hostaccount"
	"github.com/tzf1003/xmesh/internal/hostbilling"
	"github.com/tzf1003/xmesh/internal/hostportal"
	"github.com/tzf1003/xmesh/internal/hostwire"
	"github.com/tzf1003/xmesh/internal/oauth"
	"github.com/tzf1003/xmesh/internal/privdir"
	"github.com/tzf1003/xmesh/internal/saaswire"
)

type Options struct {
	Dir, Issuer, Fingerprint string
	Scopes                   []string
	SaaSWorkspaceGrants      []string
	Surface                  string
	Admission                AdmissionHook
	Usage                    UsageEmitter
	Clients                  http.Handler
	SaaSClients              http.Handler
}
type Platform struct {
	control   *controlStore
	opts      Options
	authority string
	ctx       context.Context
	cancel    context.CancelFunc
	lock      *os.File
	accounts  *hostaccount.Store
	usage     *hostbilling.Store
	reg       *registry
	connect   *connectStore
	router    *http.ServeMux
	mu        sync.Mutex
	tenants   map[string]*tenant
	attempts  map[string]attempt
}
type attempt struct {
	start time.Time
	n     int
}

type tenant struct {
	piModeMu    sync.RWMutex // serializes preference changes with full-access permits
	piScopes    []string
	control     *controlStore
	results     commandResults
	id          string
	ctx         context.Context
	cancel      context.CancelFunc
	reg         *registry
	identity    *device.Identity
	trust       *device.TrustStore
	links       *devicelink.Manager
	directory   *device.Directory
	billing     *hostbilling.Store
	surface     string
	admission   AdmissionHook
	usage       UsageEmitter
	edge        http.Handler
	enrollment  sync.Mutex
	agents      map[string]*agentChannel
	auth        *oauth.Server
	leases      map[string]*lease
	seen        sync.Map
	workspaces  chan struct{}
	maintenance maintenanceGate
	downloads   piDownloads
	lastReport  map[string]cachedReport // guarded by enrollment
	ciRead      map[string]time.Time    // last background runner read, guarded by enrollment
	loaded      time.Time
	lastOnline  map[string]bool // owned by the presence sampler
	looking     atomic.Bool     // one workflow name lookup at a time
}

// Browser TLS and device mTLS share one port. A device advertises a marker
// in the ClientHello and then speaks HTTP/1.1 for the WebSocket upgrade.
// The marker only requests a certificate. Trust still depends on its pinned key.
func TLS(cert tls.Certificate) *tls.Config {
	base := &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{cert}}
	devices := base.Clone()
	devices.ClientAuth = tls.RequireAnyClientCert
	devices.NextProtos = []string{"http/1.1"}
	base.GetConfigForClient = func(hello *tls.ClientHelloInfo) (*tls.Config, error) {
		if hello.ServerName == hostwire.DeviceSNI {
			return devices, nil
		}
		return nil, nil
	}
	return base
}

func Open(parent context.Context, o Options) (*Platform, error) {
	if !hostwire.ValidOrigin(o.Issuer) || o.Dir == "" || len(o.Fingerprint) != 64 {
		return nil, errors.New("invalid hosted server options")
	}
	switch o.Surface {
	case "":
		o.Surface = "unified"
	case "full", "unified", "compact":
	default:
		return nil, errors.New("invalid tool surface")
	}
	if len(o.Scopes) == 0 {
		o.Scopes = []string{"devices:read", "sys:*", "fs:read:*", "exec:*"}
	}
	if _, err := oauth.Expand(o.Scopes); err != nil {
		return nil, err
	}
	if _, err := oauth.Expand(o.SaaSWorkspaceGrants); err != nil {
		return nil, err
	}
	for _, grant := range o.SaaSWorkspaceGrants {
		if !strings.HasPrefix(grant, "fs:write:") && !strings.HasPrefix(grant, "pty:") {
			return nil, errors.New("SaaS workspace grants accept only fs:write:<device> and pty:<device>")
		}
	}
	if e := privdir.Ensure(o.Dir); e != nil {
		return nil, e
	}
	wait, release := context.WithTimeout(parent, 2*time.Second)
	defer release()
	lock, e := filelock.Acquire(wait, filepath.Join(o.Dir, "server.lock"))
	if e != nil {
		return nil, fmt.Errorf("lock server state: %w", e)
	}
	ctx, cancel := context.WithCancel(parent)
	authority, _ := url.Parse(o.Issuer)
	p := &Platform{opts: o, authority: authority.Host, lock: lock, ctx: ctx, cancel: cancel, tenants: make(map[string]*tenant), attempts: make(map[string]attempt)}
	success := false
	defer func() {
		if !success {
			p.Close()
		}
	}()
	if p.reg, e = loadRegistry(o.Dir); e != nil {
		return nil, e
	}
	if p.accounts, e = hostaccount.Open(filepath.Join(o.Dir, "accounts"), o.Issuer); e != nil {
		return nil, e
	}
	if p.usage, e = hostbilling.Open(filepath.Join(o.Dir, "billing"), o.Issuer); e != nil {
		return nil, e
	}
	if p.control, e = openControl(o.Dir); e != nil {
		return nil, e
	}
	mux := http.NewServeMux()
	p.router = mux
	p.accounts.Register(mux)
	p.usage.Register(mux, func(r *http.Request) (string, string, bool) {
		a, ok := p.accounts.Current(r)
		return a.TenantID, a.Email, ok
	})
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) { respond(w, 200, map[string]bool{"ok": true}) })
	mux.HandleFunc("GET /v1/overview", p.manage)
	mux.HandleFunc("GET /v1/workspace", p.workspace)
	mux.HandleFunc("POST /v1/bootstrap", p.manage)
	mux.HandleFunc("POST /v1/connect/start", p.connectDevice)
	mux.HandleFunc("POST /v1/connect/poll", p.connectDevice)
	mux.HandleFunc("POST /v1/connect/approve", p.manage)
	mux.HandleFunc("POST /v1/revoke", p.manage)
	mux.HandleFunc("POST /v1/agent", p.manage)
	mux.HandleFunc("POST /v1/connector/{tenant}/start", p.connectorDevice)
	mux.HandleFunc("POST /v1/connector/{tenant}/poll", p.connectorDevice)
	mux.HandleFunc("GET /v1/connector/{tenant}/callback", p.connectorCallback)
	for _, path := range []string{"/v1/control", "/v1/pi/chat", "/v1/pi/watch", "/v1/pi/attach", "/v1/pi/profiles", "/v1/pi/deployments", "/v1/pi/sessions", "/v1/ci/sources", "/v1/ci/bindings", "/v1/devices/{id}/config", "/v1/devices/{id}/connector", "/v1/tasks"} {
		mux.HandleFunc("POST "+path, p.manage)
	}
	p.registerHistory(mux)
	mux.HandleFunc("GET /v1/relay/{tenant}/agent", p.agentRelay)
	mux.HandleFunc("POST /v1/bootstrap/redeem", p.redeem)
	mux.HandleFunc("GET /v1/relay/{tenant}/mesh/v2/link", p.relay)
	mux.HandleFunc("/t/{tenant}/{rest...}", p.tenantHTTP)
	mux.HandleFunc("GET /.well-known/oauth-authorization-server/t/{tenant}", p.tenantHTTP)
	mux.HandleFunc("GET /.well-known/oauth-protected-resource/t/{tenant}/mcp", p.tenantHTTP)
	mux.HandleFunc("/v1/", func(w http.ResponseWriter, r *http.Request) { reject(w, 404, "unknown_endpoint") })
	if o.Clients != nil {
		mux.Handle("/client/", o.Clients)
	}
	if o.SaaSClients != nil {
		mux.Handle("/saas/", o.SaaSClients)
		if snapshot, ok := o.SaaSClients.(interface{ Version() string }); ok {
			p.control.release = snapshot.Version()
		}
	}
	mux.HandleFunc("POST /v1/agent/result", p.manage)
	mux.HandleFunc("POST /v1/relay/{tenant}/negotiate", p.negotiate)
	mux.HandleFunc("GET /v1/relay/{tenant}/private", p.privateRelay)
	mux.Handle("/", hostportal.Handler())
	p.connect = newConnectStore(ctx)
	p.control.wg.Go(func() { p.control.run(p) })
	p.control.wg.Go(p.observe)
	success = true
	return p, nil
}
func (p *Platform) Close() {
	p.cancel()
	if p.control != nil {
		p.control.wg.Wait()
		p.control.db.Close()
	}
	if p.connect != nil {
		<-p.connect.done
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, t := range p.tenants {
		t.cancel()
		t.links.Close()
		t.directory.Close()
	}
	p.tenants = nil
	_ = p.lock.Close()
}
func (p *Platform) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	if r.TLS == nil || !strings.EqualFold(r.Host, p.authority) {
		reject(w, 421, "misdirected_request")
		return
	}
	if r.URL.RawPath != "" || strings.Contains(r.URL.Path, "\\") {
		reject(w, 400, "invalid_path")
		return
	}
	if r.Body != nil {
		limit := int64(64 << 10)
		if strings.HasSuffix(r.URL.Path, "/mcp") {
			limit = 16 << 20
		} else if r.URL.Path == "/v1/billing/webhook" {
			limit = 1 << 20
		} else if r.URL.Path == "/v1/pi/attach" {
			limit = saaswire.PiAttachBody
		}
		r.Body = http.MaxBytesReader(w, r.Body, limit)
	}
	p.router.ServeHTTP(w, r)
}
func (p *Platform) getTenant(id string) (*tenant, error) {
	if !hostwire.ValidTenant(id) {
		return nil, errInvalid
	}
	a, ok, lookupErr := p.accounts.LookupChecked(id)
	if lookupErr != nil {
		return nil, lookupErr
	}
	if !ok {
		return nil, errInvalid
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.ctx.Err() != nil {
		return nil, context.Canceled
	}
	if t := p.tenants[id]; t != nil {
		return t, nil
	}
	dir := filepath.Join(p.opts.Dir, "tenants", id)
	if e := privdir.Ensure(dir); e != nil {
		return nil, e
	}
	key, e := device.LoadIdentity(p.ctx, dir)
	if e != nil {
		return nil, e
	}
	trust, e := device.OpenTrust(dir)
	if e != nil {
		return nil, e
	}
	t := &tenant{loaded: time.Now(), control: p.control, id: id, identity: key, trust: trust, reg: p.reg, billing: p.usage, surface: p.opts.Surface, admission: p.opts.Admission, usage: p.opts.Usage}
	t.piScopes = slices.Concat(p.opts.Scopes, p.opts.SaaSWorkspaceGrants)
	if e = t.reconcile(p.ctx); e != nil {
		return nil, e
	}
	authorizer, e := oauth.New(oauth.Options{Issuer: p.opts.Issuer, HostedPrefix: "/t/" + id, HostedLogin: func(email, password string) bool {
		account, valid := p.accounts.Authenticate(email, password)
		return valid && account.TenantID == a.TenantID
	}, StateDir: filepath.Join(dir, "oauth"), DynamicScopes: p.opts.Scopes})
	if e != nil {
		return nil, e
	}
	ctx, cancel := context.WithCancel(p.ctx)
	t.ctx, t.cancel = ctx, cancel
	t.workspaces = make(chan struct{}, 16)
	directory := device.NewDirectory(ctx, trust, key.ID)
	t.directory = directory
	if e = directory.SetProvider(device.ServerRelay, 1, true); e != nil {
		cancel()
		return nil, e
	}
	t.links, e = devicelink.NewManager(ctx, devicelink.Options{Identity: key, Trust: trust, Directory: directory, PathOrder: func() []device.PathKind { return []device.PathKind{device.ServerRelay} }, Dial: func(context.Context, string, device.Path) (*websocket.Conn, error) {
		return nil, devicelink.ErrUnavailable
	}, OnActivity: func(a devicelink.Activity) { t.seen.Store(a.DeviceID, time.Now().UTC()) }})
	if e != nil {
		cancel()
		return nil, e
	}
	t.auth = authorizer
	t.leases = make(map[string]*lease)
	t.edge = authorizer.Handler(t.mcpHandler())
	p.tenants[id] = t
	return t, nil
}
func (p *Platform) tenantHTTP(w http.ResponseWriter, r *http.Request) {
	t, e := p.getTenant(r.PathValue("tenant"))
	if e != nil {
		if !errors.Is(e, errInvalid) {
			reject(w, 503, "tenant_unavailable")
			return
		}
		reject(w, 404, "unknown_tenant")
		return
	}
	path := "/" + r.PathValue("rest")
	if strings.HasPrefix(r.URL.Path, "/.well-known/") {
		path, _, _ = strings.Cut(r.URL.Path, "/t/")
	}
	req := r.Clone(r.Context())
	req.URL.Path = path
	req.URL.RawPath = ""
	t.edge.ServeHTTP(w, req)
}
func (p *Platform) relay(w http.ResponseWriter, r *http.Request) {
	if len(r.TLS.PeerCertificates) != 1 || r.Header.Get("Origin") != "" {
		reject(w, 401, "device_identity_required")
		return
	}
	t, e := p.getTenant(r.PathValue("tenant"))
	if e != nil {
		if !errors.Is(e, errInvalid) {
			reject(w, 503, "tenant_unavailable")
			return
		}
		reject(w, 401, "device_unavailable")
		return
	}
	peer, e := t.trust.VerifyCertificate(r.TLS.PeerCertificates[0], "")
	if e != nil || !t.reg.active(t.id, peer.Document.DeviceID) {
		reject(w, 401, "unbound_device")
		return
	}
	if !t.admit(r.Context(), TenantContext{TenantID: t.id, DeviceID: peer.Document.DeviceID}, "relay") {
		reject(w, 429, "relay_limit")
		return
	}
	req := r.Clone(r.Context())
	req.URL.Path = devicelink.LinkPath
	t.links.Handler(device.ServerRelay).ServeHTTP(w, req)
}
func respond(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}
func reject(w http.ResponseWriter, status int, code string) {
	respond(w, status, map[string]string{"error": code})
}
func readJSON(r *http.Request, v any) bool {
	media, _, e := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if e != nil || media != "application/json" {
		return false
	}
	d := json.NewDecoder(r.Body)
	d.DisallowUnknownFields()
	return d.Decode(v) == nil && d.Decode(new(any)) == io.EOF
}
func (p *Platform) allowRedeem(addr string) bool {
	ip, _, _ := net.SplitHostPort(addr)
	p.mu.Lock()
	defer p.mu.Unlock()
	now := time.Now()
	if len(p.attempts) >= 4096 {
		for k, a := range p.attempts {
			if now.Sub(a.start) >= time.Minute {
				delete(p.attempts, k)
			}
		}
	}
	a := p.attempts[ip]
	if a.start.IsZero() && len(p.attempts) >= 4096 {
		return false
	}
	if now.Sub(a.start) >= time.Minute {
		a = attempt{start: now}
	}
	a.n++
	p.attempts[ip] = a
	return a.n <= 30
}
func (p *Platform) redeem(w http.ResponseWriter, r *http.Request) {
	if !p.allowRedeem(r.RemoteAddr) {
		w.Header().Set("Retry-After", "60")
		reject(w, 429, "rate_limited")
		return
	}
	var req hostwire.Request
	if !readJSON(r, &req) || req.Verify(p.opts.Issuer, time.Now()) != nil || len(r.TLS.PeerCertificates) != 1 {
		reject(w, 403, "invalid_proof")
		return
	}
	peer, e := device.IDFromKey(r.TLS.PeerCertificates[0].PublicKey)
	if e != nil || peer != req.Device.DeviceID {
		reject(w, 403, "invalid_proof")
		return
	}
	hash := hostwire.TokenHash(req.Token)
	t, e := p.getTenant(p.reg.owner(hash))
	if e != nil {
		if !errors.Is(e, errInvalid) {
			reject(w, 503, "tenant_unavailable")
			return
		}
		reject(w, 409, errInvalid.Error())
		return
	}
	t.enrollment.Lock()
	defer t.enrollment.Unlock()
	if !t.admit(r.Context(), TenantContext{TenantID: t.id, DeviceID: peer}, "bind") {
		reject(w, 429, "binding_limit")
		return
	}
	if e = p.reg.redeem(t.id, hash, req.Device, p.usage.Snapshot(t.id).DeviceLimit); e != nil {
		switch e {
		case errLimit, errConflict, errInvalid:
			reject(w, 409, e.Error())
		default:
			reject(w, 500, "storage_unavailable")
		}
		return
	}
	if e = t.reconcile(p.ctx); e != nil {
		reject(w, 503, "retry_binding")
		return
	}
	respond(w, 200, hostwire.Binding{Server: p.opts.Issuer, FP: p.opts.Fingerprint, TenantID: t.id, DeviceID: peer, Peer: t.identity.Document("xmesh-server")})
}

type bootstrapInvite struct {
	URL       string    `json:"url"`
	ExpiresAt time.Time `json:"expires_at"`
}

func (p *Platform) issueBootstrap(t *tenant, pairing *connectSession) (bootstrapInvite, error) {
	t.enrollment.Lock()
	defer t.enrollment.Unlock()
	if !p.usage.Snapshot(t.id).DeviceLimit.Allows(len(p.reg.list(t.id))) {
		return bootstrapInvite{}, errLimit
	}
	// Tenant initialization, enrollment and quota lookup can outlive the code.
	if pairing != nil && !p.connect.validClaim(pairing) {
		return bootstrapInvite{}, errConnectCode
	}
	raw, expiry, err := p.reg.issue(t.id)
	if err != nil {
		return bootstrapInvite{}, err
	}
	link := hostwire.Link{Server: p.opts.Issuer, FP: p.opts.Fingerprint, Token: raw}
	return bootstrapInvite{URL: link.URL(), ExpiresAt: expiry}, nil
}

func rejectBootstrap(w http.ResponseWriter, err error) {
	switch err {
	case errLimit, errConnectCode:
		reject(w, 409, err.Error())
	case errPending:
		reject(w, 429, err.Error())
	default:
		reject(w, 500, "storage_unavailable")
	}
}

func (p *Platform) manage(w http.ResponseWriter, r *http.Request) {
	a, ok := p.accounts.Current(r)
	if !ok {
		reject(w, 401, "login_required")
		return
	}
	if r.Method == "POST" && r.Header.Get("Origin") != p.opts.Issuer {
		reject(w, 403, "invalid_origin")
		return
	}
	if r.URL.Path == "/v1/connect/approve" {
		p.approveConnect(w, r, a)
		return
	}
	t, e := p.getTenant(a.TenantID)
	if e != nil {
		reject(w, 503, "tenant_unavailable")
		return
	}
	switch r.URL.Path {
	case "/v1/overview":
		view := record{"tenant_id": t.id, "email": a.Email, "mcp_url": p.opts.Issuer + "/t/" + t.id + "/mcp", "devices": t.ownerDevices(), "usage": p.usage.Snapshot(t.id)}
		if p.control.release != "" {
			view["agent_release"] = p.control.release
			if data, code := p.control.execute(r.Context(), t, controlRequest{Op: "updates"}); code == "" {
				view["agent_updates"] = data["items"]
			}
		}
		if t.control != nil {
			p.control.refreshCI(t)
			if n, err := p.control.ciAlerts(r.Context(), t); err == nil {
				view["ci_alerts"] = n
			}
		}
		respond(w, 200, view)
	case "/v1/bootstrap":
		if !readJSON(r, &struct{}{}) {
			reject(w, 400, "invalid_request")
			return
		}
		invite, e := p.issueBootstrap(t, nil)
		if e != nil {
			rejectBootstrap(w, e)
			return
		}
		respond(w, 201, invite)
	case "/v1/agent/result":
		t.agentResult(w, r)
	case "/v1/agent", "/v1/pi/sessions":
		t.manageAgent(w, r)
	case "/v1/pi/chat":
		t.chat(w, r)
	case "/v1/pi/watch":
		t.watchTurn(w, r)
	case "/v1/pi/attach":
		t.piAttach(w, r)
	case "/v1/control", "/v1/pi/profiles", "/v1/pi/deployments", "/v1/ci/sources", "/v1/ci/bindings", "/v1/tasks":
		p.control.handle(t, w, r)
	case "/v1/devices/" + r.PathValue("id") + "/config", "/v1/devices/" + r.PathValue("id") + "/connector":
		t.manageAgent(w, r)
	case "/v1/revoke":
		var in struct {
			ID string `json:"device_id"`
		}
		if !readJSON(r, &in) || in.ID == "" {
			reject(w, 400, "invalid_request")
			return
		}
		t.enrollment.Lock()
		defer t.enrollment.Unlock()
		if e = p.reg.revoke(t.id, in.ID); e != nil {
			if errors.Is(e, errInvalid) {
				reject(w, 404, "unknown_device")
			} else {
				reject(w, 500, "storage_unavailable")
			}
			return
		}
		t.closeLeasesLocked(in.ID)
		if ch := t.agents[in.ID]; ch != nil {
			delete(t.agents, in.ID)
			ch.cancel()
		}
		if e = t.reconcile(p.ctx); e != nil {
			t.links.DisablePath(device.ServerRelay)
			reject(w, 503, "trust_unavailable")
			return
		}
		t.links.RecheckTrust()
		delete(t.lastReport, in.ID)
		t.seen.Delete(in.ID)
		if t.control != nil {
			t.control.forgetDevice(t.id, in.ID)
		}
		respond(w, 200, map[string]bool{"ok": true})
	}
}

type cachedReport struct {
	generation uint64
	version    string
}

type deviceView struct {
	LastVersion string              `json:"last_agent_version,omitempty"`
	Metadata    *deviceMetadata     `json:"metadata,omitempty"`
	Report      *saaswire.Heartbeat `json:"report,omitempty"`
	ID          string              `json:"device_id"`
	Name        string              `json:"name"`
	Online      bool                `json:"online"`
	BoundAt     time.Time           `json:"bound_at"`
	LastSeen    *time.Time          `json:"last_seen"`
	Generation  uint64              `json:"-"`
}

func (t *tenant) devices() []deviceView {
	out := []deviceView{}
	for _, d := range t.reg.list(t.id) {
		id := d.Document.DeviceID
		granted, ok := t.trust.Find(id)
		if !ok {
			continue
		}
		active := t.links.Activity(id)
		v := deviceView{ID: id, Name: granted.Alias, Online: active.State == "online" || active.State == "unstable", BoundAt: d.BoundAt, Generation: granted.Generation}
		if v.Online {
			now := time.Now().UTC()
			v.LastSeen = &now
		} else if x, ok := t.seen.Load(id); ok {
			last := x.(time.Time)
			v.LastSeen = &last
		}
		out = append(out, v)
	}
	return out
}

// Management reports and private annotations are visible only to the account owner.
func (t *tenant) ownerDevices() []deviceView {
	out := t.devices()
	for i := range out {
		v := &out[i]
		if t.control != nil {
			t.control.readMetadata(t.id, v)
		}
		t.enrollment.Lock()
		ch := t.agents[v.ID]
		if last := t.lastReport[v.ID]; last.generation == v.Generation {
			v.LastVersion = last.version
		}
		t.enrollment.Unlock()
		if ch != nil && ch.generation == v.Generation && ch.ctx.Err() == nil && ch.mux != nil {
			ch.mux.Lock()
			v.Report = ch.mux.report
			ch.mux.Unlock()
		}

	}
	return out
}
