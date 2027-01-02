package saaspi

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tzf1003/xmesh/internal/saaswire"
)

type blob struct {
	role, mime string
	data       []byte
}

func picture(t *testing.T, width, height int, shade uint8) []byte {
	t.Helper()
	img := image.NewGray(image.Rect(0, 0, width, height))
	img.SetGray(0, 0, color.Gray{shade})
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func beginInput(name, kind string, blobs ...blob) saaswire.PiAttachBegin {
	var raw [16]byte
	rand.Read(raw[:])
	in := saaswire.PiAttachBegin{AttachmentID: hex.EncodeToString(raw[:]), Name: name, Kind: kind}
	for _, b := range blobs {
		sum := sha256.Sum256(b.data)
		in.Parts = append(in.Parts, saaswire.PiPart{Role: b.role, Type: b.mime, Size: len(b.data), SHA256: hex.EncodeToString(sum[:])})
		if b.role == saaswire.PiOriginal {
			in.Size = len(b.data)
		}
	}
	return in
}

// pieces lists the chunks of an upload in order.
func pieces(id string, blobs []blob) []saaswire.PiAttachChunk {
	var out []saaswire.PiAttachChunk
	for part, b := range blobs {
		for i := 0; i*saaswire.PiChunk < len(b.data); i++ {
			out = append(out, saaswire.PiAttachChunk{AttachmentID: id, Part: part, Index: i, Data: b.data[i*saaswire.PiChunk : min(len(b.data), (i+1)*saaswire.PiChunk)]})
		}
	}
	return out
}

func put(t *testing.T, m *Manager, name, kind string, blobs ...blob) string {
	t.Helper()
	in := beginInput(name, kind, blobs...)
	call(t, m, "pi.attach.begin", in)
	var last map[string]any
	for _, c := range pieces(in.AttachmentID, blobs) {
		last = call(t, m, "pi.attach.chunk", c)
	}
	if last["ready"] != true {
		t.Fatal("upload not ready", name)
	}
	return in.AttachmentID
}

func download(t *testing.T, m *Manager, id string, part int) []byte {
	t.Helper()
	var out []byte
	for i := 0; ; i++ {
		got := call(t, m, "pi.attach.read", saaswire.PiAttachRead{AttachmentID: id, Part: part, Index: i})
		out = append(out, got["data"].([]byte)...)
		if len(out) >= got["size"].(int) {
			return out
		}
	}
}

func gone(t *testing.T, m *Manager, id string) {
	t.Helper()
	if _, err := os.Lstat(filepath.Join(m.dir, attachDir, id)); !os.IsNotExist(err) {
		t.Fatal("upload left behind", err)
	}
}

func TestAttachmentUpload(t *testing.T) {
	dir := t.TempDir()
	m := New(dir)
	data := bytes.Repeat([]byte("0123456789abcdef"), 20<<10) // 320 KiB, three chunks
	blobs := []blob{{saaswire.PiOriginal, "application/zip", data}}
	in := beginInput("../../etc/包.zip", "file", blobs...)
	if got := call(t, m, "pi.attach.begin", in); got["ready"] != false || got["chunk"] != saaswire.PiChunk {
		t.Fatal(got)
	}
	parts := pieces(in.AttachmentID, blobs)
	slices.Reverse(parts)
	call(t, m, "pi.attach.chunk", parts[0])
	call(t, m, "pi.attach.chunk", parts[0])
	short := parts[1]
	short.Data = short.Data[:10]
	rejected(t, m, "pi.attach.chunk", short, "pi_attachment_invalid")
	if got := call(t, m, "pi.attach.begin", in); fmt.Sprint(got["received"]) != "[[2]]" {
		t.Fatal("progress", got["received"])
	}
	other := in
	other.Name = "other.zip"
	rejected(t, m, "pi.attach.begin", other, "revision_conflict")
	rejected(t, m, "pi.attach.read", saaswire.PiAttachRead{AttachmentID: in.AttachmentID}, "pi_attachment_missing")
	for _, c := range parts[1:] {
		call(t, m, "pi.attach.chunk", c)
	}
	if got := call(t, m, "pi.attach.begin", in); got["ready"] != true || fmt.Sprint(got["received"]) != "[[0 1 2]]" {
		t.Fatal(got)
	}
	if call(t, m, "pi.attach.chunk", parts[0])["ready"] != true {
		t.Fatal("repeat after ready")
	}
	rejected(t, m, "pi.attach.begin", other, "revision_conflict")
	if !bytes.Equal(download(t, m, in.AttachmentID, 0), data) {
		t.Fatal("bytes changed")
	}
	// The browser's name never becomes a path.
	entries, _ := os.ReadDir(filepath.Join(m.dir, attachDir, in.AttachmentID))
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	if fmt.Sprint(names) != "[meta.json original.zip]" {
		t.Fatal(names)
	}
	call(t, m, "pi.attach.discard", saaswire.PiAttachDiscard{AttachmentID: in.AttachmentID})
	call(t, m, "pi.attach.discard", saaswire.PiAttachDiscard{AttachmentID: in.AttachmentID})
	gone(t, m, in.AttachmentID)

	// A wrong digest, a wrong type, bad text and an oversized view leave nothing.
	for name, bad := range map[string]struct {
		kind  string
		blobs []blob
		edit  func(*saaswire.PiAttachBegin)
	}{
		"digest": {"file", blobs, func(in *saaswire.PiAttachBegin) { in.Parts[0].SHA256 = strings.Repeat("0", 64) }},
		"type":   {"image", []blob{{saaswire.PiOriginal, "image/jpeg", picture(t, 4, 4, 1)}}, nil},
		"edge":   {"image", []blob{{saaswire.PiOriginal, "image/png", picture(t, 2001, 4, 1)}}, nil},
		"text":   {"text", []blob{{saaswire.PiOriginal, "text/plain", []byte("a\x00b")}}, nil},
		"gbk":    {"text", []blob{{saaswire.PiOriginal, "text/plain", []byte{0xd6, 0xd0}}}, nil},
	} {
		in := beginInput("bad", bad.kind, bad.blobs...)
		if bad.edit != nil {
			bad.edit(&in)
		}
		call(t, m, "pi.attach.begin", in)
		all := pieces(in.AttachmentID, bad.blobs)
		for _, c := range all[:len(all)-1] {
			call(t, m, "pi.attach.chunk", c)
		}
		t.Log(name)
		rejected(t, m, "pi.attach.chunk", all[len(all)-1], "pi_attachment_invalid")
		gone(t, m, in.AttachmentID)
	}

	// A restarted Agent forgets a half finished upload and takes it again.
	in = beginInput("a.zip", "file", blobs...)
	call(t, m, "pi.attach.begin", in)
	call(t, m, "pi.attach.chunk", pieces(in.AttachmentID, blobs)[0])
	m = New(dir)
	rejected(t, m, "pi.attach.chunk", pieces(in.AttachmentID, blobs)[1], "pi_attachment_missing")
	if fmt.Sprint(call(t, m, "pi.attach.begin", in)["received"]) != "[[]]" {
		t.Fatal("not restarted")
	}

	// Links are not followed.
	linked := beginInput("b.zip", "file", blobs...)
	if err := os.Symlink(t.TempDir(), filepath.Join(m.dir, attachDir, linked.AttachmentID)); err == nil {
		rejected(t, m, "pi.attach.begin", linked, "pi_failed")
	}
}

func TestAttachmentLimitsAndCleanup(t *testing.T) {
	m := New(t.TempDir())
	text := []blob{{saaswire.PiOriginal, "text/plain", []byte("hello")}}
	old := put(t, m, "old.txt", "text", text...)
	fresh := put(t, m, "fresh.txt", "text", text...)
	orphan := put(t, m, "orphan.txt", "text", text...)
	age := func(id, session string, created time.Time) {
		a, err := m.attachment(id)
		if err != nil {
			t.Fatal(err)
		}
		a.Session, a.Created = session, created
		if err := m.saveMeta(t.Context(), id, a.fileMeta); err != nil {
			t.Fatal(err)
		}
	}
	age(old, "", time.Now().Add(-unsentTTL-time.Minute))
	age(orphan, "deleted-elsewhere", time.Now())
	if err := os.WriteFile(filepath.Join(m.dir, sessionFilesName("deleted-elsewhere")), []byte(`{"turns":{}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	m.files.swept = time.Time{}
	call(t, m, "pi.sessions", struct{}{})
	// No profiles yet, so the sweep runs with the first upload action.
	put(t, m, "next.txt", "text", text...)
	gone(t, m, old)
	gone(t, m, orphan)
	if _, err := os.Lstat(filepath.Join(m.dir, sessionFilesName("deleted-elsewhere"))); !os.IsNotExist(err) {
		t.Fatal("orphan list")
	}
	download(t, m, fresh, 0)

	defer func(store, free int64) { maxStore, minFree = store, free }(maxStore, minFree)
	maxStore = 8
	rejected(t, m, "pi.attach.begin", beginInput("c.txt", "text", text...), "pi_attachment_full")
	maxStore, minFree = 2<<30, 1<<62
	rejected(t, m, "pi.attach.begin", beginInput("c.txt", "text", text...), "pi_attachment_full")
}

// provider records what a model is sent and answers each request with script.
type recorded struct {
	mu     sync.Mutex
	bodies []string
}

func (r *recorded) add(req *http.Request) (string, int) {
	raw, _ := io.ReadAll(req.Body)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.bodies = append(r.bodies, string(raw))
	return string(raw), len(r.bodies)
}

func (r *recorded) last() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.bodies[len(r.bodies)-1]
}

func dataURL(data []byte) string {
	return "data:image/png;base64," + base64.StdEncoding.EncodeToString(data)
}

func TestAttachmentTurns(t *testing.T) {
	requireWorker(t)
	m := New(t.TempDir())
	defer m.Close()
	var seen recorded
	p := turnProfile(t, m, func(w http.ResponseWriter, r *http.Request) {
		_, n := seen.add(r)
		sse(w, map[string]string{"content": fmt.Sprintf("answer-%d", n)}, "stop")
	})
	view := picture(t, 40, 30, 7)
	image := put(t, m, "图.png", "image", blob{saaswire.PiOriginal, "image/png", view})
	notes := put(t, m, "notes.txt", "text", blob{saaswire.PiOriginal, "text/plain", []byte("the launch code is 4711\n")})
	turnID, session := startTurn(t, m, saaswire.PiSend{ProfileID: p.ID, Attachments: []string{image, notes}}, nil)
	if got := watch(t, m, turnID, 0); got.state != saaswire.PiTurnOK {
		t.Fatal(got.state, got.code)
	}
	first := seen.last()
	if !strings.Contains(first, dataURL(view)) || !strings.Contains(first, "the launch code is 4711") ||
		!strings.Contains(first, "notes.txt") || strings.Contains(first, `"tools"`) || strings.Contains(first, "附件：图.png") {
		t.Fatal("first request", first)
	}
	question := func() message {
		list := call(t, m, "pi.history", saaswire.PiHistory{SessionID: session})["messages"].([]message)
		return list[len(list)-2]
	}
	if q := question(); q.Text != "附件：图.png、notes.txt" || !q.AutoText || len(q.Attachments) != 2 ||
		q.Attachments[0]["width"] != 40 || q.Attachments[0]["name"] != "图.png" {
		t.Fatalf("%+v", q)
	}
	// A sent upload stays with its conversation.
	rejected(t, m, "pi.attach.discard", saaswire.PiAttachDiscard{AttachmentID: image}, "revision_conflict")
	rejected(t, m, "pi.start", saaswire.PiSend{ProfileID: p.ID, Text: "again", Attachments: []string{image}}, "pi_attachment_missing")

	turnID, _ = startTurn(t, m, saaswire.PiSend{ProfileID: p.ID, SessionID: session, Text: "what was the code?"}, nil)
	watch(t, m, turnID, 0)
	if next := seen.last(); !strings.Contains(next, dataURL(view)) || !strings.Contains(next, "4711") || !strings.Contains(next, "what was the code?") {
		t.Fatal("earlier files forgotten", next)
	}
	turnID, _ = startTurn(t, m, saaswire.PiSend{ProfileID: p.ID, SessionID: session, Text: "look again", Attachments: []string{image}}, nil)
	watch(t, m, turnID, 0)
	turnID, _ = startTurn(t, m, saaswire.PiSend{ProfileID: p.ID, SessionID: session, Regenerate: true}, nil)
	watch(t, m, turnID, 0)
	if q := question(); q.Text != "look again" || q.AutoText || len(q.Attachments) != 1 {
		t.Fatalf("redo lost its files: %+v", q)
	}
	// Older Agents decode the conversation exactly as before.
	raw, err := os.ReadFile(filepath.Join(m.dir, chatFile(session)))
	if err != nil || strings.Contains(string(raw), "attachment") {
		t.Fatal("conversation file", err)
	}
	call(t, m, "pi.delete", saaswire.PiSession{SessionID: session})
	gone(t, m, image)
	gone(t, m, notes)
	if _, err := os.Lstat(filepath.Join(m.dir, sessionFilesName(session))); !os.IsNotExist(err) {
		t.Fatal("file list left")
	}
}

func TestAttachmentReading(t *testing.T) {
	requireWorker(t)
	m := New(t.TempDir())
	defer m.Close()
	var log strings.Builder
	for i := 1; log.Len() < 5<<20; i++ {
		fmt.Fprintf(&log, "2027-01-01 line %d ordinary\n", i)
		if i == 70000 {
			log.WriteString("2027-01-01 NEEDLE disk full on /dev/sda1\n")
		}
	}
	// One very long line is read as several.
	log.WriteString(strings.Repeat("长", 4000) + "TAIL\n")
	var seen recorded
	tool := func(w http.ResponseWriter, name, args string) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"c\",\"type\":\"function\",\"function\":{\"name\":%q,\"arguments\":%q}}]},\"finish_reason\":\"tool_calls\"}]}\n\ndata: [DONE]\n\n", name, args)
	}
	p := turnProfile(t, m, func(w http.ResponseWriter, r *http.Request) {
		switch _, n := seen.add(r); n {
		case 1:
			tool(w, searchName, `{"file":"app.log","text":"needle"}`)
		case 2:
			tool(w, readName, `{"file":"app.log","line":70000,"count":3}`)
		case 3:
			tool(w, searchName, `{"file":"app.log","text":"tail"}`)
		default:
			sse(w, map[string]string{"content": "found"}, "stop")
		}
	})
	id := put(t, m, "app.log", "text", blob{saaswire.PiOriginal, "text/x-log", []byte(log.String())})
	turnID, session := startTurn(t, m, saaswire.PiSend{ProfileID: p.ID, Text: "why did it fail?", Attachments: []string{id}}, nil)
	got := watch(t, m, turnID, 0)
	if got.state != saaswire.PiTurnOK || strings.Join(got.tools, ",") != "running,done,running,done,running,done" {
		t.Fatal(got.state, got.code, got.tools)
	}
	if !strings.Contains(seen.bodies[0], readName) || strings.Contains(seen.bodies[0], "NEEDLE") || len(seen.bodies[0]) > 12<<10 {
		t.Fatal("first request", len(seen.bodies[0]))
	}
	for i, want := range map[int]string{1: "70001: 2027-01-01 NEEDLE disk full", 2: "NEEDLE disk full", 3: "长长TAIL"} {
		if !strings.Contains(seen.bodies[i], want) {
			t.Fatalf("result %d misses %q", i, want)
		}
	}
	if answer := lastMessage(t, m, session); len(answer.Blocks) != 4 || answer.Blocks[0].Name != searchName {
		t.Fatalf("%+v", answer.Blocks)
	}
	// An 8 KiB window cannot take the opening of a long name list either way.
	small := fixture(p.BaseURL)
	small.ID, small.ContextWindow, small.MaxTokens = "small", 2600, 2048
	deployProfile(t, m, small)
	wide := put(t, m, "wide.png", "image", blob{saaswire.PiOriginal, "image/png", picture(t, 2000, 2000, 1)})
	rejected(t, m, "pi.start", saaswire.PiSend{ProfileID: small.ID, Text: "see", Attachments: []string{wide}}, "pi_context_small")
	var many []string
	for range 4 {
		many = append(many, put(t, m, "big.png", "image", blob{saaswire.PiOriginal, "image/png", append(picture(t, 8, 8, 2), make([]byte, saaswire.PiMaxView-200)...)}))
	}
	rejected(t, m, "pi.start", saaswire.PiSend{ProfileID: p.ID, Text: "see", Attachments: many}, "pi_attachment_limit")
	rejected(t, m, "pi.start", saaswire.PiSend{ProfileID: p.ID, Text: "see", Attachments: []string{strings.Repeat("0", 32)}}, "pi_attachment_missing")
}

func TestAttachmentProtocols(t *testing.T) {
	requireWorker(t)
	view := picture(t, 40, 30, 9)
	encoded := base64.StdEncoding.EncodeToString(view)
	for _, tc := range []struct{ protocol, reply, stream string }{
		{saaswire.PiCompletions, `{"choices":[{"finish_reason":"stop","message":{"role":"assistant","content":"ok"}}]}`, ""},
		{saaswire.PiResponses, `{"status":"completed","output":[{"type":"message","id":"msg_1","role":"assistant","content":[{"type":"output_text","text":"ok"}]}]}`, responsesSSE},
		{saaswire.PiAnthropic, `{"role":"assistant","stop_reason":"end_turn","content":[{"type":"text","text":"ok"}]}`, anthropicReply},
		{saaswire.PiGoogle, googleJSON, "data: " + googleJSON + "\n\n"},
	} {
		for _, stream := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/%t", tc.protocol, stream), func(t *testing.T) {
				m := New(t.TempDir())
				defer m.Close()
				var seen recorded
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					seen.add(r)
					switch {
					case !stream:
						w.Header().Set("Content-Type", "application/json")
						io.WriteString(w, tc.reply)
					case tc.stream == "":
						sse(w, map[string]string{"content": "ok"}, "stop")
					default:
						w.Header().Set("Content-Type", "text/event-stream")
						io.WriteString(w, tc.stream)
					}
				}))
				defer server.Close()
				p := fixture(server.URL + "/v1")
				p.Protocol, p.Stream = tc.protocol, &stream
				deployProfile(t, m, p)
				id := put(t, m, "a.png", "image", blob{saaswire.PiOriginal, "image/png", view})
				turnID, _ := startTurn(t, m, saaswire.PiSend{ProfileID: p.ID, Text: "what is it?", Attachments: []string{id}}, nil)
				got := watch(t, m, turnID, 0)
				if got.state != saaswire.PiTurnOK || got.text != "ok" {
					t.Fatal(got.state, got.code, got.text)
				}
				body := seen.last()
				var parsed any
				if json.Unmarshal([]byte(body), &parsed) != nil || !strings.Contains(body, encoded) || !strings.Contains(body, "image/png") {
					t.Fatal("image not delivered", body)
				}
			})
		}
	}
}

func TestVision(t *testing.T) {
	requireWorker(t)
	m := New(t.TempDir())
	defer m.Close()
	var seen recorded
	var refuse bool
	p := turnProfile(t, m, func(w http.ResponseWriter, r *http.Request) {
		seen.add(r)
		if refuse {
			w.WriteHeader(400)
			return
		}
		sse(w, map[string]string{"content": "ok"}, "stop")
	})
	vision := func() any {
		list := call(t, m, "pi.profiles", struct{}{})
		if list["attachments"] != true {
			t.Fatal("capability")
		}
		return list["profiles"].([]profileOut)[0].Vision["first"]
	}
	if vision() != visionUnknown || (visionChoices{}).of("x", "openai/GPT-4o") != visionYes || (visionChoices{}).of("x", "deepseek-chat") != visionNo {
		t.Fatal("catalog", vision())
	}
	id := put(t, m, "a.png", "image", blob{saaswire.PiOriginal, "image/png", picture(t, 8, 8, 1)})
	refuse = true
	turnID, session := startTurn(t, m, saaswire.PiSend{ProfileID: p.ID, Model: "first", Text: "see", Attachments: []string{id}}, nil)
	if got := watch(t, m, turnID, 0); got.code != "pi_image_rejected" {
		t.Fatal(got.state, got.code)
	}
	refuse = false
	no := false
	if call(t, m, "pi.vision", saaswire.PiVision{ProfileID: p.ID, Model: "first", Vision: &no})["vision"] != visionNo || vision() != visionNo {
		t.Fatal("owner's word")
	}
	turnID, _ = startTurn(t, m, saaswire.PiSend{ProfileID: p.ID, Model: "first", SessionID: session, Regenerate: true}, nil)
	if got := watch(t, m, turnID, 0); got.state != saaswire.PiTurnOK {
		t.Fatal(got.state, got.code)
	}
	if body := seen.last(); strings.Contains(body, "data:image") || !strings.Contains(body, "不能看图") {
		t.Fatal("picture sent to a model that cannot read it", body)
	}
	if call(t, m, "pi.vision", saaswire.PiVision{ProfileID: p.ID, Model: "first"})["vision"] != visionUnknown {
		t.Fatal("back to the catalog")
	}
}

// inBody is how a path reads in a request: quoted in the system prompt, and
// quoted again with the whole body. Windows separators show the difference.
func inBody(path string) string {
	for range 2 {
		quoted, _ := json.Marshal(path)
		path = strings.Trim(string(quoted), `"`)
	}
	return path
}

// A turn cut off by a restart keeps its files, and a turn that may run commands
// is told where the originals are.
func TestAttachmentInterruptedAndPaths(t *testing.T) {
	requireWorker(t)
	dir := t.TempDir()
	m := New(dir)
	var seen recorded
	started := make(chan struct{})
	var once sync.Once
	p := turnProfile(t, m, func(w http.ResponseWriter, r *http.Request) {
		seen.add(r)
		w.Header().Set("Content-Type", "text/event-stream")
		chunk(w, "half")
		once.Do(func() { close(started) })
		<-r.Context().Done()
	})
	// Registered after the provider, so a failure here still ends the turn first.
	t.Cleanup(m.Close)
	id := put(t, m, "deploy.sh", "text", blob{saaswire.PiOriginal, "text/x-sh", []byte("echo MARKER\n")})
	device := &DeviceTools{Platform: "linux", Specs: []ToolSpec{{"exec_run", "Run a command", json.RawMessage(`{"type":"object","properties":{}}`)}},
		Call:   func(context.Context, string, json.RawMessage) (any, bool) { return "ok", false },
		Notify: func(saaswire.PiToolEvent) {}}
	_, session := startTurn(t, m, saaswire.PiSend{ProfileID: p.ID, ProfileRevision: p.Revision, Text: "run it",
		DeviceMode: "ask", Tools: []string{"exec_run"}, Attachments: []string{id}}, device)
	<-started
	a, err := m.attachment(id)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(seen.last(), inBody(a.path(0))) {
		t.Fatal("original path not given", seen.last())
	}
	m.Close()

	again := New(dir)
	defer again.Close()
	list := call(t, again, "pi.history", saaswire.PiHistory{SessionID: session})["messages"].([]message)
	if len(list) != 2 || len(list[0].Attachments) != 1 || list[1].State != saaswire.PiTurnInterrupted {
		t.Fatalf("%+v", list)
	}
	if got := download(t, again, id, 0); string(got) != "echo MARKER\n" {
		t.Fatalf("%q", got)
	}
}

// Only the newest pictures of a long conversation are sent again.
func TestAttachmentOldPictures(t *testing.T) {
	requireWorker(t)
	m := New(t.TempDir())
	defer m.Close()
	var seen recorded
	p := turnProfile(t, m, func(w http.ResponseWriter, r *http.Request) {
		seen.add(r)
		sse(w, map[string]string{"content": "ok"}, "stop")
	})
	session := ""
	for turn := range 3 {
		var ids []string
		for i := range 10 {
			name := fmt.Sprintf("p%d-%d.png", turn, i)
			ids = append(ids, put(t, m, name, "image", blob{saaswire.PiOriginal, "image/png", picture(t, 8, 8, uint8(turn*10+i+1))}))
		}
		turnID, next := startTurn(t, m, saaswire.PiSend{ProfileID: p.ID, SessionID: session, Text: "more", Attachments: ids}, nil)
		session = next
		if got := watch(t, m, turnID, 0); got.state != saaswire.PiTurnOK {
			t.Fatal(got.state, got.code)
		}
	}
	last := seen.last()
	if n := strings.Count(last, "data:image/png;base64,"); n != 20 {
		t.Fatal("pictures sent", n)
	}
	if !strings.Contains(last, "p0-0.png」已省略") || strings.Contains(last, "p2-9.png」已省略") {
		t.Fatal("wrong pictures left out", last[:min(len(last), 2000)])
	}
}

// A message of many large photos fits a model the catalog knows. The owner's
// own context size wins, and an unknown model keeps the small default.
func TestAttachmentContextWindow(t *testing.T) {
	requireWorker(t)
	if modelTable()["gpt-4o"].Context <= 32768 {
		t.Fatal("catalog lost gpt-4o")
	}
	for name, c := range map[string]struct {
		model   string
		context int
		code    string
	}{
		"catalog": {"gpt-4o", 0, ""},
		"vendor":  {"openai/GPT-4o", 0, ""},
		"owner":   {"gpt-4o", 16000, "pi_context_small"},
		"unknown": {"house-model", 0, "pi_context_small"},
		"raised":  {"house-model", 200000, ""},
	} {
		t.Run(name, func(t *testing.T) {
			m := New(t.TempDir())
			defer m.Close()
			var seen recorded
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				seen.add(r)
				sse(w, map[string]string{"content": "ok"}, "stop")
			}))
			defer server.Close()
			p := fixture(server.URL + "/v1")
			p.Models, p.DefaultModel, p.ModelNames, p.ContextWindow = []string{c.model}, c.model, nil, c.context
			deployProfile(t, m, p)
			var ids []string
			for i := range 10 {
				ids = append(ids, put(t, m, fmt.Sprintf("%d.png", i), "image", blob{saaswire.PiOriginal, "image/png", picture(t, 2000, 1500, uint8(i+1))}))
			}
			send := saaswire.PiSend{ProfileID: p.ID, Text: "ten photos", Attachments: ids}
			if c.code != "" {
				rejected(t, m, "pi.start", send, c.code)
				return
			}
			turnID, _ := startTurn(t, m, send, nil)
			if got := watch(t, m, turnID, 0); got.state != saaswire.PiTurnOK {
				t.Fatal(got.state, got.code)
			}
			if n := strings.Count(seen.last(), "data:image/png;base64,"); n != 10 {
				t.Fatal("pictures sent", n)
			}
		})
	}
}

