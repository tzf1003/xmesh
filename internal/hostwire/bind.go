// Package hostwire implements the public-key authenticated hosted binding protocol.
package hostwire

import (
	"bytes"
	"context"
	"crypto"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/tzf1003/xmesh/internal/device"
)

// DeviceSNI asks the shared listener for mutual TLS. The HTTP transport strips
// ALPN on WebSocket upgrades. DNS, CONNECT and Host still use the real origin.
// VerifyConnection authenticates the pinned leaf key independently of SNI.
const DeviceSNI = "device.xmesh.invalid"

var (
	ErrTimeout     = errors.New("连接平台超时，请检查网络后重试")
	ErrNetwork     = errors.New("无法连接平台，请检查网络及代理设置")
	ErrCertificate = errors.New("平台证书指纹或有效期不匹配")
	ErrRejected    = errors.New("平台拒绝绑定")
	ErrLink        = errors.New("绑定链接无效")
	ErrProof       = errors.New("设备持有证明无效")
	tenantPattern  = regexp.MustCompile(`^t-[a-f0-9]{12,64}$`)
	fpPattern      = regexp.MustCompile(`^[0-9a-f]{64}$`)
	hostPattern    = regexp.MustCompile(`^[a-zA-Z0-9.\-:\[\]]+$`)
)

func ValidTenant(id string) bool { return tenantPattern.MatchString(id) }
func ValidOrigin(raw string) bool {
	u, e := url.Parse(raw)
	if e != nil || len(raw) > 300 || u.Scheme != "https" || u.Hostname() == "" || !hostPattern.MatchString(u.Host) || strings.HasSuffix(u.Host, ":") || raw != "https://"+u.Host || u.User != nil {
		return false
	}
	if port := u.Port(); port != "" {
		n, err := strconv.ParseUint(port, 10, 16)
		if err != nil || n == 0 || strconv.Itoa(int(n)) != port {
			return false
		}
	}
	host := u.Hostname()
	if ip := net.ParseIP(host); ip != nil {
		return strings.HasPrefix(u.Host, "[") == strings.Contains(host, ":")
	}
	if strings.ContainsAny(u.Host, "[]") || strings.Contains(host, ":") || len(host) > 253 {
		return false
	}
	for part := range strings.SplitSeq(host, ".") {
		if len(part) == 0 || len(part) > 63 || part[0] == '-' || part[len(part)-1] == '-' {
			return false
		}
	}
	return true
}
func Fingerprint(c *x509.Certificate) string {
	return fmt.Sprintf("%x", sha256.Sum256(c.RawSubjectPublicKeyInfo))
}
func TokenHash(t string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(t))) }
func NewToken() string {
	var b [32]byte
	rand.Read(b[:])
	return "xmb1_" + base64.RawURLEncoding.EncodeToString(b[:])
}
func validToken(s string) bool {
	b, e := base64.RawURLEncoding.Strict().DecodeString(strings.TrimPrefix(s, "xmb1_"))
	return e == nil && len(s) == 48 && strings.HasPrefix(s, "xmb1_") && len(b) == 32
}

type Link struct{ Server, Token, FP string }

func (l Link) URL() string {
	return "xmesh://bind?v=1&server=" + url.QueryEscape(l.Server) + "&token=" + l.Token + "&fp=" + l.FP
}
func ParseLink(raw string) (Link, error) {
	if len(raw) > 2048 {
		return Link{}, ErrLink
	}
	u, e := url.Parse(raw)
	if e != nil || u.User != nil || u.Opaque != "" || u.ForceQuery || u.RawPath != "" {
		return Link{}, ErrLink
	}
	var server string
	var q url.Values
	switch {
	case u.Scheme == "xmesh" && u.Host == "bind" && u.Path == "" && !strings.Contains(raw, "#"):
		q, e = url.ParseQuery(u.RawQuery)
		server = q.Get("server")
		if len(q["server"]) != 1 {
			return Link{}, ErrLink
		}
		q.Del("server")
	case u.Scheme == "https" && u.Path == "/bind" && u.RawQuery == "":
		server = "https://" + u.Host
		q, e = url.ParseQuery(u.EscapedFragment())
	default:
		return Link{}, ErrLink
	}
	if e != nil || len(q) != 3 || len(q["v"]) != 1 || len(q["token"]) != 1 || len(q["fp"]) != 1 || q.Get("v") != "1" || !ValidOrigin(server) || !validToken(q.Get("token")) || !fpPattern.MatchString(q.Get("fp")) {
		return Link{}, ErrLink
	}
	return Link{server, q.Get("token"), q.Get("fp")}, nil
}

