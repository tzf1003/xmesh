package mcpmux

import (
	"context"
	"regexp"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const traceIDKey = "xmesh/trace_id"

type traceContextKey struct{}

var traceIDPattern = regexp.MustCompile(`^[0-9a-f]{32}$`)

// WithTraceID attaches an opaque correlation ID to Bridge.Call requests.
// An invalid value clears any inherited ID.
func WithTraceID(ctx context.Context, traceID string) context.Context {
	if !traceIDPattern.MatchString(traceID) {
		traceID = ""
	}
	return context.WithValue(ctx, traceContextKey{}, traceID)
}

// TraceID reads the optional correlation ID from an authenticated ingress call.
func TraceID(meta mcp.Meta) string {
	id, _ := meta[traceIDKey].(string)
	if !traceIDPattern.MatchString(id) {
		return ""
	}
	return id
}
