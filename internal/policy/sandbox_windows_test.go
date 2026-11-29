//go:build windows

package policy

import (
	"errors"
	"strings"
	"testing"

	"github.com/tzf1003/xmesh/internal/config"
	"github.com/tzf1003/xmesh/internal/toolerr"
)

func Test_WindowsL2SandboxUnavailableWithoutRunner(t *testing.T) {
	e, err := New(config.Policy{Isolation: "L2"})
	if err != nil {
		t.Fatal(err)
	}
	if e.SandboxRunner() != nil {
		t.Fatal("unexpected runner without UseSandboxRunner")
	}
	_, _, _, err = e.Sandbox("cmd.exe", nil, t.TempDir(), nil)
	var denied *toolerr.Error
	if !errors.As(err, &denied) || denied.Code != "policy_denied" || denied.Fields["rule"] != "sandbox.unavailable" {
		t.Fatalf("Sandbox error = %#v", err)
	}
	reason, _ := denied.Fields["reason"].(string)
	if !strings.Contains(reason, "windows_appcontainer") {
		t.Fatalf("expected Windows opt-in guidance in reason, got %q", reason)
	}
	_, _, _, _, err = e.SandboxPTY("cmd.exe", nil, t.TempDir(), nil)
	denied = nil
	if !errors.As(err, &denied) || denied.Code != "policy_denied" || denied.Fields["rule"] != "sandbox.unavailable" {
		t.Fatalf("SandboxPTY error = %#v", err)
	}
}
