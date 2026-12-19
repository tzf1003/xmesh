// Package saasstun provides UDP STUN Binding for XMesh address discovery.
package saasstun

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/netip"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/pion/stun/v3"
)

const (
	headerSize  = 20
	maxRequest  = 512
	maxResponse = 52 // header + IPv6 XOR-MAPPED-ADDRESS + FINGERPRINT
)

// Listen binds addr synchronously. Cancellation releases the socket, and
// Close waits for the single packet loop to exit. Both are safe to repeat.
func Listen(ctx context.Context, addr string) (io.Closer, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if addr == "" {
		return nil, errors.New("请指定 STUN 的 UDP 监听地址和端口")
	}
	var lc net.ListenConfig
	conn, err := lc.ListenPacket(ctx, "udp", addr)
	if err != nil {
		return nil, err
	}
	s := &server{conn: conn.(*net.UDPConn), done: make(chan struct{})}
	stop := context.AfterFunc(ctx, s.shutdown)
	go func() {
		defer close(s.done)
		defer stop()
		defer s.shutdown()
		s.serve()
	}()
	return s, nil
}

type server struct {
	conn *net.UDPConn
	done chan struct{}
	once sync.Once
	err  error
}

func (s *server) Addr() net.Addr { return s.conn.LocalAddr() }

func (s *server) shutdown() {
	s.once.Do(func() { s.err = s.conn.Close() })
}

func (s *server) Close() error {
	s.shutdown()
	<-s.done
	return s.err
}

func (s *server) serve() {
	// The extra byte makes truncated datagrams distinguishable from a valid
	// maximum-size message even on platforms that silently discard the tail.
	var buf [maxRequest + 1]byte
	requests := newLimits()
	req, res := stun.New(), stun.New()
	for {
		n, peer, err := s.conn.ReadFromUDPAddrPort(buf[:])
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return
			}
			// UDP can report an ICMP error or an oversized datagram on read.
			if n == 0 {
				time.Sleep(10 * time.Millisecond)
			}
			continue
		}
		if !bindingHeader(buf[:n]) || !requests.allow(time.Now(), peer) {
			continue
		}
		req.Raw = buf[:n]
		if answer(req, res, peer) {
			// One datagram to the observed peer. A failed send is discarded.
			_, _ = s.conn.WriteToUDPAddrPort(res.Raw, peer)
		}
	}
}

func bindingHeader(raw []byte) bool {
	// Check the wire type before decoding. A decoded method and class omit
	// the two reserved high bits. Also require exactly one complete message.
	return len(raw) <= maxRequest && len(raw)%4 == 0 && stun.IsMessage(raw) &&
		binary.BigEndian.Uint16(raw) == stun.BindingRequest.Value() &&
		int(binary.BigEndian.Uint16(raw[2:])) == len(raw)-headerSize
}

// answer handles the unauthenticated Binding profile. Only a SOFTWARE string
// and a final, verified FINGERPRINT may accompany the request.
func answer(req, res *stun.Message, peer netip.AddrPort) bool {
	if req.Decode() != nil {
		return false
	}
	var software, fingerprint bool
	for i, a := range req.Attributes {
		switch a.Type {
		case stun.AttrSoftware:
			if software || !utf8.Valid(a.Value) || utf8.RuneCount(a.Value) >= 128 {
				return false
			}
			software = true
		case stun.AttrFingerprint:
			if i != len(req.Attributes)-1 || stun.Fingerprint.Check(req) != nil {
				return false
			}
			fingerprint = true
		default:
			return false
		}
	}
	mapped := stun.XORMappedAddress{IP: peer.Addr().Unmap().AsSlice(), Port: int(peer.Port())}
	if res.Build(&stun.BindingSuccess, req, &mapped) != nil || fingerprint && stun.Fingerprint.AddTo(res) != nil {
		return false
	}
	// A minimal IPv4 response adds 12 bytes, IPv6 adds 24 bytes. A response
	// fingerprint is already paid for by the corresponding request attribute.
	return len(res.Raw) <= maxResponse && len(res.Raw) <= len(req.Raw)+24
}
