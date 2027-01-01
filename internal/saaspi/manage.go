package saaspi

import (
	"context"
	"crypto/rand"
	"errors"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/tzf1003/xmesh/internal/saaswire"
)

var errBusy = errors.New("agent_busy")
var errConflict = errors.New("revision_conflict")

type flight struct {
	profile, session string
	cancel           context.CancelFunc
	// revoke ends a device-owned turn whose profile changed underneath it.
	revoke     context.CancelFunc
	committing bool
	pending    *approval
	// idle marks a device-owned turn that waits for its owner and holds no
	// concurrency slot. limit is what it needs to get one back.
	idle  bool
	limit int
}

func (m *Manager) begin(id string, f flight, limit int) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.active == nil {
		m.active = map[string]flight{}
	}
	if _, ok := m.active[id]; ok {
		return errBusy
	}
	for _, other := range m.active {
		if f.session != "" && f.session == other.session {
			return errBusy
		}
	}
	f.limit = limit
	if m.slotsUsed(f.profile) >= limit {
		return errBusy
	}
	m.active[id] = f
	return nil
}

// slotsUsed counts the turns of a profile that may be asking the model. A
// device-owned turn waiting for its owner asks nothing and may wait a day.
// maxLiveTurns still bounds those. The caller holds m.mu.
func (m *Manager) slotsUsed(profile string) (n int) {
	for _, f := range m.active {
		if f.profile == profile && !f.idle {
			n++
		}
	}
	return n
}

// unpark waits until a confirmed turn may ask the model again.
func (m *Manager) unpark(ctx context.Context, id string) bool {
	for {
		m.mu.Lock()
		f, ok := m.active[id]
		free := ok && m.slotsUsed(f.profile) < f.limit
		if free {
			f.idle = false
			m.active[id] = f
		}
		m.mu.Unlock()
		if free || !ok {
			return free
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(200 * time.Millisecond):
		}
	}
}
func (m *Manager) finish(id string) { m.mu.Lock(); delete(m.active, id); m.mu.Unlock() }
func (m *Manager) cancelProfile(profile string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, f := range m.active {
		if f.profile != profile {
			continue
		}
		if f.revoke != nil {
			f.revoke()
		} else {
			f.cancel()
		}
	}
}
func (m *Manager) stop(id string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	f, ok := m.active[id]
	if !ok || f.committing {
		return false
	}
	f.cancel()
	return true
}
func (m *Manager) beginCommit(id string, ctx context.Context) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	f, ok := m.active[id]
	if !ok || ctx.Err() != nil {
		return false
	}
	f.committing = true
	m.active[id] = f
	return true
}

// Manage is called only after owner-channel authorization. Parse again here so
// a direct caller cannot select a URL, credential or history file via pi.send.
func (m *Manager) Manage(ctx context.Context, cmd saaswire.Command, emit func(string)) (any, string) {
	return m.ManageWithTools(ctx, cmd, emit, nil)
}

