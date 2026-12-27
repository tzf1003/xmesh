package oauth

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

var errScope = errors.New("scope 无效")
var hostedPrefixPattern = regexp.MustCompile(`^/t/t-[0-9a-f]+$`)

type Client struct {
	ID         string   `json:"client_id"`
	Name       string   `json:"client_name"`
	Redirects  []string `json:"redirect_uris"`
	Method     string   `json:"token_endpoint_auth_method"`
	SecretHash string   `json:"secret_hash,omitempty"`
	Scopes     []string `json:"scopes"`
}
type grant struct {
	Client, Redirect, Challenge, Resource string
	Scopes                                []string
	Expires                               time.Time
}
type Token struct {
	ClientID string
	Scopes   []string
	Expires  time.Time
	Family   string
}
type loginLimit struct {
	Failures    int
	LockedUntil time.Time
	checking    bool
}
type Server struct {
	mu              sync.Mutex
	issuer          string
	hostedPrefix    string
	hostedLogin     func(email, password string) bool
	passwordHash    [32]byte
	clients         map[string]Client
	codes           map[string]grant
	access, refresh map[string]Token
	csrf            map[string]time.Time
	windows         map[string][]time.Time
	login           map[string]loginLimit
	path            string
	tokensPath      string
	now             func() time.Time
	maxScopes       []string
	dynamicScopes   []string
	refreshTTL      time.Duration
	issuerHost      string
	proxied         bool
}
type Options struct {
	Issuer   string // HTTPS origin, including any non-default port.
	Password string // Single-subject login only.
	StateDir string // Private to this issuer. Leave empty for in-memory state.
	// HostedPrefix and HostedLogin must be set together. Each /t/t-<lowercase hex>
	// instance needs a callback that checks membership in that specific tenant.
	HostedPrefix string
	HostedLogin  func(email, password string) bool
	Clients      map[string][]string
	// DynamicScopes caps dynamic clients. Nil defaults to devices:read, plus
	// sys:* and fs:read:* for hosted instances. An empty slice grants no tool scope.
	DynamicScopes []string
	// RefreshTTL is how long a refresh token lasts after it is issued; every use rotates it, so a
	// client that returns within the period keeps its authorization. Zero means DefaultRefreshTTL.
	RefreshTTL time.Duration
	// Proxied marks a deployment where exactly one trusted reverse proxy fronts a
	// loopback-only listener (ingress.listen = tunnel). Only then are the proxy's
	// X-Forwarded-For and X-Forwarded-Host headers believed, and only their last
	// entry, and a loopback Host (the proxy rewriting it) is accepted.
	Proxied bool
}

// DefaultRefreshTTL is how long a refresh token lasts when the operator has not set ingress.oauth.refresh_token_ttl.
const DefaultRefreshTTL = 30 * 24 * time.Hour

// DefaultDynamicScopes is the self-hosted dynamic registration default.
var DefaultDynamicScopes = []string{"devices:read"}

