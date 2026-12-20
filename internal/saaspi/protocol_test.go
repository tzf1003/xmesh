package saaspi

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/tzf1003/xmesh/internal/saaswire"
)

const responsesSSE = `data: {"type":"response.output_item.added","output_index":0,"item":{"type":"message","id":"msg_1","role":"assistant","content":[]}}

data: {"type":"response.content_part.added","item_id":"msg_1","output_index":0,"content_index":0,"part":{"type":"output_text","text":""}}

data: {"type":"response.output_text.delta","item_id":"msg_1","content_index":0,"output_index":0,"delta":"ok"}

data: {"type":"response.output_item.done","output_index":0,"item":{"type":"message","id":"msg_1","role":"assistant","content":[{"type":"output_text","text":"ok"}]}}

data: {"type":"response.completed","response":{"id":"resp_1","status":"completed","output":[{"type":"message","id":"msg_1","role":"assistant","content":[{"type":"output_text","text":"ok"}]}]}}

`
const googleJSON = `{"candidates":[{"index":0,"content":{"role":"model","parts":[{"text":"ok"}]},"finishReason":"STOP"}]}`

func TestProtocolAdapters(t *testing.T) {
	requireWorker(t)
	for _, tc := range []struct{ protocol, path, auth, limit, reply string }{
		{saaswire.PiCompletions, "/v1/chat/completions", "Authorization", "max_tokens", `{"choices":[{"finish_reason":"stop","message":{"role":"assistant","content":"ok"}}]}`},
		{saaswire.PiResponses, "/v1/responses", "Authorization", "max_output_tokens", `{"status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}]}`},
		{saaswire.PiAnthropic, "/v1/messages?beta=true", "x-api-key", "max_tokens", `{"role":"assistant","stop_reason":"end_turn","content":[{"type":"text","text":"ok"}]}`},
		{saaswire.PiGoogle, "/v1/models/second:streamGenerateContent?alt=sse", "x-goog-api-key", "maxOutputTokens", googleJSON},
	} {
		for _, stream := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/%t", tc.protocol, stream), func(t *testing.T) {
				m := New(t.TempDir())
				p := fixture("")
				p.Protocol = tc.protocol
				p.MaxTokens = 123
				p.ContextWindow = 8192
				p.Temperature = new(0.0)
				p.Stream = &stream
				p.TimeoutSeconds = 10
				p.Reasoning = "off"
				if p.Protocol == saaswire.PiResponses && stream {
					p.Reasoning = "xhigh"
					p.MaxTokens = 12
				}
				path := tc.path
				key := p.Secret
				if tc.auth == "Authorization" {
					key = "Bearer " + key
				}
				if !stream && tc.protocol == saaswire.PiGoogle {
					path = "/v1/models/second:generateContent"
				}
				var calls atomic.Int32
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					calls.Add(1)
					var body map[string]any
					if r.Method != "POST" || r.URL.RequestURI() != path || r.Header.Get(tc.auth) != key || json.NewDecoder(r.Body).Decode(&body) != nil {
						t.Error("unexpected request route or auth")
						w.WriteHeader(400)
						return
					}
					if tc.protocol == saaswire.PiGoogle {
						body, _ = body["generationConfig"].(map[string]any)
					} else if body["model"] != "second" || body["stream"] != stream {
						t.Error("wrong default model or stream")
					}
					switch tc.protocol {
					case saaswire.PiResponses:
						reasoning, _ := body["reasoning"].(map[string]any)
						effort := "none"
						if stream {
							effort = "xhigh"
						}
						if reasoning["effort"] != effort {
							t.Error("wrong Responses effort")
						}
					case saaswire.PiCompletions:
						if body["reasoning_effort"] != "none" {
							t.Error("missing explicit reasoning off")
						}
					case saaswire.PiAnthropic:
						thinking, _ := body["thinking"].(map[string]any)
						if thinking["type"] != "disabled" {
							t.Error("expected disabled thinking")
						}
					case saaswire.PiGoogle:
						thinking, _ := body["thinkingConfig"].(map[string]any)
						if thinking["thinkingBudget"] != float64(0) {
							t.Error("expected zero thinking budget")
						}
					}
					if body[tc.limit] != float64(p.MaxTokens) || body["temperature"] != float64(0) {
						t.Errorf("limits: %v, temperature: %v", body[tc.limit], body["temperature"])
					}
					if !stream {
						w.Header().Set("Content-Type", "application/json")
						io.WriteString(w, tc.reply)
						return
					}
					w.Header().Set("Content-Type", "text/event-stream")
					switch tc.protocol {
					case saaswire.PiGoogle:
						fmt.Fprintf(w, "data: %s\n\n", googleJSON)
					case saaswire.PiResponses:
						io.WriteString(w, responsesSSE)
					case saaswire.PiAnthropic:
						io.WriteString(w, anthropicReply)
					default:
						sse(w, map[string]string{"content": "ok"}, "stop")
					}
				}))
				defer server.Close()
				p.BaseURL = server.URL + "/v1/"
				deployProfile(t, m, p)
				var chunks strings.Builder
				reply, code := m.Manage(t.Context(), command(t, "pi.send", saaswire.PiSend{ProfileID: p.ID, Text: "question"}), func(s string) { chunks.WriteString(s) })
				if code != "" || reply.(map[string]any)["text"] != "ok" || calls.Load() != 1 || stream && chunks.String() != "ok" || !stream && chunks.Len() != 0 {
					t.Fatalf("code=%s calls=%d delta bytes=%d", code, calls.Load(), chunks.Len())
				}
			})
		}
	}
}

