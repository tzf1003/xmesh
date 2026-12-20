package saasdaemon

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"time"

	"github.com/tzf1003/xmesh/internal/atomicfile"
	"github.com/tzf1003/xmesh/internal/privdir"
	"github.com/tzf1003/xmesh/internal/saaswire"
)

// An ephemeral, mutually authenticated loopback channel works with long state
// paths and Windows user ACLs. A stale port cannot impersonate a live Agent.
// The private capability is unrelated to either the device or MCP credentials.
type ipcEndpoint struct {
	Address     string `json:"address"`
	Certificate []byte `json:"certificate"`
	Seed        []byte `json:"seed"`
}

const ipcFile = "agent-ipc.json"

var ErrIPC = errors.New("无法连接本机 Agent，请检查后台服务和客户端版本")

func (e ipcEndpoint) config() (*tls.Config, error) {
	cert, err := x509.ParseCertificate(e.Certificate)
	if err != nil || len(e.Seed) != ed25519.SeedSize {
		return nil, ErrIPC
	}
	pool := x509.NewCertPool()
	pool.AddCert(cert)
	return &tls.Config{MinVersion: tls.VersionTLS13, RootCAs: pool, ClientCAs: pool, ClientAuth: tls.RequireAndVerifyClientCert, Certificates: []tls.Certificate{{Certificate: [][]byte{e.Certificate}, PrivateKey: ed25519.NewKeyFromSeed(e.Seed), Leaf: cert}}}, nil
}

// Only the IPC directory contains the ephemeral key. A caller may provide a
// traversable state root, but other users must not be able to swap its entries.
func ipcDirectory(state string, create bool) (string, error) {
	st, err := os.Lstat(state)
	if err != nil || !st.IsDir() || runtime.GOOS != "windows" && st.Mode().Perm()&0022 != 0 {
		return "", ErrIPC
	}
	dir := filepath.Join(state, "ipc")
	st, err = os.Lstat(dir)
	if create && os.IsNotExist(err) {
		if err := privdir.Ensure(dir); err != nil {
			return "", err
		}
		st, err = os.Lstat(dir)
	}
	if err != nil || !st.IsDir() || privdir.Verify(dir) != nil {
		return "", ErrIPC
	}
	return dir, nil
}

func StartIPC(parent context.Context, state string, dispatch func(context.Context, saaswire.Command) (any, string)) (func(), error) {
	dir, err := ipcDirectory(state, true)
	if err != nil {
		return nil, err
	}
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	template := &x509.Certificate{SerialNumber: big.NewInt(1), NotBefore: now.Add(-time.Hour), NotAfter: now.AddDate(10, 0, 0), IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)}, KeyUsage: x509.KeyUsageDigitalSignature}
	der, err := x509.CreateCertificate(rand.Reader, template, template, pub, key)
	if err != nil {
		return nil, err
	}
	ep := ipcEndpoint{Certificate: der, Seed: key.Seed()}
	cfg, err := ep.config()
	if err != nil {
		return nil, err
	}
	ln, err := tls.Listen("tcp4", "127.0.0.1:0", cfg)
	if err != nil {
		return nil, err
	}
	ep.Address = ln.Addr().String()
	path := filepath.Join(dir, ipcFile)
	f, err := os.CreateTemp(dir, ".ipc-*")
	if err != nil {
		ln.Close()
		return nil, err
	}
	defer os.Remove(f.Name())
	err = json.NewEncoder(f).Encode(ep)
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil || atomicfile.Replace(f.Name(), path) != nil {
		ln.Close()
		return nil, ErrIPC
	}
	ctx, cancel := context.WithCancel(parent)
	var wg sync.WaitGroup
	slots := make(chan struct{}, 8)
	wg.Go(func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			select {
			case slots <- struct{}{}:
			default:
				conn.Close()
				continue
			}
			wg.Go(func() {
				defer func() { <-slots }()
				defer conn.Close()
				stop := context.AfterFunc(ctx, func() { conn.Close() })
				defer stop()
				conn.SetDeadline(time.Now().Add(4 * time.Second))
				var action string
				if json.NewDecoder(io.LimitReader(conn, 128)).Decode(&action) != nil {
					return
				}
				var nonce [16]byte
				rand.Read(nonce[:])
				cmd := saaswire.Command{ID: hex.EncodeToString(nonce[:]), Action: action, Input: []byte("{}")}
				if saaswire.ParseConnector(cmd) == nil {
					return
				}
				call, end := context.WithTimeout(ctx, 25*time.Second)
				defer end()
				conn.SetDeadline(time.Now().Add(26 * time.Second))
				result, code := dispatch(call, cmd)
				if code == "" {
					_ = json.NewEncoder(conn).Encode(result)
				}
			})
		}
	})
	return func() { cancel(); ln.Close(); wg.Wait(); os.Remove(path) }, nil
}
func CallIPC(ctx context.Context, state, action string, out any) error {
	dir, err := ipcDirectory(state, false)
	if err != nil || saaswire.ParseConnector(saaswire.Command{Action: action, Input: []byte("{}")}) == nil {
		return ErrIPC
	}
	path := filepath.Join(dir, ipcFile)
	st, err := os.Lstat(path)
	if err != nil || !st.Mode().IsRegular() || st.Size() > 4096 || runtime.GOOS != "windows" && st.Mode().Perm() != 0600 {
		return ErrIPC
	}
	data, err := atomicfile.ReadFile(path)
	var ep ipcEndpoint
	if err != nil || !saaswire.Decode(data, &ep) {
		return ErrIPC
	}
	host, _, err := net.SplitHostPort(ep.Address)
	if err != nil || host != "127.0.0.1" {
		return ErrIPC
	}
	cfg, err := ep.config()
	if err != nil {
		return ErrIPC
	}
	ctx, cancel := context.WithTimeout(ctx, 27*time.Second)
	defer cancel()
	dial := tls.Dialer{Config: cfg, NetDialer: &net.Dialer{Timeout: 2 * time.Second}}
	conn, err := dial.DialContext(ctx, "tcp4", ep.Address)
	if err != nil {
		return ErrIPC
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	if json.NewEncoder(conn).Encode(action) != nil || json.NewDecoder(io.LimitReader(conn, 32<<10)).Decode(out) != nil {
		return ErrIPC
	}
	return nil
}
