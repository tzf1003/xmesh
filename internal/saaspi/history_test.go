package saaspi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tzf1003/xmesh/internal/saaswire"
)

func TestThreadLifecycle(t *testing.T) {
	requireWorker(t)
	var count atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req chatRequest
		if json.NewDecoder(r.Body).Decode(&req) != nil || r.Header.Get("Authorization") != "" || r.Header.Get("x-api-key") != "" {
			t.Error("anonymous request")
			w.WriteHeader(400)
			return
		}
		n := count.Add(1)
		want := 2
		if n == 3 || n == 4 {
			want = 4
		}
		if len(req.Messages) != want {
			t.Errorf("request %d has %d messages, want %d", n, len(req.Messages), want)
		}
		if n == 4 && req.Messages[len(req.Messages)-1].Content != "continue" {
			t.Error("regeneration changed question")
		}
		sse(w, map[string]string{"content": fmt.Sprintf("answer-%d", n)}, "stop")
	}))
	defer server.Close()
	dir := t.TempDir()
	m := New(dir)
	p := fixture(server.URL + "/v1")
	p.Secret = ""
	p.DefaultModel = ""
	deployProfile(t, m, p)
	probe := call(t, m, "pi.test", saaswire.PiTest{ProfileID: p.ID})
	if probe["ok"] != true || probe["model"] != "first" || probe["latency_ms"] == nil || call(t, m, "pi.sessions", struct{}{})["total"] != 0 {
		t.Fatal("probe history or default")
	}
	send := func(q saaswire.PiSend) summary { t.Helper(); return call(t, m, "pi.send", q)["session"].(summary) }
	q := saaswire.PiSend{ProfileID: p.ID, Text: "sensitive question"}
	first := send(q)
	q.SessionID = first.ID
	q.Text = "continue"
	m = New(dir)
	if next := send(q); next.ID != first.ID || next.Turns != 2 {
		t.Fatal("resume")
	}
	q.Regenerate = true
	q.Text = ""
	if next := send(q); next.ID != first.ID || next.Turns != 2 {
		t.Fatal("regenerate")
	}
	q.Model = "second"
	rejected(t, m, "pi.send", q, "invalid_request")
	q.Text = "new"
	q.Regenerate = false
	branch := send(q)
	if branch.ParentID != first.ID || branch.ID == first.ID || branch.Turns != 1 {
		t.Fatal("model branch")
	}
	q.Model = "first"
	p.ID = "another"
	q.ProfileID = p.ID
	deployProfile(t, m, p)
	if s := send(q); s.ParentID != first.ID || s.Turns != 1 {
		t.Fatal("profile branch")
	}
	p.ID = first.ProfileID
	p.Revision++
	p.BaseURL = server.URL + "/changed"
	q.ProfileID = p.ID
	deployProfile(t, m, p)
	if s := send(q); s.ParentID != first.ID || s.Turns != 1 {
		t.Fatal("gateway branch")
	}
	call(t, m, "pi.rename", saaswire.PiRename{SessionID: first.ID, Title: "项目"})
	page := call(t, m, "pi.sessions", saaswire.PiSessions{Limit: 2})
	if page["next_offset"] != 2 || page["total"] != 4 {
		t.Fatal("paging")
	}
	if page = call(t, m, "pi.sessions", saaswire.PiSessions{Offset: 2, Limit: 2}); len(page["sessions"].([]sessionView)) != 2 || page["next_offset"] != nil {
		t.Fatal("last page")
	}
	page = call(t, m, "pi.sessions", saaswire.PiSessions{Query: "ANSWER-4"})
	if page["total"] != 1 || page["sessions"].([]sessionView)[0].Title != "项目" {
		t.Fatal("full text search")
	}
	h := saaswire.PiHistory{SessionID: first.ID, Limit: 2}
	page = call(t, m, "pi.history", h)
	if page["next_before"] != 2 || page["messages"].([]message)[1].Text != "answer-4" {
		t.Fatal("latest history")
	}
	h.Before = 2
	page = call(t, m, "pi.history", h)
	if page["next_before"] != 0 || page["messages"].([]message)[0].Text != "sensitive question" {
		t.Fatal("earlier history")
	}
	call(t, m, "pi.delete", saaswire.PiSession{SessionID: first.ID})
	rejected(t, m, "pi.history", h, "invalid_request")
	if call(t, m, "pi.sessions", struct{}{})["total"] != 3 {
		t.Fatal("branch deleted")
	}
}

