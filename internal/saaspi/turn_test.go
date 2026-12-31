package saaspi

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/tzf1003/xmesh/internal/saaswire"
)

type watched struct {
	state, code, text string
	tools             []string
	events            []saaswire.PiEvent
	seq               int
	kept              bool
}

func watch(t *testing.T, m *Manager, id string, after int) watched {
	t.Helper()
	var got watched
	_, code := m.Watch(t.Context(), command(t, "pi.watch", saaswire.PiWatch{TurnID: id, After: after}), func(ev saaswire.PiEvent) {
		got.events, got.seq = append(got.events, ev), ev.Seq
		got.text += ev.Text
		if ev.Tool != nil {
			got.tools = append(got.tools, ev.Tool.State)
		}
		if ev.End != nil {
			got.state, got.code, got.kept = ev.End.State, ev.End.Error, ev.End.Kept
		}
	})
	if code != "" {
		t.Fatal("watch", code)
	}
	return got
}

func startTurn(t *testing.T, m *Manager, in saaswire.PiSend, device *DeviceTools) (string, string) {
	t.Helper()
	cmd := command(t, "pi.start", in)
	out, code := m.ManageWithTools(t.Context(), cmd, nil, device)
	if code != "" {
		t.Fatal("start", code)
	}
	if out.(map[string]any)["turn_id"] != cmd.ID {
		t.Fatal("turn id")
	}
	return cmd.ID, out.(map[string]any)["session"].(summary).ID
}

func lastMessage(t *testing.T, m *Manager, session string) message {
	t.Helper()
	list := call(t, m, "pi.history", saaswire.PiHistory{SessionID: session})["messages"].([]message)
	last := list[len(list)-1]
	// A recorded turn sends its words once, in the blocks.
	for _, b := range last.Blocks {
		last.Text += b.Text
	}
	return last
}

func chunk(w http.ResponseWriter, text string) {
	raw, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"index": 0, "delta": map[string]string{"content": text}}}})
	io.WriteString(w, "data: "+string(raw)+"\n\n")
	w.(http.Flusher).Flush()
}

func turnProfile(t *testing.T, m *Manager, handler http.HandlerFunc) saaswire.PiProfile {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	p := fixture(server.URL + "/v1")
	deployProfile(t, m, p)
	return p
}

// A turn streams before the model finishes, a watcher can leave and resume,
// and stopping keeps what was written.
func TestTurnResumesAndStops(t *testing.T) {
	requireWorker(t)
	m := New(t.TempDir())
	defer m.Close()
	release := make(chan struct{})
	p := turnProfile(t, m, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		chunk(w, "first ")
		select {
		case <-release:
		case <-r.Context().Done():
			return
		}
		chunk(w, "second")
		io.WriteString(w, "data: {\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
	})
	id, session := startTurn(t, m, saaswire.PiSend{ProfileID: p.ID, Text: "hello"}, nil)

	// The first words are readable while the provider is still writing.
	ctx, leave := context.WithCancel(t.Context())
	var seen saaswire.PiEvent
	m.Watch(ctx, command(t, "pi.watch", saaswire.PiWatch{TurnID: id}), func(ev saaswire.PiEvent) {
		seen = ev
		leave()
	})
	if seen.Text != "first " {
		t.Fatalf("first frame %+v", seen)
	}
	history := call(t, m, "pi.history", saaswire.PiHistory{SessionID: session})
	if history["turn"].(result)["user"] != "hello" || len(history["messages"].([]message)) != 0 {
		t.Fatal("running turn missing from a new session", history)
	}
	list := call(t, m, "pi.sessions", struct{}{})["sessions"].([]sessionView)
	if len(list) != 1 || list[0].TurnID != id || list[0].State != saaswire.PiTurnRunning || !m.Busy() {
		t.Fatal("running turn not listed", list)
	}
	rejected(t, m, "pi.delete", saaswire.PiSession{SessionID: session}, "agent_busy")

	release <- struct{}{}
	rest := watch(t, m, id, seen.Seq)
	if rest.text != "second" || rest.state != saaswire.PiTurnOK {
		t.Fatalf("resume %+v", rest)
	}
	if last := lastMessage(t, m, session); last.Text != "first second" || last.State != saaswire.PiTurnOK {
		t.Fatalf("saved %+v", last)
	}
	// Older Agents strictly decode thread files, so turn records stay out of them.
	if _, err := os.Stat(filepath.Join(m.dir, threadFile(session))); !os.IsNotExist(err) {
		t.Fatal("turn record visible to an older agent")
	}

	id, _ = startTurn(t, m, saaswire.PiSend{ProfileID: p.ID, SessionID: session, Model: "first", Text: "again"}, nil)
	ctx, leave = context.WithCancel(t.Context())
	m.Watch(ctx, command(t, "pi.watch", saaswire.PiWatch{TurnID: id}), func(saaswire.PiEvent) { leave() })
	// A model switch shows before the turn is saved.
	list = call(t, m, "pi.sessions", struct{}{})["sessions"].([]sessionView)
	if shown := call(t, m, "pi.history", saaswire.PiHistory{SessionID: session})["session"].(summary); list[0].Model != "first" || shown.Model != "first" {
		t.Fatal("running model", list[0].Model, shown.Model)
	}
	if call(t, m, "pi.stop", saaswire.PiStop{RequestID: id})["stopped"] != true {
		t.Fatal("stop")
	}
	if got := watch(t, m, id, 0); got.state != saaswire.PiTurnStopped || got.text != "first " {
		t.Fatalf("stopped %+v", got)
	}
	if last := lastMessage(t, m, session); last.Text != "first " || last.State != saaswire.PiTurnStopped {
		t.Fatalf("partial lost %+v", last)
	}
}

