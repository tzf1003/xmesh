package saaspi

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/tzf1003/xmesh/internal/saaswire"
)

// The per-file safety limit rejects an append atomically. It never trims old turns.
const maxThread = 128 << 20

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
	return m.save(ctx, threadFile(s.ID), s, maxThread)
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
	err := m.load(threadFile(id), maxThread, &s)
	if errors.Is(err, os.ErrNotExist) {
		return s, ErrInvalid
	}
	if err != nil || s.ID != id || s.Turns != len(s.History) || s.Turns == 0 || !saaswire.PiTitleValid(s.Title) || !saaswire.PiModelValid(s.Model) || len(s.Destination) != 64 {
		return s, ErrState
	}
	for _, t := range s.History {
		if !validText(t.User, maxInput) || !validText(t.Assistant, maxReply) {
			return s, ErrState
		}
	}
	return s, nil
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
func (m *Manager) sessions(ctx context.Context, q saaswire.PiSessions) (result, error) {
	entries, err := os.ReadDir(m.dir)
	if err != nil {
		return nil, ErrState
	}
	list := []summary{}
	query := strings.ToLower(strings.TrimSpace(q.Query))
	for _, f := range entries {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		id, ok := strings.CutPrefix(f.Name(), "thread-")
		if !ok {
			continue
		}
		id, ok = strings.CutSuffix(id, ".json")
		if !ok {
			continue
		}
		s, err := m.thread(id)
		if err != nil {
			return nil, err
		}
		if (q.ProfileID == "" || s.ProfileID == q.ProfileID) && s.matches(query) {
			list = append(list, s.summary)
		}
	}
	slices.SortFunc(list, func(a, b summary) int {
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
	Role  string        `json:"role"`
	Text  string        `json:"text"`
	Calls []toolReceipt `json:"calls,omitzero"`
}

func (m *Manager) history(q saaswire.PiHistory) (result, error) {
	s, err := m.thread(q.SessionID)
	if err != nil {
		return nil, err
	}
	entries, err := m.receipts(s)
	if err != nil {
		return nil, err
	}
	end := s.Turns * 2
	if q.Before != 0 {
		end = min(end, q.Before)
	}
	if q.Limit == 0 {
		q.Limit = 64
	}
	messages := []message{}
	budget := saaswire.MaxMessage - 4096
	for i := end - 1; i >= 0 && len(messages) < q.Limit; i-- {
		t := s.History[i/2]
		v := message{Role: "user", Text: t.User}
		if i%2 == 1 {
			v = message{Role: "assistant", Text: t.Assistant, Calls: entries[i/2]}
		}
		raw, _ := json.Marshal(v)
		budget -= len(raw) + 1
		if budget < 0 {
			break
		}
		messages = append(messages, v)
	}
	slices.Reverse(messages)
	return result{"session": s.summary, "messages": messages, "next_before": end - len(messages), "total": s.Turns * 2}, nil
}
func (m *Manager) rename(ctx context.Context, p saaswire.PiRename) (result, error) {
	s, err := m.thread(p.SessionID)
	if err != nil {
		return nil, err
	}
	s.Title = strings.TrimSpace(p.Title)
	s.UpdatedAt = time.Now().UTC()
	return result{"session": s.summary}, m.saveThread(ctx, s)
}
func (m *Manager) deleteThread(p saaswire.PiSession) (result, error) {
	if _, err := m.thread(p.SessionID); err != nil {
		return nil, err
	}
	if err := os.Remove(filepath.Join(m.dir, receiptFile(p.SessionID))); err != nil && !os.IsNotExist(err) {
		return nil, ErrState
	}
	if os.Remove(filepath.Join(m.dir, threadFile(p.SessionID))) != nil {
		return nil, ErrState
	}
	return result{"ok": true}, nil
}

// Budget conservatively in UTF-8 bytes plus role delimiters. Preserve complete
// user/assistant pairs and reserve space for the system prompt and output.
func recent(p saaswire.PiProfile, text string, h []turn) ([]turn, error) {
	window := p.ContextWindow
	if window == 0 {
		window = max(32768, p.OutputTokens()+maxInput+128)
	}
	left := window - p.OutputTokens() - 128 - len(text)
	if left < 0 {
		return nil, ErrInvalid
	}
	i := len(h)
	for i > 0 {
		t := h[i-1]
		left -= len(t.User) + len(t.Assistant) + 16
		if left < 0 {
			break
		}
		i--
	}
	return h[i:], nil
}
