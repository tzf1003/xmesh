package hostportal

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
)

var releaseVersion = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+(?:-[0-9A-Za-z.-]+)?$`)
var saasReleaseVersion = regexp.MustCompile(`^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)-saas\.(0|[1-9][0-9]*)$`)

// A dedicated, read-only release directory is mounted by the operator. Keep the
// verified files open so even an atomic release switch cannot mix two versions.
type Downloads struct {
	version  string
	prefix   string
	manifest []byte
	files    map[string]download
}

type download struct {
	file *os.File
	info os.FileInfo
	sum  string
}

// Version identifies the immutable snapshot served by this handler.
func (d *Downloads) Version() string { return d.version }

func (d *Downloads) Close() {
	for _, item := range d.files {
		item.file.Close()
	}
}

func OpenDownloads(dir string) (*Downloads, error) {
	return openDownloads(dir, "/client/", "xmesh-", releaseVersion)
}

// OpenSaaSDownloads only exposes the dedicated Agent channel. The publisher
// signature is verified when preparing this read-only mirror.
func OpenSaaSDownloads(dir string) (*Downloads, error) {
	return openDownloads(dir, "/saas/", "xmesh-saas-", saasReleaseVersion)
}

func openDownloads(dir, prefix, stem string, version *regexp.Regexp) (*Downloads, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	d, err := openSnapshot(root, prefix, stem, version)
	if err != nil {
		return nil, err
	}
	if prefix == "/saas/" {
		if err := d.loadArchive(root); err != nil {
			d.Close()
			return nil, fmt.Errorf("SaaS download archive: %w", err)
		}
	}
	return d, nil
}

// Each archive/<version> is a complete export-portal tree. Only its pinned
// assets join the routing table. The active manifest alone drives updates.
func (d *Downloads) loadArchive(root *os.Root) error {
	info, err := root.Lstat("archive")
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return errors.New("expected an archive directory")
	}
	archive, err := root.OpenRoot("archive")
	if err != nil {
		return err
	}
	defer archive.Close()
	entries, err := fs.ReadDir(archive.FS(), ".")
	if err != nil {
		return err
	}
	// Each version keeps up to ten verified files open for the server lifetime.
	const maxReleases = 32
	count := 0
	for _, entry := range entries {
		name := entry.Name()
		if !saasReleaseVersion.MatchString(name) {
			continue
		}
		count++
		if count > maxReleases || !entry.IsDir() || name == d.version {
			return fmt.Errorf("invalid or duplicate archived release %s (limit %d)", name, maxReleases)
		}
		sub, err := archive.OpenRoot(name)
		if err != nil {
			return err
		}
		snapshot, err := openSnapshot(sub, d.prefix, "xmesh-saas-", saasReleaseVersion)
		sub.Close()
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		if snapshot.version != name {
			snapshot.Close()
			return fmt.Errorf("archived manifest version mismatch for %s", name)
		}
		maps.Copy(d.files, snapshot.files)
	}
	return nil
}

func openSnapshot(root *os.Root, prefix, stem string, version *regexp.Regexp) (*Downloads, error) {
	f, err := root.Open("manifest.json")
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var manifest struct {
		Version        string            `json:"version"`
		SHA256         map[string]string `json:"sha256"`
		Installers     map[string]string `json:"installers,omitempty"`
		Verification   map[string]string `json:"verification,omitempty"`
		Takeover       bool              `json:"takeover,omitempty"`
		GitHubFallback bool              `json:"github_fallback,omitempty"`
	}
	raw, err := io.ReadAll(io.LimitReader(f, 4097))
	if err != nil || len(raw) > 4096 || json.Unmarshal(raw, &manifest, json.RejectUnknownMembers(true)) != nil || !version.MatchString(manifest.Version) || len(manifest.SHA256) == 0 {
		return nil, errors.New("invalid client manifest")
	}
	d := &Downloads{prefix: prefix, version: manifest.Version, manifest: raw, files: map[string]download{}}
	success := false
	defer func() {
		if !success {
			d.Close()
		}
	}()
	assets := make(map[string]string)
	if (manifest.Takeover || manifest.GitHubFallback) && (manifest.Installers == nil || manifest.Verification == nil) {
		return nil, errors.New("missing signed SaaS installers")
	}
	if manifest.Installers != nil {
		if prefix != "/saas/" || len(manifest.Installers) != 2 || manifest.Installers["install-saas.sh"] == "" || manifest.Installers["install-saas.ps1"] == "" {
			return nil, errors.New("invalid SaaS installer manifest")
		}
		for name, sum := range manifest.Installers {
			assets[name] = sum
		}
	}
	if v := manifest.Verification; v != nil {
		if manifest.Installers == nil || len(v) != 2 || v["saas-manifest.json"] == "" || v["saas-manifest.json.sig"] == "" {
			return nil, errors.New("invalid SaaS verification files")
		}
		for name, sum := range v {
			assets[name] = sum
		}
	}
	for target, sum := range manifest.SHA256 {
		name := stem + target
		switch target {
		case "darwin-arm64", "darwin-amd64", "linux-arm64", "linux-amd64":
		case "windows-arm64", "windows-amd64":
			name += ".exe"
		case "mac-dmg":
			if prefix != "/client/" {
				return nil, errors.New("desktop downloads require the desktop channel")
			}
			name = "xmesh-mac-arm64.dmg"
		default:
			return nil, errors.New("unknown client platform")
		}
		assets[name] = sum
	}
	for name, sum := range assets {
		path := filepath.Join(manifest.Version, name)
		info, err := root.Lstat(path)
		if err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
			return nil, fmt.Errorf("missing client release %s", name)
		}
		file, err := root.Open(path)
		if err != nil {
			return nil, err
		}
		d.files[prefix+filepath.ToSlash(path)] = download{file, info, sum}
		h := sha256.New()
		if n, err := io.Copy(h, file); err != nil || n != info.Size() || hex.EncodeToString(h.Sum(nil)) != sum {
			return nil, fmt.Errorf("client checksum mismatch for %s", name)
		}
	}
	success = true
	return d, nil
}

func (d *Downloads) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Cross-Origin-Resource-Policy", "same-origin")
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		h.Set("Allow", "GET, HEAD")
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if r.URL.RawQuery != "" || r.URL.RawPath != "" {
		http.NotFound(w, r)
		return
	}
	if r.URL.Path == d.prefix+"manifest.json" {
		h.Set("Content-Type", "application/json")
		if r.Method == http.MethodGet {
			w.Write(d.manifest)
		}
		return
	}
	item, ok := d.files[r.URL.Path]
	if !ok {
		http.NotFound(w, r)
		return
	}
	h.Set("Content-Type", "application/octet-stream")
	h.Set("Content-Disposition", `attachment; filename="`+item.info.Name()+`"`)
	h.Set("Cache-Control", "public, max-age=86400, immutable")
	h.Set("ETag", `"`+item.sum+`"`)
	http.ServeContent(w, r, item.info.Name(), item.info.ModTime(), io.NewSectionReader(item.file, 0, item.info.Size()))
}