func (m *Manager) ManageWithTools(ctx context.Context, cmd saaswire.Command, emit func(string), device *DeviceTools) (any, string) {
	in := saaswire.ParsePi(cmd)
	if in == nil {
		return nil, "invalid_request"
	}
	if ctx.Err() != nil {
		return nil, "agent_unavailable"
	}
	ctx, cancel := context.WithTimeout(ctx, chatLimit)
	defer cancel()
	var out result
	var err error
	switch v := in.(type) {
	case saaswire.PiApproval:
		if !m.approve(v) {
			return nil, "pi_approval_expired"
		}
		out = result{"ok": true}
	case saaswire.PiStop:
		out = result{"stopped": m.stop(v.RequestID)}
	case saaswire.PiSend:
		if cmd.Action == "pi.start" {
			out, err = m.start(ctx, cmd.ID, v, device)
		} else {
			out, err = m.execute(ctx, cmd, v, emit, device)
		}
	case saaswire.PiTest:
		out, err = m.execute(ctx, cmd, saaswire.PiSend{ProfileID: v.ProfileID, Model: v.Model, Text: "Reply with OK."}, nil, nil)
	case saaswire.PiDiscover:
		out, err = m.execute(ctx, cmd, saaswire.PiSend{ProfileID: v.ProfileID}, nil, nil)
	case saaswire.PiAttachChunk:
		// Chunks arrive several at a time and only touch their own upload.
		out, err = m.attachChunk(ctx, v)
	case saaswire.PiAttachRead:
		out, err = m.attachRead(v)
	case saaswire.PiAttachBegin:
		err = m.locked(ctx, func() error {
			var e error
			out, e = m.attachBegin(ctx, v)
			return e
		})
	case saaswire.PiAttachDiscard:
		err = m.locked(ctx, func() error {
			var e error
			out, e = m.attachDiscard(v)
			return e
		})
	default:
		switch cmd.Action {
		case "pi.presets":
			out = presets()
		case "pi.runtime":
			out = runtimeStatus(ctx)
		default:
			err = m.locked(ctx, func() error {
				var e error
				out, e = m.manageLocked(ctx, cmd.Action, in)
				return e
			})
		}
	}
	var code codeError
	if errors.As(err, &code) {
		return nil, string(code)
	}
	switch err {
	case nil:
		// Measured as it will be sent, or a page packed to fit would be refused.
		if raw, e := saaswire.Marshal(out); e != nil || len(raw) > saaswire.MaxMessage-512 {
			return nil, "pi_failed"
		}
		return map[string]any(out), ""
	case ErrInvalid, ErrNotConfigured, errConflict, errBusy, errToolsUnavailable, errToolLimit:
		return nil, err.Error()
	case context.Canceled:
		return nil, "pi_cancelled"
	case ErrWorker:
		return nil, "pi_unavailable"
	case context.DeadlineExceeded:
		return nil, "agent_unavailable"
	default:
		return nil, "pi_failed"
	}
}
func (m *Manager) manageLocked(ctx context.Context, action string, in any) (result, error) {
	if action == "pi.public_key" {
		pub, _, err := m.deviceKey(true)
		if err != nil {
			return nil, err
		}
		return result{"public_key": pub[:]}, nil
	}
	if sealed, ok := in.(saaswire.PiSealed); ok {
		p, err := m.unseal(sealed)
		if err != nil {
			return nil, err
		}
		in = p
	}
	c, err := m.catalog(ctx)
	if err != nil {
		return nil, err
	}
	m.recover(ctx)
	m.sweep()
	switch p := in.(type) {
	case saaswire.PiVision:
		return m.setVision(ctx, c, p)
	case saaswire.PiProfile:
		return m.deploy(ctx, c, p)
	case saaswire.PiRemove:
		return m.remove(ctx, c, p)
	case saaswire.PiSessions:
		return m.sessions(ctx, p)
	case saaswire.PiHistory:
		return m.history(p)
	case saaswire.PiSession:
		return m.deleteThread(p)
	case saaswire.PiRename:
		return m.rename(ctx, p)
	default:
		return result{"profiles": m.listProfiles(c), "attachments": true}, nil
	}
}

type task struct {
	profileView
	request request
	source  thread
	branch  bool
	// files are the uploads of the message being sent; auto marks one that
	// carries nothing else.
	files []attachment
	// inContext is every file this request still carries, from earlier messages too.
	inContext []attachment
	auto      bool
	// reader is set when some attached file is not wholly in the context.
	reader *attachmentTools
	// saved is the question as the conversation keeps it; the request's text
	// may also hold what the attached files say.
	saved string
}

