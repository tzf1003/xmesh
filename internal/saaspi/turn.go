package saaspi

import (
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/tzf1003/xmesh/internal/filelock"
	"github.com/tzf1003/xmesh/internal/saaswire"
)

// A turn started with pi.start belongs to the device. It runs under the
// Manager, numbers what happens, and lets any number of pi.watch callers
// follow along or come back later. Unfinished text is drafted to disk so a
// crash or restart keeps what was already written.
const (
	maxTurnCalls      = 100
	maxTurnText       = 96 << 10
	turnBudget        = 30 * time.Minute
	approvalLimit     = 24 * time.Hour
	draftEvery        = 3 * time.Second
	turnRetention     = 10 * time.Minute
	frameEvery        = 40 * time.Millisecond
	frameBatch        = 16
	maxFrameText      = 32 << 10
	maxPreview        = 1 << 10
	liveConcurrency   = 3
	maxLiveTurns      = 16
	defaultLiveOutput = 4096
)

var (
	errStopped   = errors.New("pi: stopped by the owner")
	errShutdown  = errors.New("pi: agent stopped")
	errTimeLimit = codeError("pi_time_limit")
	errTurnGone  = codeError("pi_turn_gone")
)

// Refused is returned by DeviceTools.Admit when the platform rejects a call.
type Refused string

func (r Refused) Error() string { return "pi: tool call refused: " + string(r) }

// turnClock counts only the time a turn spends working.
type turnClock struct {
	mu    sync.Mutex
	timer *time.Timer
	left  time.Duration
	since time.Time
}

func newClock(limit time.Duration, expire func()) *turnClock {
	return &turnClock{left: limit, since: time.Now(), timer: time.AfterFunc(limit, expire)}
}
func (c *turnClock) pause() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.timer.Stop() {
		c.left -= time.Since(c.since)
	}
}
func (c *turnClock) resume() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.since = time.Now()
	c.timer.Reset(max(c.left, time.Millisecond))
}
func (c *turnClock) stop() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.timer.Stop()
}

type liveTurn struct {
	id string
	// index is the number of saved turns before this one.
	index int
	clock *turnClock

	mu      sync.Mutex
	events  []saaswire.PiEvent
	changed chan struct{}
	session thread // identity and title, without history
	entry   turn
	state   string
	ended   bool
	// drafted counts the events covered by the draft on disk.
	drafted int
}

// snapshot is a copy of a running turn for lists and history.
type snapshot struct {
	summary
	turnID, state, user string
	base                int
}

func (t *liveTurn) snapshot() snapshot {
	t.mu.Lock()
	defer t.mu.Unlock()
	v := snapshot{summary: t.session.summary, turnID: t.id, state: t.state, user: t.entry.User, base: t.index}
	v.Turns = t.index + 1
	return v
}

// emit appends one numbered event. The caller holds t.mu.
func (t *liveTurn) emit(ev saaswire.PiEvent) {
	ev.Seq = len(t.events) + 1
	t.events = append(t.events, ev)
	close(t.changed)
	t.changed = make(chan struct{})
}

func (t *liveTurn) text(delta string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.entry.Assistant += delta
	if n := len(t.entry.Blocks); n > 0 && t.entry.Blocks[n-1].Type == "text" {
		t.entry.Blocks[n-1].Text += delta
	} else {
		t.entry.Blocks = append(t.entry.Blocks, block{Type: "text", Text: delta})
	}
	// A whole reply can arrive at once. One escaped frame must stay well inside
	// a management message.
	for len(delta) > maxFrameText {
		cut := maxFrameText
		for cut > maxFrameText-utf8.UTFMax && !utf8.RuneStart(delta[cut]) {
			cut--
		}
		t.emit(saaswire.PiEvent{Text: delta[:cut]})
		delta = delta[cut:]
	}
	t.emit(saaswire.PiEvent{Text: delta})
}

