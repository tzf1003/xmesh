package saaspi

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/tzf1003/xmesh/internal/saaswire"
)

// The per-file safety limit rejects an append atomically. It never trims old turns.
const maxThread = 128 << 20

// historyBudget leaves room in one management reply for everything around the
// messages. One message may use all of it.
const historyBudget = saaswire.MaxMessage - 32<<10

type summary struct {
	ID        string    `json:"id"`
	Title     string    `json:"title"`
	ProfileID string    `json:"profile_id"`
	Model     string    `json:"model"`
	UpdatedAt time.Time `json:"updated_at"`
	Turns     int       `json:"turns"`
	ParentID  string    `json:"parent_id,omitempty"`
}
type thread struct {
	summary
	Destination string `json:"destination"`
	History     []turn `json:"history"`
}

func threadFile(id string) string { return "thread-" + id + ".json" }

// Older Agents strictly decode every thread-*.json and fail the whole list on
// one unknown field. Automatic updates can roll back to them, so sessions with
// turn records live under another name and shadow the thread file.
func chatFile(id string) string { return "chat-" + id + ".json" }
func titleOf(text string) string {
	text = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, text)
	r := []rune(strings.TrimSpace(text))
	if len(r) == 0 {
		return "Pi"
	}
	return string(r[:min(len(r), 60)])
}
func (m *Manager) saveThread(ctx context.Context, s thread) error {
	s.Turns = len(s.History)
	name := threadFile(s.ID)
	_, err := os.Lstat(filepath.Join(m.dir, chatFile(s.ID)))
	if err == nil || slices.ContainsFunc(s.History, func(t turn) bool { return t.State != "" }) {
		name = chatFile(s.ID)
	}
	return m.save(ctx, name, s, maxThread)
}
func (m *Manager) migrate(ctx context.Context) error {
	old, err := m.read()
	if err != nil || len(old.History) == 0 {
		return err
	}
	info, err := os.Lstat(filepath.Join(m.dir, "session.json"))
	if err != nil {
		return ErrState
	}
	s := thread{summary: summary{ID: "legacy", ProfileID: "legacy", Title: titleOf(old.History[0].User), Model: old.Model, UpdatedAt: info.ModTime().UTC()}, Destination: old.Destination, History: old.History}
	if err = m.saveThread(ctx, s); err != nil {
		return err
	}
	// Retain the v1 selection while making deletion of the imported copy effective.
	old.History = nil
	old.Destination = ""
	return m.save(ctx, "session.json", old, maxState)
}
func (m *Manager) thread(id string) (thread, error) {
	var s thread
	err := m.load(chatFile(id), maxThread, &s)
	if errors.Is(err, os.ErrNotExist) {
		err = m.load(threadFile(id), maxThread, &s)
	}
	if errors.Is(err, os.ErrNotExist) {
		return s, ErrInvalid
	}
	if err != nil || s.ID != id || s.Turns != len(s.History) || s.Turns == 0 || !saaswire.PiTitleValid(s.Title) || !saaswire.PiModelValid(s.Model) || len(s.Destination) != 64 {
		return s, ErrState
	}
	for _, t := range s.History {
		if !t.valid() {
			return s, ErrState
		}
	}
	return s, nil
}

func (t turn) valid() bool {
	if !validText(t.User, maxInput) {
		return false
	}
	switch t.State {
	case "":
		return validText(t.Assistant, maxReply)
	case saaswire.PiTurnOK, saaswire.PiTurnLength, saaswire.PiTurnStopped, saaswire.PiTurnFailed, saaswire.PiTurnInterrupted:
		return len(t.Assistant) <= maxTurnText && utf8.ValidString(t.Assistant) && !strings.ContainsRune(t.Assistant, 0)
	}
	return false
}

// calls lists the tool outcomes of a recorded turn, like a pi.send receipt.
func (t turn) calls() []toolReceipt {
	var out []toolReceipt
	for _, b := range t.Blocks {
		if b.Type == "tool" {
			out = append(out, toolReceipt{b.Name, b.State})
		}
	}
	return out
}