// prepare loads the assignment and history for one request. A device-owned
// turn keeps the session when only the model changes and defaults to a longer
// answer than pi.send.
func (m *Manager) prepare(ctx context.Context, in saaswire.PiSend, live bool) (task, error) {
	var t task
	m.recover(ctx)
	c, err := m.catalog(ctx)
	if err != nil {
		return t, err
	}
	p, ok := c.Profiles[in.ProfileID]
	if !ok {
		return t, ErrNotConfigured
	}
	if in.DeviceMode != "" && in.ProfileRevision != p.Revision {
		return t, errConflict
	}
	if in.Model == "" {
		in.Model = p.DefaultModel
	}
	if !slices.Contains(p.Models, in.Model) {
		return t, ErrInvalid
	}
	key, err := m.secret(p)
	if err != nil {
		return t, err
	}
	var history []turn
	var carried sessionFiles
	if in.SessionID != "" {
		t.source, err = m.thread(in.SessionID)
		if err != nil {
			return t, err
		}
		s := t.source
		t.branch = !live && s.Model != in.Model || s.ProfileID != in.ProfileID || s.Destination != destination(p.PiProfile)
		if !t.branch {
			history = s.History
			if carried, err = m.sessionFiles(s.ID); err != nil {
				return t, err
			}
		}
		if in.Regenerate {
			if t.branch {
				return t, ErrInvalid
			}
			if len(history) == 0 {
				return t, ErrInvalid
			}
			replaced := history[len(history)-1]
			in.Text = replaced.User
			if files, ok := carried.Turns[replaced.ID]; ok && replaced.ID != "" {
				t.files, t.auto = m.turnAttachments(files), files.Auto
			}
			history = history[:len(history)-1]
		}
	}
	if len(in.Attachments) > 0 {
		session := ""
		if !t.branch {
			session = t.source.ID
		}
		if t.files, err = m.sendable(in.Attachments, session); err != nil {
			return t, err
		}
		if strings.TrimSpace(in.Text) == "" {
			names := make([]string, len(t.files))
			for i, a := range t.files {
				names[i] = a.Name
			}
			in.Text, t.auto = "附件："+strings.Join(names, "、"), true
		}
	}
	output := p.OutputTokens()
	if live && p.MaxTokens == 0 {
		output = defaultLiveOutput
		if p.ContextWindow > 0 {
			output = min(output, p.ContextWindow/2)
		}
	}
	window := contextWindow(p.ContextWindow, in.Model)
	// A small model from the catalog must still have room for the question.
	if p.ContextWindow == 0 && window > 0 {
		output = min(output, window/2)
	}
	vision := m.visionChoices().of(in.ProfileID, in.Model) != visionNo
	input, err := m.compose(window, in.Text, t.auto, t.files, history, carried, output, vision)
	if err != nil {
		return t, err
	}
	if key != "" {
		// Names and file contents are checked with everything else that is sent.
		texts := []string{in.Text, input.text}
		for _, v := range history {
			texts = append(texts, v.User, v.Assistant)
		}
		for _, v := range input.history {
			texts = append(texts, v.User, v.Assistant)
			for _, part := range v.Parts {
				texts = append(texts, part.Text)
			}
		}
		for _, part := range input.parts {
			texts = append(texts, part.Text)
		}
		for _, a := range input.files {
			texts = append(texts, a.Name)
		}
		if slices.ContainsFunc(texts, func(s string) bool { return strings.Contains(s, key) }) {
			return t, ErrInvalid
		}
	}
	t.profileView, t.reader, t.inContext = p, input.reader, input.files
	t.request = request{
		Provider: p.Provider, Protocol: p.Protocol, BaseURL: apiRoot(p.PiProfile),
		Model: in.Model, APIKey: key, History: input.history, Text: input.text, Parts: input.parts, Vision: vision,
		Temperature: p.Temperature, MaxTokens: output, ContextWindow: window,
		Reasoning: p.Reasoning, TimeoutMS: p.TimeoutSeconds * 1000, Stream: p.Stream,
	}
	// saved is the question as the conversation keeps it.
	t.saved = in.Text
	return t, nil
}

