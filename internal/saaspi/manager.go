// Package saaspi runs text conversations on the device selected by the
// authenticated owner management channel. Each binding owns a state directory.
package saaspi

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	maxInput   = 16 << 10
	maxReply   = 32 << 10
	maxHistory = 64 << 10
	maxTurns   = 12
	chatLimit  = 75 * time.Second
)

// codeError is a fixed, classified failure that may cross the device boundary.
type codeError string

func (c codeError) Error() string { return string(c) }

var workerFailures = map[string]bool{
	"pi_auth": true, "pi_rate_limited": true, "pi_model_missing": true, "pi_request_rejected": true,
	"pi_provider_unavailable": true, "pi_timeout": true, "pi_tool_limit": true, "pi_failed": true, "pi_image_rejected": true,
}

// Return only fixed errors across the device boundary. In particular, SDK
// errors can contain provider headers, URLs and parts of the conversation.
var (
	ErrNotConfigured = errors.New("pi_not_configured")
	ErrInvalid       = errors.New("invalid_request")
	ErrState         = errors.New("pi: private state unavailable")
	ErrWorker        = errors.New("pi: worker unavailable")
	ErrChat          = errors.New("pi_failed")
)

type Manager struct {
	dir    string
	mu     sync.Mutex
	active map[string]flight
	// Turns started with pi.start run under the manager, not under a request.
	turns   map[string]*liveTurn
	holders int
	lock    *os.File
	running sync.WaitGroup
	base    context.Context
	close   context.CancelCauseFunc
	files   store
}

// New takes the device's private per-account directory, never a remote path.
func New(stateDir string) *Manager {
	m := &Manager{}
	m.base, m.close = context.WithCancelCause(context.Background())
	root, err := filepath.Abs(stateDir)
	if err == nil && stateDir != "" && filepath.Dir(root) != root {
		m.dir = filepath.Join(root, "pi")
	}
	return m
}

// Configure saves the selection even if the device operator has yet to install
// credentials. Changing either field starts a new conversation.
func (m *Manager) Configure(provider, model string) error {
	if !validModel(provider, model) {
		return ErrInvalid
	}
	return m.update(context.Background(), func(s *session) error {
		if s.Provider != provider || s.Model != model {
			*s = session{Provider: provider, Model: model}
		}
		return nil
	})
}

// Model returns the last committed selection, or two empty strings if absent
// or unreadable. Atomic publication lets status reads proceed during Chat.
func (m *Manager) Model() (provider, model string) {
	s, err := m.read()
	if err != nil {
		return "", ""
	}
	return s.Provider, s.Model
}

func validText(text string, limit int) bool {
	return len(text) <= limit && utf8.ValidString(text) && strings.TrimSpace(text) != "" && !strings.ContainsRune(text, 0)
}

// Chat commits both halves of one complete turn together. The deadline also
// covers contention with another process using the same binding.
func (m *Manager) Chat(ctx context.Context, text string) (string, error) {
	if !validText(text, maxInput) {
		return "", ErrInvalid
	}
	ctx, cancel := context.WithTimeout(ctx, chatLimit)
	defer cancel()
	var reply string
	err := m.update(ctx, func(s *session) error {
		base, key, err := credentials(s.Provider)
		if err != nil {
			return err
		}
		// Changing a local endpoint must not forward the old conversation.
		destination := fmt.Sprintf("%x", sha256.Sum256([]byte(base)))
		if destination != s.Destination {
			s.History = nil
			s.Destination = destination
		}
		if strings.Contains(text, key) {
			return ErrInvalid
		}
		var history []wireTurn
		for _, v := range s.History {
			history = append(history, wireTurn{User: v.User, Assistant: v.Assistant})
		}
		reply, err = m.run(ctx, request{
			Provider: s.Provider, Model: s.Model, BaseURL: base, APIKey: key,
			History: history, Text: text,
		})
		if err != nil {
			return err
		}
		s.append(turn{User: text, Assistant: reply})
		return nil
	})
	if err != nil {
		return "", err
	}
	return reply, nil
}

// Reset forgets all turns, retaining the selected provider and model.
func (m *Manager) Reset() error {
	return m.update(context.Background(), func(s *session) error {
		s.History = nil
		s.Destination = ""
		return nil
	})
}