func (t *liveTurn) tool(ev saaswire.PiToolEvent) {
	t.mu.Lock()
	defer t.mu.Unlock()
	i := slices.IndexFunc(t.entry.Blocks, func(b block) bool { return b.Type == "tool" && b.Call == ev.Call })
	if i < 0 {
		t.entry.Blocks = append(t.entry.Blocks, block{Type: "tool", Call: ev.Call, Name: ev.Name})
		i = len(t.entry.Blocks) - 1
	}
	b := &t.entry.Blocks[i]
	b.Name, b.State = ev.Name, ev.State
	if len(ev.Arguments) > 0 {
		b.Arguments = slices.Clone(ev.Arguments)
	}
	if ev.Output != "" {
		b.Output = ev.Output
	}
	t.state = saaswire.PiTurnRunning
	if ev.State == "approval" {
		t.state = saaswire.PiTurnApproval
	}
	// Arguments travel once per call, on the first event a watcher sees.
	if ev.State == "done" || ev.State == "error" {
		ev.Arguments = nil
	}
	t.emit(saaswire.PiEvent{Tool: &ev})
}

// after returns the next events, merging neighbouring text into frames that
// keep the last merged number.
func (t *liveTurn) after(seq int) ([]saaswire.PiEvent, <-chan struct{}, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	var out []saaswire.PiEvent
	for i := max(seq, 0); i < len(t.events) && len(out) < frameBatch; i++ {
		ev := t.events[i]
		if n := len(out); n > 0 && ev.Text != "" && out[n-1].Text != "" && len(out[n-1].Text)+len(ev.Text) <= maxFrameText {
			out[n-1].Text += ev.Text
			out[n-1].Seq = ev.Seq
			continue
		}
		out = append(out, ev)
	}
	return out, t.changed, t.ended
}

func (m *Manager) liveSessions() map[string]sessionView {
	out := map[string]sessionView{}
	for _, t := range m.liveTurns() {
		v := t.snapshot()
		v.UpdatedAt = time.Now().UTC()
		out[v.ID] = sessionView{summary: v.summary, TurnID: v.turnID, State: v.state}
	}
	return out
}

func (m *Manager) liveTurns() []*liveTurn {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []*liveTurn
	for id, t := range m.turns {
		if _, running := m.active[id]; running {
			out = append(out, t)
		}
	}
	return out
}

func (m *Manager) liveSession(id string) (snapshot, bool) {
	for _, t := range m.liveTurns() {
		if v := t.snapshot(); v.ID == id {
			return v, true
		}
	}
	return snapshot{}, false
}

func (m *Manager) retitle(turnID, title string) {
	m.mu.Lock()
	t := m.turns[turnID]
	m.mu.Unlock()
	if t != nil {
		t.mu.Lock()
		t.session.Title = title
		t.mu.Unlock()
	}
}

func (m *Manager) sessionBusy(id string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, f := range m.active {
		if f.session == id {
			return true
		}
	}
	return false
}

// Busy reports whether a device-owned turn is still running.
func (m *Manager) Busy() bool { return len(m.liveTurns()) > 0 }

// Close interrupts running turns and waits for them to be saved.
func (m *Manager) Close() {
	m.close(errShutdown)
	done := make(chan struct{})
	go func() { m.running.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
	}
}

