// Command xmesh-server runs the account console, OAuth edge and outbound relay.
package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/tzf1003/xmesh/internal/atomicfile"
	"github.com/tzf1003/xmesh/internal/hosted"
	"github.com/tzf1003/xmesh/internal/hostportal"
	"github.com/tzf1003/xmesh/internal/hostwire"
	"github.com/tzf1003/xmesh/internal/privdir"
	"github.com/tzf1003/xmesh/internal/saasstun"
)

var buildVersion = "dev"

func main() {
	if e := run(); e != nil {
		log.Fatal(e)
	}
}
func run() error {
	if len(os.Args) == 2 && (os.Args[1] == "version" || os.Args[1] == "--version") {
		fmt.Println("xmesh-server", buildVersion)
		return nil
	}
	stunOnly := flag.Bool("stun-only", false, "serve only STUN Binding at --stun-listen")
	stun := flag.String("stun-listen", "", "optional UDP address for the STUN Binding service")
	saas := flag.String("saas-client-dir", "", "verified standalone Agent release directory")
	clients := flag.String("client-dir", "", "read-only client release directory with manifest.json")
	deviceWS := flag.Bool("device-websocket", false, "accept pinned device mTLS inside a WebSocket behind an HTTPS reverse proxy")
	listen := flag.String("listen", "127.0.0.1:9443", "HTTPS listen address")
	issuer := flag.String("issuer", "", "HTTPS origin matching the public certificate")
	root := flag.String("state-dir", "", "private server state directory (required)")
	certFile := flag.String("cert", "", "TLS certificate chain PEM")
	keyFile := flag.String("key", "", "TLS private key PEM")
	local := flag.Bool("local", false, "create a local development certificate on a loopback listener")
	surface := flag.String("surface", "unified", "MCP tool list: unified, compact or full")
	scopes := flag.String("scopes", "devices:read sys:* fs:read:* exec:*", "space-separated OAuth scopes and baseline console permissions")
	workspaceGrants := flag.String("saas-workspace-grants", "", "additional owner console permissions for managed SaaS Agents: fs:write:<device> and pty:<device>")
	flag.Parse()
	if *stunOnly {
		if *stun == "" || flag.NArg() != 0 || flag.NFlag() != 2 {
			return errors.New("use --stun-only with --stun-listen host:port")
		}
		ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer cancel()
		s, err := saasstun.Listen(ctx, *stun)
		if err != nil {
			return err
		}
		defer s.Close()
		<-ctx.Done()
		return nil
	}
	if *root == "" || flag.NArg() != 0 || len(strings.Fields(*scopes)) == 0 {
		return errors.New("supply --state-dir, see --help")
	}
	dir, e := filepath.Abs(*root)
	if e != nil {
		return e
	}
	if filepath.Dir(dir) == dir {
		return errors.New("use a dedicated server directory")
	}
	if st, err := os.Lstat(dir); err == nil && (!st.IsDir() || st.Mode().Perm()&0077 != 0) {
		return errors.New("server directory must be a private directory (0700)")
	}
	if e = privdir.Ensure(dir); e != nil {
		return e
	}
	ln, e := net.Listen("tcp", *listen)
	if e != nil {
		return e
	}
	defer ln.Close()
	var cert tls.Certificate
	if *local {
		if !ln.Addr().(*net.TCPAddr).IP.IsLoopback() || *issuer != "" || *keyFile != "" || *certFile != "" {
			return errors.New("--local requires a loopback listener and generates its own origin and certificate")
		}
		*issuer = "https://" + ln.Addr().String()
		cert, e = localCertificate(dir)
	} else {
		if !hostwire.ValidOrigin(*issuer) || *certFile == "" || *keyFile == "" {
			return errors.New("supply --issuer https://host --cert and --key, or use --local for development")
		}
		cert, e = tls.LoadX509KeyPair(*certFile, *keyFile)
	}
	if e != nil {
		return e
	}
	leaf, e := x509.ParseCertificate(cert.Certificate[0])
	if e != nil {
		return e
	}
	u, _ := url.Parse(*issuer)
	if e = leaf.VerifyHostname(u.Hostname()); e != nil {
		return e
	}
	if time.Now().Before(leaf.NotBefore) || time.Now().After(leaf.NotAfter) {
		return errors.New("TLS certificate is not currently valid")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	opts := hosted.Options{Dir: dir, Issuer: *issuer, Fingerprint: hostwire.Fingerprint(leaf), Scopes: strings.Fields(*scopes),
		SaaSWorkspaceGrants: strings.Fields(*workspaceGrants), Surface: *surface}
	if *clients != "" {
		downloads, err := hostportal.OpenDownloads(*clients)
		if err != nil {
			return fmt.Errorf("client releases: %w", err)
		}
		defer downloads.Close()
		opts.Clients = downloads
	}
	if *saas != "" {
		downloads, err := hostportal.OpenSaaSDownloads(*saas)
		if err != nil {
			return fmt.Errorf("SaaS releases: %w", err)
		}
		defer downloads.Close()
		opts.SaaSClients = downloads
	}
	p, e := hosted.Open(ctx, opts)
	if e != nil {
		return e
	}
	defer p.Close()
	if *deviceWS {
		p.EnableDeviceWebSocket(cert)
	}
	if *stun != "" {
		listener, err := saasstun.Listen(ctx, *stun)
		if err != nil {
			return err
		}
		defer listener.Close()
	}
	server := &http.Server{Handler: p, TLSConfig: hosted.TLS(cert), ReadHeaderTimeout: 8 * time.Second, ReadTimeout: 45 * time.Second, IdleTimeout: 90 * time.Second, MaxHeaderBytes: 32 << 10}
	done := make(chan error, 1)
	go func() { done <- server.ServeTLS(ln, "", "") }()
	fmt.Printf("xmesh-server %s listening %s\n", buildVersion, *issuer)
	select {
	case e = <-done:
		return e
	case <-ctx.Done():
	}
	deadline, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if e = server.Shutdown(deadline); e != nil {
		return server.Close()
	}
	return nil
}

// Keep the local key stable so a restart never invalidates confirmed SPKI pins.
func localCertificate(dir string) (tls.Certificate, error) {
	path := filepath.Join(dir, "loopback.pem")
	if raw, e := atomicfile.ReadFile(path); e == nil {
		return tls.X509KeyPair(raw, raw)
	} else if !os.IsNotExist(e) {
		return tls.Certificate{}, e
	}
	priv, e := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if e != nil {
		return tls.Certificate{}, e
	}
	now := time.Now()
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(now.UnixNano()), Subject: pkix.Name{CommonName: "localhost"}, NotBefore: now.Add(-time.Minute), NotAfter: now.AddDate(1, 0, 0), KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, IPAddresses: []net.IP{net.ParseIP("127.0.0.1"), net.IPv6loopback}, DNSNames: []string{"localhost"}}
	der, e := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &priv.PublicKey, priv)
	if e != nil {
		return tls.Certificate{}, e
	}
	key, e := x509.MarshalPKCS8PrivateKey(priv)
	if e != nil {
		return tls.Certificate{}, e
	}
	raw := append(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: key})...)
	f, e := os.CreateTemp(dir, ".tls-*")
	if e != nil {
		return tls.Certificate{}, e
	}
	defer os.Remove(f.Name())
	if _, e = f.Write(raw); e == nil {
		e = f.Sync()
	}
	if ce := f.Close(); e == nil {
		e = ce
	}
	if e == nil {
		e = atomicfile.Create(f.Name(), path)
	}
	if e != nil {
		return tls.Certificate{}, e
	}
	return tls.X509KeyPair(raw, raw)
}
