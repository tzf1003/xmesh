package hosted

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"strings"
	"time"
)

// TenantContext carries only server-authenticated identifiers. DeviceID is
// empty on gateway-only calls. A hook can further restrict the built-in rules.
type TenantContext struct {
	TenantID, DeviceID, TraceID string
}

type AdmissionHook func(context.Context, TenantContext, string) error

type UsageEvent struct {
	TenantContext
	ToolGroup        string
	Tool, Client     string // tool and client names, never arguments
	RxBytes, TxBytes int64
	Duration         time.Duration
	Failed           bool
}

// UsageEmitter receives bounded metadata, never the MCP request or response.
type UsageEmitter func(UsageEvent)

func (t *tenant) admit(ctx context.Context, info TenantContext, op string) bool {
	return t.admission == nil || t.admission(ctx, info, op) == nil
}

func newTraceID() string {
	var id [16]byte
	rand.Read(id[:])
	return hex.EncodeToString(id[:])
}

func toolGroup(name, backend string) string {
	if backend != "" {
		return "backend"
	}
	group, _, _ := strings.Cut(strings.ReplaceAll(name, ".", "_"), "_")
	switch group {
	case "exec", "sys", "fs", "pty", "delegate", "computer", "backend":
		return group
	}
	return "other"
}

type usageKey struct{}

// caller describes who made a metered call, for the owner's history. Quiet
// calls are counted but not listed.
type callerKey struct{}
type caller struct {
	tool, client string
	quiet        bool
}

// After a downgrade, keep the earliest devices eligible. The console retains
// all enrollments so the owner can choose which devices to revoke.
func (t *tenant) inPlan(id string) bool {
	limit := t.billing.Snapshot(t.id).DeviceLimit
	for i, entry := range t.reg.list(t.id) {
		if !limit.Allows(i) {
			break
		}
		if entry.Document.DeviceID == id {
			return true
		}
	}
	return false
}
