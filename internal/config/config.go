package config

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net"
	"net/netip"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/tzf1003/xmesh/docs/contracts/schemas"
	"github.com/tzf1003/xmesh/internal/atomicfile"
	"github.com/tzf1003/xmesh/internal/cfpreferred"
	"github.com/tzf1003/xmesh/internal/computer"
	"github.com/tzf1003/xmesh/internal/cwd"
	"go.yaml.in/yaml/v3"
)

type Config struct {
	SchemaVersion int     `json:"schema_version,omitempty"`
	Node          Node    `json:"node"`
	Mesh          Mesh    `json:"mesh"`
	Gateway       Gateway `json:"gateway"`
	Ingress       Ingress `json:"ingress"`
	Agent         Agent   `json:"agent"`
	Audit         Audit   `json:"audit"`
	CI            CI      `json:"ci"`
}

// DefaultControlURL is the default coordination service used by setup clients.
const DefaultControlURL = "https://controlplane.tailscale.com"

// SupportsFunnel reports whether a coordination URL supports the Funnel path.
func SupportsFunnel(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && officialControlURL(u)
}

type Node struct {
	Name  string   `json:"name"`
	Roles []string `json:"roles"`
}
type Mesh struct {
	Mode        string `json:"mode"`
	ControlURL  string `json:"control_url"`
	AuthkeyFile string `json:"authkey_file"`
	AuthMethod  string `json:"auth_method,omitempty"`
	Ephemeral   bool   `json:"ephemeral"`
	LAN         struct {
		Enabled *bool `json:"enabled,omitempty"`
		MDNS    bool  `json:"mdns"`
		// Interface pins the network interface the LAN node listens and advertises on.
		// Explicit selection also accepts a system Tailscale IPv4 address; use mdns: false.
		Interface string `json:"interface"`
	} `json:"lan"`
	Tailnet       Tailnet       `json:"tailnet,omitempty"`
	Direct        Direct        `json:"direct,omitempty"`
	Cloudflare    Cloudflare    `json:"cloudflare,omitempty"`
	PathSelection PathSelection `json:"path_selection,omitempty"`
}

// PathKinds are the device paths, in the order xmesh tries them when nothing says otherwise.
var PathKinds = []string{"lan", "tailnet", "direct", "cloudflare"}

// PathSelection decides which path a device pair uses when several are reachable. In manual mode
// the user's priority list is followed strictly: the first listed path that connects wins. In smart
// mode xmesh measures each path (latency, loss, drops) and uses the steadiest one, moving a live link
// only when another path is clearly and lastingly better; the priority list then breaks ties and
// orders paths that have no measurements yet.
type PathSelection struct {
	// Mode is "smart" (also the meaning of empty) or "manual".
	Mode string `json:"mode,omitempty"`
	// Priority lists paths from most to least preferred. Paths left out follow in the default order.
	Priority []string `json:"priority,omitempty"`
	// Disabled paths are never dialed and never accepted for device links.
	Disabled []string `json:"disabled,omitempty"`
}

// Smart reports whether paths are chosen by measured quality.
func (p PathSelection) Smart() bool { return p.Mode == "" || p.Mode == "smart" }

// Order is the paths to use, most preferred first, without the disabled ones.
func (p PathSelection) Order() []string {
	out := make([]string, 0, len(PathKinds))
	add := func(kind string) {
		if !slices.Contains(out, kind) && !slices.Contains(p.Disabled, kind) {
			out = append(out, kind)
		}
	}
	for _, kind := range p.Priority {
		add(kind)
	}
	for _, kind := range PathKinds {
		add(kind)
	}
	return out
}

func (p PathSelection) valid() bool {
	if p.Mode != "" && p.Mode != "manual" && p.Mode != "smart" {
		return false
	}
	for _, list := range [][]string{p.Priority, p.Disabled} {
		seen := map[string]bool{}
		for _, kind := range list {
			if !slices.Contains(PathKinds, kind) || seen[kind] {
				return false
			}
			seen[kind] = true
		}
	}
	return true
}

// Direct connects devices over a public address one of them listens on, with no third party. The listener
// accepts only paired devices (strict mTLS); an unpaired device can reach pairing on it only while an
// invite is open, or always when AllowPairing is set. It is off by default because it exposes a port.
type Direct struct {
	Enabled bool `json:"enabled"`
	// Listen is the address the public listener binds. Default 0.0.0.0:7435.
	Listen string `json:"listen,omitempty"`
	// Advertise is the public host:port peers dial to reach this device; it is shown and shared, never bound.
	Advertise string `json:"advertise,omitempty"`
	// Peers maps a paired device ID to the host:port it listens on.
	Peers map[string]string `json:"peers,omitempty"`
	// AllowPairing keeps pairing open on the public port. Off, pairing is reachable only during an invite.
	AllowPairing bool `json:"allow_pairing,omitempty"`
	// AllowIPs, when set, restricts the public port to these source IPs or CIDR ranges; others are dropped before TLS.
	AllowIPs []string `json:"allow_ips,omitempty"`
	// MaxPreauth caps connections that have not finished the TLS handshake and sent a request. Zero or omitted means the default, 64.
	MaxPreauth int `json:"max_preauth,omitempty"`
}

