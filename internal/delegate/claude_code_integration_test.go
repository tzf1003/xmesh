package delegate

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// claudeCodeEnv names the real Claude Code binary for the injection test. CI sets it on Linux to a pinned npm install.
// Without it the test is skipped, so a machine without Claude Code still runs the rest of the suite.
const claudeCodeEnv = "XMESH_TEST_CLAUDE_CODE_BIN"

// claudeFixtureKey is the API key of the Claude Code process under test. The mock API accepts any key; Claude Code
// only needs it approved in the seeded configuration, so no real account is involved.
const claudeFixtureKey = "sk-test-not-real"

// claudeTurnDelay holds the first turn of the Claude Code process busy, so the injection lands mid-turn.
const claudeTurnDelay = 6 * time.Second

// injectedText is the body of the message that the test injects into the busy session.
const injectedText = "hello from the delegate test"

// mockAPI answers the Messages API of the Claude Code process. The first turn is held for delay. Every request is
// recorded with its arrival time and the time its response was written.
type mockAPI struct {
	srv   *httptest.Server
	delay time.Duration
	mu    sync.Mutex
	reqs  []mockRequest
}

type mockRequest struct {
	body       []byte
	start, end time.Time
}

func newMockAPI(t *testing.T, delay time.Duration) *mockAPI {
	t.Helper()
	m := &mockAPI{delay: delay}
	m.srv = httptest.NewServer(http.HandlerFunc(m.serve))
	t.Cleanup(m.srv.Close)
	return m
}

func (m *mockAPI) serve(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	w.Header().Set("Content-Type", "application/json")
	if r.URL.Path != "/v1/messages" {
		if r.URL.Path == "/v1/messages/count_tokens" {
			_, _ = io.WriteString(w, `{"input_tokens":1}`)
			return
		}
		_, _ = io.WriteString(w, "{}")
		return
	}
	var req struct {
		Model  string `json:"model"`
		Stream bool   `json:"stream"`
	}
	_ = json.Unmarshal(body, &req)
	m.mu.Lock()
	idx := len(m.reqs)
	m.reqs = append(m.reqs, mockRequest{body: body, start: time.Now()})
	m.mu.Unlock()
	if idx == 0 {
		time.Sleep(m.delay)
	}
	text := fmt.Sprintf("mock-reply-%d", idx+1)
	if req.Stream {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, sseReply(req.Model, text))
	} else {
		reply := map[string]any{"id": "msg_mock", "type": "message", "role": "assistant", "model": req.Model, "stop_reason": "end_turn",
			"content": []any{map[string]any{"type": "text", "text": text}}, "usage": map[string]any{"input_tokens": 1, "output_tokens": 1}}
		_ = json.NewEncoder(w).Encode(reply)
	}
	m.mu.Lock()
	m.reqs[idx].end = time.Now()
	m.mu.Unlock()
}

// sseReply is the server-sent event stream of one text reply.
func sseReply(model, text string) string {
	events := []struct {
		name string
		data map[string]any
	}{
		{"message_start", map[string]any{"type": "message_start", "message": map[string]any{"id": "msg_mock", "type": "message", "role": "assistant",
			"model": model, "content": []any{}, "stop_reason": nil, "stop_sequence": nil, "usage": map[string]any{"input_tokens": 1, "output_tokens": 1}}}},
		{"content_block_start", map[string]any{"type": "content_block_start", "index": 0, "content_block": map[string]any{"type": "text", "text": ""}}},
		{"content_block_delta", map[string]any{"type": "content_block_delta", "index": 0, "delta": map[string]any{"type": "text_delta", "text": text}}},
		{"content_block_stop", map[string]any{"type": "content_block_stop", "index": 0}},
		{"message_delta", map[string]any{"type": "message_delta", "delta": map[string]any{"stop_reason": "end_turn", "stop_sequence": nil}, "usage": map[string]any{"output_tokens": 1}}},
		{"message_stop", map[string]any{"type": "message_stop"}},
	}
	var b strings.Builder
	for _, e := range events {
		data, _ := json.Marshal(e.data)
		fmt.Fprintf(&b, "event: %s\ndata: %s\n\n", e.name, data)
	}
	return b.String()
}

// snapshot copies the requests recorded so far.
func (m *mockAPI) snapshot() []mockRequest {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]mockRequest(nil), m.reqs...)
}

// responded reports whether the response to request i has been written.
func (m *mockAPI) responded(i int) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return i < len(m.reqs) && !m.reqs[i].end.IsZero()
}

