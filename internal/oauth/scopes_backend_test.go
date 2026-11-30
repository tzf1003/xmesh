package oauth

import (
	"strings"
	"testing"

	"github.com/tzf1003/xmesh/internal/mcpmux"
)

// A backend name long enough that FormatExposedName truncates its prefix.
const longBackend = "very-long-backend-name-for-the-windows-device"

func TestAllowsLongBackendUsesResolvedName(t *testing.T) {
	exposed := mcpmux.FormatExposedName(longBackend, "_", "decompile_function", mcpmux.MaxExposedToolNameLen)
	if strings.HasPrefix(exposed, longBackend) {
		t.Fatalf("test needs a truncated exposed name, got %q", exposed)
	}
	truncated, _, _ := strings.Cut(exposed, "_")
	if truncated == longBackend {
		t.Fatalf("exposed prefix %q was not truncated", truncated)
	}
	if !Allows([]string{"backend:win:" + longBackend}, "win", exposed, longBackend) {
		t.Fatal("scope for the full backend name must allow its truncated-name tool")
	}
	if !Allows([]string{"backend:win:*"}, "win", exposed, longBackend) || !Allows([]string{"backend:*:*"}, "win", exposed, longBackend) {
		t.Fatal("wildcard backend scopes must allow it")
	}
	// A different backend that happens to be named like the truncated prefix must not share scope.
	if Allows([]string{"backend:win:" + truncated}, "win", exposed, longBackend) {
		t.Fatal("scope for a backend named like the truncated prefix allowed the long backend's tool")
	}
	// ...and the reverse: the long-name scope must not open the short-named backend.
	short := mcpmux.FormatExposedName(truncated, "_", "echo", mcpmux.MaxExposedToolNameLen)
	if Allows([]string{"backend:win:" + longBackend}, "win", short, truncated) {
		t.Fatal("scope for the long backend allowed the backend named like its truncated prefix")
	}
	if !Allows([]string{"backend:win:" + truncated}, "win", short, truncated) {
		t.Fatal("scope for the short backend must allow its own tool")
	}
}

func TestAllowsBackendToolFailsClosedWithoutBackend(t *testing.T) {
	exposed := mcpmux.FormatExposedName(longBackend, "_", "decompile_function", mcpmux.MaxExposedToolNameLen)
	for _, scope := range []string{"backend:win:*", "backend:*:*", "backend:win:" + longBackend} {
		if Allows([]string{scope}, "win", exposed, "") || Allows([]string{scope}, "win", "ida_echo", "") {
			t.Fatalf("scope %q allowed an underscore backend tool whose backend was not resolved", scope)
		}
	}
}

func TestAllowsNormalAndLegacyBackendNamesUnchanged(t *testing.T) {
	if !Allows([]string{"backend:win:ida"}, "win", "ida_echo", "ida") || Allows([]string{"backend:win:ghidra"}, "win", "ida_echo", "ida") {
		t.Fatal("regular backend scope matching changed")
	}
	// Legacy dotted names carry the exact backend name and need no resolution.
	if !Allows([]string{"backend:win:" + longBackend}, "win", longBackend+".decompile", "") || Allows([]string{"backend:win:ida"}, "win", longBackend+".decompile", "") {
		t.Fatal("dotted names must keep using the name before the dot")
	}
}
