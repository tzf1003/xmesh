package saaspi

import (
	"context"
	"encoding/hex"
	stdjson "encoding/json"
	json "encoding/json/v2"
	"io"
	"os"
	"path/filepath"
	"runtime"

	"github.com/tzf1003/xmesh/internal/atomicfile"
	"github.com/tzf1003/xmesh/internal/filelock"
	"github.com/tzf1003/xmesh/internal/privdir"
)

const maxState = 512 << 10 // Includes JSON escapes for a full history.

// A turn committed whole by pi.send or pi.chat has only the two texts. A
// device-owned turn also records how it ended and what happened in order.
type turn struct {
	// ID is the device-owned turn that last wrote this entry.
	ID        string  `json:"id,omitzero"`
	User      string  `json:"user"`
	Assistant string  `json:"assistant"`
	State     string  `json:"state,omitzero"`
	Error     string  `json:"error,omitzero"`
	Blocks    []block `json:"blocks,omitzero"`
}

type block struct {
	Type      string             `json:"type"` // text or tool
	Text      string             `json:"text,omitzero"`
	Call      int                `json:"call,omitzero"`
	Name      string             `json:"name,omitzero"`
	State     string             `json:"state,omitzero"`
	Arguments stdjson.RawMessage `json:"arguments,omitzero"`
	Output    string             `json:"output,omitzero"`
}

type session struct {
	Provider    string `json:"provider"`
	Model       string `json:"model"`
	Destination string `json:"destination,omitempty"`
	History     []turn `json:"history,omitempty"`
}

func (s *session) append(t turn) {
	s.History = append(s.History, t)
	for len(s.History) > maxTurns || s.size() > maxHistory {
		s.History = s.History[1:]
	}
}

func (s session) size() int {
	n := 0
	for _, t := range s.History {
		n += len(t.User) + len(t.Assistant)
	}
	return n
}

func (s session) valid() bool {
	if !validModel(s.Provider, s.Model) || len(s.History) > maxTurns || s.size() > maxHistory {
		return false
	}
	if len(s.History) == 0 {
		return s.Destination == ""
	}
	if d, err := hex.DecodeString(s.Destination); err != nil || len(d) != 32 {
		return false
	}
	for _, t := range s.History {
		if !validText(t.User, maxInput) || !validText(t.Assistant, maxReply) {
			return false
		}
	}
	return true
}

func regular(info os.FileInfo) bool {
	return info.Mode().IsRegular() && (runtime.GOOS == "windows" || info.Mode().Perm()&0077 == 0)
}

func (m *Manager) checkDir(create bool) error {
	if m.dir == "" {
		return ErrState
	}
	for _, path := range []string{filepath.Dir(m.dir), m.dir} {
		info, err := os.Lstat(path)
		if os.IsNotExist(err) && create {
			if privdir.Ensure(path) != nil {
				return ErrState
			}
		} else if err != nil || !info.IsDir() {
			return ErrState
		}
	}
	if privdir.Verify(m.dir) != nil {
		return ErrState
	}
	return nil
}

func (m *Manager) read() (session, error) {
	if m.checkDir(false) != nil {
		return session{}, ErrState
	}
	path := filepath.Join(m.dir, "session.json")
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return session{}, nil
	}
	if err != nil || !regular(info) || info.Size() > maxState {
		return session{}, ErrState
	}
	f, err := atomicfile.Open(path)
	if err != nil {
		return session{}, ErrState
	}
	defer f.Close()
	var s session
	raw, err := io.ReadAll(io.LimitReader(f, maxState+1))
	if err != nil || len(raw) > maxState || json.Unmarshal(raw, &s, json.RejectUnknownMembers(true)) != nil || !s.valid() {
		return session{}, ErrState
	}
	return s, nil
}

// Hold the binding lock across inference as well as publication. Reset and
// Configure cannot race a late reply, even from a second Manager or process.
func (m *Manager) update(ctx context.Context, apply func(*session) error) error {
	return m.locked(ctx, func() error {
		s, err := m.read()
		if err != nil {
			return err
		}
		if err := apply(&s); err != nil || s.Provider == "" {
			return err
		}
		raw, err := json.Marshal(s)
		if err != nil || len(raw) > maxState || !s.valid() {
			return ErrState
		}
		return m.publish(ctx, "session.json", raw)
	})
}

func (m *Manager) locked(ctx context.Context, apply func() error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := m.checkDir(true); err != nil {
		return err
	}
	path := filepath.Join(m.dir, "session.lock")
	if info, err := os.Lstat(path); !os.IsNotExist(err) && (err != nil || !regular(info)) {
		return ErrState
	}
	wait, cancel := context.WithTimeout(ctx, chatLimit)
	defer cancel()
	lock, err := filelock.Acquire(wait, path)
	if err != nil {
		if wait.Err() != nil {
			return wait.Err()
		}
		return ErrState
	}
	defer lock.Close()
	return apply()
}

func (m *Manager) publish(ctx context.Context, name string, raw []byte) error {
	f, err := os.CreateTemp(m.dir, ".session-*")
	if err != nil {
		return ErrState
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(raw); err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err != nil || closeErr != nil {
		return ErrState
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if atomicfile.Replace(f.Name(), filepath.Join(m.dir, name)) != nil {
		return ErrState
	}
	return nil
}
