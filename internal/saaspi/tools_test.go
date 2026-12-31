package saaspi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/tzf1003/xmesh/internal/saaswire"
)

func TestPiToolRoundTrip(t *testing.T) {
	requireWorker(t)
	const toolJSON = `{"role":"assistant","content":"checking","reasoning_content":"internal-plan","tool_calls":[{"id":"call_1","index":0,"type":"function","function":{"name":"sys_info","arguments":"{}"}}]}`
	const responseCall = `{"type":"function_call","id":"fc_123","call_id":"call_1","name":"sys_info","arguments":"{}","status":"completed"}`
	const googleCall = `{"candidates":[{"index":0,"content":{"role":"model","parts":[{"functionCall":{"name":"sys_info","args":{}}}]},"finishReason":"STOP"}]}`
	const anthropicCall = `event: message_start
data: {"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":"second","content":[],"usage":{"input_tokens":1,"output_tokens":0}}}

event: content_block_start
data: {"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"call_1","name":"sys_info","input":{}}}

event: content_block_delta
data: {"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{}"}}

event: content_block_stop
data: {"type":"content_block_stop","index":0}

event: message_delta
data: {"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":1}}

event: message_stop
data: {"type":"message_stop"}

`
	for _, protocol := range []string{saaswire.PiCompletions, saaswire.PiResponses, saaswire.PiAnthropic, saaswire.PiGoogle} {
		for _, stream := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/%t", protocol, stream), func(t *testing.T) {
				m := New(t.TempDir())
				p := fixture("")
				p.Protocol, p.Stream, p.TimeoutSeconds = protocol, &stream, 10
				if protocol == saaswire.PiCompletions {
					p.Provider = "deepseek"
				}
				var hops atomic.Int32
				gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					raw, _ := io.ReadAll(r.Body)
					hop := hops.Add(1)
					if !bytes.Contains(raw, []byte("sys_info")) || !bytes.Contains(raw, []byte(`"tools"`)) || hop > 2 {
						t.Error("missing tool declaration or unexpected provider request")
						w.WriteHeader(400)
						return
					}
					first := hop == 1
					if !first && (!bytes.Contains(raw, []byte("sentinel_result")) || protocol == saaswire.PiCompletions && !bytes.Contains(raw, []byte("internal-plan"))) {
						t.Error("missing device result or reasoning replay")
					}
					if stream {
						w.Header().Set("Content-Type", "text/event-stream")
						switch protocol {
						case saaswire.PiCompletions:
							if first {
								sse(w, json.RawMessage(toolJSON), "tool_calls")
							} else {
								sse(w, map[string]string{"content": "ok"}, "stop")
							}
						case saaswire.PiAnthropic:
							if first {
								io.WriteString(w, anthropicCall)
							} else {
								io.WriteString(w, anthropicReply)
							}
						case saaswire.PiGoogle:
							body := googleJSON
							if first {
								body = googleCall
							}
							fmt.Fprintf(w, "data: %s\n\n", body)
						case saaswire.PiResponses:
							if first {
								fmt.Fprintf(w, "data: {\"type\":\"response.output_item.done\",\"output_index\":0,\"item\":%s}\n\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_1\",\"status\":\"completed\",\"output\":[%s]}}\n\n", responseCall, responseCall)
							} else {
								io.WriteString(w, responsesSSE)
							}
						}
						return
					}
					w.Header().Set("Content-Type", "application/json")
					var body string
					switch protocol {
					case saaswire.PiCompletions:
						body = `{"choices":[{"finish_reason":"stop","message":{"role":"assistant","content":"ok"}}]}`
						if first {
							body = `{"choices":[{"finish_reason":"tool_calls","message":` + toolJSON + `}]}`
						}
					case saaswire.PiResponses:
						body = `{"status":"completed","output":[{"id":"msg_1","type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}]}`
						if first {
							body = `{"status":"completed","output":[` + responseCall + `]}`
						}
					case saaswire.PiAnthropic:
						body = `{"role":"assistant","stop_reason":"end_turn","content":[{"type":"text","text":"ok"}]}`
						if first {
							body = `{"role":"assistant","stop_reason":"tool_use","content":[{"type":"tool_use","id":"call_1","name":"sys_info","input":{}}]}`
						}
					case saaswire.PiGoogle:
						body = googleJSON
						if first {
							body = googleCall
						}
					}
					io.WriteString(w, body)
				}))
				defer gateway.Close()
				p.BaseURL = gateway.URL + "/v1"
				deployProfile(t, m, p)
				var events []string
				var chunks strings.Builder
				executed := 0
				d := &DeviceTools{Platform: "windows", Specs: []ToolSpec{{"sys_info", "System info", json.RawMessage(`{"type":"object","properties":{}}`)}},
					Notify: func(e saaswire.PiToolEvent) { events = append(events, e.State) },
					Call: func(_ context.Context, name string, args json.RawMessage) (any, bool) {
						executed++
						if name != "sys_info" || string(args) != "{}" {
							t.Errorf("unexpected call %s", name)
						}
						return map[string]string{"hostname": "sentinel_result"}, false
					}}
				q := saaswire.PiSend{ProfileID: p.ID, ProfileRevision: p.Revision, Text: "query", DeviceMode: "read", Tools: []string{"sys_info"}}
				out, code := m.ManageWithTools(t.Context(), command(t, "pi.send", q), func(s string) { chunks.WriteString(s) }, d)
				if code != "" || hops.Load() != 2 || executed != 1 || !reflect.DeepEqual(events, []string{"running", "done"}) || out.(map[string]any)["text"] != "ok" || stream && chunks.String() != "ok" || !stream && chunks.Len() != 0 {
					t.Fatalf("code=%s hops=%d executed=%d events=%v deltas=%q", code, hops.Load(), executed, events, chunks.String())
				}
				id := out.(map[string]any)["session_id"].(string)
				thread, err := m.thread(id)
				records, readErr := m.receipts(thread)
				if err != nil || readErr != nil || !reflect.DeepEqual(records[0], []toolReceipt{{"sys_info", "done"}}) || !reflect.DeepEqual(thread.History, []turn{{User: "query", Assistant: "ok"}}) {
					t.Fatal("invalid tool receipt or raw provider data stored", err)
				}
				raw, err := os.ReadFile(filepath.Join(m.dir, threadFile(id)))
				if err != nil || bytes.Contains(raw, []byte(`"calls"`)) {
					t.Fatal("incompatible history format")
				}
				records[0] = []toolReceipt{}
				if err := m.save(t.Context(), receiptFile(id), records, maxThread); err != nil {
					t.Fatal(err)
				}
				history := call(t, m, "pi.history", saaswire.PiHistory{SessionID: id})
				raw, _ = json.Marshal(history)
				if !bytes.Contains(raw, []byte(`"calls":[]`)) {
					t.Fatal("empty receipt lost")
				}
				call(t, m, "pi.delete", saaswire.PiSession{SessionID: id})
				if _, err := os.Stat(filepath.Join(m.dir, receiptFile(id))); !os.IsNotExist(err) {
					t.Fatal("orphaned receipt")
				}
				// The same exchange as a device-owned turn streams every part.
				hops.Store(0)
				events, executed = nil, 0
				start := command(t, "pi.start", q)
				if _, code := m.ManageWithTools(t.Context(), start, nil, d); code != "" {
					t.Fatal("start", code)
				}
				got := watch(t, m, start.ID, 0)
				wantText := "ok"
				if protocol == saaswire.PiCompletions {
					wantText = "checkingok"
				}
				if got.state != saaswire.PiTurnOK || got.text != wantText || executed != 1 || !reflect.DeepEqual(got.tools, []string{"running", "done"}) {
					t.Fatalf("turn state=%s error=%s text=%q tools=%v executed=%d", got.state, got.code, got.text, got.tools, executed)
				}
			})
		}
	}
}

