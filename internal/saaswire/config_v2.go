package saaswire

import (
	"io/fs"
	"net"
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/tzf1003/xmesh/internal/filelimit"
)

// Config is a full desired snapshot. Revision is the version being replaced.
// Optional zero values preserve the defaults of installations with a v1 file.
type Config struct {
	Revision        uint64   `json:"revision"`
	Directory       string   `json:"directory"`
	DefaultCWD      string   `json:"default_cwd,omitempty"`
	Access          string   `json:"access"`
	RetentionDays   int      `json:"retention_days"`
	LogLevel        string   `json:"log_level,omitempty"`        // debug, info (default), warn, error. Audit is mandatory.
	CIDrainSeconds  int      `json:"ci_drain_seconds,omitempty"` // 1..75, default 30, before a process restart.
	DisabledTools   []string `json:"disabled_tools,omitempty"`
	MaxFileSize     string   `json:"max_file_size,omitempty"`
	CallsPerHour    int      `json:"calls_per_hour,omitempty"`
	MaxConcurrent   int      `json:"max_concurrent,omitempty"`
	MaxCallDuration string   `json:"max_call_duration,omitempty"`
	SignalTimeoutMS int      `json:"signal_timeout_ms,omitempty"`
	DirectTimeoutMS int      `json:"direct_timeout_ms,omitempty"`
	RelayTimeoutMS  int      `json:"relay_timeout_ms,omitempty"`
	StallTimeoutMS  int      `json:"stall_timeout_ms,omitempty"`
	MaxRTTMS        int      `json:"max_rtt_ms,omitempty"`
	MaxJitterMS     int      `json:"max_jitter_ms,omitempty"`
	MaxLossPct      int      `json:"max_loss_pct,omitempty"`
	BackoffMS       int      `json:"backoff_ms,omitempty"`
	MaxBackoffMS    int      `json:"max_backoff_ms,omitempty"`
	DisableUDP      bool     `json:"disable_udp,omitempty"`
	Route           string   `json:"route,omitempty"`
	STUN            string   `json:"stun,omitempty"`
	ConnectorPort   int      `json:"connector_port,omitempty"`
}

var readTools = []string{"sys.info", "fs.read", "fs.download", "fs.list", "fs.glob", "fs.grep", "fs.stat", "fs.sha256"}
var writeTools = []string{"fs.write", "fs.upload", "fs.edit", "fs.mkdir", "fs.move", "fs.delete"}
var execTools = []string{"exec.run", "exec.output"}

// Tools returns the maximum grant for this access mode, narrowed by the owner.
func (c Config) Tools() []string {
	tools := slices.Clone(readTools)
	if c.Access == "developer" {
		tools = append(tools, writeTools...)
	}
	return slices.DeleteFunc(tools, func(name string) bool { return slices.Contains(c.DisabledTools, name) })
}

// ExecTools returns the command tools of developer access, narrowed by the owner.
func (c Config) ExecTools() []string {
	if c.Access != "developer" {
		return nil
	}
	return slices.DeleteFunc(slices.Clone(execTools), func(name string) bool { return slices.Contains(c.DisabledTools, name) })
}

var configDuration = regexp.MustCompile(`^([0-9]+(\.[0-9]+)?(ns|us|µs|ms|s|m|h))+$`)
var stunLabel = regexp.MustCompile(`^[a-zA-Z0-9]([a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?$`)

// The QUIC endpoint also checks every DNS response before sending packets.
func validSTUN(value string) bool {
	if value == "" || value == "off" {
		return true
	}
	host, port, err := net.SplitHostPort(value)
	n, perr := strconv.ParseUint(port, 10, 16)
	if err != nil || perr != nil || n < 1024 || len(host) > 253 || net.JoinHostPort(host, strconv.Itoa(int(n))) != value {
		return false
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		return PublicIP(ip)
	}
	labels := strings.Split(host, ".")
	if len(labels) < 2 || strings.IndexFunc(labels[len(labels)-1], unicode.IsLetter) < 0 {
		return false
	}
	for _, part := range labels {
		if !stunLabel.MatchString(part) {
			return false
		}
	}
	return true
}

func optionalRange(n, low, high int) bool { return n == 0 || n >= low && n <= high }

func configPath(value string) bool {
	return len(value) <= 512 && strings.TrimSpace(value) != "" && fs.ValidPath(value) && !strings.ContainsAny(value, `\:$`) && strings.IndexFunc(value, unicode.IsControl) < 0 && !strings.Contains(value, "%USERPROFILE%")
}