func New(o Options) (*Server, error) {
	u, e := url.Parse(o.Issuer)
	if e != nil || u.Scheme != "https" || u.Host == "" || u.Path != "" || u.RawQuery != "" || u.Fragment != "" || u.User != nil {
		return nil, fmt.Errorf("OAuth issuer 必须是 HTTPS 源")
	}
	hosted := o.HostedLogin != nil
	if hosted != (o.HostedPrefix != "") {
		return nil, fmt.Errorf("OAuth HostedPrefix 和 HostedLogin 必须同时配置")
	}
	if hosted {
		if !hostedPrefixPattern.MatchString(o.HostedPrefix) {
			return nil, fmt.Errorf("OAuth HostedPrefix 必须为 /t/t- 加小写十六进制租户 ID")
		}
		// Even an empty query or fragment would swallow the appended prefix.
		if u.Hostname() == "" || strings.ContainsAny(o.Issuer, "?#") || strings.HasSuffix(u.Host, ":") {
			return nil, fmt.Errorf("OAuth issuer 必须是 HTTPS 源")
		}
		if p := u.Port(); p != "" {
			if port, err := strconv.ParseUint(p, 10, 16); err != nil || port == 0 {
				return nil, fmt.Errorf("OAuth issuer 端口无效")
			}
		}
	} else if o.Password == "" {
		return nil, fmt.Errorf("入口需要单主体登录口令文件")
	}
	dynamic := o.DynamicScopes
	if dynamic == nil {
		dynamic = DefaultDynamicScopes
		if hosted {
			dynamic = []string{"devices:read", "sys:*", "fs:read:*", "exec:*"}
		}
	}
	dynamic, e = Expand(dynamic)
	if e != nil {
		return nil, e
	}
	refreshTTL := o.RefreshTTL
	if refreshTTL <= 0 {
		refreshTTL = DefaultRefreshTTL
	}
	s := &Server{
		issuer: o.Issuer + o.HostedPrefix, issuerHost: hostKey(u.Host), proxied: o.Proxied,
		hostedPrefix: o.HostedPrefix, hostedLogin: o.HostedLogin,
		dynamicScopes: dynamic, refreshTTL: refreshTTL, now: time.Now,
		clients: map[string]Client{}, codes: map[string]grant{},
		access: map[string]Token{}, refresh: map[string]Token{},
		csrf: map[string]time.Time{}, windows: map[string][]time.Time{}, login: map[string]loginLimit{},
	}
	if hosted {
		// Public discovery advertises the scopes available to a new client.
		s.maxScopes = dynamic
	} else {
		s.passwordHash = sha256.Sum256([]byte(o.Password))
		s.maxScopes = []string{"devices:read", "exec:*", "pty:*", "fs:read:*", "fs:write:*", "sys:*", "backend:*:*", "computer:observe:*", "computer:control:*", "computer:clipboard-read:*", "computer:clipboard-write:*"}
	}
	if o.StateDir != "" {
		if e = os.MkdirAll(o.StateDir, 0700); e != nil {
			return nil, e
		}
		s.path = filepath.Join(o.StateDir, "oauth-clients.json")
		b, e := os.ReadFile(s.path)
		if e == nil {
			if e = json.Unmarshal(b, &s.clients); e != nil {
				return nil, e
			}
		} else if !os.IsNotExist(e) {
			return nil, e
		}
		s.tokensPath = filepath.Join(o.StateDir, "oauth-tokens.json")
	}
	// A dynamic client keeps no more than the current cap, so tightening the cap
	// (or upgrading from a build that granted every scope) takes effect on restart.
	for id, c := range s.clients {
		if _, configured := o.Clients[id]; !configured {
			kept := []string{}
			for _, scope := range c.Scopes {
				if subset([]string{scope}, dynamic) {
					kept = append(kept, scope)
				}
			}
			c.Scopes = kept
			s.clients[id] = c
		}
	}
	for id, scopes := range o.Clients {
		expanded, e := Expand(scopes)
		if e != nil {
			return nil, e
		}
		if existing, ok := s.clients[id]; ok {
			existing.Scopes = expanded
			s.clients[id] = existing
		} else {
			s.clients[id] = Client{ID: id, Name: id, Method: "none", Scopes: expanded}
		}
	}
	if s.tokensPath != "" {
		if e = s.loadTokens(); e != nil {
			return nil, e
		}
	}
	return s, nil
}
func random() string {
	b := make([]byte, 32)
	if _, e := rand.Read(b); e != nil {
		panic(e)
	}
	return base64.RawURLEncoding.EncodeToString(b)
}
func digest(text string) string {
	h := sha256.Sum256([]byte(text))
	return base64.RawURLEncoding.EncodeToString(h[:])
}
func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
func oauthError(w http.ResponseWriter, status int, code string) {
	writeJSON(w, status, map[string]string{"error": code})
}

// clientIP is the rate-limit identity of the caller. Behind the one trusted
// reverse proxy it is the last X-Forwarded-For entry, which that proxy appended
// itself; entries further left are client-supplied and ignored. Everywhere else
// the socket peer is used, so a forged header cannot mint fresh limit buckets.
func (s *Server) clientIP(r *http.Request) string {
	if s.proxied {
		parts := strings.Split(r.Header.Get("X-Forwarded-For"), ",")
		if ip, e := netip.ParseAddr(strings.TrimSpace(parts[len(parts)-1])); e == nil {
			return ip.Unmap().String()
		}
	}
	host, _, _ := net.SplitHostPort(r.RemoteAddr)
	return host
}

// hostKey lower-cases a host[:port] and drops the default HTTPS port.
func hostKey(host string) string {
	host = strings.ToLower(strings.TrimSpace(host))
	return strings.TrimSuffix(host, ":443")
}