// Older Agents strictly decode every thread when listing sessions. Keep
// receipts separate and index by the immutable position of the user question.
func receiptFile(id string) string { return "calls-" + id + ".json" }

func (m *Manager) receipts(s thread) (map[int][]toolReceipt, error) {
	entries := make(map[int][]toolReceipt)
	err := m.load(receiptFile(s.ID), maxThread, &entries)
	if errors.Is(err, os.ErrNotExist) {
		return entries, nil
	}
	if err != nil || entries == nil {
		return nil, ErrState
	}
	for index, calls := range entries {
		if index < 0 || index >= s.Turns || calls == nil || len(calls) > maxToolCalls {
			return nil, ErrState
		}
		for _, receipt := range calls {
			if saaswire.PiToolKind(receipt.Name) == "" || receipt.State != "done" && receipt.State != "error" && receipt.State != "denied" {
				return nil, ErrState
			}
		}
	}
	return entries, nil
}
func (s thread) matches(query string) bool {
	if query == "" || strings.Contains(strings.ToLower(s.Title+" "+s.Model), query) {
		return true
	}
	for _, t := range s.History {
		if strings.Contains(strings.ToLower(t.User), query) || strings.Contains(strings.ToLower(t.Assistant), query) {
			return true
		}
	}
	return false
}

// sessionView adds the running turn, if any, to a session summary.
type sessionView struct {
	summary
	TurnID string `json:"turn_id,omitempty"`
	State  string `json:"state,omitempty"`
}

func (m *Manager) sessions(ctx context.Context, q saaswire.PiSessions) (result, error) {
	entries, err := os.ReadDir(m.dir)
	if err != nil {
		return nil, ErrState
	}
	list := []sessionView{}
	seen := map[string]bool{}
	live := m.liveSessions()
	query := strings.ToLower(strings.TrimSpace(q.Query))
	for _, f := range entries {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		id, ok := strings.CutPrefix(f.Name(), "thread-")
		if !ok {
			id, ok = strings.CutPrefix(f.Name(), "chat-")
		}
		if !ok {
			continue
		}
		id, ok = strings.CutSuffix(id, ".json")
		if !ok || seen[id] {
			continue
		}
		seen[id] = true
		s, err := m.thread(id)
		if err != nil {
			return nil, err
		}
		if (q.ProfileID == "" || s.ProfileID == q.ProfileID) && s.matches(query) {
			v := sessionView{summary: s.summary}
			if t, ok := live[id]; ok {
				v.TurnID, v.State, v.UpdatedAt = t.TurnID, t.State, t.UpdatedAt
				v.Title, v.Model = t.Title, t.Model
			}
			list = append(list, v)
		}
	}
	// A first turn has no file until it ends.
	for id, v := range live {
		if !seen[id] && (q.ProfileID == "" || v.ProfileID == q.ProfileID) && (query == "" || strings.Contains(strings.ToLower(v.Title+" "+v.Model), query)) {
			list = append(list, v)
		}
	}
	slices.SortFunc(list, func(a, b sessionView) int {
		if n := b.UpdatedAt.Compare(a.UpdatedAt); n != 0 {
			return n
		}
		return strings.Compare(a.ID, b.ID)
	})
	if q.Limit == 0 {
		q.Limit = 100
	}
	start := min(q.Offset, len(list))
	end := min(start+q.Limit, len(list))
	out := result{"sessions": list[start:end], "total": len(list)}
	if end < len(list) {
		out["next_offset"] = end
	}
	return out, nil
}

type message struct {
	Role   string        `json:"role"`
	Text   string        `json:"text"`
	Calls  []toolReceipt `json:"calls,omitzero"`
	State  string        `json:"state,omitempty"`
	Error  string        `json:"error,omitempty"`
	Blocks []block       `json:"blocks,omitempty"`
	// Truncated marks a message that did not fit; the device still has all of it.
	Truncated bool `json:"truncated,omitempty"`
	// Attachments are the files of a question. AutoText marks a question whose
	// text only names them.
	Attachments []result `json:"attachments,omitempty"`
	AutoText    bool     `json:"auto_text,omitempty"`
}