// A command can still use a file sent in an earlier message.
func TestAttachmentPathsAfterTurn(t *testing.T) {
	requireWorker(t)
	m := New(t.TempDir())
	var seen recorded
	p := turnProfile(t, m, func(w http.ResponseWriter, r *http.Request) {
		seen.add(r)
		sse(w, map[string]string{"content": "ok"}, "stop")
	})
	t.Cleanup(m.Close)
	id := put(t, m, "deploy.sh", "text", blob{saaswire.PiOriginal, "text/x-sh", []byte("echo MARKER\n")})
	turnID, session := startTurn(t, m, saaswire.PiSend{ProfileID: p.ID, Text: "keep this", Attachments: []string{id}}, nil)
	watch(t, m, turnID, 0)
	device := &DeviceTools{Platform: "linux", Specs: []ToolSpec{{"exec_run", "Run a command", json.RawMessage(`{"type":"object","properties":{}}`)}},
		Call:   func(context.Context, string, json.RawMessage) (any, bool) { return "ok", false },
		Notify: func(saaswire.PiToolEvent) {}}
	turnID, _ = startTurn(t, m, saaswire.PiSend{ProfileID: p.ID, ProfileRevision: p.Revision, SessionID: session, Text: "put that file in the project",
		DeviceMode: "ask", Tools: []string{"exec_run"}}, device)
	watch(t, m, turnID, 0)
	a, err := m.attachment(id)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(seen.last(), inBody(a.path(0))) {
		t.Fatal("earlier original not given", seen.last())
	}
}

