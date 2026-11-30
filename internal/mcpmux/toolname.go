package mcpmux

import (
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	// MaxExposedToolNameLen caps every MCP tool name exposed by xmesh so that
	// adding a client server prefix (at least 16 chars reserved, e.g.
	// "mcp_xmesh_" is 10 chars) stays within the 64-character limit.
	MaxExposedToolNameLen = 48

	// DeviceSeparator separates a device prefix from a tool name in exposed
	// MCP tool names without violating ^[a-zA-Z0-9_-]{1,64}$.
	DeviceSeparator = "__"
)

var validToolNamePattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// ValidMCPToolName reports whether name satisfies ^[a-zA-Z0-9_-]{1,64}$.
func ValidMCPToolName(name string) bool {
	return validToolNamePattern.MatchString(name)
}

// SanitizeToolSegment replaces any byte outside [A-Za-z0-9_-] with '_'.
func SanitizeToolSegment(s string) string {
	if s == "" {
		return "_"
	}
	b := make([]byte, len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '_' || c == '-' {
			b[i] = c
		} else {
			b[i] = '_'
		}
	}
	return string(b)
}

// FormatExposedName formats prefix + sep + tool so the result matches
// ^[A-Za-z0-9_-]{1,maxLen}$ and deterministically shortens overlong names
// using an 8-hex-character SHA-256 suffix.
func FormatExposedName(prefix, sep, tool string, maxLen int) string {
	if maxLen <= 0 {
		maxLen = MaxExposedToolNameLen
	}
	st := SanitizeToolSegment(tool)
	if prefix == "" {
		return shortenToolName(st, tool, maxLen)
	}
	sp := SanitizeToolSegment(prefix)
	candidate := sp + sep + st
	if len(candidate) <= maxLen {
		return candidate
	}
	sum := sha256.Sum256([]byte(prefix + "\x00" + tool))
	hash := hex.EncodeToString(sum[:4])
	overhead := len(sep) + 1 + len(hash)
	if maxLen <= overhead+2 {
		return shortenToolName(candidate, prefix+"\x00"+tool, maxLen)
	}
	avail := maxLen - overhead
	pKeep, tKeep := allocateBudget(len(sp), len(st), avail, sep)
	return sp[:pKeep] + sep + st[:tKeep] + "_" + hash
}

func allocateBudget(pLen, tLen, avail int, sep string) (int, int) {
	if pLen+tLen <= avail {
		return pLen, tLen
	}
	// Preserve short backend names (single "_" separator) whenever possible so
	// toolGroup() continues to recover the exact backend name.
	if sep == "_" {
		pMax := max(1, avail-9)
		if pLen <= pMax {
			return pLen, avail - pLen
		}
		// A short tool name must not be asked for more bytes than it has.
		tKeep := min(tLen, avail-pMax)
		return min(pLen, avail-tKeep), tKeep
	}
	half := avail / 2
	switch {
	case pLen <= half:
		return pLen, avail - pLen
	case tLen <= avail-half:
		return avail - tLen, tLen
	default:
		return half, avail - half
	}
}

func shortenToolName(sanitized, raw string, maxLen int) string {
	if len(sanitized) <= maxLen {
		return sanitized
	}
	sum := sha256.Sum256([]byte(raw))
	hash := hex.EncodeToString(sum[:4])
	if maxLen <= len(hash)+1 {
		return hash[:maxLen]
	}
	keep := maxLen - len(hash) - 1
	return sanitized[:keep] + "_" + hash
}

// SplitDevicePrefix splits a device-prefixed tool name on either "/" (legacy)
// or "__" (exposed MCP format).
func SplitDevicePrefix(name string) (device, tool string, ok bool) {
	if prefix, rest, found := strings.Cut(name, "/"); found {
		return prefix, rest, true
	}
	if prefix, rest, found := strings.Cut(name, DeviceSeparator); found {
		return prefix, rest, true
	}
	return "", "", false
}

// HasDevicePrefix reports whether name carries a "/" or "__" device prefix.
func HasDevicePrefix(name string) bool {
	return strings.Contains(name, "/") || strings.Contains(name, DeviceSeparator)
}

// CanonicalToolBase converts legacy dot-separated built-in names (e.g.
// "exec.run") to underscore-separated names ("exec_run").
func CanonicalToolBase(name string) string {
	return strings.ReplaceAll(name, ".", "_")
}

// MetaBackendKey is the _meta key an Agent sets on every backend tool it
// exposes. It carries the real backend name, because the exposed name may be
// truncated (FormatExposedName) and so cannot be reversed reliably.
const MetaBackendKey = "xmesh/backend"

// ToolBackend returns the backend name an Agent recorded on an exposed tool,
// or "" when the tool is not a backend tool (or was exposed by an Agent that
// does not record it).
func ToolBackend(t *mcp.Tool) string {
	if t == nil {
		return ""
	}
	name, _ := t.Meta[MetaBackendKey].(string)
	return name
}

// WithBackend returns a copy of tool whose _meta names its backend. Any value a
// backend put under MetaBackendKey itself is overwritten.
func WithBackend(tool *mcp.Tool, backend string) *mcp.Tool {
	out := *tool
	meta := make(mcp.Meta, len(tool.Meta)+1)
	for k, v := range tool.Meta {
		meta[k] = v
	}
	meta[MetaBackendKey] = backend
	out.Meta = meta
	return &out
}