func TestTurnKeepsFailuresApart(t *testing.T) {
	requireWorker(t)
	m := New(t.TempDir())
	defer m.Close()
	status := 401
	p := turnProfile(t, m, func(w http.ResponseWriter, r *http.Request) {
		if status == 0 {
			// Two words, then the connection drops.
			w.Header().Set("Content-Type", "text/event-stream")
			chunk(w, "Th")
			panic(http.ErrAbortHandler)
		}
		if status != 200 {
			w.WriteHeader(status)
			io.WriteString(w, `{"error":{"message":"provider detail"}}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		chunk(w, "cut off")
		io.WriteString(w, "data: {\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"length\"}]}\n\ndata: [DONE]\n\n")
	})
	session := ""
	for code, want := range map[int]string{401: "pi_auth", 429: "pi_rate_limited", 404: "pi_model_missing", 400: "pi_request_rejected", 500: "pi_provider_unavailable"} {
		status = code
		id, s := startTurn(t, m, saaswire.PiSend{ProfileID: p.ID, SessionID: session, Text: "hello"}, nil)
		session = s
		got := watch(t, m, id, 0)
		if got.state != saaswire.PiTurnFailed || got.code != want || got.text != "" {
			t.Fatalf("status %d: %+v", code, got)
		}
		if last := lastMessage(t, m, session); last.Error != want || last.State != saaswire.PiTurnFailed {
			t.Fatalf("failure not recorded %+v", last)
		}
		rejected(t, m, "pi.test", saaswire.PiTest{ProfileID: p.ID}, want)
	}
	// An answer cut off by the output limit is kept, and redoing it replaces it.
	status = 200
	id, _ := startTurn(t, m, saaswire.PiSend{ProfileID: p.ID, SessionID: session, Regenerate: true}, nil)
	if got := watch(t, m, id, 0); got.state != saaswire.PiTurnLength || got.text != "cut off" {
		t.Fatalf("length %+v", got)
	}
	if history := call(t, m, "pi.history", saaswire.PiHistory{SessionID: session}); history["total"] != 10 || lastMessage(t, m, session).State != saaswire.PiTurnLength {
		t.Fatal("redo appended instead of replacing", history["total"])
	}
	// A redo that fails keeps the answer, whether or not it wrote anything.
	for _, status = range []int{500, 0} {
		id, _ = startTurn(t, m, saaswire.PiSend{ProfileID: p.ID, SessionID: session, Regenerate: true}, nil)
		if got := watch(t, m, id, 0); got.state != saaswire.PiTurnFailed || !got.kept {
			t.Fatalf("redo %d: %+v", status, got)
		}
		if last := lastMessage(t, m, session); last.Text != "cut off" || last.State != saaswire.PiTurnLength {
			t.Fatal("answer replaced by a failure", last)
		}
	}
}

// One large delta is split, so no escaped frame outgrows a management message.
func TestTurnSplitsLargeReplies(t *testing.T) {
	requireWorker(t)
	m := New(t.TempDir())
	defer m.Close()
	reply := strings.Repeat("<a>&", 18000) + strings.Repeat("长", 2000)
	p := turnProfile(t, m, func(w http.ResponseWriter, r *http.Request) {
		sse(w, map[string]string{"content": reply}, "stop")
	})
	id, _ := startTurn(t, m, saaswire.PiSend{ProfileID: p.ID, Text: "markup"}, nil)
	got := watch(t, m, id, 0)
	if got.state != saaswire.PiTurnOK || got.text != reply {
		t.Fatal("reply", got.state, len(got.text))
	}
	for _, ev := range got.events {
		if raw, _ := json.Marshal(saaswire.Reply{PiEvent: &ev}); len(ev.Text) > maxFrameText || len(raw) > saaswire.MaxMessage-4<<10 {
			t.Fatal("oversized frame", len(ev.Text), len(raw))
		}
	}
	// Past the output limit, what fits is kept.
	reply = strings.Repeat("长", maxTurnText/3+100)
	id, _ = startTurn(t, m, saaswire.PiSend{ProfileID: p.ID, Text: "longer"}, nil)
	if got = watch(t, m, id, 0); got.state != saaswire.PiTurnLength || len(got.text) <= maxTurnText-utf8.UTFMax || !strings.HasPrefix(reply, got.text) {
		t.Fatal("cut reply", got.state, len(got.text))
	}
}

// A long reply full of markup reads back whole, with what it ran.
func TestTurnHistoryKeepsLongReplies(t *testing.T) {
	requireWorker(t)
	m := New(t.TempDir())
	defer m.Close()
	row := "      <li class=\"item\"><a href=\"/items/1\">Item number one</a></li>\n"
	reply := strings.Repeat(row, 80_000/len(row))
	p := turnProfile(t, m, func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		if strings.Contains(string(raw), "tool_call_id") {
			sse(w, map[string]string{"content": reply}, "stop")
			return
		}
		sse(w, json.RawMessage(`{"tool_calls":[{"id":"call_1","index":0,"type":"function","function":{"name":"sys_info","arguments":"{}"}}]}`), "tool_calls")
	})
	device := &DeviceTools{Platform: "linux", Specs: []ToolSpec{{"sys_info", "System info", json.RawMessage(`{"type":"object","properties":{}}`)}},
		Call: func(context.Context, string, json.RawMessage) (any, bool) {
			return map[string]string{"hostname": "box"}, false
		},
		Notify: func(saaswire.PiToolEvent) {},
	}
	id, session := startTurn(t, m, saaswire.PiSend{ProfileID: p.ID, ProfileRevision: p.Revision, Text: "page", DeviceMode: "full", ModeRevision: strings.Repeat("a", 32), Tools: []string{"sys_info"}}, device)
	watch(t, m, id, 0)
	history := call(t, m, "pi.history", saaswire.PiHistory{SessionID: session})
	last := lastMessage(t, m, session)
	if last.Truncated || last.Text != reply || len(last.Blocks) != 2 || !strings.Contains(last.Blocks[0].Output, "box") {
		t.Fatal("long reply", last.Truncated, len(last.Text), len(reply), len(last.Blocks))
	}
	if raw, err := saaswire.Marshal(history); err != nil || len(raw) > saaswire.MaxMessage-4<<10 {
		t.Fatal("history does not fit", len(raw), err)
	}
	// What can never fit keeps its tool records and says that it was cut.
	cut, size := message{Role: "assistant", Blocks: []block{{Type: "tool", Call: 1, Name: "sys_info", State: "done", Output: "box"},
		{Type: "text", Text: strings.Repeat("\x1b", maxTurnText)}}}.fit(historyBudget - 1)
	if !cut.Truncated || size >= historyBudget || len(cut.Blocks) != 2 || cut.Blocks[0].Name != "sys_info" || cut.Blocks[1].Text == "" {
		t.Fatal("oversized message", cut.Truncated, size, len(cut.Blocks))
	}
	many := message{Role: "assistant", Blocks: slices.Repeat([]block{{Type: "tool", Name: "sys_info", State: "done"}}, 9000)}
	many.Calls = turn{Blocks: many.Blocks}.calls()
	if cut, size = many.fit(historyBudget - 1); size >= historyBudget || len(cut.Blocks) == 0 {
		t.Fatal("tool records alone", size, len(cut.Blocks))
	}
}

// History is measured as it is sent: markup never makes a conversation
// unreadable, however many long replies share a page.
func TestTurnHistoryPagesMarkup(t *testing.T) {
	requireWorker(t)
	m := New(t.TempDir())
	defer m.Close()
	var reply string
	p := turnProfile(t, m, func(w http.ResponseWriter, r *http.Request) {
		sse(w, map[string]string{"content": reply}, "stop")
	})
	row := "      <li class=\"item\"><a href=\"/items/1\">Item number one</a></li>\n"
	for name, c := range map[string]struct {
		reply string
		turns int
	}{
		"all markup":     {strings.Repeat("<a>&", 18000), 1},
		"page of markup": {strings.Repeat(row, 60_000/len(row)), 6},
	} {
		reply = c.reply
		session := ""
		for range c.turns {
			var id string
			id, session = startTurn(t, m, saaswire.PiSend{ProfileID: p.ID, SessionID: session, Text: "page"}, nil)
			watch(t, m, id, 0)
		}
		read, before := 0, 0
		for pages := 0; pages == 0 || before > 0; pages++ {
			page := call(t, m, "pi.history", saaswire.PiHistory{SessionID: session, Before: before})
			messages := page["messages"].([]message)
			if len(messages) == 0 || pages > 2*c.turns {
				t.Fatal(name, "paging stuck at", before)
			}
			for _, v := range messages {
				if v.Role != "assistant" {
					continue
				}
				if v.Truncated || len(v.Blocks) != 1 || v.Blocks[0].Text != reply {
					t.Fatal(name, "reply cut", v.Truncated, len(v.Blocks))
				}
			}
			read += len(messages)
			before = page["next_before"].(int)
			raw, err := saaswire.Marshal(page)
			if err != nil || len(raw) > saaswire.MaxMessage-512 {
				t.Fatal(name, "page does not fit", len(raw), err)
			}
		}
		if read != 2*c.turns {
			t.Fatal(name, "messages", read)
		}
	}
}

// A confirmed turn waits for a free slot before it asks the model again.
func TestTurnQueuesAfterApproval(t *testing.T) {
	requireWorker(t)
	m := New(t.TempDir())
	defer m.Close()
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		switch {
		case strings.Contains(string(raw), "tool_call_id"):
			sse(w, map[string]string{"content": "after"}, "stop")
		case strings.Contains(string(raw), "hold"):
			select {
			case <-release:
			case <-r.Context().Done():
				return
			}
			sse(w, map[string]string{"content": "held"}, "stop")
		default:
			sse(w, json.RawMessage(`{"tool_calls":[{"id":"call_1","index":0,"type":"function","function":{"name":"sys_info","arguments":"{}"}}]}`), "tool_calls")
		}
	}))
	defer server.Close()
	p := fixture(server.URL + "/v1")
	p.Concurrency = 1
	deployProfile(t, m, p)
	var executed atomic.Int32
	device := &DeviceTools{Platform: "linux", Specs: []ToolSpec{{"sys_info", "System info", json.RawMessage(`{"type":"object","properties":{}}`)}},
		Call: func(context.Context, string, json.RawMessage) (any, bool) {
			executed.Add(1)
			return map[string]string{"hostname": "box"}, false
		},
		Notify: func(saaswire.PiToolEvent) {},
	}
	first, _ := startTurn(t, m, saaswire.PiSend{ProfileID: p.ID, ProfileRevision: p.Revision, Text: "query", DeviceMode: "ask", Tools: []string{"sys_info"}}, device)
	ctx, leave := context.WithCancel(t.Context())
	callID := ""
	m.Watch(ctx, command(t, "pi.watch", saaswire.PiWatch{TurnID: first}), func(ev saaswire.PiEvent) {
		if ev.Tool != nil && ev.Tool.State == "approval" {
			callID = ev.Tool.CallID
			leave()
		}
	})
	second, _ := startTurn(t, m, saaswire.PiSend{ProfileID: p.ID, Text: "hold"}, nil)
	allow := true
	call(t, m, "pi.approve", saaswire.PiApproval{RequestID: first, CallID: callID, Allow: &allow})
	time.Sleep(time.Second)
	if executed.Load() != 0 {
		t.Fatal("resumed past the concurrency limit")
	}
	close(release)
	if got := watch(t, m, first, 0); got.state != saaswire.PiTurnOK || executed.Load() != 1 {
		t.Fatalf("queued turn %+v", got)
	}
	watch(t, m, second, 0)
}

func TestTurnConfirmsAndAdmits(t *testing.T) {
	requireWorker(t)
	m := New(t.TempDir())
	defer m.Close()
	p := turnProfile(t, m, func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		if strings.Contains(string(raw), "tool_call_id") {
			sse(w, map[string]string{"content": "after"}, "stop")
			return
		}
		sse(w, json.RawMessage(`{"content":"before","tool_calls":[{"id":"call_1","index":0,"type":"function","function":{"name":"sys_info","arguments":"{}"}}]}`), "tool_calls")
	})
	var admitted, executed, reported int
	var refuse error
	device := &DeviceTools{Platform: "linux", Specs: []ToolSpec{{"sys_info", "System info", json.RawMessage(`{"type":"object","properties":{}}`)}},
		Call: func(context.Context, string, json.RawMessage) (any, bool) {
			executed++
			return map[string]string{"hostname": "box"}, false
		},
		Notify: func(saaswire.PiToolEvent) {},
		Admit: func(context.Context, string, int) (func(bool, int), error) {
			admitted++
			return func(bool, int) { reported++ }, refuse
		},
	}
	in := saaswire.PiSend{ProfileID: p.ID, ProfileRevision: p.Revision, Text: "query", DeviceMode: "ask", Tools: []string{"sys_info"}}
	pending := func(id string) (callID string) {
		ctx, leave := context.WithCancel(t.Context())
		m.Watch(ctx, command(t, "pi.watch", saaswire.PiWatch{TurnID: id}), func(ev saaswire.PiEvent) {
			if ev.Tool != nil && ev.Tool.State == "approval" {
				callID = ev.Tool.CallID
				leave()
			}
		})
		return callID
	}
	decide := func(id string, allow bool) watched {
		call_ := pending(id)
		if list := call(t, m, "pi.sessions", struct{}{})["sessions"].([]sessionView); list[0].State != saaswire.PiTurnApproval && list[1%len(list)].State != saaswire.PiTurnApproval {
			t.Fatal("waiting turn not marked", list)
		}
		call(t, m, "pi.approve", saaswire.PiApproval{RequestID: id, CallID: call_, Allow: &allow})
		return watch(t, m, id, 0)
	}
	id, session := startTurn(t, m, in, device)
	got := decide(id, true)
	if got.state != saaswire.PiTurnOK || got.text != "beforeafter" || admitted != 1 || executed != 1 || reported != 1 || strings.Join(got.tools, ",") != "approval,running,done" {
		t.Fatalf("approved %+v admitted=%d executed=%d reported=%d", got, admitted, executed, reported)
	}
	// Reloading shows the same order as the live stream.
	blocks := lastMessage(t, m, session).Blocks
	if len(blocks) != 3 || blocks[0].Text != "before" || blocks[1].Name != "sys_info" || blocks[1].State != "done" || !strings.Contains(blocks[1].Output, "box") || blocks[2].Text != "after" {
		t.Fatalf("blocks %+v", blocks)
	}
	// A redo leaves what was already run on record: a failed one adds its own
	// operations to the good answer, a good one carries the earlier ones over.
	redo := in
	redo.Text, redo.Regenerate, redo.SessionID = "", true, session
	refuse = Refused("pi_mode_changed")
	id, _ = startTurn(t, m, redo, device)
	if got = decide(id, true); got.state != saaswire.PiTurnFailed || !got.kept {
		t.Fatalf("failed redo %+v", got)
	}
	ran := func() (calls []int, text string) {
		for _, b := range lastMessage(t, m, session).Blocks {
			if b.Type == "tool" {
				calls = append(calls, b.Call)
			}
			text += b.Text
		}
		return calls, text
	}
	if calls, text := ran(); !slices.Equal(calls, []int{1, 2}) || text != "beforeafter" || lastMessage(t, m, session).State != saaswire.PiTurnOK {
		t.Fatal("after a failed redo", calls, text)
	}
	refuse = nil
	id, _ = startTurn(t, m, redo, device)
	if got = decide(id, true); got.state != saaswire.PiTurnOK || got.kept {
		t.Fatalf("redo %+v", got)
	}
	if calls, text := ran(); !slices.Equal(calls, []int{1, 2, 3}) || text != "beforeafter" {
		t.Fatal("after a redo", calls, text)
	}
	admitted, executed, reported = 1, 1, 1
	id, _ = startTurn(t, m, in, device)
	if got = decide(id, false); got.state != saaswire.PiTurnOK || executed != 1 || admitted != 1 || strings.Join(got.tools, ",") != "approval,denied" {
		t.Fatalf("declined %+v", got)
	}
	refuse = Refused("pi_mode_changed")
	id, _ = startTurn(t, m, in, device)
	if got = decide(id, true); got.state != saaswire.PiTurnFailed || got.code != "pi_mode_changed" || executed != 1 || got.text != "before" {
		t.Fatalf("refused %+v", got)
	}
	// Unanswered confirmations do not use up the profile's concurrent turns.
	for range liveConcurrency + 1 {
		id, _ = startTurn(t, m, in, device)
		pending(id)
	}
}

// Text drafted by a process that died is kept as an interrupted turn.
func TestTurnRecoversDraft(t *testing.T) {
	m := New(t.TempDir())
	call(t, m, "pi.sessions", struct{}{})
	d := draft{
		Session: thread{summary: summary{ID: "lost", Title: "lost", ProfileID: "gateway", Model: "second"}, Destination: strings.Repeat("a", 64)},
		Turn:    turn{User: "question", Assistant: "half", State: saaswire.PiTurnInterrupted},
	}
	id := strings.Repeat("1", 32)
	if err := m.save(t.Context(), draftFile(id), d, maxThread); err != nil {
		t.Fatal(err)
	}
	// While another process holds the turns, its drafts are left alone.
	other := New(filepath.Dir(m.dir))
	if err := other.holdTurns(t.Context()); err != nil {
		t.Fatal(err)
	}
	if call(t, m, "pi.sessions", struct{}{})["total"] != 0 {
		t.Fatal("a running process still owns its draft")
	}
	other.releaseTurns()
	if last := lastMessage(t, m, "lost"); last.Text != "half" || last.State != saaswire.PiTurnInterrupted {
		t.Fatalf("recovered %+v", last)
	}
	if _, err := os.Stat(filepath.Join(m.dir, draftFile(id))); !os.IsNotExist(err) {
		t.Fatal("draft kept")
	}
}

// A tool call cut off by the output limit ends the turn after one request and
// never runs.
func TestTurnStopsAtTruncatedToolCall(t *testing.T) {
	requireWorker(t)
	const call = `{"type":"function_call","id":"fc_1","call_id":"call_1","name":"sys_info","arguments":"{}","status":"incomplete"}`
	streamed := map[string]string{
		saaswire.PiCompletions: "data: {\"choices\":[{\"index\":0,\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"call_1\",\"type\":\"function\",\"function\":{\"name\":\"sys_info\",\"arguments\":\"{\\\"a\"}}]},\"finish_reason\":\"length\"}]}\n\ndata: [DONE]\n\n",
		saaswire.PiResponses:   "data: {\"type\":\"response.output_item.done\",\"output_index\":0,\"item\":" + call + "}\n\ndata: {\"type\":\"response.incomplete\",\"response\":{\"id\":\"r\",\"status\":\"incomplete\",\"incomplete_details\":{\"reason\":\"max_output_tokens\"},\"output\":[" + call + "]}}\n\n",
		saaswire.PiAnthropic: "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"m\",\"type\":\"message\",\"role\":\"assistant\",\"model\":\"second\",\"content\":[],\"usage\":{\"input_tokens\":1,\"output_tokens\":0}}}\n\n" +
			"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"tool_use\",\"id\":\"call_1\",\"name\":\"sys_info\",\"input\":{}}}\n\n" +
			"event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n" +
			"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"max_tokens\"},\"usage\":{\"output_tokens\":9}}\n\n" +
			"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n",
		saaswire.PiGoogle: "data: {\"candidates\":[{\"index\":0,\"content\":{\"role\":\"model\",\"parts\":[{\"functionCall\":{\"name\":\"sys_info\",\"args\":{}}}]},\"finishReason\":\"MAX_TOKENS\"}]}\n\n",
	}
	whole := map[string]string{
		saaswire.PiCompletions: `{"choices":[{"finish_reason":"length","message":{"role":"assistant","tool_calls":[{"id":"call_1","type":"function","function":{"name":"sys_info","arguments":"{\"a"}}]}}]}`,
		saaswire.PiResponses:   `{"status":"incomplete","incomplete_details":{"reason":"max_output_tokens"},"output":[` + call + `]}`,
		saaswire.PiAnthropic:   `{"role":"assistant","stop_reason":"max_tokens","content":[{"type":"tool_use","id":"call_1","name":"sys_info","input":{}}]}`,
		saaswire.PiGoogle:      `{"candidates":[{"index":0,"content":{"role":"model","parts":[{"functionCall":{"name":"sys_info","args":{}}}]},"finishReason":"MAX_TOKENS"}]}`,
	}
	for protocol := range streamed {
		for _, stream := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/%t", protocol, stream), func(t *testing.T) {
				m := New(t.TempDir())
				defer m.Close()
				var hops atomic.Int32
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					hops.Add(1)
					if stream {
						w.Header().Set("Content-Type", "text/event-stream")
						io.WriteString(w, streamed[protocol])
						return
					}
					w.Header().Set("Content-Type", "application/json")
					io.WriteString(w, whole[protocol])
				}))
				defer server.Close()
				p := fixture(server.URL + "/v1")
				p.Protocol, p.Stream = protocol, &stream
				deployProfile(t, m, p)
				executed := 0
				device := &DeviceTools{Platform: "linux", Specs: []ToolSpec{{"sys_info", "System info", json.RawMessage(`{"type":"object","properties":{}}`)}},
					Call: func(context.Context, string, json.RawMessage) (any, bool) { executed++; return "ok", false }}
				id, _ := startTurn(t, m, saaswire.PiSend{ProfileID: p.ID, ProfileRevision: p.Revision, Text: "write", DeviceMode: "read", Tools: []string{"sys_info"}}, device)
				got := watch(t, m, id, 0)
				if got.state != saaswire.PiTurnLength || executed != 0 || hops.Load() != 1 {
					t.Fatalf("%+v executed=%d requests=%d", got, executed, hops.Load())
				}
			})
		}
	}
}

// A provider that never answers is reported as a timeout.
func TestTurnReportsSilentProvider(t *testing.T) {
	requireWorker(t)
	for _, protocol := range []string{saaswire.PiCompletions, saaswire.PiResponses, saaswire.PiAnthropic, saaswire.PiGoogle} {
		t.Run(protocol, func(t *testing.T) {
			m := New(t.TempDir())
			defer m.Close()
			release := make(chan struct{})
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				select {
				case <-r.Context().Done():
				case <-release:
				}
			}))
			defer server.Close()
			defer close(release)
			p := fixture(server.URL + "/v1")
			p.Protocol, p.TimeoutSeconds = protocol, 1
			deployProfile(t, m, p)
			id, _ := startTurn(t, m, saaswire.PiSend{ProfileID: p.ID, Text: "hello"}, nil)
			if got := watch(t, m, id, 0); got.state != saaswire.PiTurnFailed || got.code != "pi_timeout" {
				t.Fatalf("%+v", got)
			}
		})
	}
}
