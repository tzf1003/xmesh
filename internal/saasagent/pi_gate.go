package saasagent

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"sync"
	"time"

	"github.com/tzf1003/xmesh/internal/saaspi"
	"github.com/tzf1003/xmesh/internal/saaswire"
)

// Tool calls of a device-owned turn are admitted by the platform without any
// browser attached. Requests and completion reports outlive the management
// connection: whatever is unanswered is sent again after a reconnect.
type piGate struct {
	mu      sync.Mutex
	link    *piLink
	permits map[string]piPermit
	reports map[string]saaswire.PiAdmission
}

// A link is one management connection.
type piLink struct{ send func(saaswire.Reply) }

type piPermit struct {
	request saaswire.PiAdmission
	answer  chan string // empty when admitted, else the refusal code
}

const maxPiReports = 1024

func piMessage(a saaswire.PiAdmission) saaswire.Reply {
	raw, _ := json.Marshal(a)
	return saaswire.Reply{ID: saaswire.PiEventID, Result: raw}
}

func (g *piGate) deliver(a saaswire.PiAdmission) {
	g.mu.Lock()
	link := g.link
	g.mu.Unlock()
	if link != nil {
		link.send(piMessage(a))
	}
}

// attach routes through a new connection and repeats everything outstanding.
func (g *piGate) attach(send func(saaswire.Reply)) (resend, detach func()) {
	link := &piLink{send}
	g.mu.Lock()
	g.link = link
	outstanding := make([]saaswire.PiAdmission, 0, len(g.permits)+len(g.reports))
	for _, p := range g.permits {
		outstanding = append(outstanding, p.request)
	}
	for _, report := range g.reports {
		outstanding = append(outstanding, report)
	}
	g.mu.Unlock()
	return func() {
			for _, a := range outstanding {
				send(piMessage(a))
			}
		}, func() {
			g.mu.Lock()
			defer g.mu.Unlock()
			if g.link == link {
				g.link = nil
			}
		}
}

// answer consumes a platform reply and reports whether it belonged here.
func (g *piGate) answer(id, code string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if p, ok := g.permits[id]; ok {
		delete(g.permits, id)
		p.answer <- code
		return true
	}
	for permit := range g.reports {
		if saaswire.PiDoneReceipt(permit) == id {
			delete(g.reports, permit)
			return true
		}
	}
	return false
}

// admit is DeviceTools.Admit for one turn.
func (g *piGate) admit(turn, mode, revision string) func(context.Context, string, int) (func(bool, int), error) {
	return func(ctx context.Context, name string, size int) (func(bool, int), error) {
		request := saaswire.PiAdmission{Kind: saaswire.PiPermit, ID: rand.Text(), TurnID: turn, Name: name, Bytes: size, Mode: mode, ModeRevision: revision}
		p := piPermit{request, make(chan string, 1)}
		g.mu.Lock()
		if g.permits == nil {
			g.permits = map[string]piPermit{}
		}
		g.permits[request.ID] = p
		g.mu.Unlock()
		g.deliver(request)
		select {
		case code := <-p.answer:
			if code != "" {
				return nil, saaspi.Refused(code)
			}
		case <-ctx.Done():
			g.mu.Lock()
			delete(g.permits, request.ID)
			g.mu.Unlock()
			return nil, ctx.Err()
		}
		started := time.Now()
		return func(failed bool, sent int) {
			report := saaswire.PiAdmission{Kind: saaswire.PiDone, ID: request.ID, TurnID: turn, Name: name,
				Bytes: size, SentBytes: sent, DurationMS: time.Since(started).Milliseconds(), Failed: failed}
			g.mu.Lock()
			if g.reports == nil {
				g.reports = map[string]saaswire.PiAdmission{}
			}
			if len(g.reports) < maxPiReports {
				g.reports[report.ID] = report
			}
			g.mu.Unlock()
			g.deliver(report)
		}, nil
	}
}
