package saaspi

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func requireWorker(t *testing.T) {
	t.Helper()
	if _, err := fs.Stat(assets, bundlePath); err != nil {
		if os.Getenv("XMESH_PI_REQUIRE_BUNDLE") == "1" || !errors.Is(err, fs.ErrNotExist) {
			t.Fatal("build packages/saas-pi before testing the embedded worker")
		}
		t.Skip("source-only build, run npm --prefix packages/saas-pi run build to exercise Pi")
	}
}

type chatRequest struct {
	Model     string          `json:"model"`
	Stream    bool            `json:"stream"`
	MaxTokens int             `json:"max_tokens"`
	Tools     json.RawMessage `json:"tools"`
	Messages  []struct {
		Role    string `json:"role"`
		Content string `json:"content"`
	} `json:"messages"`
}

func mockPi(t *testing.T, handle func(http.ResponseWriter, *http.Request, chatRequest)) string {
	t.Helper()
	requireWorker(t)
	key := rand.Text()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var input chatRequest
		if r.Method != http.MethodPost || r.URL.RequestURI() != "/v1/chat/completions" ||
			r.Header.Get("Authorization") != "Bearer "+key ||
			json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&input) != nil ||
			!input.Stream || len(input.Tools) != 0 || input.MaxTokens != 2048 || input.Model != "mock-chat" {
			t.Error("unexpected OpenAI request, credentials, tool declarations or limits")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		handle(w, r, input)
	}))
	t.Cleanup(server.Close)
	t.Setenv("XMESH_PI_LOCAL_BASE_URL", server.URL+"/v1/")
	t.Setenv("XMESH_PI_LOCAL_API_KEY", key)
	t.Setenv("NODE_OPTIONS", "--invalid-if-inherited")
	return key
}

func sse(w http.ResponseWriter, delta any, finish string) {
	w.Header().Set("Content-Type", "text/event-stream")
	chunk, _ := json.Marshal(delta)
	fmt.Fprintf(w, "data: {\"id\":\"chatcmpl-1\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":%s,\"finish_reason\":null}]}\n\n", chunk)
	fmt.Fprintf(w, "data: {\"id\":\"chatcmpl-1\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":%q}]}\n\ndata: [DONE]\n\n", finish)
}

func TestEmbeddedPi(t *testing.T) {
	var count atomic.Int32
	want := [][]string{{"你好"}, {"你好", "回复 1", "继续"}, {"新对话"}}
	key := mockPi(t, func(w http.ResponseWriter, _ *http.Request, req chatRequest) {
		n := int(count.Add(1))
		var got []string
		for i, message := range req.Messages {
			if i == 0 && message.Role == "system" {
				continue
			}
			if message.Role != []string{"user", "assistant"}[len(got)%2] {
				t.Error("unexpected transcript role")
			}
			got = append(got, message.Content)
		}
		if n > len(want) || !slices.Equal(got, want[n-1]) {
			t.Errorf("unexpected transcript for turn %d", n)
		}
		sse(w, map[string]string{"role": "assistant", "content": fmt.Sprintf("回复 %d", n)}, "stop")
	})
	dir := t.TempDir()
	m := New(dir)
	if err := m.Configure("local", "mock-chat"); err != nil {
		t.Fatal(err)
	}
	for i, text := range []string{"你好", "继续", "新对话"} {
		m = New(dir)
		if i == 2 {
			if err := m.Reset(); err != nil {
				t.Fatal(err)
			}
		}
		got, err := m.Chat(t.Context(), text)
		if err != nil || got != fmt.Sprintf("回复 %d", i+1) {
			t.Fatalf("turn %d failed, err=%v", i+1, err)
		}
		assertPrivate(t, m.dir, key, strings.TrimSuffix(os.Getenv("XMESH_PI_LOCAL_BASE_URL"), "/"))
	}
	if count.Load() != 3 {
		t.Fatal("unexpected extra provider calls")
	}
}

func TestRejectedResponses(t *testing.T) {
	var calls atomic.Int32
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		t.Error("provider redirect followed")
	}))
	defer redirect.Close()
	key := mockPi(t, func(w http.ResponseWriter, r *http.Request, req chatRequest) {
		calls.Add(1)
		prompt := req.Messages[len(req.Messages)-1].Content
		switch prompt {
		case "redirect":
			http.Redirect(w, r, redirect.URL, http.StatusTemporaryRedirect)
		case "provider error":
			http.Error(w, r.Header.Get("Authorization"), http.StatusTooManyRequests)
		case "echo":
			sse(w, map[string]string{"content": r.Header.Get("Authorization")}, "stop")
		case "short":
			sse(w, map[string]string{"content": "unfinished"}, "length")
		case "oversize":
			sse(w, map[string]string{"content": strings.Repeat("x", maxReply+1)}, "stop")
		case "body limit":
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprintf(w, ":%s\n\n", strings.Repeat("x", 2<<20))
			sse(w, map[string]string{"content": "over limit"}, "stop")
		case "tool":
			delta := json.RawMessage(`{"content":"ignored","tool_calls":[{"index":0,"id":"t1","type":"function","function":{"name":"shell","arguments":"{}"}}]}`)
			sse(w, delta, "tool_calls")
		case "empty":
			sse(w, map[string]string{"content": "   "}, "stop")
		case "recovery":
			if len(req.Messages) != 2 {
				t.Error("failed prompt replayed")
			}
			sse(w, map[string]string{"content": "ok", "reasoning_content": "private thinking"}, "stop")
		default:
			t.Error("unexpected prompt")
		}
	})
	m := New(t.TempDir())
	if err := m.Configure("local", "mock-chat"); err != nil {
		t.Fatal(err)
	}
	bad := []string{"redirect", "provider error", "echo", "short", "oversize", "body limit", "tool", "empty"}
	for _, prompt := range bad {
		if text, err := m.Chat(t.Context(), prompt); text != "" || err != ErrChat {
			t.Errorf("expected a sanitized failure for %s", prompt)
		}
		assertPrivate(t, m.dir, key, prompt)
	}
	if text, err := m.Chat(t.Context(), "recovery"); text != "ok" || err != nil {
		t.Fatalf("recovery: %v", err)
	}
	assertPrivate(t, m.dir, key, "private thinking")
	if int(calls.Load()) != len(bad)+1 {
		t.Fatal("unexpected SDK retry or tool follow-up")
	}
}

