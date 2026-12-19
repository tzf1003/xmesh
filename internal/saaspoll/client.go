package saaspoll

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

var (
	errTransport = errors.New("device poll unavailable")
	hostPort     = regexp.MustCompile(`^[a-zA-Z0-9.\-:\[\]]+$`)
)

// hostwire checks the enrolled origin. Also enforce a bare HTTPS origin here
// before attaching the opaque stream capability to any request.
func validOrigin(s string) bool {
	if len(s) > 300 {
		return false
	}
	u, err := url.Parse(s)
	if err != nil || u.Hostname() == "" || u.User != nil || s != "https://"+u.Host || !hostPort.MatchString(u.Host) || strings.HasSuffix(u.Host, ":") {
		return false
	}
	if p := u.Port(); p != "" {
		n, err := strconv.ParseUint(p, 10, 16)
		if err != nil || n == 0 || strconv.FormatUint(n, 10) != p {
			return false
		}
	}
	if strings.ContainsAny(u.Host, "[]") || strings.Contains(u.Hostname(), ":") {
		return strings.HasPrefix(u.Host, "[") && strings.Contains(u.Hostname(), ":") && net.ParseIP(u.Hostname()) != nil
	}
	for label := range strings.SplitSeq(u.Hostname(), ".") {
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
	}
	return true
}

type clientStream struct {
	client   http.Client
	endpoint string
	auth     string
}

// Dial opens one stream to the enrolled platform. The caller immediately runs
// the pinned device mTLS handshake on it. ctx bounds opening only. The shared
// HTTP transport must permit concurrent pull and push requests and a 20s wait.
func Dial(ctx context.Context, client *http.Client, origin string) (net.Conn, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if client == nil || !validOrigin(origin) {
		return nil, errTransport
	}
	p := &clientStream{endpoint: origin + Path, client: http.Client{
		Transport: client.Transport, Timeout: client.Timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
	key, ok := p.exchange(ctx, "open", 0, nil)
	if !ok {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, errTransport
	}
	p.auth = "Bearer " + base64.RawURLEncoding.EncodeToString(key)
	live, cancel := context.WithCancel(context.Background())
	app, wire := net.Pipe()
	context.AfterFunc(live, func() { wire.Close() })
	go func() {
		p.upload(live, wire)
		cancel()
		p.exchange(context.Background(), "close", 0, nil)
	}()
	go func() {
		defer cancel()
		p.download(live, wire)
	}()
	return &streamConn{Conn: app, cancel: cancel}, nil
}

type streamConn struct {
	net.Conn
	cancel context.CancelFunc
	once   sync.Once
}

func (c *streamConn) Close() error {
	c.once.Do(func() {
		_ = c.Conn.Close()
		// Closing the pipe wakes upload immediately. Allow its last accepted
		// block a bounded drain even when the caller closes after Write.
		time.AfterFunc(time.Second, c.cancel)
	})
	return nil
}

func (p *clientStream) upload(ctx context.Context, wire net.Conn) {
	var seq uint64
	for {
		buf := make([]byte, blockSize)
		n, err := wire.Read(buf)
		if err != nil {
			return
		}
		if n == 0 {
			continue
		}
		seq++
		if _, ok := p.exchange(ctx, "push", seq, buf[:n]); !ok {
			return
		}
	}
}

func (p *clientStream) download(ctx context.Context, wire net.Conn) {
	var ack uint64
	for {
		data, ok := p.exchange(ctx, "pull", ack, nil)
		if !ok {
			return
		}
		if len(data) > 0 {
			_ = wire.SetWriteDeadline(time.Now().Add(idleLimit))
			if _, err := wire.Write(data); err != nil {
				return
			}
			ack++
		}
	}
}

// Only retransmit an immutable block or receipt within the same live stream.
// A failed open or a protocol error always ends the attempt.
func (p *clientStream) exchange(ctx context.Context, op string, n uint64, body []byte) ([]byte, bool) {
	limit := writeLimit
	switch op {
	case "pull":
		limit = pollWait + writeLimit
	case "push":
		limit = writeLimit + 2*time.Second
	case "close":
		limit = 2 * time.Second
	}
	for attempt := 0; ; attempt++ {
		call, cancel := context.WithTimeout(ctx, limit)
		data, ok, retry := p.post(call, op, n, body)
		cancel()
		if !retry || attempt >= 2 || op == "open" || op == "close" {
			return data, ok
		}
		select {
		case <-ctx.Done():
			return nil, false
		case <-time.After((100 * time.Millisecond) << attempt):
		}
	}
}

func (p *clientStream) post(ctx context.Context, op string, n uint64, body []byte) (data []byte, ok, retry bool) {
	r, err := http.NewRequestWithContext(ctx, http.MethodPost, p.endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, false, false
	}
	r.Header.Set("Content-Type", mediaType)
	r.Header.Set("Accept-Encoding", "identity")
	r.Header.Set("Cache-Control", "no-store, no-transform")
	r.Header.Set(opHeader, op)
	if p.auth != "" {
		r.Header.Set("Authorization", p.auth)
	}
	switch op {
	case "pull":
		r.Header.Set(ackHeader, strconv.FormatUint(n, 10))
	case "push":
		r.Header.Set(seqHeader, strconv.FormatUint(n, 10))
	}
	start := time.Now()
	resp, err := p.client.Do(r)
	if err != nil {
		return nil, false, true
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusRequestTimeout, http.StatusTooManyRequests, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return nil, false, true
	case http.StatusOK, http.StatusCreated, http.StatusNoContent:
	default:
		return nil, false, false
	}
	if resp.Uncompressed || resp.Header.Values("Content-Encoding") != nil {
		return nil, false, false
	}
	limit := 0
	if op == "pull" {
		limit = blockSize
	} else if op == "open" {
		limit = keySize
	}
	if resp.ContentLength > int64(limit) {
		return nil, false, false
	}
	data, err = io.ReadAll(io.LimitReader(resp.Body, int64(limit+1)))
	if err != nil {
		return nil, false, true
	}
	if len(data) > limit || len(data) > 0 && single(resp.Header, "Content-Type") != mediaType {
		return nil, false, false
	}
	switch op {
	case "open":
		ok = resp.StatusCode == http.StatusCreated && len(data) == keySize
	case "push":
		ack, valid := number(resp.Header, ackHeader)
		ok = valid && ack == n && resp.StatusCode == http.StatusNoContent
	case "pull":
		seq, valid := number(resp.Header, seqHeader)
		if resp.StatusCode == http.StatusNoContent {
			ok = valid && seq == n && time.Since(start) >= pollWait-time.Second
		} else {
			ok = valid && seq == n+1 && resp.StatusCode == http.StatusOK && len(data) > 0
		}
	case "close":
		ok = resp.StatusCode == http.StatusNoContent
	}
	return data, ok, false
}