func (m *Manager) execute(ctx context.Context, cmd saaswire.Command, in saaswire.PiSend, emit func(string), device *DeviceTools) (result, error) {
	var t task
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	err := m.locked(ctx, func() error {
		var e error
		t, e = m.prepare(ctx, in, false)
		if e != nil {
			return e
		}
		return m.begin(cmd.ID, flight{profile: in.ProfileID, session: in.SessionID, cancel: cancel}, max(1, t.Concurrency))
	})
	if err != nil {
		return nil, err
	}
	finish := sync.OnceFunc(func() { m.finish(cmd.ID) })
	defer finish()
	if t.TimeoutSeconds != 0 {
		var stop context.CancelFunc
		ctx, stop = context.WithTimeout(ctx, time.Duration(t.TimeoutSeconds)*time.Second)
		defer stop()
	}
	if cmd.Action == "pi.discover" || cmd.Action == "pi.models" {
		return discover(ctx, t.request)
	}
	if cmd.Action == "pi.test" {
		// A test reports why the provider refused, like a watched turn.
		start := time.Now()
		if _, err := m.live(ctx, t.request, nil, nil); err != nil {
			if errors.Is(err, context.DeadlineExceeded) {
				return nil, codeError("pi_timeout")
			}
			return nil, err
		}
		return result{"ok": true, "latency_ms": time.Since(start).Milliseconds(), "model": t.request.Model}, nil
	}
	if t.Stream != nil && !*t.Stream {
		emit = nil
	}
	var tools *toolTurn
	if in.DeviceMode != "" {
		tools = m.toolTurn(cmd.ID, in, device)
		if tools == nil {
			return nil, errToolsUnavailable
		}
		t.request.Tools = device.Specs
		t.request.Platform = device.Platform
		t.request.DeviceFiles = device.DeviceFiles
		t.request.MaxCalls = maxToolCalls
	}
	text, err := m.stream(ctx, t.request, emit, tools)
	if err != nil {
		return nil, err
	}
	var out result
	err = m.locked(ctx, func() error {
		c, err := m.catalog(ctx)
		if err != nil {
			return err
		}
		if !reflect.DeepEqual(c.Profiles[in.ProfileID], t.profileView) {
			return errConflict
		}
		s := t.source
		if s.ID != "" {
			current, err := m.thread(s.ID)
			if err != nil || current.Turns != s.Turns || !current.UpdatedAt.Equal(s.UpdatedAt) {
				return errConflict
			}
		}
		if s.ID == "" || t.branch {
			s = thread{
				summary: summary{ID: rand.Text(), Title: titleOf(t.saved),
					ProfileID: in.ProfileID, Model: t.request.Model, ParentID: s.ID},
				Destination: destination(t.PiProfile),
			}
		}
		if in.Regenerate {
			s.History = s.History[:len(s.History)-1]
		}
		s.History = append(s.History, turn{User: t.saved, Assistant: text})
		s.Turns = len(s.History)
		s.UpdatedAt = time.Now().UTC()
		// Mark the atomic history publication boundary while holding the flight
		// mutex. A pi.stop accepted before it cancels the request. After this
		// point pi.stop reports stopped=false and the complete turn is committed.
		if !m.beginCommit(cmd.ID, ctx) {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return errBusy
		}
		if err = m.saveThread(ctx, s); err != nil {
			return err
		}
		out = result{"session_id": s.ID, "session": s.summary, "text": text}
		if tools != nil || in.Regenerate {
			entries, loadErr := m.receipts(s)
			if tools != nil {
				out["calls"] = tools.receipts
				if loadErr == nil {
					entries[s.Turns-1] = tools.receipts
					loadErr = m.save(ctx, receiptFile(s.ID), entries, maxThread)
				}
			} else if calls, ok := entries[s.Turns-1]; ok {
				out["calls"] = calls
			}
			if loadErr != nil {
				out["receipt_error"] = true
			}
		}
		return nil
	})
	return out, err
}