// The first command after a crash may be the next upload: cleaning up then must
// still see the conversation its draft is about to restore.
func TestAttachmentSurvivesUploadAfterCrash(t *testing.T) {
	m := New(t.TempDir())
	call(t, m, "pi.sessions", struct{}{})
	text := blob{saaswire.PiOriginal, "text/plain", []byte("hello")}
	kept := put(t, m, "kept.txt", "text", text)
	a, err := m.attachment(kept)
	if err != nil {
		t.Fatal(err)
	}
	turnID := strings.Repeat("1", 32)
	if err := m.bind(t.Context(), "lost", turnID, []attachment{a}, false); err != nil {
		t.Fatal(err)
	}
	d := draft{
		Session: thread{summary: summary{ID: "lost", Title: "lost", ProfileID: "gateway", Model: "second"}, Destination: strings.Repeat("a", 64)},
		Turn:    turn{ID: turnID, User: "question", Assistant: "half", State: saaswire.PiTurnInterrupted},
	}
	if err := m.save(t.Context(), draftFile(turnID), d, maxThread); err != nil {
		t.Fatal(err)
	}
	again := New(filepath.Dir(m.dir))
	call(t, again, "pi.attach.begin", beginInput("next.txt", "text", text))
	list := call(t, again, "pi.history", saaswire.PiHistory{SessionID: "lost"})["messages"].([]message)
	if len(list) != 2 || len(list[0].Attachments) != 1 {
		t.Fatalf("%+v", list)
	}
	if got := download(t, again, kept, 0); string(got) != "hello" {
		t.Fatalf("%q", got)
	}
}
