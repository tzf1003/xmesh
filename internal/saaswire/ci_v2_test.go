package saaswire

import (
	"encoding/json"
	"strings"
	"testing"
)

func ciPayload(t *testing.T, action string, in any) any {
	t.Helper()
	data, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	return ParseCI(Command{Action: action, Input: data})
}
func TestCIContract(t *testing.T) {
	for _, tc := range []struct{ provider, auth, scope, target string }{
		{"github", "pat", "repo", "team/public"}, {"github", "app_token", "org", "team"}, {"github", "registration_token", "enterprise", "enterprise"},
		{"gitlab", "api_token", "project", "22"}, {"gitlab", "runner_token", "group", "123"}, {"gitlab", "api_token", "instance", ""},
		{"gitea", "api_token", "repo", "owner/repo"}, {"gitea", "registration_token", "org", "org"}, {"gitea", "api_token", "instance", ""},
		{"forgejo", "registration_token", "user", "alice"}, {"forgejo", "registration_token", "org", "team"}, {"forgejo", "registration_token", "repo", "team/project"}, {"forgejo", "runner_secret", "instance", ""},
	} {
		s := CISource{ID: "s-1", Name: "来源", Provider: tc.provider, AuthType: tc.auth, Revision: 2, BaseURL: "https://ci.internal:8443"}
		if tc.auth == "runner_secret" {
			s.UUID = "12345678-1234-1234-1234-123456789abc"
		}
		in := CIRequest{ID: "task", Source: s, Scope: tc.scope, Target: tc.target, Name: "build-1"}
		if !s.Valid() || ciPayload(t, "ci.install", in) != nil {
			t.Fatalf("catalog mismatch %v", tc)
		}
		in.Source.Secret = "opaque"
		in.Labels = []string{}
		p, ok := ciPayload(t, "ci.install", in).(CIRequest)
		if !ok || p.Mode != "isolated" || p.Concurrency != 1 || p.Labels != nil {
			t.Fatalf("invalid defaults %v", tc)
		}
		in.Mode = "host"
		in.Concurrency = 2
		if (ciPayload(t, "ci.bind", in) == nil) != (tc.auth == "registration_token" || tc.auth == "runner_secret") {
			t.Errorf("concurrency %v", tc)
		}
	}
	for _, action := range []string{"ci.pause", "ci.resume", "ci.drain", "ci.restart", "ci.repair", "ci.upgrade", "ci.remove", "ci.unbind"} {
		if ciPayload(t, action, map[string]string{"id": "old"}) == nil || ciPayload(t, action, map[string]string{"id": "old", "path": "/tmp"}) != nil {
			t.Fatal(action)
		}
	}
	for _, action := range []string{"ci.list", "ci.status", "ci.jobs", "ci.discover"} {
		if ciPayload(t, action, struct{}{}) == nil {
			t.Fatal(action)
		}
	}
}
func TestCIRejectsUnstructuredAndInvalidInput(t *testing.T) {
	s := CISource{ID: "src", Name: "source", Revision: 1, Provider: "github", AuthType: "pat", Secret: "opaque", BaseURL: "https://github.com", Scope: "repo", Target: "org/repo"}
	valid := CIRequest{ID: "task", Source: s, Name: "runner"}
	for n, change := range []func(*CIRequest){
		func(i *CIRequest) { i.ID = "" }, func(i *CIRequest) { i.ID = "../escape" }, func(i *CIRequest) { i.Name = "$(id)" }, func(i *CIRequest) { i.Target = "victim/repo" }, func(i *CIRequest) { i.Scope = "org" }, func(i *CIRequest) { i.Mode = "shell" }, func(i *CIRequest) { i.Concurrency = 9 }, func(i *CIRequest) { i.Labels = []string{"a", "a"} }, func(i *CIRequest) { i.Labels = []string{"echo;"} }, func(i *CIRequest) { i.Source.Secret = "token\nextra" }, func(i *CIRequest) { i.Source.Revision = 0 }, func(i *CIRequest) { i.Source.UUID = "invalid" }, func(i *CIRequest) { i.Source.AuthType = "api_token" },
	} {
		in := valid
		change(&in)
		if ciPayload(t, "ci.install", in) != nil {
			t.Errorf("accepted %d", n)
		}
	}
	for _, value := range []string{"http://github.com", "https://u:p@github.com", "https://github.com/a", "https://github.com?x=1", "https://github.com/#x", "https://github.com:99999", "https://host%40other", "https://github.com\\@host", "https://169.254.169.254"} {
		src := s
		src.BaseURL = value
		if src.Valid() {
			t.Error("accepted", value)
		}
	}
	for _, raw := range []string{`{"id":"one","id":"two"}`, `{"id":"one","command":"echo"}`, `{"id":"one","source":{}}`, strings.Repeat("x", MaxMessage+1)} {
		if ParseCI(Command{Action: "ci.remove", Input: []byte(raw)}) != nil {
			t.Fatal("accepted malformed change")
		}
	}
	for _, preserve := range []bool{true, false} {
		p := CIRequest{ID: "old", Mode: "host", Source: s, PreserveRegistration: &preserve}
		if (ciPayload(t, "ci.takeover", p) != nil) != preserve {
			t.Fatal("takeover preservation")
		}
	}
}