// The locally confirmed link carries the HTTPS key, including for a private
// installation with a self-signed certificate. Never reuse this policy for other origins.
func (l Link) TLSConfig(id *device.Identity) *tls.Config {
	c := &tls.Config{MinVersion: tls.VersionTLS13, InsecureSkipVerify: true, VerifyConnection: func(state tls.ConnectionState) error {
		if len(state.PeerCertificates) == 0 {
			return ErrLink
		}
		leaf := state.PeerCertificates[0]
		now := time.Now()
		if now.Before(leaf.NotBefore) || now.After(leaf.NotAfter) || Fingerprint(leaf) != l.FP {
			return ErrCertificate
		}
		return nil
	}}
	if id != nil {
		c.ServerName = DeviceSNI
		c.GetClientCertificate = func(*tls.CertificateRequestInfo) (*tls.Certificate, error) { return id.TLSCertificate(), nil }
	}
	return c
}

type Binding struct {
	TenantID string          `json:"tenant_id"`
	Server   string          `json:"server"`
	FP       string          `json:"fp"`
	DeviceID string          `json:"device_id"`
	Peer     device.Document `json:"server_identity"`
}
type Request struct {
	Token     string          `json:"token"`
	Device    device.Document `json:"device"`
	Nonce     string          `json:"nonce"`
	Timestamp int64           `json:"ts"`
	Proof     []byte          `json:"proof"`
}

func (r Request) message(origin string) []byte {
	return []byte(fmt.Sprintf("xmesh-bind-v1\n%s\n%s\n%s\n%s\n%s\n%d", origin, TokenHash(r.Token), r.Device.DeviceID, r.Device.Name, r.Nonce, r.Timestamp))
}
func (r Request) Verify(origin string, now time.Time) error {
	n, e := hex.DecodeString(r.Nonce)
	if !validToken(r.Token) || e != nil || len(n) != 24 || r.Device.Validate() != nil || r.Timestamp < now.Unix()-60 || r.Timestamp > now.Unix()+60 {
		return ErrProof
	}
	pub, e := x509.ParsePKIXPublicKey(r.Device.PublicKey)
	if e != nil {
		return ErrProof
	}
	key, ok := pub.(ed25519.PublicKey)
	if !ok || !ed25519.Verify(key, r.message(origin), r.Proof) {
		return ErrProof
	}
	return nil
}
func NewRequest(link Link, id *device.Identity, name string) (Request, error) {
	var nonce [24]byte
	rand.Read(nonce[:])
	r := Request{Token: link.Token, Device: id.Document(name), Nonce: hex.EncodeToString(nonce[:]), Timestamp: time.Now().Unix()}
	if !validToken(link.Token) || !ValidOrigin(link.Server) || !fpPattern.MatchString(link.FP) || r.Device.Validate() != nil {
		return Request{}, ErrLink
	}
	signer, ok := id.TLSCertificate().PrivateKey.(crypto.Signer)
	if !ok {
		return Request{}, ErrProof
	}
	var err error
	r.Proof, err = signer.Sign(rand.Reader, r.message(link.Server), crypto.Hash(0))
	return r, err
}
func Redeem(ctx context.Context, link Link, id *device.Identity, name string) (Binding, error) {
	p, e := NewRequest(link, id, name)
	if e != nil {
		return Binding{}, e
	}
	raw, e := json.Marshal(p)
	if e != nil {
		return Binding{}, e
	}
	req, e := http.NewRequestWithContext(ctx, http.MethodPost, link.Server+"/v1/bootstrap/redeem", bytes.NewReader(raw))
	if e != nil {
		return Binding{}, ErrLink
	}
	req.Header.Set("Content-Type", "application/json")
	tr := link.Transport(id)
	defer tr.CloseIdleConnections()
	client := &http.Client{Timeout: 42 * time.Second, Transport: tr, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, e := client.Do(req)
	if e != nil {
		return Binding{}, connectionError(e)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		if resp.StatusCode == http.StatusConflict {
			var result struct {
				Error string `json:"error"`
			}
			if json.NewDecoder(io.LimitReader(resp.Body, 1024)).Decode(&result) == nil && result.Error == "invalid_or_expired_link" {
				return Binding{}, ErrLink
			}
		}
		return Binding{}, fmt.Errorf("%w（HTTP %d）", ErrRejected, resp.StatusCode)
	}
	var b Binding
	if json.NewDecoder(io.LimitReader(resp.Body, 16384)).Decode(&b) != nil || b.Peer.Validate() != nil || b.DeviceID != id.ID || b.Peer.DeviceID == id.ID || b.Server != link.Server || b.FP != link.FP || !ValidTenant(b.TenantID) {
		return Binding{}, ErrLink
	}
	return b, nil
}

// Do not forward network diagnostics or server-supplied strings to the operator.
func connectionError(err error) error {
	var timeout net.Error
	var cert *tls.CertificateVerificationError
	switch {
	case errors.Is(err, ErrCertificate), errors.As(err, &cert):
		return ErrCertificate
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &timeout) && timeout.Timeout():
		return ErrTimeout
	default:
		return ErrNetwork
	}
}
