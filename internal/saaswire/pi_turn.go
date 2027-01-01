package saaswire

import "time"

// A turn started with pi.start belongs to the device. Browsers attach with
// pi.watch, detach at any time and resume after the last sequence number seen.

// PiWatchWindow bounds one watch request. The browser resumes with a new one.
const PiWatchWindow = 9 * time.Minute

type PiWatch struct {
	TurnID string `json:"turn_id"`
	After  int    `json:"after,omitempty"`
}

// Turn states. Running and approval describe a live turn, the rest how it ended.
const (
	PiTurnRunning     = "running"
	PiTurnApproval    = "approval"
	PiTurnOK          = "ok"
	PiTurnLength      = "length"
	PiTurnStopped     = "stopped"
	PiTurnFailed      = "failed"
	PiTurnInterrupted = "interrupted"
)

// PiEvent carries exactly one of Text, Tool or End.
type PiEvent struct {
	Seq  int          `json:"seq"`
	Text string       `json:"text,omitempty"`
	Tool *PiToolEvent `json:"tool,omitempty"`
	End  *PiTurnEnd   `json:"end,omitempty"`
}

type PiTurnEnd struct {
	State string `json:"state"`
	Error string `json:"error,omitempty"`
	// Kept marks a redo that left the earlier answer saved.
	Kept bool `json:"kept,omitempty"`
	// Session names the conversation, for a watcher that never got the start reply.
	Session string `json:"session,omitempty"`
}

// PiEventID marks a device-initiated message about a turn. The payload is a
// PiAdmission. Older platforms ignore replies with an unknown ID.
const PiEventID = "event.pi"

const (
	PiPermit = "permit"
	PiDone   = "done"
)

// PiAdmission asks the platform to admit one tool call, or reports how an
// admitted call ended. It carries names, sizes and timings, never content.
// The platform answers a permit with control.received or control.refused on
// ID, and a done report with control.received on PiDoneReceipt(ID).
type PiAdmission struct {
	Kind         string `json:"kind"`
	ID           string `json:"permit_id"`
	TurnID       string `json:"turn_id"`
	Name         string `json:"name"`
	Bytes        int    `json:"bytes,omitempty"`
	Mode         string `json:"device_mode,omitempty"`
	ModeRevision string `json:"mode_revision,omitempty"`
	SentBytes    int    `json:"sent_bytes,omitempty"`
	DurationMS   int64  `json:"duration_ms,omitempty"`
	Failed       bool   `json:"failed,omitempty"`
}

func PiDoneReceipt(id string) string { return "done-" + id }

func (a PiAdmission) Valid() bool {
	return (a.Kind == PiPermit || a.Kind == PiDone) && piID.MatchString(a.ID) && piID.MatchString(a.TurnID) &&
		PiToolKind(a.Name) != "" && a.Bytes >= 0 && a.Bytes <= MaxMessage && a.SentBytes >= 0 && a.SentBytes <= 64<<20 && a.DurationMS >= 0
}

// PiRefusal is the input of control.refused.
type PiRefusal struct {
	Error string `json:"error"`
}
