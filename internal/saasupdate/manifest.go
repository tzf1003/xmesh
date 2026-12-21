// Package saasupdate verifies and installs the standalone XMesh SaaS Agent.
package saasupdate

import (
	"bytes"
	"crypto/sha512"
	"encoding/base64"
	json "encoding/json/v2"
	"encoding/pem"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"golang.org/x/crypto/ssh"
)

const (
	manifestFile = "saas-manifest.json"
	namespace    = "xmesh-saas-update"
	maxManifest  = 64 << 10
	maxSignature = 4096
	maxAsset     = 512 << 20
)

// Set independently of the downloaded release at build time. The key is the
// second field of a publisher-approved OpenSSH Ed25519 public key.
var publisherKey, channelRoot string

var (
	versionRE    = regexp.MustCompile(`^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)-saas\.(0|[1-9][0-9]*)$`)
	digestRE     = regexp.MustCompile(`^[0-9a-f]{64}$`)
	errSignature = errors.New("SaaS 发布签名校验失败，请核对独立配置的发布公钥和发布文件")
	errManifest  = errors.New("SaaS 发布清单的产品、版本、平台或文件信息无效")
)

// Newer compares only canonical SaaS versions, including the numeric release index.
func Newer(candidate, current string) bool {
	return validVersion(candidate) && validVersion(current) && compare(candidate, current) > 0
}
func ValidVersion(s string) bool { return validVersion(s) }
func validVersion(s string) bool { return len(s) <= 80 && versionRE.MatchString(s) }

// Inputs have canonical decimal components. Comparing lengths first avoids
// both machine integer overflow and lexical ordering of .10 before .2.
func compare(a, b string) int {
	x, y := versionRE.FindStringSubmatch(a), versionRE.FindStringSubmatch(b)
	for i := 1; i < len(x); i++ {
		if d := len(x[i]) - len(y[i]); d != 0 {
			return d
		}
		if d := strings.Compare(x[i], y[i]); d != 0 {
			return d
		}
	}
	return 0
}

type Asset struct {
	Name   string `json:"name"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

type Manifest struct {
	Schema     int              `json:"schema_version"`
	Product    string           `json:"product"`
	Channel    string           `json:"channel"`
	Version    string           `json:"version"`
	Tag        string           `json:"tag"`
	Clients    map[string]Asset `json:"clients"`
	Servers    map[string]Asset `json:"servers"`
	Installers map[string]Asset `json:"installers"`
}

func clientName(version, platform string) string {
	name := "xmesh-saas-" + version + "-" + platform
	if strings.HasPrefix(platform, "windows-") {
		name += ".exe"
	}
	return name
}

func (a Asset) valid(name string) bool {
	return a.Name == name && a.Size > 0 && a.Size <= maxAsset && digestRE.MatchString(a.SHA256)
}

// VerifyManifest takes a trusted public key from the caller's configuration,
// never from an asset or a field of the signed document. A mirror may carry
// only a subset of platforms. The requested client must still be present.
func VerifyManifest(raw, signature []byte, publicKey string) (Manifest, error) {
	var m Manifest
	if len(raw) > maxManifest || len(signature) > maxSignature || !verifySignature(raw, signature, publicKey) {
		return m, errSignature
	}
	if json.Unmarshal(raw, &m, json.RejectUnknownMembers(true)) != nil ||
		m.Schema != 1 || m.Product != "xmesh-saas" || m.Channel != "saas" ||
		!validVersion(m.Version) || m.Tag != "saas-"+m.Version || len(m.Clients) == 0 || len(m.Installers) != 2 {
		return Manifest{}, errManifest
	}
	for p, a := range m.Clients {
		switch p {
		case "darwin-amd64", "darwin-arm64", "linux-amd64", "linux-arm64", "windows-amd64", "windows-arm64":
		default:
			return Manifest{}, errManifest
		}
		if !a.valid(clientName(m.Version, p)) {
			return Manifest{}, errManifest
		}
	}
	for p, a := range m.Servers {
		if (p != "linux-amd64" && p != "linux-arm64") || !a.valid("xmesh-server-"+m.Version+"-"+p+".tar.gz") {
			return Manifest{}, errManifest
		}
	}
	for _, name := range []string{"install-saas.sh", "install-saas.ps1"} {
		if !m.Installers[name].valid(name) {
			return Manifest{}, errManifest
		}
	}
	return m, nil
}

func parseKey(encoded string) (ssh.PublicKey, error) {
	raw, err := base64.StdEncoding.Strict().DecodeString(encoded)
	if err != nil || len(raw) != 51 || base64.StdEncoding.EncodeToString(raw) != encoded {
		return nil, errSignature
	}
	key, err := ssh.ParsePublicKey(raw)
	if err != nil || key.Type() != ssh.KeyAlgoED25519 {
		return nil, errSignature
	}
	return key, nil
}

// OpenSSH PROTOCOL.sshsig v1, restricted to the release namespace, Ed25519
// and ssh-keygen's default SHA-512 message prehash. Asset digests use SHA-256.
func verifySignature(raw, armor []byte, publicKey string) bool {
	key, err := parseKey(publicKey)
	if err != nil {
		return false
	}
	block, rest := pem.Decode(armor)
	if block == nil || block.Type != "SSH SIGNATURE" || len(block.Headers) != 0 || len(bytes.TrimSpace(rest)) != 0 || !bytes.HasPrefix(block.Bytes, []byte("SSHSIG")) {
		return false
	}
	var envelope struct {
		Version                   uint32
		PublicKey                 []byte
		Namespace, Reserved, Hash string
		Signature                 []byte
	}
	if ssh.Unmarshal(block.Bytes[6:], &envelope) != nil || envelope.Version != 1 || !bytes.Equal(envelope.PublicKey, key.Marshal()) || envelope.Namespace != namespace || envelope.Reserved != "" || envelope.Hash != "sha512" {
		return false
	}
	var sig ssh.Signature
	if ssh.Unmarshal(envelope.Signature, &sig) != nil || len(sig.Rest) != 0 || sig.Format != ssh.KeyAlgoED25519 {
		return false
	}
	digest := sha512.Sum512(raw)
	message := ssh.Marshal(struct {
		Namespace, Reserved, Hash string
		Digest                    []byte
	}{namespace, "", "sha512", digest[:]})
	return key.Verify(append([]byte("SSHSIG"), message...), &sig) == nil
}

func (m Manifest) client(platform string) (Asset, error) {
	a, ok := m.Clients[platform]
	if !ok {
		return Asset{}, fmt.Errorf("发布版本 %s 缺少 %s 客户端", m.Version, platform)
	}
	return a, nil
}