func TestMigrationAndContext(t *testing.T) {
	dir := t.TempDir()
	m := New(dir)
	if err := m.update(t.Context(), func(s *session) error {
		*s = session{Provider: "local", Model: "mock-chat", Destination: strings.Repeat("a", 64), History: []turn{{User: "旧问题", Assistant: "旧回复"}}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	sessions := call(t, m, "pi.sessions", struct{}{})["sessions"].([]sessionView)
	if len(sessions) != 1 || sessions[0].ID != "legacy" || sessions[0].Model != "mock-chat" {
		t.Fatal("migration")
	}
	if h := call(t, m, "pi.history", saaswire.PiHistory{SessionID: "legacy"}); h["messages"].([]message)[1].Text != "旧回复" {
		t.Fatal("missing legacy answer")
	}
	call(t, m, "pi.delete", saaswire.PiSession{SessionID: "legacy"})
	m = New(dir)
	if call(t, m, "pi.sessions", struct{}{})["total"] != 0 {
		t.Fatal("reimported deleted history")
	}
	if provider, model := m.Model(); provider != "local" || model != "mock-chat" {
		t.Fatal("v1 selection")
	}
	p := fixture("https://gateway.example/v1")
	p.ContextWindow = 2048 + 128 + 65
	deployProfile(t, m, p)
	s := thread{summary: summary{ID: "history", Title: "long", ProfileID: p.ID, Model: p.DefaultModel, UpdatedAt: time.Now().UTC()}, Destination: destination(p)}
	for i := 0; i < 40; i++ {
		s.History = append(s.History, turn{User: fmt.Sprintf("user%02d", i), Assistant: "answer"})
	}
	if err := m.saveThread(t.Context(), s); err != nil {
		t.Fatal(err)
	}
	task, err := m.prepare(t.Context(), saaswire.PiSend{ProfileID: p.ID, SessionID: s.ID, Text: "next"}, false)
	if err != nil || len(task.request.History) != 2 || task.request.History[0].User != "user38" {
		t.Fatal("context budget")
	}
	if h := call(t, New(dir), "pi.history", saaswire.PiHistory{SessionID: s.ID, Limit: 256}); h["total"] != 80 || len(h["messages"].([]message)) != 80 {
		t.Fatal("trimmed stored history")
	}
}

func TestStopAndRevoke(t *testing.T) {
	requireWorker(t)
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"id\":\"chatcmpl-1\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"partial\"}}]}\n\n")
		w.(http.Flusher).Flush()
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	defer server.Close()
	defer close(release)
	m := New(t.TempDir())
	p := fixture(server.URL + "/v1")
	deployProfile(t, m, p)
	for _, action := range []string{"pi.stop", "context", "pi.remove"} {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		in := saaswire.PiSend{ProfileID: p.ID, Text: "run"}
		cmd := command(t, "pi.send", in)
		ready := make(chan struct{}, 1)
		done := make(chan string, 1)
		go func() {
			_, code := m.Manage(ctx, cmd, func(s string) {
				if s == "partial" {
					ready <- struct{}{}
				}
			})
			done <- code
		}()
		select {
		case <-ready:
		case code := <-done:
			t.Fatalf("premature end %s", code)
		case <-time.After(8 * time.Second):
			t.Fatal("no live delta")
		}
		rejected(t, m, "pi.send", in, "agent_busy")
		switch action {
		case "pi.stop":
			if call(t, m, action, saaswire.PiStop{RequestID: cmd.ID})["stopped"] != true {
				t.Fatal("stop")
			}
		case "context":
			cancel()
		case "pi.remove":
			call(t, m, action, saaswire.PiRemove{ProfileID: p.ID, Revision: p.Revision})
		}
		select {
		case code := <-done:
			if code == "" {
				t.Fatal("cancelled worker succeeded")
			}
		case <-time.After(3 * time.Second):
			t.Fatal("worker still active")
		}
		if call(t, m, "pi.sessions", struct{}{})["total"] != 0 {
			t.Fatal("partial turn committed")
		}
	}
}

func TestSplitCredentialEcho(t *testing.T) {
	var out strings.Builder
	_, err := readFrames(strings.NewReader("{\"delta\":\"safe prefix-\"}\n{\"delta\":\"suffix\"}\n"), "prefix-suffix", func(s string) { out.WriteString(s) })
	if err == nil || out.String() != "safe " {
		t.Fatal("split echo")
	}
}

func TestParallelTurnsAndTimeout(t *testing.T) {
	requireWorker(t)
	started := make(chan struct{}, 4)
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req chatRequest
		if json.NewDecoder(r.Body).Decode(&req) != nil {
			t.Error("request")
			return
		}
		if req.Messages[len(req.Messages)-1].Content != "initial" {
			started <- struct{}{}
			select {
			case <-r.Context().Done():
				return
			case <-release:
			}
		}
		sse(w, map[string]string{"content": "complete"}, "stop")
	}))
	defer server.Close()
	defer close(release)
	m := New(t.TempDir())
	p := fixture(server.URL)
	p.Concurrency = 2
	deployProfile(t, m, p)
	q := saaswire.PiSend{ProfileID: p.ID, Text: "initial"}
	id := call(t, m, "pi.send", q)["session_id"].(string)
	q.SessionID = id
	q.Text = "slow"
	done := make(chan string, 2)
	start := func() string {
		cmd := command(t, "pi.send", q)
		go func() { _, code := m.Manage(t.Context(), cmd, nil); done <- code }()
		select {
		case <-started:
		case code := <-done:
			t.Fatalf("unexpected early completion %s", code)
		case <-time.After(5 * time.Second):
			t.Fatal("request did not reach gateway")
		}
		return cmd.ID
	}
	first := start()
	rejected(t, m, "pi.send", q, "agent_busy")
	q.SessionID = ""
	second := start()
	rejected(t, m, "pi.send", q, "agent_busy")
	for _, id := range []string{first, second} {
		if call(t, m, "pi.stop", saaswire.PiStop{RequestID: id})["stopped"] != true {
			t.Fatal("missing flight")
		}
		if code := <-done; code != "pi_cancelled" {
			t.Fatal(code)
		}
	}
	p.Revision++
	p.TimeoutSeconds = 1
	deployProfile(t, m, p)
	begin := time.Now()
	start()
	select {
	case code := <-done:
		if code != "agent_unavailable" || time.Since(begin) < 900*time.Millisecond {
			t.Fatalf("profile deadline %s", code)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("deadline ignored")
	}
	if call(t, m, "pi.history", saaswire.PiHistory{SessionID: id})["total"] != 2 || call(t, m, "pi.sessions", struct{}{})["total"] != 1 {
		t.Fatal("unexpected history")
	}
}