// originOK reports whether the request was addressed to the issuer's origin.
// Behind the one trusted reverse proxy the listener is loopback-only, and a
// proxy that rewrites Host to that loopback address is expected; its
// X-Forwarded-Host, when present, names the origin the client really used.
func (s *Server) originOK(r *http.Request) bool {
	if s.proxied {
		if forwarded := r.Header.Get("X-Forwarded-Host"); forwarded != "" {
			parts := strings.Split(forwarded, ",")
			return hostKey(parts[len(parts)-1]) == s.issuerHost
		}
		if host := r.Host; host != "" {
			if name, _, e := net.SplitHostPort(host); e == nil {
				host = name
			}
			if ip, e := netip.ParseAddr(strings.Trim(host, "[]")); (e == nil && ip.IsLoopback()) || strings.EqualFold(host, "localhost") {
				return true
			}
		}
	}
	return hostKey(r.Host) == s.issuerHost
}
func (s *Server) limited(w http.ResponseWriter, r *http.Request, action string, n int, window time.Duration) bool {
	key := action + ":" + s.clientIP(r)
	now := s.now()
	old := s.windows[key]
	kept := old[:0]
	for _, v := range old {
		if v.After(now.Add(-window)) {
			kept = append(kept, v)
		}
	}
	s.windows[key] = kept
	if len(kept) >= n {
		seconds := max(1, int(kept[0].Add(window).Sub(now).Seconds())+1)
		w.Header().Set("Retry-After", fmt.Sprint(seconds))
		oauthError(w, 429, "rate_limited")
		return true
	}
	s.windows[key] = append(kept, now)
	return false
}

// Handler expects paths relative to the issuer. The outer router selects the
// hosted instance and strips HostedPrefix before dispatching the request.
func (s *Server) Handler(mcp http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		if !s.originOK(r) {
			oauthError(w, 421, "misdirected_request")
			return
		}
		switch r.URL.Path {
		case "/.well-known/oauth-protected-resource", "/.well-known/oauth-protected-resource/mcp":
			if r.Method != "GET" {
				oauthError(w, 405, "invalid_request")
				return
			}
			writeJSON(w, 200, map[string]any{
				"resource":                 s.resourceURL(),
				"authorization_servers":    []string{s.issuer},
				"bearer_methods_supported": []string{"header"},
				"scopes_supported":         s.maxScopes,
			})
		case "/.well-known/oauth-authorization-server":
			if r.Method != "GET" {
				oauthError(w, 405, "invalid_request")
				return
			}
			metadata := map[string]any{
				"issuer":                                s.issuer,
				"authorization_endpoint":                s.issuer + "/oauth/authorize",
				"token_endpoint":                        s.issuer + "/oauth/token",
				"registration_endpoint":                 s.issuer + "/oauth/register",
				"code_challenge_methods_supported":      []string{"S256"},
				"grant_types_supported":                 []string{"authorization_code", "refresh_token"},
				"response_types_supported":              []string{"code"},
				"token_endpoint_auth_methods_supported": []string{"none", "client_secret_basic"},
				"scopes_supported":                      s.maxScopes,
			}
			if s.hostedLogin != nil {
				metadata["authorization_response_iss_parameter_supported"] = true
			}
			writeJSON(w, 200, metadata)
		case "/oauth/register":
			s.register(w, r)
		case "/oauth/authorize":
			s.authorize(w, r)
		case "/oauth/token":
			s.token(w, r)
		case "/mcp":
			token, ok := s.Authenticate(r)
			if !ok {
				w.Header().Set("WWW-Authenticate", `Bearer resource_metadata="`+s.issuer+`/.well-known/oauth-protected-resource"`)
				oauthError(w, 401, "invalid_token")
				return
			}
			forward := r.WithContext(withToken(r.Context(), token))
			if s.proxied {
				// The origin was checked against the issuer above. The MCP SDK's
				// DNS-rebinding guard rejects a public Host on a loopback listener,
				// so hand it the loopback address the proxy actually reached.
				forward.Host = "127.0.0.1"
			}
			mcp.ServeHTTP(w, forward)
		default:
			http.NotFound(w, r)
		}
	})
}

// redirectValid accepts an https redirect, or an http redirect that loginCSP can
// allow: a loopback callback on 127.0.0.1 or localhost, with a valid port if one
// is given. [::1] is refused; see loopbackOrigin.
func redirectValid(raw string) bool {
	u, e := url.Parse(raw)
	if e != nil || !u.IsAbs() || u.Host == "" || u.User != nil || u.Fragment != "" {
		return false
	}
	return u.Scheme == "https" || loopbackOrigin(raw) != ""
}