// PreauthLimit is the cap on connections that have not authenticated yet.
func (d Direct) PreauthLimit() int {
	if d.MaxPreauth <= 0 {
		return 64
	}
	return d.MaxPreauth
}

// ListenAddr is the address of the public listener.
func (d Direct) ListenAddr() string {
	if d.Listen == "" {
		return "0.0.0.0:7435"
	}
	return d.Listen
}

// validHostPort reports whether s is a host:port with a plain hostname or IP address.
func validHostPort(s string) bool {
	host, port, err := net.SplitHostPort(s)
	if err != nil || host == "" || strings.ContainsAny(host, "/@?# ") {
		return false
	}
	n, perr := strconv.Atoi(port)
	return perr == nil && n >= 1 && n <= 65535
}

// Cloudflare connects devices that have no public address through Cloudflare Tunnel. Every device
// runs its own tunnel with its own hostname; the tunnel only forwards bytes and the inner pinned
// mTLS decides who is a device. cloudflared itself is started by the user (or, later, by xmesh).
type Cloudflare struct {
	Enabled bool `json:"enabled"`
	// Hostname is this device's tunnel hostname. Empty means dial-only: the device connects to others
	// but cannot be connected to.
	Hostname string `json:"hostname,omitempty"`
	// Listen is the loopback address cloudflared forwards the tunnel to (tcp://). Default 127.0.0.1:7434.
	Listen string `json:"listen,omitempty"`
	// AccessClientID and AccessClientSecretFile are the Cloudflare Access service token presented when
	// dialing other devices; the secret lives in a private file, never in the config.
	AccessClientID         string `json:"access_client_id,omitempty"`
	AccessClientSecretFile string `json:"access_client_secret_file,omitempty"`
	// TunnelTokenFile makes the kernel run cloudflared for this device: a private file holding the tunnel
	// token, so the device needs no separate cloudflared service. Empty means cloudflared is run by hand.
	TunnelTokenFile string `json:"tunnel_token_file,omitempty"`
	// Cloudflared is the cloudflared binary to run. Empty means "cloudflared" from PATH.
	Cloudflared string `json:"cloudflared,omitempty"`
	// Peers maps a paired device ID to its tunnel hostname.
	Peers map[string]string `json:"peers,omitempty"`
	// PreferredIPs are Cloudflare edge addresses dialed, in order, instead of what DNS returns for a peer's
	// tunnel hostname; they must lie inside Cloudflare's published ranges. SNI, Host and the Access token
	// stay the hostname's, and when every address fails the normal address is tried.
	PreferredIPs []string `json:"preferred_ips,omitempty"`
	// PreferredIPsFile is an absolute path to a list of preferred addresses (one per line, or a
	// CloudflareSpeedTest result.csv), read again on each dial and tried after PreferredIPs.
	PreferredIPsFile string `json:"preferred_ips_file,omitempty"`
	// PreferredIP is the full preferred-address policy: sources, scheduled scan, mode and per-device overrides.
	PreferredIP *PreferredIP `json:"preferred_ip,omitempty"`
	// AllowPairing lets an unpaired device run the connection-password pairing through the tunnel.
	// It is off by default because anyone holding the Access token could otherwise lock pairing.
	AllowPairing bool `json:"allow_pairing,omitempty"`
}

// ListenAddr is the loopback address of the tunnel listener.
func (c Cloudflare) ListenAddr() string {
	if c.Listen == "" {
		return "127.0.0.1:7434"
	}
	return c.Listen
}

type Tailnet struct {
	Enabled     bool   `json:"enabled"`
	ControlURL  string `json:"control_url,omitempty"`
	AuthkeyFile string `json:"authkey_file,omitempty"`
	AuthMethod  string `json:"auth_method,omitempty"`
	Ephemeral   bool   `json:"ephemeral,omitempty"`
}

func (m Mesh) LANEnabled() bool        { return m.LAN.Enabled == nil || *m.LAN.Enabled }
func (m Mesh) TailnetEnabled() bool    { return m.Tailnet.Enabled }
func (m Mesh) DirectEnabled() bool     { return m.Direct.Enabled }
func (m Mesh) CloudflareEnabled() bool { return m.Cloudflare.Enabled }

// NetworkMode names the enabled device paths: one provider by its own name, any two or more as
// "coexist" (LAN, Tailnet, Direct and Cloudflare may run in every combination).
func (m Mesh) NetworkMode() string {
	enabled := 0
	for _, on := range []bool{m.LANEnabled(), m.TailnetEnabled(), m.DirectEnabled(), m.CloudflareEnabled()} {
		if on {
			enabled++
		}
	}
	switch {
	case enabled > 1:
		return "coexist"
	case m.TailnetEnabled():
		return "tailnet"
	case m.DirectEnabled():
		return "direct"
	case m.CloudflareEnabled():
		return "cloudflare"
	case m.LANEnabled():
		return "lan"
	}
	return "offline"
}

