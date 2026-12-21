package saaswire

import (
	"encoding/json"
	"testing"
)

func TestManagementCommands(t *testing.T) {
	for _, tc := range []struct {
		action, input string
		valid         bool
	}{
		{"status", `{}`, true}, {"status", `{"config_only":true}`, true},
		{"status", `{"config_only":"true"}`, false}, {"status", `{"config_only":true,"extra":1}`, false},
		{"service.restart", `{"config_only":true}`, false}, {"service.restart", `{}`, true}, {"pi.reset", `{}`, true},
		{"ci.bind", `{"repo":"owner/repo"}`, true}, {"ci.unbind", `{"repo":"owner/repo"}`, true},
		{"pi.configure", `{"provider":"openai","model":"small"}`, true},
		{"pi.chat", `{"text":"hello"}`, true},
		{"config.apply", `{"revision":1,"directory":"sub/path","access":"developer","retention_days":30}`, true},
		{"status", `{"tenant_id":"other"}`, false}, {"status", `null`, false}, {"service.restart", `{"unit":"other"}`, false},
		{"pi.configure", `{"provider":"openai","model":"small","key":"private"}`, false},
		{"pi.chat", `{"text":"one","text":"two"}`, false}, {"pi.chat", `{"text":""}`, false},
		{"ci.bind", `{"repo":"../repo"}`, false}, {"ci.bind", `{"repo":"https://example.test/owner/repo"}`, false},
		{"config.apply", `{"revision":0,"directory":".","access":"readonly","retention_days":30}`, false},
		{"config.apply", `{"revision":1,"directory":"../other","access":"developer","retention_days":30}`, false},
		{"config.apply", `{"revision":1,"directory":".","access":"developer","retention_days":0}`, false},
		{"update.apply", `{}`, true}, {"update.apply", `{"version":"v0.1.0-saas.10"}`, true},
		{"update.check", `{"version":"v0.1.0-saas.10"}`, true},
		{"update.apply", `{"version":"v0.1.0-saas.01"}`, false},
		{"update.apply", `{"version":"v1.0.0"}`, false},
		{"update.apply", `{"url":"https://example.invalid"}`, false},
		{"update.apply", `{"version":"v1.0.0-saas.1","path":"data"}`, false},
		{"exec", `{}`, false},
	} {
		cmd := Command{ID: "id", Action: tc.action, Input: json.RawMessage(tc.input)}
		raw, _ := json.Marshal(cmd)
		var parsed Command
		if (Decode(raw, &parsed) && parsed.Parse() != nil) != tc.valid {
			t.Errorf("%s %s", tc.action, tc.input)
		}
	}
}