func TestDiscovery(t *testing.T) {
	for _, protocol := range []string{saaswire.PiCompletions, saaswire.PiResponses, saaswire.PiAnthropic, saaswire.PiGoogle} {
		t.Run(protocol, func(t *testing.T) {
			p := fixture("")
			p.Protocol = protocol
			m := New(t.TempDir())
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "GET" {
					t.Error("method")
				}
				switch protocol {
				case saaswire.PiGoogle:
					if r.Header.Get("x-goog-api-key") != p.Secret || r.URL.Path != "/v1beta/models" {
						t.Error("google request")
					}
					if r.URL.Query().Get("pageToken") == "next" {
						io.WriteString(w, `{"models":[{"name":"models/b"}]}`)
						return
					}
					io.WriteString(w, `{"nextPageToken":"next","models":[{"name":"models/a","displayName":"A"},{"name":"models/embedding","supportedGenerationMethods":["embedContent"]}]}`)
				case saaswire.PiAnthropic:
					if r.Header.Get("x-api-key") != p.Secret || r.URL.Path != "/v1/models" || r.Header.Get("anthropic-version") == "" {
						t.Error("anthropic request")
					}
					if r.URL.Query().Get("after_id") == "a" {
						io.WriteString(w, `{"data":[{"id":"b"}]}`)
						return
					}
					io.WriteString(w, `{"data":[{"id":"a","display_name":"A"}],"has_more":true,"last_id":"a"}`)
				default:
					if r.Header.Get("Authorization") != "Bearer "+p.Secret || r.URL.Path != "/v1/models" {
						t.Error("openai request")
					}
					fmt.Fprintf(w, `{"data":[{"id":"a","name":"A"},{"id":"a"},{"id":"../bad"},{"id":"b","name":%q},{"id":%q}]}`, p.Secret, p.Secret)
				}
			}))
			defer server.Close()
			p.BaseURL = server.URL
			if protocol != saaswire.PiGoogle {
				p.BaseURL += "/v1"
			}
			deployProfile(t, m, p)
			out := call(t, m, "pi.discover", saaswire.PiDiscover{ProfileID: p.ID})
			names := out["model_names"].(map[string]string)
			if !slices.Equal(out["models"].([]string), []string{"a", "b"}) || names["a"] != "A" || len(names) != 1 || out["truncated"] != false {
				t.Error("bad discovery result")
			}
			rejected(t, m, "pi.test", saaswire.PiTest{ProfileID: p.ID, Model: "a"}, "invalid_request")
		})
	}
}

func TestDiscoveryRedirect(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("discovery followed redirect") }))
	defer target.Close()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusTemporaryRedirect)
	}))
	defer server.Close()
	m := New(t.TempDir())
	p := fixture(server.URL)
	deployProfile(t, m, p)
	rejected(t, m, "pi.models", saaswire.PiDiscover{ProfileID: p.ID}, "pi_failed")
}

func TestIncompleteStreams(t *testing.T) {
	requireWorker(t)
	for protocol, body := range map[string]string{
		saaswire.PiCompletions: `data: {"id":"chatcmpl-1","choices":[{"index":0,"delta":{"content":"partial"},"finish_reason":null}]}`,
		saaswire.PiAnthropic:   strings.Split(anthropicReply, "event: message_stop")[0],
		saaswire.PiResponses:   strings.Split(responsesSSE, `data: {"type":"response.completed"`)[0],
		saaswire.PiGoogle:      "data: " + strings.Replace(googleJSON, `,"finishReason":"STOP"`, "", 1),
	} {
		t.Run(protocol, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				io.WriteString(w, body+"\n\n")
			}))
			defer server.Close()
			m := New(t.TempDir())
			p := fixture(server.URL)
			p.Protocol = protocol
			deployProfile(t, m, p)
			rejected(t, m, "pi.send", saaswire.PiSend{ProfileID: p.ID, Text: "question"}, "pi_failed")
			if call(t, m, "pi.sessions", struct{}{})["total"] != 0 {
				t.Fatal("saved truncated turn")
			}
		})
	}
}