// Watch sends the events of a turn after in.After until the turn ends or the
// watch window closes. A browser that leaves costs the turn nothing.
func (m *Manager) Watch(ctx context.Context, cmd saaswire.Command, emit func(saaswire.PiEvent)) (any, string) {
	in, ok := saaswire.ParsePi(cmd).(saaswire.PiWatch)
	if !ok || cmd.Action != "pi.watch" || emit == nil {
		return nil, "invalid_request"
	}
	m.mu.Lock()
	t := m.turns[in.TurnID]
	m.mu.Unlock()
	if t == nil {
		return nil, errTurnGone.Error()
	}
	window := time.NewTimer(saaswire.PiWatchWindow)
	defer window.Stop()
	after := in.After
	for {
		events, changed, ended := t.after(after)
		for _, ev := range events {
			emit(ev)
			after = ev.Seq
			if ev.End != nil {
				return map[string]any{"state": ev.End.State, "seq": after}, ""
			}
		}
		if len(events) > 0 {
			// Pace the frames so a fast model or a long replay cannot outrun the relay.
			select {
			case <-ctx.Done():
				return nil, "pi_cancelled"
			case <-time.After(frameEvery):
				continue
			}
		}
		if ended {
			t.mu.Lock()
			state := t.state
			t.mu.Unlock()
			return map[string]any{"state": state, "seq": after}, ""
		}
		select {
		case <-ctx.Done():
			return nil, "pi_cancelled"
		case <-window.C:
			return map[string]any{"state": saaswire.PiTurnRunning, "seq": after}, ""
		case <-changed:
			select {
			case <-ctx.Done():
				return nil, "pi_cancelled"
			case <-time.After(frameEvery):
			}
		}
	}
}

// start validates the request, reserves the session and returns at once. The
// Manager owns the turn from then on and closes the tool session when it ends.
func (m *Manager) start(ctx context.Context, id string, in saaswire.PiSend, device *DeviceTools) (result, error) {
	turnCtx, cancel := context.WithCancelCause(m.base)
	stop := func() { cancel(errStopped) }
	revoke := func() { cancel(errConflict) }
	var t task
	live := &liveTurn{id: id, changed: make(chan struct{}), state: saaswire.PiTurnRunning}
	held := false
	defer func() {
		if held {
			m.releaseTurns()
		}
	}()
	err := m.locked(ctx, func() error {
		if m.base.Err() != nil {
			return ErrState
		}
		var err error
		if t, err = m.prepare(ctx, in, true); err != nil {
			return err
		}
		live.session = thread{summary: t.source.summary, Destination: destination(t.PiProfile)}
		if t.source.ID == "" || t.branch {
			live.session.summary = summary{ID: rand.Text(), Title: titleOf(t.saved), ProfileID: in.ProfileID, ParentID: t.source.ID}
		} else {
			live.index = t.source.Turns
			if in.Regenerate {
				live.index--
			}
		}
		live.session.Model, live.session.UpdatedAt = t.request.Model, time.Now().UTC()
		limit := t.Concurrency
		if limit == 0 {
			limit = liveConcurrency
		}
		if len(m.liveTurns()) >= maxLiveTurns {
			return errBusy
		}
		if err := m.holdTurns(ctx); err != nil {
			return err
		}
		held = true
		return m.begin(id, flight{profile: in.ProfileID, session: live.session.ID, cancel: stop, revoke: revoke}, limit)
	})
	if err != nil {
		cancel(err)
		return nil, err
	}
	live.entry = turn{ID: id, User: t.saved, State: saaswire.PiTurnInterrupted}
	var tools *toolTurn
	if in.DeviceMode != "" {
		if device != nil {
			device.Notify = live.tool
		}
		if tools = m.toolTurn(id, in, device); tools == nil {
			m.finish(id)
			cancel(errToolsUnavailable)
			return nil, errToolsUnavailable
		}
		tools.live = live
		t.request.Tools = device.Specs
		t.request.Platform = device.Platform
		t.request.DeviceFiles = device.DeviceFiles
		t.request.MaxCalls = maxTurnCalls
		if slices.ContainsFunc(device.Specs, func(s ToolSpec) bool { return s.Name == "exec_run" }) {
			t.request.Files = t.originals()
		}
	}
	if t.reader != nil {
		// Reading an attachment needs no device tools and asks nobody.
		if tools == nil {
			tools = &toolTurn{manager: m, id: id, receipts: []toolReceipt{}, live: live}
		}
		tools.reader = t.reader
		t.request.Tools = append(slices.Clone(t.request.Tools), t.reader.specs()...)
		t.request.MaxCalls = maxTurnCalls
	}
	if len(t.files) > 0 {
		// Written before the turn runs, so an interrupted one keeps its files.
		if err := m.locked(ctx, func() error { return m.bind(ctx, live.session.ID, id, t.files, t.auto) }); err != nil {
			m.finish(id)
			cancel(err)
			return nil, err
		}
	}
	// The profile's limit bounds one silent model request here, not the turn.
	live.clock = newClock(turnBudget, func() { cancel(errTimeLimit) })
	m.mu.Lock()
	if m.turns == nil {
		m.turns = map[string]*liveTurn{}
	}
	m.turns[id] = live
	m.mu.Unlock()
	m.writeDraft(live, in.Regenerate, saaswire.PiTurnInterrupted, "")
	m.running.Add(1)
	held = false
	go func() {
		defer m.running.Done()
		defer m.releaseTurns()
		defer cancel(nil)
		if device != nil && device.Close != nil {
			defer device.Close()
		}
		m.runTurn(turnCtx, live, t, tools, in)
	}()
	out := result{"turn_id": id, "session": live.snapshot().summary}
	if len(t.files) > 0 {
		out["attachments"], out["auto_text"] = views(t.files), t.auto
	}
	return out, nil
}