// fit sends the words once and, only if a message is still larger than limit,
// drops tool detail and then shortens the longest text.
func (v message) fit(limit int) (message, int) {
	if len(v.Blocks) > 0 {
		v.Text = "" // The blocks hold the same words in order.
	}
	size := func() int { raw, _ := saaswire.Marshal(v); return len(raw) }
	n := size()
	if n <= limit {
		return v, n
	}
	v.Truncated = true
	v.Blocks = slices.Clone(v.Blocks)
	for i := range v.Blocks {
		v.Blocks[i].Output = ""
	}
	if n = size(); n <= limit {
		return v, n
	}
	for i := range v.Blocks {
		v.Blocks[i].Arguments = nil
	}
	for n = size(); n > limit; n = size() {
		longest := &v.Text
		for i := range v.Blocks {
			if len(v.Blocks[i].Text) > len(*longest) {
				longest = &v.Blocks[i].Text
			}
		}
		if len(*longest) > 16 {
			*longest = strings.ToValidUTF8((*longest)[:len(*longest)*3/4], "") + "…"
			continue
		}
		// Only tool records are left, carried over many redos. Keep the newest.
		v.Blocks = v.Blocks[(len(v.Blocks)+1)/2:]
		v.Calls = v.Calls[(len(v.Calls)+1)/2:]
	}
	return v, n
}

func (m *Manager) history(q saaswire.PiHistory) (result, error) {
	live, running := m.liveSession(q.SessionID)
	s, err := m.thread(q.SessionID)
	if err != nil {
		if !running || live.base > 0 {
			return nil, err
		}
		s = thread{summary: live.summary}
	}
	if running {
		// A rename or model switch is not on disk until the turn ends.
		s.Title, s.Model = live.Title, live.Model
	}
	entries, err := m.receipts(s)
	if err != nil {
		return nil, err
	}
	carried, err := m.sessionFiles(s.ID)
	if err != nil {
		return nil, err
	}
	// The running turn may replace the last one, which the browser then omits.
	count := s.Turns
	if running {
		count = min(count, live.base)
	}
	end := count * 2
	if q.Before != 0 {
		end = min(end, q.Before)
	}
	if q.Limit == 0 {
		q.Limit = 64
	}
	messages := []message{}
	budget := historyBudget
	var inFlight result
	if running {
		inFlight = result{"turn_id": live.turnID, "state": live.state, "user": live.user}
		if f, ok := carried.Turns[live.turnID]; ok {
			inFlight["attachments"], inFlight["auto_text"] = views(m.turnAttachments(f)), f.Auto
		}
		raw, _ := saaswire.Marshal(inFlight)
		budget -= len(raw)
	}
	// Any one message fits an empty page, so paging always moves.
	largest := budget - 1
	for i := end - 1; i >= 0 && len(messages) < q.Limit; i-- {
		t := s.History[i/2]
		v := message{Role: "user", Text: t.User}
		if f, ok := carried.Turns[t.ID]; ok && t.ID != "" && i%2 == 0 {
			v.Attachments, v.AutoText = views(m.turnAttachments(f)), f.Auto
		}
		if i%2 == 1 {
			v = message{Role: "assistant", Text: t.Assistant, Calls: entries[i/2], State: t.State, Error: t.Error, Blocks: t.Blocks}
			if len(t.Blocks) > 0 {
				v.Calls = t.calls()
			}
		}
		v, size := v.fit(largest)
		budget -= size + 1
		if budget < 0 {
			break
		}
		messages = append(messages, v)
	}
	slices.Reverse(messages)
	out := result{"session": s.summary, "messages": messages, "next_before": end - len(messages), "total": count * 2}
	if running {
		out["turn"] = inFlight
	}
	return out, nil
}
func (m *Manager) rename(ctx context.Context, p saaswire.PiRename) (result, error) {
	title := strings.TrimSpace(p.Title)
	live, running := m.liveSession(p.SessionID)
	if running {
		m.retitle(live.turnID, title)
	}
	s, err := m.thread(p.SessionID)
	if err != nil {
		if running && live.base == 0 {
			live.summary.Title = title
			return result{"session": live.summary}, nil
		}
		return nil, err
	}
	s.Title = title
	s.UpdatedAt = time.Now().UTC()
	return result{"session": s.summary}, m.saveThread(ctx, s)
}
func (m *Manager) deleteThread(p saaswire.PiSession) (result, error) {
	if m.sessionBusy(p.SessionID) {
		return nil, errBusy
	}
	if _, err := m.thread(p.SessionID); err != nil {
		return nil, err
	}
	if err := m.forgetFiles(p.SessionID); err != nil {
		return nil, err
	}
	// The thread file goes last: while it exists the session stays listed.
	for _, name := range []string{receiptFile(p.SessionID), chatFile(p.SessionID), threadFile(p.SessionID)} {
		if err := os.Remove(filepath.Join(m.dir, name)); err != nil && !os.IsNotExist(err) {
			return nil, ErrState
		}
	}
	return result{"ok": true}, nil
}