// Hosted consent explicitly identifies the registered HTTPS callback. Chrome
// checks the 302 destination against form-action too. Only a canonical hostname
// and numeric port can enter the policy, never path, query or client metadata.
var callbackLabel = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9-]{0,61}[A-Za-z0-9])?$`)

func httpsCallback(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || len(u.Hostname()) > 253 || strings.HasSuffix(u.Host, ":") {
		return ""
	}
	for label := range strings.SplitSeq(u.Hostname(), ".") {
		if !callbackLabel.MatchString(label) {
			return ""
		}
	}
	origin := "https://" + strings.ToLower(u.Hostname())
	if port := u.Port(); port != "" {
		n, err := strconv.ParseUint(port, 10, 16)
		if err != nil || n == 0 {
			return ""
		}
		if n != 443 {
			origin += ":" + strconv.FormatUint(n, 10)
		}
	}
	return origin
}
func (s *Server) validRedirect(raw string) bool {
	return redirectValid(raw) && (s.hostedLogin == nil || loopbackOrigin(raw) != "" || httpsCallback(raw) != "")
}
func (s *Server) consentCSP(redirect string) string {
	if origin := httpsCallback(redirect); s.hostedLogin != nil && origin != "" {
		return "default-src 'none'; style-src " + loginStyleSource + "; form-action 'self' " + origin + "; frame-ancestors 'none'"
	}
	return loginCSP(redirect)
}

// loginStyle is the login page's only stylesheet. It lets a long callback origin
// wrap instead of pushing the page wider than the screen.
const loginStyle = `*{box-sizing:border-box}body{background:#f3f7fb;color:#152c46;font:15px/1.55 system-ui,sans-serif;margin:0;padding:clamp(14px,6vh,80px) 14px}main{max-width:510px;margin:auto;background:white;border:1px solid #dce5ef;border-radius:20px;padding:clamp(20px,5vw,36px);box-shadow:0 12px 36px #112c480a;overflow-wrap:anywhere}main:before{content:"xmesh   /   OAuth 2.1";font-weight:700;letter-spacing:.04em;color:#007f70}h1{font-size:25px;letter-spacing:-.03em;margin:14px 0 24px}p{margin:14px 0}code{overflow-wrap:anywhere;display:block;color:#143950;padding:9px 12px;border-radius:8px;background:#f1f6fa;font-size:13px}form{padding-top:14px;margin-top:22px;border-top:1px solid #dce5ef}input,button{accent-color:#008474;font:inherit}input:not([type=checkbox]),button{display:block;width:100%;border:1px solid #cbd8e5;border-radius:9px;padding:10px 13px;margin:6px 0 14px}input:focus-visible,button:focus-visible{outline:3px solid #52d9c7}button{background:#007f70;color:white;border:0;font-weight:600;cursor:pointer;margin:20px 0 0}button:hover{background:#00675d}`

// loginStyleSource is the CSP source for loginStyle. An inline <style> is allowed
// only by its hash, so the policy admits this one stylesheet and no other style.
var loginStyleSource = func() string {
	sum := sha256.Sum256([]byte(loginStyle))
	return "'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) + "'"
}()

// loginCSP is the login page's policy. Submitting the form answers with a 302
// to redirect_uri, and browsers apply form-action to that redirect as well, so
// 'self' alone keeps Chrome on the login page. Only a loopback callback origin
// (127.0.0.1 or localhost) is added: the CLI listens there, while any other
// origin would receive the code as soon as the password is typed. style-src
// admits loginStyle and nothing else; it does not widen form-action.
func loginCSP(redirect string) string {
	source := "'self'"
	if origin := loopbackOrigin(redirect); origin != "" {
		source += " " + origin
	}
	return "default-src 'none'; style-src " + loginStyleSource + "; form-action " + source + "; frame-ancestors 'none'"
}

// loopbackOrigin returns the origin of an http redirect to 127.0.0.1 or localhost,
// or "" for anything else. The port is re-encoded from a bounded number, so a
// malformed redirect cannot add directives to the policy. [::1] is not accepted:
// Chromium ignores IPv6 host-sources in form-action, so a 302 to it would be
// blocked and the login page would stay where it is.
func loopbackOrigin(redirect string) string {
	u, e := url.Parse(redirect)
	if e != nil || u.Scheme != "http" {
		return ""
	}
	host := strings.ToLower(u.Hostname())
	if host != "127.0.0.1" && host != "localhost" {
		return ""
	}
	port := u.Port()
	if port == "" {
		return "http://" + host
	}
	n, e := strconv.ParseUint(port, 10, 16)
	if e != nil || n == 0 {
		return ""
	}
	return "http://" + host + ":" + strconv.FormatUint(n, 10)
}

// callbackOrigin is the scheme, host and port of a validated redirect. The login
// page shows it so the user can see where the code will go; the path and query
// are left out. The host is shown as written, not converted to punycode. It
// returns "" when the redirect has no scheme or no host.
func callbackOrigin(redirect string) string {
	u, e := url.Parse(redirect)
	if e != nil || u.Scheme == "" || u.Host == "" {
		return ""
	}
	return u.Scheme + "://" + strings.TrimSuffix(u.Host, ":")
}

func (s *Server) saveClients() error {
	if s.path == "" {
		return nil
	}
	b, e := json.Marshal(s.clients)
	if e != nil {
		return e
	}
	return writeAtomic(s.path, b)
}

// persistedTokens is the on-disk form of the issued tokens. Both maps are keyed by token digest,
// so the file never holds a usable bearer or refresh token.
type persistedTokens struct {
	Access  map[string]Token `json:"access"`
	Refresh map[string]Token `json:"refresh"`
}

// loadTokens restores the tokens saved by saveTokens, so that a restart does not force every
// client to authorize again. Expired tokens and tokens of unknown clients are dropped.
func (s *Server) loadTokens() error {
	b, e := os.ReadFile(s.tokensPath)
	if os.IsNotExist(e) {
		return nil
	}
	if e != nil {
		return e
	}
	var saved persistedTokens
	if e = json.Unmarshal(b, &saved); e != nil {
		return e
	}
	for k, t := range saved.Access {
		if _, ok := s.clients[t.ClientID]; ok {
			s.access[k] = t
		}
	}
	for k, t := range saved.Refresh {
		if _, ok := s.clients[t.ClientID]; ok {
			s.refresh[k] = t
		}
	}
	s.sweep()
	return nil
}

// saveTokens writes the issued tokens next to the clients. A failed write is not fatal: the
// tokens still work until the process restarts.
func (s *Server) saveTokens() error {
	if s.tokensPath == "" {
		return nil
	}
	b, e := json.Marshal(persistedTokens{Access: s.access, Refresh: s.refresh})
	if e != nil {
		return e
	}
	return writeAtomic(s.tokensPath, b)
}

func writeAtomic(path string, b []byte) error {
	f, e := os.CreateTemp(filepath.Dir(path), ".oauth-*")
	if e != nil {
		return e
	}
	defer os.Remove(f.Name())
	defer f.Close()
	if e = f.Chmod(0600); e != nil {
		return e
	}
	if _, e = f.Write(b); e != nil {
		return e
	}
	if e = f.Sync(); e != nil {
		return e
	}
	if e = f.Close(); e != nil {
		return e
	}
	return os.Rename(f.Name(), path)
}

// Issuer returns the public issuer URL, including HostedPrefix when configured.
func (s *Server) Issuer() string { return s.issuer }

func (s *Server) resourceURL() string { return s.issuer + "/mcp" }

// Clients lists the registered clients by id. The secret hash is not included.
func (s *Server) Clients() []Client {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Client, 0, len(s.clients))
	for _, c := range s.clients {
		c.SecretHash = ""
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// RevokeClient removes a client and every code, access token and refresh token it holds. It reports
// whether the client existed. A client named in the configuration is registered again at the next
// start, but its tokens stay revoked.
func (s *Server) RevokeClient(id string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	client, ok := s.clients[id]
	if !ok {
		return false, nil
	}
	delete(s.clients, id)
	if e := s.saveClients(); e != nil {
		s.clients[id] = client
		return false, e
	}
	for k, g := range s.codes {
		if g.Client == id {
			delete(s.codes, k)
		}
	}
	for k, t := range s.access {
		if t.ClientID == id {
			delete(s.access, k)
		}
	}
	for k, t := range s.refresh {
		if t.ClientID == id {
			delete(s.refresh, k)
		}
	}
	_ = s.saveTokens()
	return true, nil
}

// SetPassword replaces the single-subject password. Hosted login is managed by HostedLogin.
func (s *Server) SetPassword(password string) {
	if s.hostedLogin != nil {
		return
	}
	s.mu.Lock()
	s.passwordHash = sha256.Sum256([]byte(password))
	s.mu.Unlock()
}

func (s *Server) register(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		oauthError(w, 405, "invalid_request")
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sweep()
	if s.limited(w, r, "register", 5, time.Hour) {
		return
	}
	var req struct {
		Name      string          `json:"client_name"`
		Redirects []string        `json:"redirect_uris"`
		Grants    []string        `json:"grant_types"`
		Method    string          `json:"token_endpoint_auth_method"`
		Scope     json.RawMessage `json:"scope"`
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	if decoder.Decode(&req) != nil || decoder.Decode(new(any)) != io.EOF || req.Name == "" || len(req.Name) > 200 || len(req.Redirects) == 0 || len(req.Redirects) > 20 {
		oauthError(w, 400, "invalid_client_metadata")
		return
	}
	for _, u := range req.Redirects {
		if !s.validRedirect(u) {
			oauthError(w, 400, "invalid_redirect_uri")
			return
		}
	}
	for _, g := range req.Grants {
		if g != "authorization_code" && g != "refresh_token" {
			oauthError(w, 400, "invalid_client_metadata")
			return
		}
	}
	if req.Method == "" {
		req.Method = "none"
	}
	if req.Method != "none" && req.Method != "client_secret_basic" {
		oauthError(w, 400, "invalid_client_metadata")
		return
	}
	scopes := append([]string{}, s.dynamicScopes...)
	if s.hostedLogin != nil && req.Scope != nil {
		var scope *string
		if json.Unmarshal(req.Scope, &scope) != nil || scope == nil {
			oauthError(w, 400, "invalid_client_metadata")
			return
		}
		var err error
		scopes, err = requestedScopes(*scope, s.dynamicScopes)
		if err != nil {
			oauthError(w, 400, "invalid_scope")
			return
		}
	}
	c := Client{ID: random(), Name: req.Name, Redirects: req.Redirects, Method: req.Method, Scopes: scopes}
	secret := ""
	if c.Method == "client_secret_basic" {
		secret = random()
		c.SecretHash = digest(secret)
	}
	s.clients[c.ID] = c
	if e := s.saveClients(); e != nil {
		delete(s.clients, c.ID)
		oauthError(w, 500, "server_error")
		return
	}
	response := map[string]any{"client_id": c.ID, "client_name": c.Name, "redirect_uris": c.Redirects, "token_endpoint_auth_method": c.Method, "grant_types": []string{"authorization_code", "refresh_token"}, "response_types": []string{"code"}, "scope": strings.Join(c.Scopes, " ")}
	if secret != "" {
		response["client_secret"] = secret
	}
	writeJSON(w, 201, response)
}

var challengePattern = regexp.MustCompile(`^[A-Za-z0-9_-]{43}$`)
var verifierPattern = regexp.MustCompile(`^[A-Za-z0-9._~-]{43,128}$`)
var loginPage = template.Must(template.New("login").Parse(`<!doctype html>
<html lang="zh"><meta charset="utf-8"><meta name="viewport" content="width=device-width">
<title>XmeSh 授权</title><style>` + loginStyle + `</style>
<body><main>
<h1>允许连接 XmeSh</h1>
<p>客户端：<bdi>{{.Name}}</bdi></p>
{{if .Resource}}<p>MCP 资源：<code id="resource">{{.Resource}}</code></p>{{end}}
<p>权限：<code id="scopes">{{.Scopes}}</code>{{if not .Scopes}}仅登录{{end}}</p>
<p>授权码将发往：<code id="callback">{{.Callback}}</code></p>
<form method="post" action="{{.Action}}">
<input type="hidden" name="csrf" value="{{.CSRF}}">
{{if .Resource}}
<p><label>邮箱 <input type="email" name="email" autocomplete="username" required></label></p>
<p><label>密码 <input type="password" name="password" autocomplete="current-password" required></label></p>
<p><label><input type="checkbox" name="consent" value="yes" required> 我同意该客户端按上述权限访问此 MCP 资源</label></p>
{{else}}
<label>登录口令 <input type="password" name="password" autocomplete="current-password" required></label>
{{end}}
<button type="submit">登录并授权</button>
</form></main></body></html>`))

// The hosted issuer serves exactly one resource, including on refresh and when
// the original authorization omitted the optional resource parameter.
func (s *Server) validResource(v url.Values) bool {
	if s.hostedLogin == nil {
		return v.Get("resource") == "" || v.Get("resource") == s.resourceURL()
	}
	targets := v["resource"]
	return len(targets) == 0 || (len(targets) == 1 && targets[0] == s.resourceURL())
}

func (c Client) allowsRedirect(redirect string) bool {
	for _, uri := range c.Redirects {
		if uri == redirect {
			return true
		}
	}
	return len(c.Redirects) == 0 // First consent binds a preconfigured client.
}

func (s *Server) authorize(w http.ResponseWriter, r *http.Request) {
	if r.Method != "GET" && r.Method != "POST" {
		oauthError(w, 405, "invalid_request")
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sweep()
	if r.Method == "GET" && s.limited(w, r, "authorize", 60, time.Minute) {
		return
	}
	q := r.URL.Query()
	c, ok := s.clients[q.Get("client_id")]
	if !ok || q.Get("response_type") != "code" || q.Get("state") == "" || q.Get("code_challenge_method") != "S256" || !challengePattern.MatchString(q.Get("code_challenge")) {
		oauthError(w, 400, "invalid_request")
		return
	}
	redirect := q.Get("redirect_uri")
	if !s.validRedirect(redirect) || !c.allowsRedirect(redirect) {
		oauthError(w, 400, "invalid_redirect_uri")
		return
	}
	resource := q.Get("resource")
	if !s.validResource(q) {
		oauthError(w, 400, "invalid_target")
		return
	}
	scopes := c.Scopes
	if q.Has("scope") {
		var e error
		scopes, e = requestedScopes(q.Get("scope"), c.Scopes)
		if e != nil {
			oauthError(w, 400, "invalid_scope")
			return
		}
	}
	host := s.clientIP(r)
	if r.Method == "GET" {
		csrf := random()
		s.csrf[digest(csrf+"|"+r.URL.RawQuery)] = s.now().Add(5 * time.Minute)
		action := s.hostedPrefix + "/oauth/authorize"
		http.SetCookie(w, &http.Cookie{Name: "xmesh_csrf", Value: csrf, Path: action, Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode, MaxAge: 300})
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Security-Policy", s.consentCSP(redirect))
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		page := map[string]string{
			"Name": c.Name, "Scopes": strings.Join(scopes, " "), "Callback": callbackOrigin(redirect),
			"Action": action + "?" + r.URL.RawQuery, "CSRF": csrf,
		}
		if s.hostedLogin != nil {
			page["Resource"] = s.resourceURL()
		}
		_ = loginPage.Execute(w, page)
		return
	}
	limit := s.login[host]
	if limit.checking || limit.LockedUntil.After(s.now()) {
		w.Header().Set("Retry-After", fmt.Sprint(max(1, int(limit.LockedUntil.Sub(s.now()).Seconds()))))
		oauthError(w, 429, "rate_limited")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	if r.ParseForm() != nil {
		oauthError(w, 400, "invalid_request")
		return
	}
	cookie, e := r.Cookie("xmesh_csrf")
	csrf := r.PostForm.Get("csrf")
	csrfKey := digest(csrf + "|" + r.URL.RawQuery)
	expires, exists := s.csrf[csrfKey]
	if e != nil || cookie.Value != csrf || !exists || !expires.After(s.now()) {
		oauthError(w, 400, "invalid_request")
		return
	}
	if s.hostedLogin != nil && (len(r.PostForm["consent"]) != 1 || r.PostForm.Get("consent") != "yes") {
		oauthError(w, 400, "invalid_request")
		return
	}
	if !s.checkLogin(host, r.PostForm) {
		limit.Failures++
		if limit.Failures >= 5 {
			limit.LockedUntil = s.now().Add(15 * time.Minute)
			limit.Failures = 0
		}
		s.login[host] = limit
		oauthError(w, 401, "access_denied")
		return
	}
	delete(s.login, host)
	if s.hostedLogin != nil {
		// While the callback ran, another request could have consumed the CSRF
		// token, revoked the client, or bound its first redirect.
		c, ok = s.clients[c.ID]
		if !ok || !c.allowsRedirect(redirect) || !s.csrf[csrfKey].After(s.now()) {
			oauthError(w, 400, "invalid_request")
			return
		}
	}
	delete(s.csrf, csrfKey)
	// Configuration provides scopes before a CLI has chosen its loopback port.
	// Bind the first redirect only after the subject's authenticated consent.
	if len(c.Redirects) == 0 {
		previous := c
		c.Redirects = []string{redirect}
		s.clients[c.ID] = c
		if e := s.saveClients(); e != nil {
			s.clients[c.ID] = previous
			oauthError(w, 500, "server_error")
			return
		}
	}
	code := random()
	s.codes[digest(code)] = grant{Client: c.ID, Redirect: redirect, Challenge: q.Get("code_challenge"), Resource: resource, Scopes: scopes, Expires: s.now().Add(time.Minute)}
	target, _ := url.Parse(redirect)
	values := target.Query()
	values.Set("code", code)
	values.Set("state", q.Get("state"))
	if s.hostedLogin != nil {
		values.Set("iss", s.issuer)
	}
	target.RawQuery = values.Encode()
	http.Redirect(w, r, target.String(), 302)
}

// checkLogin enters and leaves with s.mu held. Reserve this IP's login slot
// while the account service runs so other requests can still use their tokens.
func (s *Server) checkLogin(host string, form url.Values) bool {
	password := form.Get("password")
	if s.hostedLogin == nil {
		hash := sha256.Sum256([]byte(password))
		return subtle.ConstantTimeCompare(hash[:], s.passwordHash[:]) == 1
	}
	email := strings.TrimSpace(form.Get("email"))
	if email == "" || password == "" {
		return false
	}
	limit := s.login[host]
	limit.checking = true
	s.login[host] = limit
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		limit.checking = false
		s.login[host] = limit
	}()
	return s.hostedLogin(email, password)
}

func requestedScopes(raw string, allowed []string) ([]string, error) {
	scopes, err := Expand(strings.Fields(raw))
	if err != nil || !subset(scopes, allowed) {
		return nil, errScope
	}
	return scopes, nil
}

func subset(requested, allowed []string) bool {
	for _, scope := range requested {
		found := false
		for _, a := range allowed {
			match := a == scope
			need, parts := strings.Split(scope, ":"), strings.Split(a, ":")
			if len(need) == len(parts) {
				if len(parts) == 3 && parts[0] == "computer" && parts[1] == "control" && need[0] == "computer" && need[1] == "observe" {
					parts[1] = "observe"
				}
				match = true
				for i, p := range parts {
					if p != "*" && p != need[i] {
						match = false
						break
					}
				}
			}
			if match {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}
func (s *Server) token(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		oauthError(w, 405, "invalid_request")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	if r.ParseForm() != nil {
		oauthError(w, 400, "invalid_request")
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sweep()
	id := r.PostForm.Get("client_id")
	basicID, secret, basic := r.BasicAuth()
	if basic {
		if id != "" && id != basicID {
			oauthError(w, 401, "invalid_client")
			return
		}
		id = basicID
	}
	c, ok := s.clients[id]
	if !ok || (c.Method == "client_secret_basic" && (!basic || subtle.ConstantTimeCompare([]byte(digest(secret)), []byte(c.SecretHash)) != 1)) || (c.Method == "none" && basic) {
		oauthError(w, 401, "invalid_client")
		return
	}
	if s.hostedLogin != nil && !s.validResource(r.PostForm) {
		oauthError(w, 400, "invalid_target")
		return
	}
	var scopes []string
	family := ""
	switch r.PostForm.Get("grant_type") {
	case "authorization_code":
		key := digest(r.PostForm.Get("code"))
		g, exists := s.codes[key]
		if !exists || g.Client != id || !g.Expires.After(s.now()) || g.Redirect != r.PostForm.Get("redirect_uri") || !verifierPattern.MatchString(r.PostForm.Get("code_verifier")) || g.Challenge != digest(r.PostForm.Get("code_verifier")) || (g.Resource != "" && g.Resource != r.PostForm.Get("resource")) {
			oauthError(w, 400, "invalid_grant")
			return
		}
		delete(s.codes, key)
		scopes = g.Scopes
		family = random()
	case "refresh_token":
		key := digest(r.PostForm.Get("refresh_token"))
		g, exists := s.refresh[key]
		if !exists || g.ClientID != id || !g.Expires.After(s.now()) {
			oauthError(w, 400, "invalid_grant")
			return
		}
		scopes = g.Scopes
		family = g.Family
		if r.PostForm.Has("scope") {
			var e error
			scopes, e = requestedScopes(r.PostForm.Get("scope"), g.Scopes)
			if e != nil {
				oauthError(w, 400, "invalid_scope")
				return
			}
		}
		delete(s.refresh, key)
	default:
		oauthError(w, 400, "unsupported_grant_type")
		return
	}
	access, refresh := random(), random()
	s.access[digest(access)] = Token{id, scopes, s.now().Add(time.Hour), family}
	s.refresh[digest(refresh)] = Token{id, scopes, s.now().Add(s.refreshTTL), family}
	s.sweep()
	_ = s.saveTokens()
	writeJSON(w, 200, map[string]any{"access_token": access, "token_type": "Bearer", "expires_in": 3600, "refresh_token": refresh, "scope": strings.Join(scopes, " ")})
}
func (s *Server) Authenticate(r *http.Request) (Token, bool) {
	scheme, token, ok := strings.Cut(r.Header.Get("Authorization"), " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") || token == "" {
		return Token{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.access[digest(token)]
	if !ok || !t.Expires.After(s.now()) {
		return Token{}, false
	}
	return t, true
}
func (s *Server) sweep() {
	now := s.now()
	for k, v := range s.codes {
		if !v.Expires.After(now) {
			delete(s.codes, k)
		}
	}
	for k, v := range s.access {
		if !v.Expires.After(now) {
			delete(s.access, k)
		}
	}
	for k, v := range s.refresh {
		if !v.Expires.After(now) {
			delete(s.refresh, k)
		}
	}
	for k, v := range s.csrf {
		if !v.After(now) {
			delete(s.csrf, k)
		}
	}
	for key, values := range s.windows {
		window := time.Minute
		if strings.HasPrefix(key, "register:") {
			window = time.Hour
		}
		kept := values[:0]
		for _, value := range values {
			if now.Sub(value) < window {
				kept = append(kept, value)
			}
		}
		if len(kept) == 0 {
			delete(s.windows, key)
		} else {
			s.windows[key] = kept
		}
	}
	for key, limit := range s.login {
		if !limit.LockedUntil.IsZero() && !limit.LockedUntil.After(now) {
			delete(s.login, key)
		}
	}
}

// AccessCheck rechecks the original grant at session redemption without retaining a bearer token.
func (s *Server) AccessCheck(r *http.Request, grant Token) func() bool {
	_, value, _ := strings.Cut(r.Header.Get("Authorization"), " ")
	key := digest(value)
	return func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		t, ok := s.access[key]
		return ok && t.ClientID == grant.ClientID && t.Family == grant.Family && t.Expires.After(s.now()) && slices.Equal(t.Scopes, grant.Scopes)
	}
}