type Gateway struct {
	// Listen is the local bind address. Its host is "" or 0.0.0.0 or [::] for every interface, or a
	// loopback address to serve this machine only (CTR-CFG-01).
	Listen string `json:"listen"`
	// Access says which sources may connect (CTR-GW-07). Every request needs a token.
	Access         []string `json:"access"`
	Hosts          []string `json:"hosts"`
	ExposeBackends string   `json:"expose_backends"`
	// ToolSurface is the tools/list shape: full, unified or compact.
	ToolSurface string `json:"tool_surface"`
	// ListedGroups are the tool groups listed in tools/list outside the full surface.
	ListedGroups []string `json:"listed_groups"`
	// PinnedTools are tool names always listed regardless of group.
	PinnedTools []string `json:"pinned_tools"`
	// MaxListedTools caps the number of tools listed; at least 1.
	MaxListedTools int            `json:"max_listed_tools"`
	PATs           map[string]PAT `json:"pats"`
	Quota          Quota          `json:"quota"`
}

// Quota bounds the tool calls one principal may make. A zero field means the
// built-in default, so hand-built configurations keep working.
type Quota struct {
	CallsPerHour    int    `json:"calls_per_hour"`
	MaxConcurrent   int    `json:"max_concurrent"`
	MaxCallDuration string `json:"max_call_duration"`
}

const (
	DefaultCallsPerHour  = 10000
	DefaultMaxConcurrent = 64
	DefaultCallDuration  = 10 * time.Minute
)

// Limits returns the effective quota with defaults applied.
func (q Quota) Limits() (hourly, concurrent int, duration time.Duration) {
	hourly, concurrent, duration = q.CallsPerHour, q.MaxConcurrent, DefaultCallDuration
	if hourly <= 0 {
		hourly = DefaultCallsPerHour
	}
	if concurrent <= 0 {
		concurrent = DefaultMaxConcurrent
	}
	if d, e := time.ParseDuration(q.MaxCallDuration); e == nil && d > 0 {
		duration = d
	}
	return
}

type PAT struct {
	TokenFile string   `json:"token_file"`
	Scopes    []string `json:"scopes"`
}

var nodeNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]{0,62}$`)

type Ingress struct {
	MaxPTYPerClient int    `json:"max_pty_per_client"`
	PTYBudgetFile   string `json:"pty_budget_file"`
	// PTYBudgetAuthority names the Agent that hosts the cross-host admission lease.
	PTYBudgetAuthority string `json:"pty_budget_authority"`
	Listen             string `json:"listen"`
	// TunnelListen is the loopback address a reverse tunnel reaches the ingress on; only for
	// listen "tunnel". The --tunnel-listen flag wins over it; absent means 127.0.0.1:8443.
	TunnelListen string `json:"tunnel_listen"`
	Domain       string `json:"domain"`
	TLS          string `json:"tls"`
	CertFile     string `json:"cert_file"`
	KeyFile      string `json:"key_file"`
	OAuth        struct {
		Issuer  string `json:"issuer"`
		Clients map[string]struct {
			Scopes []string `json:"scopes"`
		} `json:"clients"`
		// DynamicClientScopes caps what a dynamically registered client may hold.
		// Absent means devices:read only; an empty list means none.
		DynamicClientScopes []string `json:"dynamic_client_scopes"`
		// RefreshTokenTTL is a Go duration for how long a refresh token lasts; empty means 30 days.
		// Each use issues a new one, so it is how long a client may stay away before signing in again.
		RefreshTokenTTL string `json:"refresh_token_ttl"`
	} `json:"oauth"`
}

const (
	DefaultRefreshTokenTTL = 30 * 24 * time.Hour
	MinRefreshTokenTTL     = time.Hour
	MaxRefreshTokenTTL     = 365 * 24 * time.Hour
)

// RefreshTokenTTL returns the effective refresh token lifetime. A value outside the allowed range falls
// back to the default; Validate rejects such a file before it gets here.
func (i Ingress) RefreshTokenTTL() time.Duration {
	if i.OAuth.RefreshTokenTTL == "" {
		return DefaultRefreshTokenTTL
	}
	d, e := time.ParseDuration(i.OAuth.RefreshTokenTTL)
	if e != nil || d < MinRefreshTokenTTL || d > MaxRefreshTokenTTL {
		return DefaultRefreshTokenTTL
	}
	return d
}

type Agent struct {
	Computer   computer.Settings        `json:"computer"`
	DefaultCWD string                   `json:"default_cwd"`
	Workspaces map[string]cwd.Workspace `json:"workspaces"`
	CWDPolicy  cwd.Policy               `json:"cwd_policy"`
	Exec       Exec                     `json:"exec"`
	PTY        PTY                      `json:"pty"`
	Backends   map[string]Backend       `json:"backends"`
	Authz      map[string]Grant         `json:"authz"`
	// DisabledTools names built-in tools that are switched off; absent means all are on.
	DisabledTools []string     `json:"disabled_tools"`
	Policy        Policy       `json:"policy"`
	Quota         Quota        `json:"quota"`
	FS            FileTransfer `json:"fs"`
	// Delegate is agent delegation (CTR-DLG-06). It is off unless enabled.
	Delegate Delegate `json:"delegate"`
}

type FileTransfer struct {
	MaxFileSize string `json:"max_file_size"`
}

var fileSizePattern = regexp.MustCompile(`^([0-9]+)([KMGT]iB|B)?$`)

// Limit returns the per-file byte limit. Zero explicitly means unlimited.
func (f FileTransfer) Limit() (int64, error) {
	s := f.MaxFileSize
	if s == "" {
		s = "1GiB"
	}
	if s == "unlimited" {
		return 0, nil
	}
	m := fileSizePattern.FindStringSubmatch(s)
	if m == nil {
		return 0, fmt.Errorf("文件大小无效")
	}
	n, err := strconv.ParseUint(m[1], 10, 64)
	shift := uint(0)
	if m[2] != "" && m[2] != "B" {
		shift = uint(strings.Index("KMGT", m[2][:1])+1) * 10
	}
	if err != nil || n == 0 || n > uint64(math.MaxInt64)>>shift {
		return 0, fmt.Errorf("文件大小必须为正数，且不超过 int64 字节范围")
	}
	return int64(n << shift), nil
}

type Exec struct {
	MaxConcurrent     int    `json:"max_concurrent"`
	ExclusiveSlots    int    `json:"exclusive_slots"`
	DefaultTimeout    string `json:"default_timeout"`
	IdempotencyCache  int    `json:"idempotency_cache"`
	InlineOutputBytes string `json:"inline_output_bytes"`
}
type PTY struct {
	MaxSessions     int    `json:"max_sessions"`
	MaxPerCaller    int    `json:"max_per_caller"`
	IdleTimeout     string `json:"idle_timeout"`
	OrphanGrace     string `json:"orphan_grace"`
	ScrollbackBytes string `json:"scrollback_bytes"`
	DefaultShell    string `json:"default_shell"`
	ClosedRetain    string `json:"closed_retain"`
	ClosedRetainMax int    `json:"closed_retain_max"`
}
type Backend struct {
	Transport       string   `json:"transport"`
	Command         []string `json:"command"`
	URL             string   `json:"url"`
	CWD             string   `json:"cwd"`
	Policy          string   `json:"policy"`
	IdleTimeout     string   `json:"idle_timeout"`
	Favorite        bool     `json:"favorite"`
	ShutdownTimeout string   `json:"shutdown_timeout,omitempty"`
	ProcessCleanup  string   `json:"process_cleanup,omitempty"`
	Desc            string   `json:"desc,omitempty"`
}
type Grant struct {
	Backends []string `json:"backends"`
	Tools    []string `json:"tools"`
}
type Policy struct {
	Isolation      string `json:"isolation"`
	AllowDangerous bool   `json:"allow_dangerous"`
	Exec           struct {
		AllowCmd     []string `json:"allow_cmd"`
		DenyPatterns []string `json:"deny_patterns"`
	} `json:"exec"`
	Env struct {
		DenyNames          []string `json:"deny_names"`
		DenyPathSubstrings []string `json:"deny_path_substrings"`
	} `json:"env"`
	// WindowsAppContainer opts a Windows node into the managed AppContainer runner
	// for L2. It is read at startup; changing it requires a restart.
	WindowsAppContainer bool `json:"windows_appcontainer"`
}
type Audit struct {
	Retention string `json:"retention"`
	Dir       string `json:"dir"`
}

// CI configures the hosted GitHub Actions runners (CTR-CTL-15). It holds no secrets.
type CI struct {
	PreventSleepWhileBusy bool        `json:"prevent_sleep_while_busy"`
	StopTimeout           string      `json:"stop_timeout"`
	Accounts              []CIAccount `json:"accounts"`
	Bindings              []CIBinding `json:"bindings"`
}

// CIAccount names a saved GitHub credential; the token lives in the keychain or a 0600 file.
type CIAccount struct {
	ID    string `json:"id"`
	Host  string `json:"host"`
	Login string `json:"login"`
}

type CIBinding struct {
	ID          string   `json:"id"`
	Scope       string   `json:"scope"`
	Target      string   `json:"target"`
	Source      string   `json:"source"`
	Account     string   `json:"account"`
	Public      *bool    `json:"public"`
	Concurrency int      `json:"concurrency"`
	Labels      []string `json:"labels"`
	Paused      bool     `json:"paused"`
	Dir         string   `json:"dir"`
}

// DefaultCIStopTimeout is how long stopping the kernel waits for running jobs.
const DefaultCIStopTimeout = 30 * time.Minute

// StopTimeoutDuration is the effective stop timeout.
func (c CI) StopTimeoutDuration() time.Duration {
	if d, e := time.ParseDuration(c.StopTimeout); e == nil && d >= 0 && c.StopTimeout != "" {
		return d
	}
	return DefaultCIStopTimeout
}

func (c *Config) HasRole(role string) bool {
	for _, r := range c.Node.Roles {
		if role == r {
			return true
		}
	}
	return false
}
func Load(path string) (*Config, error) {
	b, e := atomicfile.ReadFile(path)
	if e != nil {
		return nil, e
	}
	return Parse(b)
}
func Parse(b []byte) (*Config, error) {
	var doc map[string]any
	d := yaml.NewDecoder(bytes.NewReader(b))
	if e := d.Decode(&doc); e != nil {
		return nil, e
	}
	var extra any
	if e := d.Decode(&extra); e != io.EOF {
		return nil, fmt.Errorf("配置只能包含一个 YAML 文档")
	}
	schemaBytes, _ := schemas.Files.ReadFile("config.schema.json")
	var schema any
	if e := json.Unmarshal(schemaBytes, &schema); e != nil {
		return nil, e
	}
	compiler := jsonschema.NewCompiler()
	compiler.AssertFormat()
	if e := compiler.AddResource("urn:xmesh:config", schema); e != nil {
		return nil, e
	}
	compiled, e := compiler.Compile("urn:xmesh:config")
	if e != nil {
		return nil, e
	}
	// JSON conversion normalizes the YAML decoder's numeric representation.
	raw, e := json.Marshal(doc)
	if e != nil {
		return nil, e
	}
	var normalized any
	if e = json.Unmarshal(raw, &normalized); e != nil {
		return nil, e
	}
	// relay is a known future mode, not a typo: name it as unimplemented (CON-NET-08)
	// instead of surfacing a bare enum mismatch. The process still refuses to start.
	if root, ok := normalized.(map[string]any); ok {
		if mesh, ok := root["mesh"].(map[string]any); ok && mesh["mode"] == "relay" {
			return nil, fmt.Errorf("配置无效: /mesh/mode: relay 模式本期未实现，请改用 tailnet 或 lan")
		}
		if agentMap, ok := root["agent"].(map[string]any); ok {
			if disabled, ok := agentMap["disabled_tools"].([]any); ok {
				for i, item := range disabled {
					if s, ok := item.(string); ok && strings.Contains(s, ".") {
						disabled[i] = strings.ReplaceAll(s, ".", "_")
					}
				}
			}
		}
	}
	if e = compiled.Validate(normalized); e != nil {
		return nil, e
	}
	c := &Config{}
	c.Agent.Exec = Exec{4, 1, "120s", 200, "256KiB"}
	c.Agent.PTY = PTY{20, 8, "30m", "10m", "1MiB", "auto", "5m", 20}
	c.Agent.FS.MaxFileSize = "1GiB"
	setDelegateDefaults(&c.Agent.Delegate)
	c.Agent.Policy.Isolation = "L1"
	c.Agent.DefaultCWD = "~"
	c.Gateway.ExposeBackends = "all"
	c.Gateway.ToolSurface = "unified" // 2026-11-01 起缺省为 unified；库内 gateway.Surface 零值仍是 full
	c.Gateway.ListedGroups = []string{"fs", "exec", "pty", "sys"}
	c.Gateway.PinnedTools = []string{}
	c.Gateway.MaxListedTools = 40
	c.Gateway.Listen = ":8080"
	c.Gateway.Access = []string{"localhost", "lan", "tailnet"}
	c.Ingress.MaxPTYPerClient = 8
	c.Agent.Quota = Quota{DefaultCallsPerHour, DefaultMaxConcurrent, DefaultCallDuration.String()}
	c.Gateway.Quota = c.Agent.Quota
	c.Audit.Retention = "720h"
	c.CI.PreventSleepWhileBusy = true
	c.CI.StopTimeout = DefaultCIStopTimeout.String()
	if e = json.Unmarshal(raw, c); e != nil {
		return nil, e
	}
	if c.SchemaVersion == 2 {
		if mesh, ok := doc["mesh"].(map[string]any); ok {
			lan, _ := mesh["lan"].(map[string]any)
			if _, set := lan["mdns"]; !set {
				c.Mesh.LAN.MDNS = true
			}
		}
	}
	for i := range c.CI.Bindings {
		b := &c.CI.Bindings[i]
		if b.Scope == "" {
			b.Scope = "repo"
		}
		if b.Source == "" {
			b.Source = "account"
		}
		if b.Concurrency == 0 {
			b.Concurrency = 1
		}
	}
	for i := range c.CI.Accounts {
		if c.CI.Accounts[i].Host == "" {
			c.CI.Accounts[i].Host = "github.com"
		}
	}
	if e = c.Validate(); e != nil {
		return nil, e
	}
	return c, nil
}

// listenHostAllowed admits the wildcard hosts and loopback. A specific interface address is refused:
// the LAN and tailnet range is chosen with gateway.access, which also applies per request.
func listenHostAllowed(host string) bool {
	switch host {
	case "", "0.0.0.0", "::", "127.0.0.1", "::1":
		return true
	}
	return false
}

var (
	hostnamePattern = regexp.MustCompile(`^([a-zA-Z0-9]([a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?\.)+[a-zA-Z]{2,63}$`)
	devicePattern   = regexp.MustCompile(`^dev-[0-9a-f]{64}$`)
)

func (c *Config) Validate() error {
	fail := func(p string) error { return fmt.Errorf("配置无效: %s", p) }
	if c.SchemaVersion == 2 && c.Mesh.Tailnet.Enabled {
		u, err := url.Parse(c.Mesh.Tailnet.ControlURL)
		if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil {
			return fail("/mesh/tailnet/control_url")
		}
	}
	if c.SchemaVersion == 2 && !c.Mesh.PathSelection.valid() {
		return fail("/mesh/path_selection: mode 只能是 manual，priority 与 disabled 只能是不重复的 lan、tailnet、direct、cloudflare")
	}
	if d := c.Mesh.Direct; c.SchemaVersion == 2 && d.Enabled {
		if !validHostPort(d.ListenAddr()) {
			return fail("/mesh/direct/listen: 必须是 主机:端口")
		}
		if d.Advertise != "" && !validHostPort(d.Advertise) {
			return fail("/mesh/direct/advertise: 必须是 主机:端口")
		}
		if d.MaxPreauth < 0 {
			return fail("/mesh/direct/max_preauth: 不能为负数")
		}
		for _, entry := range d.AllowIPs {
			if _, _, err := net.ParseCIDR(entry); err != nil && net.ParseIP(entry) == nil {
				return fail("/mesh/direct/allow_ips: 必须是 IP 地址或 CIDR 网段")
			}
		}
		addrs := map[string]bool{}
		for id, addr := range d.Peers {
			if !devicePattern.MatchString(id) || !validHostPort(addr) || addrs[strings.ToLower(addr)] {
				return fail("/mesh/direct/peers: 设备 ID 与 主机:端口 须有效，且地址不能重复")
			}
			addrs[strings.ToLower(addr)] = true
		}
	}
	if cf := c.Mesh.Cloudflare; c.SchemaVersion == 2 && cf.Enabled {
		if cf.Hostname != "" && !hostnamePattern.MatchString(cf.Hostname) {
			return fail("/mesh/cloudflare/hostname")
		}
		host, port, e := net.SplitHostPort(cf.ListenAddr())
		number, perr := strconv.Atoi(port)
		if e != nil || (host != "127.0.0.1" && host != "::1") || perr != nil || number < 1 || number > 65535 {
			return fail("/mesh/cloudflare/listen: 必须是回环地址 127.0.0.1:端口（1 到 65535）")
		}
		if (cf.AccessClientID == "") != (cf.AccessClientSecretFile == "") {
			return fail("/mesh/cloudflare/access_client_id: 服务令牌的 ID 与密钥文件须同时填写")
		}
		if cf.AccessClientSecretFile != "" && !filepath.IsAbs(cf.AccessClientSecretFile) {
			return fail("/mesh/cloudflare/access_client_secret_file")
		}
		if cf.TunnelTokenFile != "" && (!filepath.IsAbs(cf.TunnelTokenFile) || cf.Hostname == "") {
			return fail("/mesh/cloudflare/tunnel_token_file: 须为绝对路径，且需要 hostname")
		}
		if cf.Cloudflared != "" && (cf.TunnelTokenFile == "" || strings.ContainsAny(cf.Cloudflared, "\x00\r\n")) {
			return fail("/mesh/cloudflare/cloudflared: 只在 tunnel_token_file 时使用")
		}
		if len(cf.PreferredIPs) > cfpreferred.MaxList {
			return fail("/mesh/cloudflare/preferred_ips: 最多 64 个地址")
		}
		for _, ip := range cf.PreferredIPs {
			if _, err := cfpreferred.Parse(ip); err != nil {
				return fail("/mesh/cloudflare/preferred_ips: " + err.Error())
			}
		}
		if cf.PreferredIPsFile != "" && !filepath.IsAbs(cf.PreferredIPsFile) {
			return fail("/mesh/cloudflare/preferred_ips_file: 须为绝对路径")
		}
		if ptr, ok := cf.PreferredIP.validate(); !ok {
			return fail(ptr)
		}
		hosts := map[string]bool{}
		for id, host := range cf.Peers {
			if !devicePattern.MatchString(id) || !hostnamePattern.MatchString(host) || hosts[strings.ToLower(host)] {
				return fail("/mesh/cloudflare/peers: 设备 ID 与主机名须有效，且主机名不能重复")
			}
			hosts[strings.ToLower(host)] = true
		}
	}
	cs := c.Agent.Computer.Effective()
	if cs.MaxSessions < 1 || cs.MaxSessions > 32 || cs.LeaseSeconds < 10 || cs.LeaseSeconds > 600 || cs.MaxImageBytes < 1024 || cs.MaxImageBytes > 4<<20 {
		return fail("/agent/computer: 会话数、租期或截图大小超出允许范围")
	}
	if ep := cs.Endpoint; ep != "" && !computer.ValidEndpoint(ep) {
		return fail("/agent/computer/endpoint: 必须是当前平台支持的本机 Computer 地址")
	}
	switch cs.Engine.AutoUpdate {
	case "off", "check", "apply":
	default:
		return fail("/agent/computer/engine/auto_update: 可选 off、check 或 apply")
	}
	if c.Ingress.PTYBudgetFile != "" && !filepath.IsAbs(c.Ingress.PTYBudgetFile) {
		return fail("/ingress/pty_budget_file")
	}
	if c.Agent.CWDPolicy.DenyFile != "" && !filepath.IsAbs(c.Agent.CWDPolicy.DenyFile) {
		return fail("/agent/cwd_policy/deny_file")
	}
	if c.Ingress.PTYBudgetAuthority != "" && !nodeNamePattern.MatchString(c.Ingress.PTYBudgetAuthority) {
		return fail("/ingress/pty_budget_authority")
	}
	if c.Ingress.TunnelListen != "" {
		host, port, e := net.SplitHostPort(c.Ingress.TunnelListen)
		n, perr := strconv.Atoi(port)
		if c.Ingress.Listen != "tunnel" || e != nil || host != "127.0.0.1" || perr != nil || n < 1 || n > 65535 {
			return fail("/ingress/tunnel_listen: 只用于 listen: tunnel，且必须是 127.0.0.1:端口")
		}
	}
	if v := c.Ingress.OAuth.RefreshTokenTTL; v != "" {
		if d, e := time.ParseDuration(v); e != nil || d < MinRefreshTokenTTL || d > MaxRefreshTokenTTL {
			return fail("/ingress/oauth/refresh_token_ttl: 必须是 1h 到 8760h（365 天）之间的时长")
		}
	}
	if c.Gateway.Listen != "" {
		if host, _, e := GatewayListenHost(c.Gateway.Listen); e != nil || !listenHostAllowed(host) {
			return fail("/gateway/listen")
		}
	}
	if _, e := ParseAccess(c.Gateway.Access); e != nil {
		return fail("/gateway/access")
	}
	switch c.Gateway.ToolSurface {
	case "", "full", "unified", "compact":
	default:
		return fail("/gateway/tool_surface")
	}
	for _, g := range c.Gateway.ListedGroups {
		if strings.TrimSpace(g) == "" {
			return fail("/gateway/listed_groups")
		}
	}
	for _, n := range c.Gateway.PinnedTools {
		if strings.TrimSpace(n) == "" {
			return fail("/gateway/pinned_tools")
		}
	}
	if c.Gateway.MaxListedTools < 0 {
		return fail("/gateway/max_listed_tools")
	}
	for _, h := range c.Gateway.Hosts {
		if net.ParseIP(h) != nil {
			return fail("/gateway/hosts")
		}
	}
	if c.HasRole("ingress") {
		if c.SchemaVersion != 2 && c.Mesh.Mode == "lan" {
			return fail("/ingress: lan 模式不提供 OAuth 或 Funnel")
		}
		if c.Ingress.Listen == "funnel" {
			controlURL := c.Mesh.ControlURL
			if c.SchemaVersion == 2 {
				if !c.Mesh.Tailnet.Enabled {
					return fail("/ingress: Funnel 需要启用 Tailnet")
				}
				controlURL = c.Mesh.Tailnet.ControlURL
			}
			u, e := url.Parse(controlURL)
			if e != nil || !officialControlURL(u) {
				return fail("/mesh/control_url: Funnel 要求官方控制面")
			}
		}
		if e := c.validateIssuerOrigin(); e != nil {
			return e
		}
	}
	for _, q := range []struct {
		path  string
		quota Quota
	}{{"/agent/quota", c.Agent.Quota}, {"/gateway/quota", c.Gateway.Quota}} {
		if q.quota.CallsPerHour < 0 || q.quota.MaxConcurrent < 0 {
			return fail(q.path)
		}
		if q.quota.MaxCallDuration != "" {
			if d, e := time.ParseDuration(q.quota.MaxCallDuration); e != nil || d <= 0 {
				return fail(q.path + "/max_call_duration")
			}
		}
	}
	for name, b := range c.Agent.Backends {
		switch name {
		case "fs", "exec", "pty", "sys", "backend", "computer", "delegate":
			return fail("/agent/backends/" + name + ": 保留名称，不得与内置工具组同名")
		}
		if utf8.RuneCountInString(b.Desc) > 200 {
			return fail("/agent/backends/" + name + "/desc: 不得超过 200 个字符")
		}
		if b.ProcessCleanup != "" && b.ProcessCleanup != "tree" {
			return fail("/agent/backends/" + name + "/process_cleanup")
		}
		if b.Transport != "stdio" && (b.ProcessCleanup != "" || b.ShutdownTimeout != "") {
			return fail("/agent/backends/" + name + ": process lifecycle options require stdio")
		}
		if b.ShutdownTimeout != "" {
			d, e := time.ParseDuration(b.ShutdownTimeout)
			if e != nil || d <= 0 || d > 30*time.Second {
				return fail("/agent/backends/" + name + "/shutdown_timeout")
			}
		}
		if b.Transport == "http" {
			u, e := url.Parse(b.URL)
			if e != nil || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil {
				return fail("/agent/backends/" + name + "/url")
			}
			host := u.Hostname()
			ip, e := netip.ParseAddr(host)
			tailnet := netip.MustParsePrefix("100.64.0.0/10")
			v6 := netip.MustParsePrefix("fd7a:115c:a1e0::/48")
			if host != "localhost" && (e != nil || (!ip.IsLoopback() && !tailnet.Contains(ip) && !v6.Contains(ip))) {
				return fail("/agent/backends/" + name + "/url")
			}
		}
	}
	durations := map[string]string{"/agent/exec/default_timeout": c.Agent.Exec.DefaultTimeout, "/agent/pty/idle_timeout": c.Agent.PTY.IdleTimeout, "/agent/pty/orphan_grace": c.Agent.PTY.OrphanGrace, "/agent/pty/closed_retain": c.Agent.PTY.ClosedRetain, "/audit/retention": c.Audit.Retention}
	for name, b := range c.Agent.Backends {
		if b.IdleTimeout != "" {
			durations["/agent/backends/"+name+"/idle_timeout"] = b.IdleTimeout
		}
	}
	for p, s := range durations {
		v, e := time.ParseDuration(s)
		if e != nil || v < 0 {
			return fail(p)
		}
	}
	// The call budget's deadline would silently cut a longer default short.
	if _, _, limit := c.Agent.Quota.Limits(); Duration(c.Agent.Exec.DefaultTimeout) > limit {
		return fail("/agent/exec/default_timeout: 不得超过 agent.quota.max_call_duration")
	}
	for p, s := range map[string]string{"/agent/exec/inline_output_bytes": c.Agent.Exec.InlineOutputBytes, "/agent/pty/scrollback_bytes": c.Agent.PTY.ScrollbackBytes} {
		n, e := Size(s)
		if e != nil || n < 1 {
			return fail(p)
		}
	}
	for _, p := range c.Agent.Policy.Exec.DenyPatterns {
		if _, e := regexp.Compile(p); e != nil {
			return fail("/agent/policy/exec/deny_patterns")
		}
	}
	if _, err := c.Agent.FS.Limit(); err != nil {
		return fail("/agent/fs/max_file_size")
	}
	if err := c.validateDelegate(); err != nil {
		return err
	}
	return c.validateCI()
}

// validateCI checks what the schema cannot say: ids are unique, a binding names an account that
// exists, and a directory is absolute.
func (c *Config) validateCI() error {
	fail := func(p string) error { return fmt.Errorf("配置无效: %s", p) }
	if c.CI.StopTimeout != "" {
		if d, e := time.ParseDuration(c.CI.StopTimeout); e != nil || d < 0 {
			return fail("/ci/stop_timeout")
		}
	}
	accounts := map[string]bool{}
	for i, a := range c.CI.Accounts {
		if accounts[a.ID] {
			return fail(fmt.Sprintf("/ci/accounts/%d/id: 重复", i))
		}
		accounts[a.ID] = true
	}
	bindings := map[string]bool{}
	targets := map[string]bool{}
	for i, b := range c.CI.Bindings {
		p := fmt.Sprintf("/ci/bindings/%d", i)
		if bindings[b.ID] {
			return fail(p + "/id: 重复")
		}
		bindings[b.ID] = true
		key := strings.ToLower(b.Target)
		if targets[key] {
			return fail(p + "/target: 同一个仓库只能绑定一次")
		}
		targets[key] = true
		if b.Account != "" && !accounts[b.Account] {
			return fail(p + "/account: 没有这个账号")
		}
		if b.Source == "account" && b.Account == "" {
			return fail(p + "/account: source 为 account 时必须指定账号")
		}
		if b.Source == "import" && b.Dir == "" {
			return fail(p + "/dir: source 为 import 时必须指定目录")
		}
		if b.Source == "import" && b.Concurrency != 1 {
			return fail(p + "/concurrency: 接管的运行器只有一个实例")
		}
		if b.Dir != "" && !absAnyOS(b.Dir) {
			return fail(p + "/dir")
		}
	}
	return nil
}

// absAnyOS reports whether p is absolute on some supported system. A config written on one
// system (the shared examples among them) must stay valid when another system loads it; whether
// the directory exists is checked where it is used.
func absAnyOS(p string) bool {
	if filepath.IsAbs(p) || strings.HasPrefix(p, "/") {
		return true
	}
	return len(p) >= 3 && p[1] == ':' && (p[2] == '\\' || p[2] == '/') && (p[0]|0x20 >= 'a' && p[0]|0x20 <= 'z')
}

func Duration(s string) time.Duration { v, _ := time.ParseDuration(s); return v }
func Size(s string) (int, error) {
	re := regexp.MustCompile(`^([0-9]+)([KMGT]iB|B)?$`)
	m := re.FindStringSubmatch(s)
	if m == nil {
		return 0, fmt.Errorf("尺寸无效")
	}
	n, e := strconv.ParseUint(m[1], 10, 64)
	if e != nil {
		return 0, e
	}
	shift := uint(0)
	if m[2] != "" && m[2] != "B" {
		shift = uint(strings.Index("KMGT", m[2][:1])+1) * 10
	}
	if n > uint64(math.MaxInt)>>shift {
		return 0, fmt.Errorf("尺寸溢出")
	}
	return int(n << shift), nil
}

// officialControlHosts are the control planes Funnel is allowed to talk to.
// Anything else, including look-alike suffixes and self-hosted control planes, is refused.
var officialControlHosts = map[string]bool{"controlplane.tailscale.com": true, "login.tailscale.com": true}

// OfficialControlURL reports whether raw is the vendor's own hosted control plane, as opposed to a
// self-hosted one. Only offers and admin tooling that must tell the two apart call it.
func OfficialControlURL(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && officialControlURL(u)
}

func officialControlURL(u *url.URL) bool {
	return u.Scheme == "https" && u.User == nil && officialControlHosts[strings.ToLower(u.Hostname())] && (u.Port() == "" || u.Port() == "443") && (u.Path == "" || u.Path == "/")
}

// IssuerHost returns the issuer's lower-case host without a default port.
func IssuerHost(issuer string) string {
	u, e := url.Parse(issuer)
	if e != nil {
		return ""
	}
	host := strings.ToLower(u.Hostname())
	if port := u.Port(); port != "" && port != "443" {
		return host + ":" + port
	}
	return host
}

// validateIssuerOrigin ties the OAuth issuer to the origin clients really use.
func (c *Config) validateIssuerOrigin() error {
	fail := func(p string) error { return fmt.Errorf("配置无效: %s", p) }
	issuer := c.Ingress.OAuth.Issuer
	if issuer == "" {
		return nil
	}
	host := IssuerHost(issuer)
	switch c.Ingress.Listen {
	case "public:443":
		if host != strings.ToLower(c.Ingress.Domain) {
			return fail("/ingress/oauth/issuer: 必须与 ingress.domain 一致")
		}
	case "funnel":
		if !strings.HasSuffix(host, ".ts.net") {
			return fail("/ingress/oauth/issuer: Funnel 的 issuer 必须是该节点的 ts.net 源")
		}
	}
	return nil
}