func TestPiIncompleteToolCall(t *testing.T) {
	requireWorker(t)
	for _, finish := range []string{"length", "stop"} {
		t.Run(finish, func(t *testing.T) {
			var hops atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if hops.Add(1) == 1 {
					sse(w, json.RawMessage(`{"role":"assistant","tool_calls":[{"index":0,"id":"c","type":"function","function":{"name":"sys_info","arguments":"{}"}}]}`), finish)
				} else {
					sse(w, map[string]string{"content": "incomplete"}, "stop")
				}
			}))
			defer server.Close()
			m := New(t.TempDir())
			p := fixture(server.URL + "/v1")
			deployProfile(t, m, p)
			d := &DeviceTools{Specs: []ToolSpec{{"sys_info", "System info", json.RawMessage(`{"type":"object","properties":{}}`)}},
				Notify: func(saaswire.PiToolEvent) { t.Error("incomplete model offer reached the device") },
				Call: func(context.Context, string, json.RawMessage) (any, bool) {
					t.Error("unexpected execution")
					return nil, true
				}}
			q := saaswire.PiSend{ProfileID: p.ID, ProfileRevision: p.Revision, Text: "query", DeviceMode: "read", Tools: []string{"sys_info"}}
			out, code := m.ManageWithTools(t.Context(), command(t, "pi.send", q), nil, d)
			if hops.Load() != 2 || code != "" || len(out.(map[string]any)["calls"].([]toolReceipt)) != 0 {
				t.Fatal("missing empty receipt", code, hops.Load())
			}
		})
	}
}