// awaitRequest returns the index of the first request whose text contains want. It fails after 90 seconds.
func (m *mockAPI) awaitRequest(t *testing.T, want string) int {
	t.Helper()
	for deadline := time.Now().Add(90 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		for i, r := range m.snapshot() {
			if strings.Contains(requestText(r.body), want) {
				return i
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("no API request contained %q within 90s; requests: %d", want, len(m.snapshot()))
		}
	}
}

// requestText joins the text of every message in one Messages API request body.
func requestText(body []byte) string {
	var req struct {
		Messages []struct {
			Content any `json:"content"`
		} `json:"messages"`
	}
	_ = json.Unmarshal(body, &req)
	var parts []string
	for _, m := range req.Messages {
		switch c := m.Content.(type) {
		case string:
			parts = append(parts, c)
		case []any:
			for _, blk := range c {
				if obj, ok := blk.(map[string]any); ok {
					if s, ok := obj["text"].(string); ok {
						parts = append(parts, s)
					}
				}
			}
		}
	}
	return strings.Join(parts, "\n")
}

// seedClaudeConfig writes a global configuration in which Claude Code starts without onboarding, approves the fixture
// key, and trusts the project directory.
func seedClaudeConfig(t *testing.T, cfg, project string) {
	t.Helper()
	seed := map[string]any{
		"hasCompletedOnboarding": true,
		"numStartups":            5,
		"theme":                  "dark",
		"customApiKeyResponses":  map[string]any{"approved": []string{claudeFixtureKey}, "rejected": []string{}},
		"projects": map[string]any{project: map[string]any{"hasTrustDialogAccepted": true, "allowedTools": []string{},
			"mcpServers": map[string]any{}}},
	}
	b, err := json.Marshal(seed)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(cfg, ".claude.json"), string(b))
}

// claudeEnv is the environment of the Claude Code process: the test's own environment without any inherited Claude
// Code session marker, plus the private configuration directory and the mock API. A Claude Code process that runs the
// tests would otherwise report itself as a child session and disable its own session files.
func claudeEnv(cfg, apiURL string) []string {
	var env []string
	for _, kv := range os.Environ() {
		name, _, _ := strings.Cut(kv, "=")
		switch {
		case strings.HasPrefix(name, "CLAUDE_CODE_"), strings.HasPrefix(name, "CLAUDE_AGENT_SDK_"),
			name == "CLAUDECODE", name == "CLAUDE_PID", name == "CLAUDE_EFFORT", name == "CLAUDE_CONFIG_DIR",
			name == "ANTHROPIC_API_KEY", name == "ANTHROPIC_BASE_URL", name == "ANTHROPIC_AUTH_TOKEN":
			continue
		}
		env = append(env, kv)
	}
	return append(env,
		"CLAUDE_CONFIG_DIR="+cfg,
		"ANTHROPIC_BASE_URL="+apiURL,
		"ANTHROPIC_API_KEY="+claudeFixtureKey,
		"DISABLE_AUTOUPDATER=1",
		"CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1",
	)
}