// originals names the attached files of the conversation still in context.
func (t task) originals() []wireFile {
	var out []wireFile
	for _, a := range t.files {
		out = append(out, wireFile{a.Name, a.path(a.part(saaswire.PiOriginal))})
	}
	return out
}

type modelInput struct {
	text    string
	parts   []wirePart
	history []wireTurn
	// files are every upload the request draws on.
	files  []attachment
	reader *attachmentTools
}

// compose fits a message, its files and as much history as there is room for
// into the context. Budget conservatively in UTF-8 bytes plus role delimiters,
// preserve complete user/assistant pairs and reserve space for the system
// prompt and output.
func (m *Manager) compose(p saaswire.PiProfile, text string, auto bool, files []attachment, history []turn, carried sessionFiles, output int, vision bool) (modelInput, error) {
	// A turn that failed before writing anything has nothing to replay.
	type earlier struct {
		turn
		files []attachment
		auto  bool
	}
	h := make([]earlier, 0, len(history))
	c := &composer{vision: vision}
	var all []attachment
	for _, t := range history {
		if t.Assistant == "" {
			continue
		}
		e := earlier{turn: t}
		if f, ok := carried.Turns[t.ID]; ok && t.ID != "" {
			e.files, e.auto = m.turnAttachments(f), f.Auto
			all = append(all, e.files...)
		}
		h = append(h, e)
	}
	all = append(all, files...)
	c.labelled(all)
	window := p.ContextWindow
	if window == 0 {
		window = max(32768, output+maxInput+128)
	}
	c.left = window - output - 128
	c.half = c.left / 2
	var out modelInput
	if len(files) == 0 {
		out.text = text
		if c.left -= len(text); c.left < 0 {
			return out, ErrInvalid
		}
	} else {
		question := text
		if auto {
			question = ""
		}
		parts, cost, ok := c.message(question, files, true)
		if !ok {
			return out, errContextSmall
		}
		c.left -= cost
		out.text, out.parts = flatten(parts)
		out.files = files
	}
	var replay []wireTurn
	var used []attachment
	for i := len(h) - 1; i >= 0; i-- {
		t := h[i]
		v := wireTurn{User: t.User, Assistant: t.Assistant}
		left := c.left - len(t.Assistant) - 16
		if len(t.files) == 0 {
			left -= len(t.User)
		} else {
			question := t.User
			if t.auto {
				question = ""
			}
			c.left = left
			parts, cost, ok := c.message(question, t.files, false)
			if !ok {
				break
			}
			left -= cost
			v.User, v.Parts = flatten(parts)
		}
		if left < 0 {
			break
		}
		c.left = left
		replay = append(replay, v)
		used = append(used, t.files...)
	}
	slices.Reverse(replay)
	out.history = replay
	out.files = append(used, out.files...)
	if c.partial {
		out.reader = newAttachmentTools(c, all)
	}
	return out, nil
}
