package saasci

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"io"
	"net/http"
	"os"
	"path/filepath"

	"github.com/tzf1003/xmesh/internal/atomicfile"
)

// Only the device administrator can choose this file. Never pass its path or
// unparsed contents to a runner (a slot may be mounted into a container).
const giteaCAEnv = "XMESH_SAAS_CI_GITEA_CA_FILE"

func giteaCA() ([]*x509.Certificate, error) {
	path := os.Getenv(giteaCAEnv)
	if path == "" {
		return nil, nil
	}
	const limit = 1 << 20
	if !filepath.IsAbs(path) {
		return nil, ErrUnavailable
	}
	st, err := os.Lstat(path)
	if err != nil || !st.Mode().IsRegular() || st.Size() <= 0 || st.Size() > limit {
		return nil, ErrUnavailable
	}
	f, err := atomicfile.Open(path)
	if err != nil {
		return nil, ErrUnavailable
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil || !os.SameFile(st, opened) {
		return nil, ErrUnavailable
	}
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || len(data) > limit {
		return nil, ErrUnavailable
	}
	var certs []*x509.Certificate
	for data = bytes.TrimSpace(data); len(data) > 0; {
		if !bytes.HasPrefix(data, []byte("-----BEGIN CERTIFICATE-----")) {
			return nil, ErrUnavailable
		}
		block, rest := pem.Decode(data)
		// pem.Decode can silently skip a malformed first block.
		if block == nil || block.Type != "CERTIFICATE" || len(block.Headers) != 0 ||
			bytes.Count(data[:len(data)-len(rest)], []byte("-----BEGIN ")) != 1 {
			return nil, ErrUnavailable
		}
		cert, err := x509.ParseCertificate(block.Bytes)
		if err != nil || !cert.IsCA {
			return nil, ErrUnavailable
		}
		certs = append(certs, cert)
		data = bytes.TrimSpace(rest)
	}
	if len(certs) == 0 {
		return nil, ErrUnavailable
	}
	return certs, nil
}

// Keep the extra roots on this Gitea request only. The shared client also
// sends credentials to other providers and must retain its own trust policy.
func (f *fleet) providerRequest(provider string, req *http.Request) (*http.Response, error) {
	if provider != "gitea" || os.Getenv(giteaCAEnv) == "" {
		return f.client.Do(req)
	}
	certs, err := giteaCA()
	if err != nil {
		return nil, err
	}
	base := f.client.Transport
	if base == nil {
		base = http.DefaultTransport
	}
	t, ok := base.(*http.Transport)
	if !ok {
		return nil, ErrUnavailable
	}
	tr := t.Clone()
	tr.DisableKeepAlives = true
	if tr.TLSClientConfig == nil {
		tr.TLSClientConfig = &tls.Config{}
	}
	if tr.TLSClientConfig.InsecureSkipVerify {
		return nil, ErrUnavailable
	}
	roots := tr.TLSClientConfig.RootCAs
	if roots == nil {
		roots, err = x509.SystemCertPool()
		if err != nil {
			return nil, ErrUnavailable
		}
	} else {
		roots = roots.Clone()
	}
	for _, cert := range certs {
		roots.AddCert(cert)
	}
	tr.TLSClientConfig.RootCAs = roots
	client := *f.client
	client.Transport = tr
	return client.Do(req)
}