// conformance: CTR-DLG-04
// Test_CTRDLG04_InjectsIntoRunningClaudeCodeSession runs the real Claude Code binary in print mode against a mock
// Messages API. While its first turn is busy, the test lists the session, checks that allow_sessions false hides and
// refuses it, then injects a message. The injected frame must reach the API in a later request, after the busy turn
// ends (queued behind it), and the session must disappear once the process exits.
func Test_CTRDLG04_InjectsIntoRunningClaudeCodeSession(t *testing.T) {
	bin := os.Getenv(claudeCodeEnv)
	if bin == "" {
		t.Skipf("set %s to a Claude Code binary to run the injection test against a real process", claudeCodeEnv)
	}
	h := newHarness(t, testSettings(nil))
	// The messaging socket lives under the configuration directory, so it gets a short path (sun_path limit).
	cfg, err := os.MkdirTemp("", "xmcc")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(cfg) })
	t.Setenv("CLAUDE_CONFIG_DIR", cfg)
	seedClaudeConfig(t, cfg, h.dir)
	api := newMockAPI(t, claudeTurnDelay)

	cmd := exec.Command(bin, "-p", "first turn", "--output-format", "text")
	cmd.Dir = h.dir
	cmd.Env = claudeEnv(cfg, api.srv.URL)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan struct{})
	var waitErr error
	go func() {
		waitErr = cmd.Wait()
		close(exited)
	}()
	t.Cleanup(func() {
		select {
		case <-exited:
		default:
			_ = cmd.Process.Kill()
			<-exited
		}
	})

	// Wait until the session file is listed and the session is busy in its first turn.
	var live Object
	for deadline := time.Now().Add(90 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		select {
		case <-exited:
			t.Fatalf("claude exited before its session was busy: %v\nstdout: %q\nstderr: %q", waitErr, stdout.String(), stderr.String())
		default:
		}
		if time.Now().After(deadline) {
			t.Fatalf("no busy session within 90s\nstderr: %q", stderr.String())
		}
		sessions := h.ok(callerA, "delegate.list", map[string]any{})["sessions"].([]Object)
		if len(sessions) == 1 && sessions[0]["status"] == "busy" {
			live = sessions[0]
			break
		}
	}
	sid, _ := live["session_id"].(string)
	if sid == "" || live["pid"] != cmd.Process.Pid || live["cwd"] != h.dir || live["runner"] != "claude" || live["tier"] != "push" {
		t.Fatalf("live session = %v; want pid %d and cwd %s", live, cmd.Process.Pid, h.dir)
	}
	// The injection must land while turn 1 is in flight, so wait until turn 1's request has reached the API.
	for deadline := time.Now().Add(30 * time.Second); len(api.snapshot()) == 0; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("turn 1 never reached the API")
		}
	}
	if api.responded(0) {
		t.Fatal("turn 1 had already ended before the injection; the busy window was missed")
	}

	// allow_sessions false: the live session is not listed, and a send to it is refused before anything is written.
	off := false
	h.settings.AllowSessions = &off
	if n := len(h.ok(callerA, "delegate.list", map[string]any{})["sessions"].([]Object)); n != 0 {
		t.Fatalf("%d sessions listed with allow_sessions false", n)
	}
	_, err = h.call(callerA, "delegate.send", map[string]any{"session_id": sid, "message": injectedText})
	h.wantCode(err, "policy_denied")
	if rule := fieldOf(err, "rule"); rule != "delegate.sessions_disabled" {
		t.Fatalf("rule = %v, want delegate.sessions_disabled", rule)
	}
	on := true
	h.settings.AllowSessions = &on

	// Inject into the busy turn. The reply names the status seen at injection, which is busy.
	out := h.ok(callerA, "delegate.send", map[string]any{"session_id": sid, "message": injectedText})
	if out["delivered"] != true || out["tier"] != "push" || out["status"] != "busy" {
		t.Fatalf("send = %v, want delivered push while busy", out)
	}
	msgID, _ := out["message_id"].(string)
	if len(msgID) != 32 {
		t.Fatalf("message_id %q is not 16 random bytes in hex", msgID)
	}
	if api.responded(0) {
		t.Fatal("turn 1 had already ended at injection; the busy window was missed")
	}

	// The frame reaches the API in a later request, after turn 1 has ended: the message waited for the busy turn.
	frame := `<xmesh-message from="node-a/alice" id="` + msgID + `">` + "\n" + injectedText + "\n</xmesh-message>"
	idx := api.awaitRequest(t, frame)
	reqs := api.snapshot()
	if idx == 0 {
		t.Fatal("the frame reached the first request, which was already in flight")
	}
	if reqs[0].end.IsZero() {
		t.Fatal("the frame request arrived before turn 1 ended")
	}
	if !reqs[idx].start.After(reqs[0].end) {
		t.Fatalf("queued request started at %v, before turn 1 ended at %v", reqs[idx].start, reqs[0].end)
	}

	select {
	case <-exited:
	case <-time.After(90 * time.Second):
		t.Fatalf("claude did not exit after the queued turn\nstdout: %q", stdout.String())
	}
	if waitErr != nil {
		t.Fatalf("claude exited with %v\nstdout: %q\nstderr: %q", waitErr, stdout.String(), stderr.String())
	}
	if n := strings.Count(stdout.String(), "mock-reply"); n < 2 {
		t.Fatalf("stdout has %d replies, want turn 1 and the queued turn: %q", n, stdout.String())
	}

	// Exactly one frame reached the API: the refused send injected nothing. The exited process is no longer listed.
	frames := 0
	for _, r := range api.snapshot() {
		frames += strings.Count(requestText(r.body), "<xmesh-message ")
	}
	if frames != 1 {
		t.Fatalf("%d frames reached the API, want exactly the accepted one", frames)
	}
	if n := len(h.ok(callerA, "delegate.list", map[string]any{})["sessions"].([]Object)); n != 0 {
		t.Fatalf("%d sessions listed after claude exited", n)
	}
}
