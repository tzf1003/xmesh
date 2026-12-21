package saasupdate

import (
	"context"
	"crypto/tls"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
)

// Managed uses only the built-in publisher and either the enrolled server's
// immutable SaaS mirror or the embedded distribution channel. The remote
// command carries a canonical version, never a location or a signing key.
func Managed(ctx context.Context, current, attempt, target, server string, localTLS *tls.Config, progress func(string, int)) (map[string]any, error) {
	if !validVersion(current) || attempt != "" && !attemptRE.MatchString(attempt) || target != "" && target != current && !Newer(target, current) {
		return nil, errManifest
	}
	key := publisherFingerprint()
	if key == "" {
		return nil, errSignature
	}
	src, err := newSource("", "")
	if err != nil {
		return nil, err
	}
	if target != "" {
		src, err = newSource("", server)
		if err != nil {
			return nil, err
		}
		src.mirror = true
		src.http.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		u, _ := url.Parse(server)
		if localTLS != nil && (net.ParseIP(u.Hostname()) != nil || strings.EqualFold(u.Hostname(), "localhost")) {
			src.http.Transport = &http.Transport{TLSClientConfig: localTLS}
		}
		defer src.http.CloseIdleConnections()
	}
	m, err := src.resolve(ctx, target, publisherKey)
	if err != nil {
		return nil, err
	}
	a, err := m.client(platform)
	if err != nil {
		return nil, err
	}
	if compare(m.Version, current) < 0 || attempt != "" && m.Version == current {
		return nil, errRollback
	}
	if attempt != "" {
		exe, e := os.Executable()
		if e != nil {
			return nil, e
		}
		p := publication{owner: ownerID(server), target: exe, version: m.Version, running: current, asset: a, publisher: key, probe: probe, attempt: attempt, progress: progress}
		if err = p.apply(ctx, src); err != nil {
			return nil, err
		}
	}
	return map[string]any{"verified": true, "current": current, "latest": m.Version, "restarting": attempt != ""}, nil
}