func (m *Manager) runTurn(ctx context.Context, live *liveTurn, t task, tools *toolTurn, in saaswire.PiSend) {
	drafted := make(chan struct{})
	quit := make(chan struct{})
	go func() {
		defer close(drafted)
		tick := time.NewTicker(draftEvery)
		defer tick.Stop()
		for {
			select {
			case <-quit:
				return
			case <-tick.C:
				if live.unsaved() {
					m.writeDraft(live, in.Regenerate, saaswire.PiTurnInterrupted, "")
				}
			}
		}
	}()
	end, err := m.live(ctx, t.request, live.text, tools)
	live.clock.stop()
	// From here pi.stop reports stopped=false.
	m.mu.Lock()
	if f, ok := m.active[live.id]; ok {
		f.committing, f.pending = true, nil
		m.active[live.id] = f
	}
	m.mu.Unlock()
	close(quit)
	<-drafted

	state, code := saaswire.PiTurnOK, ""
	if end == "length" {
		state = saaswire.PiTurnLength
	}
	if err != nil {
		state, code = outcome(context.Cause(ctx), err)
	} else if state == saaswire.PiTurnOK && live.empty() {
		state, code = saaswire.PiTurnFailed, "pi_failed"
	}
	kept, saveErr := m.commit(live, in, state, code)
	if saveErr != nil {
		state, code = saaswire.PiTurnFailed, "pi_failed"
		var fixed codeError
		if errors.As(saveErr, &fixed) {
			code = string(fixed)
		}
	}
	// Release the session before watchers hear the end, so a follow-up sent
	// right away is accepted.
	m.finish(live.id)
	live.mu.Lock()
	live.ended, live.state = true, state
	live.emit(saaswire.PiEvent{End: &saaswire.PiTurnEnd{State: state, Error: code, Kept: kept, Session: live.session.ID}})
	live.mu.Unlock()
	time.AfterFunc(turnRetention, func() {
		m.mu.Lock()
		delete(m.turns, live.id)
		m.mu.Unlock()
	})
}

// outcome classifies why a turn did not complete.
func outcome(cause, err error) (string, string) {
	var fixed codeError
	var refused Refused
	switch {
	case errors.Is(cause, errStopped):
		return saaswire.PiTurnStopped, ""
	case errors.Is(cause, errShutdown):
		return saaswire.PiTurnInterrupted, ""
	case errors.Is(cause, errTimeLimit):
		return saaswire.PiTurnFailed, errTimeLimit.Error()
	case errors.Is(cause, errConflict):
		return saaswire.PiTurnFailed, errConflict.Error()
	case errors.Is(err, errToolLimit):
		return saaswire.PiTurnFailed, errToolLimit.Error()
	case errors.Is(err, ErrWorker):
		return saaswire.PiTurnFailed, "pi_unavailable"
	case errors.As(err, &refused):
		return saaswire.PiTurnFailed, saaswire.ErrorCode(string(refused))
	case errors.As(err, &fixed):
		return saaswire.PiTurnFailed, string(fixed)
	}
	return saaswire.PiTurnFailed, "pi_failed"
}

