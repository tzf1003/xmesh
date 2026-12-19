package saasquic

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"github.com/quic-go/quic-go"
	"github.com/tzf1003/xmesh/internal/device"
	"github.com/tzf1003/xmesh/internal/saaswire"
)

const (
	protocol        = saaswire.PrivateProtocol
	quicIdleTimeout = 30 * time.Second
)

func verifiedID(cert *x509.Certificate) string {
	if cert == nil {
		return ""
	}
	id, err := device.IDFromKey(cert.PublicKey)
	now := time.Now()
	if err != nil || cert.Subject.CommonName != id || now.Before(cert.NotBefore) || !now.Before(cert.NotAfter) ||
		cert.CheckSignature(cert.SignatureAlgorithm, cert.RawTBSCertificate, cert.Signature) != nil {
		return ""
	}
	return id
}

func (e *Endpoint) tlsConfig(expected string, requested *atomic.Bool) *tls.Config {
	cfg := &tls.Config{
		MinVersion: tls.VersionTLS13, NextProtos: []string{protocol}, SessionTicketsDisabled: true,
		VerifyConnection: func(cs tls.ConnectionState) error {
			if cs.NegotiatedProtocol != protocol || len(cs.PeerCertificates) != 1 {
				return device.ErrUntrusted
			}
			peer := verifiedID(cs.PeerCertificates[0])
			if peer == "" || peer == e.id.ID || expected != "" && peer != expected {
				return device.ErrUntrusted
			}
			return nil
		},
	}
	if expected == "" {
		cfg.ClientAuth = tls.RequireAnyClientCert
		cfg.GetCertificate = func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
			return e.id.TLSCertificate(), nil
		}
	} else {
		// The expected device ID pins the Ed25519 SPKI in VerifyConnection.
		cfg.InsecureSkipVerify = true
		cfg.GetClientCertificate = func(*tls.CertificateRequestInfo) (*tls.Certificate, error) {
			requested.Store(true)
			return e.id.TLSCertificate(), nil
		}
	}
	return cfg
}

func quicConfig() *quic.Config {
	return &quic.Config{
		HandshakeIdleTimeout: 2 * time.Second, MaxIdleTimeout: quicIdleTimeout,
		MaxIncomingStreams: 64, MaxIncomingUniStreams: -1,
		InitialStreamReceiveWindow: 32 << 10, InitialConnectionReceiveWindow: 256 << 10,
	}
}

// Conn is a mutually authenticated device connection shared by multiple
// streams. Each stream needs its own authorization before processing data.
type Conn struct {
	q        *quic.Conn
	peer     string
	endpoint *Endpoint
	// Protected by endpoint.mu. Transport keepalives are independent of use.
	retired   bool
	streams   int
	idleSince time.Time
}

// Quality describes the current path and connection-wide QUIC packet counts.
// Jitter is the RTT mean deviation. Late ACKs can revise Lost downward.
type Quality struct {
	RTT, Jitter time.Duration
	Sent, Lost  uint64
	Closed      bool
}

// Quality returns a concurrent snapshot. Closed reports transport shutdown,
// so a retired connection can still carry live streams.
func (c *Conn) Quality() Quality {
	stats := c.q.ConnectionStats()
	return Quality{
		RTT: stats.SmoothedRTT, Jitter: stats.MeanDeviation,
		Sent: stats.PacketsSent, Lost: stats.PacketsLost,
		Closed: c.q.Context().Err() != nil,
	}
}

// Retire stops reuse and new streams. The endpoint keeps the connection
// tracked until its last stream has closed and had time to drain.
func (c *Conn) Retire() {
	c.endpoint.mu.Lock()
	c.retired = true
	c.endpoint.mu.Unlock()
}

// PeerID is the verified public key identity to match against the stream ticket.
func (c *Conn) PeerID() string { return c.peer }

func (c *Conn) Path() string { return path(c.q.RemoteAddr().(*net.UDPAddr).AddrPort().Addr().Unmap()) }

// Open creates a bidirectional stream. Write the ticket first. QUIC makes the
// stream visible to the peer on the first write.
func (c *Conn) Open(ctx context.Context) (net.Conn, error) {
	return c.stream(ctx, c.q.OpenStreamSync)
}

// Accept returns a raw stream. The caller must verify its ticket against
// PeerID, the local device and tenant before dispatching any application data.
func (c *Conn) Accept(ctx context.Context) (net.Conn, error) {
	return c.stream(ctx, c.q.AcceptStream)
}

func (c *Conn) stream(ctx context.Context, acquire func(context.Context) (*quic.Stream, error)) (net.Conn, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	c.endpoint.mu.Lock()
	retired := c.retired
	c.endpoint.mu.Unlock()
	if retired {
		return nil, net.ErrClosed
	}

	// Acquisition can block on stream credit or a peer. Recheck retirement
	// under the same lock as registration before handing the stream out.
	s, err := acquire(ctx)
	if err != nil {
		return nil, err
	}
	c.endpoint.mu.Lock()
	if _, live := c.endpoint.active[c]; !live || c.retired || c.q.Context().Err() != nil {
		c.endpoint.mu.Unlock()
		s.CancelRead(0)
		s.CancelWrite(0)
		return nil, net.ErrClosed
	}
	c.streams++
	c.endpoint.mu.Unlock()
	return &stream{Stream: s, conn: c}, nil
}

func (c *Conn) streamClosed() {
	c.endpoint.mu.Lock()
	defer c.endpoint.mu.Unlock()
	c.streams--
	if c.streams == 0 {
		c.idleSince = time.Now()
	}
}

// Close ends all streams on this connection. Close the stream alone to finish one call.
func (c *Conn) Close() error { return c.q.CloseWithError(0, "") }

type stream struct {
	*quic.Stream
	conn    *Conn
	writeMu sync.Mutex
	once    sync.Once
}

func (s *stream) LocalAddr() net.Addr  { return s.conn.q.LocalAddr() }
func (s *stream) RemoteAddr() net.Addr { return s.conn.q.RemoteAddr() }

func (s *stream) Write(p []byte) (int, error) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	return s.Stream.Write(p)
}

func (s *stream) Close() (err error) {
	s.once.Do(func() {
		defer s.conn.streamClosed()
		s.CancelRead(0)
		// A QUIC FIN must not race a running Write. If flow control is
		// blocking it, abort that direction to honor net.Conn.Close.
		if !s.writeMu.TryLock() {
			s.CancelWrite(0)
			return
		}
		defer s.writeMu.Unlock()
		err = s.Stream.Close()
	})
	return err
}