func TestLocalEndpointChange(t *testing.T) {
	m := New(t.TempDir())
	if err := m.Configure("local", "mock-chat"); err != nil {
		t.Fatal(err)
	}
	for _, prompt := range []string{"first", "second"} {
		mockPi(t, func(w http.ResponseWriter, _ *http.Request, req chatRequest) {
			if len(req.Messages) != 2 || req.Messages[1].Content != prompt {
				t.Error("history crossed endpoint boundary")
			}
			sse(w, map[string]string{"content": "ok"}, "stop")
		})
		if _, err := m.Chat(t.Context(), prompt); err != nil {
			t.Fatal(err)
		}
	}
	assertPrivate(t, m.dir, "first")
}

// Exercise each SDK adapter on loopback. Only this in-package test supplies a
// fixture URL directly to the private worker pipe, bypassing the cloud table.
func TestProviderAdapters(t *testing.T) {
	requireWorker(t)
	for id, base := range providers {
		if base == "" {
			continue
		}
		t.Run(id, func(t *testing.T) {
			key := rand.Text()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var input chatRequest
				if json.NewDecoder(r.Body).Decode(&input) != nil || len(input.Tools) != 0 || !input.Stream || input.Model != "mock-chat" {
					t.Error("unexpected provider payload")
				}
				if id == "anthropic" {
					if r.URL.Path != "/v1/messages" || r.Header.Get("X-Api-Key") != key {
						t.Error("unexpected Anthropic endpoint or key")
					}
					w.Header().Set("Content-Type", "text/event-stream")
					io.WriteString(w, anthropicReply)
					return
				}
				if r.URL.Path != "/chat/completions" || r.Header.Get("Authorization") != "Bearer "+key {
					t.Error("unexpected completions endpoint or key")
				}
				sse(w, map[string]string{"content": "ok"}, "stop")
			}))
			defer server.Close()
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			m := New(t.TempDir())
			if err := m.checkDir(true); err != nil {
				t.Fatal(err)
			}
			got, err := m.run(ctx, request{Provider: id, Model: "mock-chat", BaseURL: server.URL, APIKey: key, Text: "hello"})
			if err != nil || got != "ok" {
				t.Fatalf("adapter failed: %v", err)
			}
		})
	}
}

const anthropicReply = `event: message_start
data: {"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":"mock-chat","content":[],"usage":{"input_tokens":1,"output_tokens":0}}}

event: content_block_start
data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}

event: content_block_delta
data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"ok"}}

event: content_block_stop
data: {"type":"content_block_stop","index":0}

event: message_delta
data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":1}}

event: message_stop
data: {"type":"message_stop"}

`

func assertPrivate(t *testing.T, dir string, forbidden ...string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 2 {
		t.Fatal("unexpected private files after worker exit")
	}
	for _, entry := range entries {
		info, err := entry.Info()
		if err != nil || !regular(info) {
			t.Fatal("state is not a private file")
		}
		raw, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		for _, text := range forbidden {
			if strings.Contains(string(raw), text) {
				t.Fatal("unexpected sensitive or uncommitted content in state")
			}
		}
	}
}

func TestWorkerCancellation(t *testing.T) {
	started := make(chan struct{}, 1)
	closed := make(chan struct{}, 1)
	mockPi(t, func(w http.ResponseWriter, r *http.Request, req chatRequest) {
		started <- struct{}{}
		select {
		case <-r.Context().Done():
			closed <- struct{}{}
		case <-time.After(5 * time.Second):
			t.Error("provider request outlived cancellation")
		}
	})
	m := New(t.TempDir())
	if err := m.Configure("openai-compatible", "mock-chat"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { _, err := m.Chat(ctx, "cancel me"); done <- err }()
	select {
	case <-started:
		cancel()
	case err := <-done:
		t.Fatalf("worker exited before request: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("worker did not start")
	}
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("worker cancellation: %v", err)
	}
	select {
	case <-closed:
	case <-time.After(3 * time.Second):
		t.Fatal("provider connection stayed open")
	}
	assertPrivate(t, m.dir, "cancel me")
}