func (t *liveTurn) empty() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return strings.TrimSpace(t.entry.Assistant) == "" && len(t.entry.Blocks) == 0
}

// record returns the turn as it will be saved.
func (t *liveTurn) record(state, code string) (thread, turn) {
	t.mu.Lock()
	defer t.mu.Unlock()
	entry := t.entry
	entry.State, entry.Error = state, code
	entry.Blocks = slices.Clone(entry.Blocks)
	for i := range entry.Blocks {
		b := &entry.Blocks[i]
		b.Call = max(b.Call, 0)
		if b.Type == "tool" && (b.State == "running" || b.State == "approval") {
			// Nobody saw this call finish.
			if b.State == "running" {
				b.State = "unknown"
			} else {
				b.State = "denied"
			}
		}
	}
	return t.session, entry
}

// commit appends the finished turn to the session as it is on disk now, so a
// rename made meanwhile survives. The draft stays until the text is safe.
// kept reports that a redo left the earlier answer in place.
func (m *Manager) commit(live *liveTurn, in saaswire.PiSend, state, code string) (kept bool, _ error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	m.writeDraft(live, in.Regenerate, state, code)
	session, entry := live.record(state, code)
	err := m.locked(ctx, func() error {
		var err error
		kept, err = m.merge(ctx, session, live.index, in.Regenerate, entry)
		if settled(err) {
			m.removeDraft(live.id)
		}
		return err
	})
	return kept, err
}

// settled reports that a draft has nothing left to contribute: it was saved,
// its session is gone, or the session already moved past it.
func settled(err error) bool {
	return err == nil || errors.Is(err, errConflict) || errors.Is(err, ErrInvalid)
}

// merge writes one turn at position index of a session. A redo replaces a good
// answer only with another one, and what either of them ran on the device stays
// on record. The caller holds the lock.
func (m *Manager) merge(ctx context.Context, session thread, index int, replace bool, entry turn) (kept bool, _ error) {
	current := session
	if index > 0 || replace {
		var err error
		if current, err = m.thread(session.ID); err != nil {
			return false, err
		}
	}
	expected := index
	if replace {
		expected++
	}
	if len(current.History) != expected {
		return false, errConflict
	}
	model, destination := session.Model, session.Destination
	if replace {
		earlier := current.History[index]
		if earlier.ID != "" && earlier.ID == entry.ID {
			return false, nil // A draft that was already saved.
		}
		ran, err := m.operations(current, index)
		if err != nil {
			return false, err
		}
		good := earlier.State == "" || earlier.State == saaswire.PiTurnOK || earlier.State == saaswire.PiTurnLength
		redone := entry.State == saaswire.PiTurnOK || entry.State == saaswire.PiTurnLength
		if !redone && (good || entry.Assistant == "" && len(entry.Blocks) == 0) {
			added := toolBlocks(entry.Blocks)
			if len(added) == 0 {
				return true, nil
			}
			if len(earlier.Blocks) == 0 {
				earlier.Blocks = append([]block{{Type: "text", Text: earlier.Assistant}}, ran...)
			}
			earlier.ID, earlier.State = entry.ID, cmp.Or(earlier.State, saaswire.PiTurnOK)
			earlier.Blocks = renumber(append(earlier.Blocks, added...))
			entry, kept = earlier, true
			model, destination = current.Model, current.Destination
		} else if len(ran) > 0 {
			entry.Blocks = renumber(append(ran, entry.Blocks...))
		}
	}
	current.History = append(current.History[:index:index], entry)
	current.Model, current.Destination = model, destination
	current.UpdatedAt = time.Now().UTC()
	return kept, m.saveThread(ctx, current)
}

