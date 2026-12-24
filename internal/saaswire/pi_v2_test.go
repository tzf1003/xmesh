package saaswire

import (
	"crypto/rand"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"golang.org/x/crypto/nacl/box"
)

func TestPiDeviceModes(t *testing.T) {
	check := func(action, raw string, valid bool) {
		t.Helper()
		if (ParsePi(Command{Action: action, Input: json.RawMessage(raw)}) != nil) != valid {
			t.Fatalf("%s: %s", action, raw)
		}
	}
	for _, input := range []string{`"device_mode":"auto"`, `"device_tools":["sys_info"]`, `"device_mode":"read","device_tools":["exec_run"]`, `"device_mode":"read","device_tools":["fs_write"]`, `"device_mode":"ask","device_tools":["pty_open"]`, `"device_mode":"ask","device_tools":["fs_read","fs_read"]`} {
		check("pi.send", `{"profile_id":"p","profile_revision":1,"text":"hi",`+input+`}`, false)
	}
	check("pi.send", `{"profile_id":"p","device_mode":"read","text":"query"}`, false)
	check("pi.send", `{"profile_id":"p","profile_revision":1,"device_mode":"read","text":"query"}`, true)
	check("pi.send", `{"profile_id":"p","profile_revision":1,"device_mode":"ask","device_tools":["exec_run"],"text":"query"}`, true)
	for _, test := range []struct {
		mode, revision string
		valid          bool
	}{
		{"full", "", false}, {"full", "oops", false}, {"full", strings.Repeat("b", 32), true},
		{"ask", strings.Repeat("b", 32), false}, {"other", strings.Repeat("b", 32), false},
	} {
		data, _ := json.Marshal(PiSend{ProfileID: "p", ProfileRevision: 1, DeviceMode: test.mode, ModeRevision: test.revision, Text: "build", Tools: []string{"fs_read", "fs_write", "exec_run"}})
		check("pi.send", string(data), test.valid)
	}
	check("pi.send", `{"profile_id":"p","profile_revision":1,"session_id":"s","device_mode":"full","mode_revision":"00112233445566778899aabbccddeeff","regenerate":true}`, false)
	check("pi.send", `{"profile_id":"p","profile_revision":1,"session_id":"s","device_mode":"ask","regenerate":true}`, false)
	prefix := `{"request_id":"00112233445566778899aabbccddeeff","call_id":"abc"`
	check("pi.approve", prefix+`}`, false)
	check("pi.approve", prefix+`,"allow":false}`, true)
	check("pi.approve", prefix+`,"allow":true,"arguments":{}}`, false)
	c := Config{Access: "developer", DisabledTools: []string{"fs.write", "fs.read"}}
	if slices.Contains(c.PiTools(true), "fs_write") || slices.Contains(c.PiTools(true), "fs_read") || slices.Contains(c.PiTools(false), "exec_run") || !slices.Contains(c.PiTools(true), "exec_run") {
		t.Fatal("local grants")
	}
}

func TestPiV2Envelope(t *testing.T) {
	pub, priv, err := box.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	p := PiProfile{ID: "p", Name: "模型", Revision: 1, Provider: "custom", Protocol: PiResponses, BaseURL: "https://gateway.internal:8443/proxy/v1", Models: []string{"vendor/model:free"}, Secret: rand.Text(), Stream: new(false), Temperature: new(0.0)}
	sealed, err := SealPi(p, pub[:])
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(sealed)
	cmd := Command{Action: "pi.deploy", Input: raw}
	parsed, ok := ParsePi(cmd).(PiSealed)
	if !ok || strings.Contains(string(raw), p.Secret) {
		t.Fatal("sealed deploy")
	}
	body, ok := box.OpenAnonymous(nil, parsed.Sealed, pub, priv)
	var got PiProfile
	if !ok || !Decode(body, &got) || got.Secret != p.Secret || got.Stream == nil || *got.Stream || got.Temperature == nil || *got.Temperature != 0 {
		t.Fatal("round trip")
	}
	cmd.Input = body
	if ParsePi(cmd) != nil {
		t.Fatal("accepted unsealed input")
	}
	for _, change := range []func(*PiProfile){
		func(p *PiProfile) { p.DefaultModel = "other" }, func(p *PiProfile) { p.Models = []string{"a", "a"} }, func(p *PiProfile) { p.ModelNames = map[string]string{"other": "模型"} }, func(p *PiProfile) { p.Protocol = PiGoogle }, func(p *PiProfile) { p.Protocol = "unknown" }, func(p *PiProfile) { p.Revision = 0 }, func(p *PiProfile) { p.Temperature = new(-1.0) }, func(p *PiProfile) { p.MaxTokens = 32769 }, func(p *PiProfile) { p.ContextWindow = 2176 }, func(p *PiProfile) { p.Reasoning = "unsupported" }, func(p *PiProfile) { p.Concurrency = 9 }, func(p *PiProfile) { p.TimeoutSeconds = 76 }, func(p *PiProfile) { p.Secret = "invalid\n" },
	} {
		v := p
		change(&v)
		if v.Valid() {
			t.Fatal("invalid profile accepted")
		}
	}
}
func TestPiV2Boundary(t *testing.T) {
	for _, url := range []string{"https://10.1.1.1/v1/", "https://intranet/model/v1", "http://[::1]:1234/v1", "http://localhost:8888"} {
		if !PiBaseURL(url) {
			t.Errorf("rejected %s", url)
		}
	}
	for _, url := range []string{"file:///etc", "http://intranet/v1", "https://a:b@server", "https://server/v1?key=x", "https://example.com/#x", "https://example.com:0", "https://127.1", "https://0x7f000001", "https://169.254.169.254", "https://gateway/../v1", "https://server/%2e%2e"} {
		if PiBaseURL(url) {
			t.Errorf("accepted %s", url)
		}
	}
	for action, raw := range map[string]string{"pi.send": `{"profile_id":"p","text":"ok","base_url":"https://example.org"}`, "pi.test": `{"profile_id":"p","secret":"x"}`, "pi.history": `{"session_id":"../x"}`, "pi.delete": `{"session_id":"a","session_id":"b"}`, "pi.remove": `{"profile_id":"p"}`, "pi.sessions": `{"offset":-1}`, "pi.profiles": `{"extra":true}`, "pi.rename": `{"session_id":"a","title":"\n"}`, "pi.discover": `{"profile_id":"p","models":["extra"]}`, "pi.stop": `{}`, "pi.unknown": `{}`} {
		if ParsePi(Command{Action: action, Input: []byte(raw)}) != nil {
			t.Error(action)
		}
	}
}
