package saaspoll

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

type server struct {
	ctx     context.Context
	serve   func(net.Conn, string)
	mu      sync.Mutex
	streams map[[32]byte]*session
}

type session struct {
	ctx  context.Context
	wire net.Conn
	stop context.CancelFunc
	idle *time.Timer

	pushMu   sync.Mutex
	received uint64
	digest   [32]byte

	pullMu  sync.Mutex
	sent    uint64
	pending []byte
}

// Handler attaches each stream to the supplied blocking device mTLS server.
// serve receives the initial request's RemoteAddr. Returning closes its end of
// the pipe. Cancelling ctx tears down all streams, including hijacked ones.
func Handler(ctx context.Context, serve func(net.Conn, string)) http.Handler {
	return &server{ctx: ctx, serve: serve, streams: make(map[[32]byte]*session)}
}

func (h *server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store, no-transform")
	w.Header().Set("Content-Type", mediaType)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	op := single(r.Header, opHeader)
	if op == "" || r.Method != http.MethodPost || r.TLS == nil || r.URL.Path != Path || r.URL.RawPath != "" ||
		r.URL.RawQuery != "" || r.URL.ForceQuery || r.URL.IsAbs() || r.URL.User != nil ||
		r.Header.Values("Origin") != nil || r.Header.Values("Upgrade") != nil || r.Header.Values("Cookie") != nil ||
		r.Header.Values("Content-Encoding") != nil || single(r.Header, "Content-Type") != mediaType ||
		(op != "push" && (r.ContentLength != 0 || r.Header.Values(seqHeader) != nil)) ||
		(op != "pull" && r.Header.Values(ackHeader) != nil) {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	if h.ctx.Err() != nil || h.serve == nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(pollWait + writeLimit))
	if op == "open" && r.Header.Values("Authorization") == nil {
		h.open(w, r.RemoteAddr)
		return
	}
	token, ok := strings.CutPrefix(single(r.Header, "Authorization"), "Bearer ")
	if !ok || len(token) != base64.RawURLEncoding.EncodedLen(keySize) {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	h.mu.Lock()
	s := h.streams[sha256.Sum256([]byte(token))]
	h.mu.Unlock()
	// Cancellation revokes the capability immediately. Pipe and table cleanup
	// can still be running in the cancellation callback.
	if s == nil || s.ctx.Err() != nil {
		w.WriteHeader(http.StatusGone)
		return
	}
	switch op {
	case "pull":
		s.pull(w, r)
	case "push":
		s.push(w, r)
	case "close":
		s.stop()
		w.WriteHeader(http.StatusNoContent)
	default:
		w.WriteHeader(http.StatusBadRequest)
	}
}

func (h *server) open(w http.ResponseWriter, remote string) {
	var secret [keySize]byte
	rand.Read(secret[:])
	id := sha256.Sum256([]byte(base64.RawURLEncoding.EncodeToString(secret[:])))
	h.mu.Lock()
	if len(h.streams) >= maxStreams || h.streams[id] != nil || h.ctx.Err() != nil {
		h.mu.Unlock()
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	app, wire := net.Pipe()
	ctx, stop := context.WithCancel(h.ctx)
	s := &session{ctx: ctx, wire: wire, stop: stop, idle: time.AfterFunc(firstByte, stop)}
	h.streams[id] = s
	h.mu.Unlock()
	context.AfterFunc(ctx, func() {
		s.idle.Stop()
		wire.Close()
		h.mu.Lock()
		delete(h.streams, id)
		h.mu.Unlock()
	})
	go func() {
		defer app.Close()
		h.serve(app, remote)
	}()
	w.WriteHeader(http.StatusCreated)
	if _, err := w.Write(secret[:]); err != nil {
		stop()
	}
}

// A push is committed only once. Finish an accepted write even if the HTTPS
// response is lost. A retry of that block gets the identical receipt.
func (s *session) push(w http.ResponseWriter, r *http.Request) {
	seq, ok := number(r.Header, seqHeader)
	if !ok || seq == 0 || r.ContentLength <= 0 || r.ContentLength > blockSize {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	if !s.pushMu.TryLock() {
		w.WriteHeader(http.StatusTooManyRequests)
		return
	}
	defer s.pushMu.Unlock()
	_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(writeLimit))
	data := make([]byte, r.ContentLength)
	if _, err := io.ReadFull(r.Body, data); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	hash := sha256.Sum256(data)
	switch {
	case seq == s.received && hash == s.digest:
	case seq == s.received+1:
		_ = s.wire.SetWriteDeadline(time.Now().Add(writeLimit))
		if _, err := s.wire.Write(data); err != nil {
			s.stop()
			w.WriteHeader(http.StatusGone)
			return
		}
		s.received, s.digest = seq, hash
		s.idle.Reset(idleLimit)
	default:
		s.stop()
		w.WriteHeader(http.StatusConflict)
		return
	}
	w.Header().Set(ackHeader, strconv.FormatUint(seq, 10))
	w.WriteHeader(http.StatusNoContent)
}

func (s *session) pull(w http.ResponseWriter, r *http.Request) {
	ack, ok := number(r.Header, ackHeader)
	if !ok {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	if !s.pullMu.TryLock() {
		w.WriteHeader(http.StatusTooManyRequests)
		return
	}
	defer s.pullMu.Unlock()
	switch {
	case ack == s.sent:
		if s.pending == nil {
			s.pending = make([]byte, blockSize)
		}
		n, err := s.read(r.Context(), s.pending[:blockSize])
		s.pending = s.pending[:n]
		if n == 0 {
			if errors.Is(err, os.ErrDeadlineExceeded) {
				w.Header().Set(seqHeader, strconv.FormatUint(s.sent, 10))
				w.WriteHeader(http.StatusNoContent)
			} else {
				s.stop()
				w.WriteHeader(http.StatusGone)
			}
			return
		}
		s.sent++
		s.idle.Reset(idleLimit)
	case len(s.pending) > 0 && ack == s.sent-1:
		// The previous response was lost. Keep the same bytes and sequence.
	default:
		s.stop()
		w.WriteHeader(http.StatusConflict)
		return
	}
	w.Header().Set(seqHeader, strconv.FormatUint(s.sent, 10))
	w.Write(s.pending)
}

// Interrupt this poll on HTTP cancellation without closing the stream. Join
// the callback before allowing another poll to set its own read deadline.
func (s *session) read(ctx context.Context, p []byte) (int, error) {
	_ = s.wire.SetReadDeadline(time.Now().Add(pollWait))
	done := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		_ = s.wire.SetReadDeadline(time.Now())
		close(done)
	})
	n, err := s.wire.Read(p)
	if !stop() {
		<-done
	}
	return n, err
}