// operations lists what a saved turn ran, from its blocks or older receipts.
func (m *Manager) operations(s thread, index int) ([]block, error) {
	if blocks := s.History[index].Blocks; len(blocks) > 0 {
		return toolBlocks(blocks), nil
	}
	entries, err := m.receipts(s)
	if err != nil {
		return nil, err
	}
	var out []block
	for _, r := range entries[index] {
		out = append(out, block{Type: "tool", Name: r.Name, State: r.State})
	}
	return out, nil
}

func toolBlocks(blocks []block) []block {
	var out []block
	for _, b := range blocks {
		if b.Type == "tool" {
			out = append(out, b)
		}
	}
	return out
}

// renumber keeps calls from different attempts apart.
func renumber(blocks []block) []block {
	n := 0
	for i := range blocks {
		if blocks[i].Type == "tool" {
			n++
			blocks[i].Call = n
		}
	}
	return blocks
}

type draft struct {
	Session thread `json:"session"`
	Index   int    `json:"index"`
	Replace bool   `json:"replace,omitempty"`
	Turn    turn   `json:"turn"`
}

func draftFile(id string) string { return "draft-" + id + ".json" }

// writeDraft is best effort.
func (m *Manager) writeDraft(live *liveTurn, replace bool, state, code string) {
	ctx, cancel := context.WithTimeout(context.Background(), draftEvery)
	defer cancel()
	live.mu.Lock()
	covered := len(live.events)
	live.mu.Unlock()
	session, entry := live.record(state, code)
	if m.save(ctx, draftFile(live.id), draft{session, live.index, replace, entry}, maxThread) == nil {
		live.mu.Lock()
		live.drafted = covered
		live.mu.Unlock()
	}
}

func (t *liveTurn) unsaved() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.drafted < len(t.events)
}

func (m *Manager) removeDraft(id string) {
	_ = os.Remove(filepath.Join(m.dir, draftFile(id)))
}

// turnsLock marks the process that owns the drafts. It is held while any turn
// runs, so whoever can take it knows every other draft was abandoned.
const turnsLock = "turns.lock"

func (m *Manager) tryTurnsLock(ctx context.Context) (*os.File, error) {
	return filelock.AcquireWithWait(ctx, filepath.Join(m.dir, turnsLock), 0)
}

func (m *Manager) holdTurns(ctx context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.holders == 0 {
		lock, err := m.tryTurnsLock(ctx)
		if err != nil {
			return errBusy
		}
		m.lock = lock
	}
	m.holders++
	return nil
}

func (m *Manager) releaseTurns() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.holders--; m.holders == 0 {
		_ = m.lock.Close()
		m.lock = nil
	}
}

// recover saves turns whose process ended without finishing them. The caller
// holds the state lock.
func (m *Manager) recover(ctx context.Context) {
	entries, err := os.ReadDir(m.dir)
	if err != nil {
		return
	}
	var drafts []string
	for _, f := range entries {
		if id, ok := strings.CutPrefix(f.Name(), "draft-"); ok {
			if id, ok = strings.CutSuffix(id, ".json"); ok {
				drafts = append(drafts, id)
			}
		}
	}
	if len(drafts) == 0 {
		return
	}
	m.mu.Lock()
	ours := m.holders > 0
	m.mu.Unlock()
	if !ours {
		lock, err := m.tryTurnsLock(ctx)
		if err != nil {
			return // Another process is running these turns.
		}
		defer lock.Close()
	}
	for _, id := range drafts {
		m.mu.Lock()
		_, running := m.active[id]
		m.mu.Unlock()
		if running {
			continue
		}
		var d draft
		if m.load(draftFile(id), maxThread, &d) != nil || d.Index < 0 || !d.Turn.valid() || !saaswire.PiTitleValid(d.Session.Title) {
			continue
		}
		if _, err := m.merge(ctx, d.Session, d.Index, d.Replace, d.Turn); settled(err) {
			m.removeDraft(id)
		}
	}
}
