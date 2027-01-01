package hosted

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tzf1003/xmesh/internal/saaswire"
)

// lockedLog collects log lines written by any goroutine.
type lockedLog struct {
	sync.Mutex
	to *bytes.Buffer
}

func (l *lockedLog) Write(p []byte) (int, error) {
	l.Lock()
	defer l.Unlock()
	return l.to.Write(p)
}

// Uploads reach the device through their own endpoint, the conversation gets
// them, and neither the platform's storage nor its log learns a name or a byte.
func TestPiAttachments(t *testing.T) {
	if os.Getenv("XMESH_PI_REQUIRE_BUNDLE") != "1" {
		t.Skip("build the embedded worker first")
	}
	var logged bytes.Buffer
	logMu := &lockedLog{to: &logged}
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(logMu, nil)))
	defer slog.SetDefault(previous)
	f, o := startControlAgentWithGrants(t, nil, nil, nil)
	device := o.Binding.DeviceID
	var prompt string
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		prompt = string(raw)
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"seen\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
	}))
	defer gateway.Close()
	model := record{"name": "test", "provider": "deepseek", "protocol": saaswire.PiCompletions, "base_url": gateway.URL + "/v1", "models": []string{"flash"}, "default_model": "flash"}
	id := f.controlOperation(t, record{"op": "save", "kind": "pi", "data": model}, 200)["item"].(map[string]any)["id"]
	f.controlOperation(t, record{"op": "deploy", "kind": "pi", "id": id, "revision": 1, "devices": []string{device}, "input": record{"models": []string{"flash"}, "default_model": "flash"}}, 200)
	job := f.controlOperation(t, record{"op": "tasks", "id": id}, 200)["items"].([]any)[0].(map[string]any)
	f.waitTask(t, job["id"].(string), "succeeded")

	attach := func(action string, input any) *httptest.ResponseRecorder {
		return f.post("/v1/pi/attach", string(asRaw(record{"device_id": device, "action": action, "input": input})))
	}
	// Two full chunks, so one request is larger than any other path accepts.
	data := []byte(strings.Repeat("SECRETLINE of the attachment\n", 6000))
	sum := sha256.Sum256(data)
	upload := strings.Repeat("ab", 16)
	begin := saaswire.PiAttachBegin{AttachmentID: upload, Name: "SECRETNAME.log", Kind: "text", Size: len(data),
		Parts: []saaswire.PiPart{{Role: saaswire.PiOriginal, Type: "text/plain", Size: len(data), SHA256: fmt.Sprintf("%x", sum)}}}
	if w := attach("pi.attach.begin", begin); w.Code != 200 || !strings.Contains(w.Body.String(), `"ready":false`) {
		t.Fatal("begin", w.Code, w.Body)
	}
	for i := 0; i*saaswire.PiChunk < len(data); i++ {
		chunk := saaswire.PiAttachChunk{AttachmentID: upload, Index: i, Data: data[i*saaswire.PiChunk : min(len(data), (i+1)*saaswire.PiChunk)]}
		if w := attach("pi.attach.chunk", chunk); w.Code != 200 {
			t.Fatal("chunk", w.Code, w.Body)
		}
	}
	for range 2 {
		w := attach("pi.attach.read", saaswire.PiAttachRead{AttachmentID: upload, Index: 1})
		var out struct{ Result struct{ Data []byte } }
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &out) != nil || !bytes.Equal(out.Result.Data, data[saaswire.PiChunk:]) {
			t.Fatal("read", w.Code)
		}
	}
	// Only these actions, and only here.
	if w := attach("pi.history", record{"session_id": "x"}); w.Code != 400 {
		t.Fatal("other action", w.Code)
	}
	manage := func(path, action string, input any) *httptest.ResponseRecorder {
		return f.post(path, string(asRaw(record{"device_id": device, "action": action, "request_id": newTraceID(), "input": input})))
	}
	if w := manage("/v1/agent", "pi.attach.begin", begin); w.Code != 400 {
		t.Fatal("management endpoint took an upload", w.Code)
	}
	if w := f.post("/v1/pi/attach", `{"device_id":"`+strings.Repeat("a", saaswire.PiAttachBody)+`"}`); w.Code != 400 {
		t.Fatal("oversized", w.Code)
	}
	if w := f.post("/v1/agent", `{"device_id":"`+strings.Repeat("a", 70<<10)+`"}`); w.Code != 400 {
		t.Fatal("other paths must stay small", w.Code)
	}
	if w := f.post("/v1/pi/attach", string(asRaw(record{"device_id": "someone-else", "action": "pi.attach.read", "input": saaswire.PiAttachRead{AttachmentID: upload}}))); w.Code != 404 {
		t.Fatal("unknown device", w.Code)
	}

	turn := newTraceID()
	start := string(asRaw(record{"device_id": device, "action": "pi.start", "request_id": turn,
		"input": record{"profile_id": id, "text": "", "attachments": []string{upload}}}))
	w := f.post("/v1/pi/chat", start)
	var started struct {
		Result struct {
			Session     struct{ ID string }
			Attachments []struct{ Name string }
		}
	}
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &started) != nil || len(started.Result.Attachments) != 1 {
		t.Fatal("start", w.Code, w.Body)
	}
	var history string
	for deadline := time.Now().Add(15 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		history = manage("/v1/agent", "pi.history", record{"session_id": started.Result.Session.ID}).Body.String()
		if strings.Contains(history, `"state":"ok"`) && !strings.Contains(history, `"turn":`) {
			break
		}
	}
	if !strings.Contains(history, "SECRETNAME.log") || !strings.Contains(prompt, "SECRETLINE") {
		t.Fatal("conversation", history)
	}

	var events []string
	rows, err := f.p.control.db.Query("SELECT action FROM events WHERE action LIKE 'pi.attach.%'")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var action string
		if rows.Scan(&action) != nil {
			t.Fatal("scan")
		}
		events = append(events, action)
	}
	// One line to begin and one for the first download, none for chunks.
	if strings.Join(events, ",") != "pi.attach.begin,pi.attach.read" {
		t.Fatal("audit", events)
	}
	leaks := []string{"SECRETNAME", "SECRETLINE"}
	logMu.Lock()
	for _, secret := range leaks {
		if strings.Contains(logged.String(), secret) {
			t.Fatal("logged", secret)
		}
	}
	logMu.Unlock()
	if err := filepath.WalkDir(f.p.opts.Dir, func(path string, e os.DirEntry, err error) error {
		if err != nil || !e.Type().IsRegular() {
			return err
		}
		raw, err := os.ReadFile(path)
		for _, secret := range leaks {
			if bytes.Contains(raw, []byte(secret)) {
				t.Error("platform stored", secret, "in", e.Name())
			}
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}