func TestPiToolConfirmation(t *testing.T) {
	for _, decision := range []string{"allow", "deny", "stop"} {
		t.Run(decision, func(t *testing.T) {
			m := New(t.TempDir())
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			id := strings.Repeat("a", 32)
			if err := m.begin(id, flight{cancel: cancel}, 1); err != nil {
				t.Fatal(err)
			}
			defer m.finish(id)
			count := 0
			var approval saaswire.PiApproval
			d := &DeviceTools{Specs: []ToolSpec{{Name: "fs_write"}}, Call: func(context.Context, string, json.RawMessage) (any, bool) { count++; return "ok", false }, Notify: func(e saaswire.PiToolEvent) {
				if e.State != "approval" {
					return
				}
				if count != 0 || string(e.Arguments) != `{"path":"sentinel"}` {
					t.Fatal("approval did not precede exact arguments")
				}
				approval = saaswire.PiApproval{RequestID: id, CallID: e.CallID, Allow: new(decision == "allow")}
				wrong := approval
				wrong.RequestID = strings.Repeat("b", 32)
				rejected(t, m, "pi.approve", wrong, "pi_approval_expired")
				wrong = approval
				wrong.CallID += "b"
				rejected(t, m, "pi.approve", wrong, "pi_approval_expired")
				if decision == "stop" {
					m.stop(id)
					return
				}
				call(t, m, "pi.approve", approval)
				rejected(t, m, "pi.approve", approval, "pi_approval_expired")
			}}
			turn := m.toolTurn(id, saaswire.PiSend{DeviceMode: "ask", Tools: []string{"fs_write"}}, d)
			answer, err := turn.invoke(ctx, "", toolCall{"fs_write", json.RawMessage(`{"path":"sentinel"}`)})
			if decision == "stop" {
				if err != context.Canceled || count != 0 {
					t.Fatal("stop", err)
				}
			} else if err != nil || (count == 1) != (decision == "allow") || answer.Failed != (decision == "deny") {
				t.Fatal(decision, err, count)
			}
			m.finish(id)
			rejected(t, m, "pi.approve", approval, "pi_approval_expired")
		})
	}
}

func TestPiWorkerToolLimits(t *testing.T) {
	if !containsKey([]byte(`{"nested":[{"field":"val\u003cue"}]}`), "val<ue") ||
		!containsKey([]byte(`{"val\u003cue":1}`), "val<ue") ||
		containsKey([]byte(`{"path":"C:\\dir"}`), "val<ue") {
		t.Fatal("incorrect filtering of escaped JSON")
	}
	m := New(t.TempDir())
	count := 0
	d := &DeviceTools{Specs: []ToolSpec{{Name: "fs_read"}}, Notify: func(saaswire.PiToolEvent) {}, Call: func(context.Context, string, json.RawMessage) (any, bool) {
		count++
		if count == 1 {
			return "secret-key", false
		}
		return strings.Repeat("a", maxToolResult*2), false
	}}
	turn := m.toolTurn("turn", saaswire.PiSend{DeviceMode: "read", Tools: []string{"fs_read"}}, d)
	for _, line := range []string{`{"tool":{"name":"fs_write","arguments":{}}}`, `{"tool":{"name":"fs_read","arguments":{"path":"secret-key"}}}`, `{"delta":"ok","tool":{"name":"fs_read","arguments":{}}}`, `{"tool":{"name":"fs_read","arguments":{},"allow":true}}`} {
		if _, err := workerFrames(t.Context(), strings.NewReader(line), io.Discard, "secret-key", nil, turn); err != ErrChat || count != 0 {
			t.Fatal("invalid tool frame accepted")
		}
	}
	for i := 0; i <= maxToolCalls; i++ {
		answer, err := turn.invoke(t.Context(), "secret-key", toolCall{"fs_read", json.RawMessage(`{}`)})
		if i == maxToolCalls {
			if err != errToolLimit || count != maxToolCalls {
				t.Fatal("tool budget exceeded")
			}
		} else if err != nil || strings.Contains(answer.Text, "secret-key") || i == 0 && !answer.Failed || i > 0 && !strings.HasSuffix(answer.Text, "[truncated]") {
			t.Fatal("unbounded or unfiltered result")
		}
	}
}
