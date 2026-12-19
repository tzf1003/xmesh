package saasci_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/tzf1003/xmesh/internal/saasci"
)

func TestNewWithoutCredentials(t *testing.T) {
	t.Setenv("XMESH_SAAS_CI_GITHUB_TOKEN", "")
	t.Setenv("GITHUB_TOKEN", "unrelated")
	t.Setenv("GH_TOKEN", "unrelated")
	for _, tc := range []struct {
		name, allow, reason string
		want                error
	}{
		{"unconfigured", "", "XMESH_SAAS_CI_ALLOWED_REPOS", saasci.ErrNotAllowed},
		{"missing credential", "octo/build", "XMESH_SAAS_CI_GITHUB_TOKEN", saasci.ErrUnavailable},
		{"wrong owner", "other/build", "", saasci.ErrNotAllowed},
		{"malformed list", "octo/build,octo/*", "XMESH_SAAS_CI_ALLOWED_REPOS", saasci.ErrNotAllowed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("XMESH_SAAS_CI_ALLOWED_REPOS", tc.allow)
			m, err := saasci.New(t.Context(), t.TempDir())
			if err != nil || m == nil {
				t.Fatalf("New failed: %v", err)
			}
			defer m.Close()
			for _, op := range []func(context.Context, string) error{m.Bind, m.Unbind} {
				err = op(t.Context(), "octo/build")
				if !errors.Is(err, tc.want) || !strings.Contains(err.Error(), tc.reason) {
					t.Fatalf("unexpected rejection, want %v", tc.want)
				}
			}
			got := m.Status()
			data, err := json.Marshal(got)
			if got == nil || err != nil || string(data) != "[]" {
				t.Fatal("Status must be a non-nil empty array")
			}
		})
	}
}