// QualityLimits returns the default thresholds and retry window for zero fields.
func (c Config) QualityLimits() (rtt, jitter, loss, backoff, maximum int) {
	fallback := func(value, defaultValue int) int {
		if value == 0 {
			return defaultValue
		}
		return value
	}
	return fallback(c.MaxRTTMS, 750), fallback(c.MaxJitterMS, 250), fallback(c.MaxLossPct, 8), fallback(c.BackoffMS, 15000), fallback(c.MaxBackoffMS, 300000)
}

func (c Config) CIDrainTimeout() time.Duration {
	if c.CIDrainSeconds == 0 {
		return 30 * time.Second
	}
	return time.Duration(c.CIDrainSeconds) * time.Second
}

func logSeverity(level string) int {
	switch level {
	case "debug":
		return 1
	case "info":
		return 2
	case "warn":
		return 3
	case "error":
		return 4
	}
	return 0
}

// LogEnabled controls operational messages only. Audit records bypass this filter.
func (c Config) LogEnabled(level string) bool {
	threshold := logSeverity(c.LogLevel)
	if c.LogLevel == "" {
		threshold = logSeverity("info")
	}
	return threshold > 0 && logSeverity(level) >= threshold
}

func (c Config) Valid() bool {
	if c.LogLevel != "" && logSeverity(c.LogLevel) == 0 || !optionalRange(c.CIDrainSeconds, 1, 75) {
		return false
	}
	if c.Revision == 0 || c.Revision >= 1<<53 || c.RetentionDays < 1 || c.RetentionDays > 365 ||
		(c.Access != "developer" && c.Access != "readonly") || !configPath(c.Directory) || c.DefaultCWD != "" && !configPath(c.DefaultCWD) {
		return false
	}
	rtt, jitter, loss, backoff, maximum := c.QualityLimits()
	if rtt < 50 || rtt > 2000 || jitter < 10 || jitter > 2000 || loss < 1 || loss > 25 || backoff < 1000 || backoff > maximum || maximum > 1800000 {
		return false
	}
	if c.Route != "" && c.Route != "private-direct" && c.Route != "relay" || !validSTUN(c.STUN) ||
		!optionalRange(c.ConnectorPort, 1024, 65535) || !optionalRange(c.SignalTimeoutMS, 1000, 30000) ||
		!optionalRange(c.DirectTimeoutMS, 250, 4000) || !optionalRange(c.RelayTimeoutMS, 1000, 30000) ||
		!optionalRange(c.StallTimeoutMS, 1000, 45000) || !optionalRange(c.CallsPerHour, 1, 1000000) || !optionalRange(c.MaxConcurrent, 1, 1024) {
		return false
	}
	if c.MaxFileSize != "" {
		if len(c.MaxFileSize) > 22 || c.MaxFileSize[0] == '0' {
			return false
		}
		if size, err := filelimit.Parse(c.MaxFileSize); err != nil || size <= 0 {
			return false
		}
	}
	if c.MaxCallDuration != "" {
		d, err := time.ParseDuration(c.MaxCallDuration)
		if len(c.MaxCallDuration) > 32 || err != nil || d < time.Second || d > 24*time.Hour || !configDuration.MatchString(c.MaxCallDuration) {
			return false
		}
	}
	if len(c.DisabledTools) > len(readTools)+len(writeTools)+len(execTools) {
		return false
	}
	for i, tool := range c.DisabledTools {
		if slices.Contains(c.DisabledTools[:i], tool) || (!slices.Contains(readTools, tool) && !slices.Contains(writeTools, tool) && !slices.Contains(execTools, tool)) {
			return false
		}
	}
	return true
}

var special = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("192.88.99.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("2001::/23"),
	netip.MustParsePrefix("2001:db8::/32"),
	netip.MustParsePrefix("2002::/16"),
	netip.MustParsePrefix("3fff::/20"),
}

var globalV6 = netip.MustParsePrefix("2000::/3")

// PublicIP is the shared address policy for STUN and direct candidates.
func PublicIP(ip netip.Addr) bool {
	if !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.Zone() != "" || ip.Is6() && !globalV6.Contains(ip) {
		return false
	}
	for _, p := range special {
		if p.Contains(ip) {
			return false
		}
	}
	return true
}