func TestTakeoverCheckUsesDiscoveredIdentity(t *testing.T) {
	s := CISource{ID: "selected", Name: "CI", Revision: 1, Provider: "github", AuthType: "pat", BaseURL: "https://github.com", Secret: "opaque"}
	const action = "ci.takeover_check"
	for _, auth := range []string{"pat", "app_token", "registration_token"} {
		s.AuthType = auth
		in := CIRequest{ID: "external-slot", Source: s}
		p, ok := ciPayload(t, action, in).(CIRequest)
		if ok != (auth != "registration_token") || ok && (p.Source != s || p.ID != in.ID || p.Mode != "host") {
			t.Fatal("unexpected admission", auth)
		}
	}
	s.AuthType = "pat"
	for _, field := range []string{"target", "name", "agent_id", "path", "mode", "preserve_registration"} {
		if ciPayload(t, action, map[string]any{"id": "external-slot", "source": s, field: "x"}) != nil {
			t.Fatal("accepted a client override", field)
		}
	}
	s.Secret = ""
	if ciPayload(t, action, CIRequest{ID: "external-slot", Source: s}) != nil {
		t.Fatal("accepted a redacted source")
	}
}

func TestTakeoverDiagnosticCompatibility(t *testing.T) {
	for code, legacy := range map[string]string{
		"ci_source_mismatch": "ci_not_allowed", "ci_source_unauthorized": "ci_not_allowed",
		"ci_source_forbidden": "ci_not_allowed", "ci_registration_missing": "ci_runner_unverified",
		"ci_runner_mismatch": "ci_runner_unverified", "ci_provider_limited": "ci_unavailable",
		"ci_busy": "ci_busy", "agent_unavailable": "agent_unavailable",
	} {
		reply := Reply{ID: "example", Error: code}.WithTakeoverDiagnostic()
		if reply.Error != legacy || reply.TakeoverError() != code || ErrorCode(code) != code {
			t.Fatal("incompatible failure", code)
		}
	}
	for _, body := range []string{`{"takeover_error":"raw"}`, `{"takeover_error":"ci_source_forbidden"}`, `{"takeover_error":"ci_provider_limited","other":1}`} {
		r := Reply{Error: "ci_unavailable", Result: json.RawMessage(body)}
		if r.TakeoverError() != r.Error {
			t.Fatal("invalid detail accepted")
		}
	}
}

func TestCISourceExpiryAndDisabledAreCatalogMetadata(t *testing.T) {
	base := CISource{ID: "src", Name: "source", Revision: 1, Provider: "github", AuthType: "pat", BaseURL: "https://github.com"}
	for _, tc := range []struct {
		name     string
		disabled bool
		expires  string
	}{
		{name: "active"},
		{name: "disabled", disabled: true},
		{name: "expired", expires: "2020-01-02T03:04:05Z"},
		{name: "disabled and expired", disabled: true, expires: "2020-01-02T03:04:05+08:00"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := base
			s.Disabled = tc.disabled
			s.ExpiresAt = tc.expires
			data, err := json.Marshal(s)
			if err != nil {
				t.Fatal(err)
			}
			var got CISource
			if err := json.Unmarshal(data, &got); err != nil || got != s || !got.Valid() {
				t.Fatalf("source metadata round trip failed: valid=%v err=%v", got.Valid(), err)
			}
		})
	}
	for _, expires := range []string{"yesterday", "2020-01-02", "2020-01-02T03:04:05", "2020-13-02T03:04:05Z"} {
		s := base
		s.ExpiresAt = expires
		if s.Valid() {
			t.Errorf("accepted non-RFC3339 expiry %q", expires)
		}
	}
}
