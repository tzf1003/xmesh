package saaswire

import (
	"crypto"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"regexp"
	"time"

	"github.com/tzf1003/xmesh/internal/device"
	"github.com/tzf1003/xmesh/internal/oauth"
)

const PrivateProtocol = "xmesh-private-v1"
const TicketLife = 45 * time.Second

var ErrTicket = errors.New("invalid or expired session ticket")
var noncePattern = regexp.MustCompile(`^[0-9a-f]{32}$`)

type Claims struct {
	Version string   `json:"protocol_version"`
	Tenant  string   `json:"tenant_id"`
	Caller  string   `json:"caller_id"`
	Target  string   `json:"target_device_id"`
	Alias   string   `json:"target_alias"`
	Client  string   `json:"client_id"`
	Scopes  []string `json:"scopes"`
	Purpose string   `json:"purpose"`
	Session string   `json:"session_id"`
	Nonce   string   `json:"nonce"`
	Issued  int64    `json:"issued_at"`
	Expires int64    `json:"expires_at"`
}

type Ticket struct {
	Claims    Claims `json:"claims"`
	Signature []byte `json:"signature"`
}

func randomID() string { var buf [16]byte; rand.Read(buf[:]); return hex.EncodeToString(buf[:]) }
func (c Claims) signed() []byte {
	b, _ := json.Marshal(c)
	return append([]byte("xmesh-private-ticket-v1\n"), b...)
}
func Issue(id *device.Identity, c Claims, now time.Time) (Ticket, error) {
	c.Version = PrivateProtocol
	c.Issued = now.Unix()
	limit := now.Add(TicketLife).Unix()
	if c.Expires == 0 || c.Expires > limit {
		c.Expires = limit
	}
	c.Nonce = randomID()
	c.Session = randomID()
	signer, ok := id.TLSCertificate().PrivateKey.(crypto.Signer)
	if !ok {
		return Ticket{}, ErrTicket
	}
	sig, err := signer.Sign(rand.Reader, c.signed(), crypto.Hash(0))
	if err != nil {
		return Ticket{}, err
	}
	t := Ticket{c, sig}
	return t, t.Verify(id.Document("issuer"), c.Tenant, c.Caller, c.Target, now)
}

// Both endpoints verify the key enrolled at binding, never a key carried by a ticket.
func (t Ticket) Verify(issuer device.Document, tenant, caller, target string, now time.Time) error {
	c := t.Claims
	if c.Version != PrivateProtocol || tenant == "" || c.Tenant != tenant || caller == "" || caller != c.Caller || target == "" || target != c.Target || c.Client == "" || c.Alias == "" || !noncePattern.MatchString(c.Nonce) || !noncePattern.MatchString(c.Session) || c.Issued > now.Unix()+5 || c.Issued < now.Unix()-45 || c.Expires <= now.Unix() || c.Expires <= c.Issued || c.Expires-c.Issued > 45 || issuer.Validate() != nil {
		return ErrTicket
	}
	switch c.Purpose {
	case "catalog", "call":
		if _, err := oauth.Expand(c.Scopes); err != nil || !oauth.Allows(c.Scopes, "", "devices_list", "") {
			return ErrTicket
		}
	default:
		return ErrTicket
	}
	key, err := x509.ParsePKIXPublicKey(issuer.PublicKey)
	pub, ok := key.(ed25519.PublicKey)
	if err != nil || !ok || !ed25519.Verify(pub, c.signed(), t.Signature) {
		return ErrTicket
	}
	return nil
}

type Device struct {
	ID      string `json:"device_id"`
	Name    string `json:"name"`
	Online  bool   `json:"online"`
	Private bool   `json:"private_direct"`
}
type Signal struct {
	Op         string   `json:"op"`
	Action     string   `json:"action,omitempty"`
	Target     string   `json:"target,omitempty"`
	Session    string   `json:"session_id,omitempty"`
	Candidates []string `json:"candidates,omitempty"`
	Path       string   `json:"path,omitempty"`
	Rx         int64    `json:"rx_bytes,omitempty"`
	Tx         int64    `json:"tx_bytes,omitempty"`
}
type Offer struct {
	Ticket     Ticket   `json:"ticket"`
	Candidates []string `json:"candidates,omitempty"`
}
type SignalResult struct {
	Devices []Device `json:"devices,omitempty"`
	Offer   *Offer   `json:"offer,omitempty"`
	OK      bool     `json:"ok"`
}
