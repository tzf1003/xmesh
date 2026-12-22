package cwd

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// CredentialDirectories is shared by setup and the account file browser.
func CredentialDirectories() []string {
	return []string{"~/.ssh", "~/.gnupg", "~/.aws", "~/.config/gcloud", "~/.azure", "~/.kube", "~/.docker"}
}

// UseDevicePaths applies to one authorized call. Keep the configured directory
// as the starting point and preserve every configured denial.
func (r *Resolver) UseDevicePaths(stateRoot, workspace string) {
	if !filepath.IsAbs(stateRoot) || !filepath.IsAbs(workspace) || r.devicePaths {
		return
	}
	r.devicePaths = true
	r.anchors = append([]string{r.Home, r.Default, workspace}, r.Policy.Allow...)
	r.Policy.Allow = nil
	paths := append(CredentialDirectories(), stateRoot, "~/.config/gh", "~/.local/bin/.xmesh-saas-update")
	if runtime.GOOS != "windows" {
		paths = append(paths, "/dev", "/proc", "/sys")
	}
	for _, rule := range paths {
		p, _, err := r.expand(rule, r.Default, map[string]bool{})
		if err != nil {
			continue
		}
		r.protected = append(r.protected, p)
		if real, err := canonical(p, Parents); err == nil && real != p {
			r.protected = append(r.protected, real)
		}
	}
}

// A device path is local to the selected computer. Exclude Windows network
// shares, device namespaces, alternate data streams and drive-relative paths.
func localPath(p string) bool {
	if runtime.GOOS != "windows" {
		return true
	}
	p = filepath.FromSlash(p)
	for _, part := range strings.Split(p, string(os.PathSeparator)) {
		if part != "." && part != ".." && strings.TrimRight(part, " .") != part {
			return false
		}
	}
	volume := filepath.VolumeName(p)
	return (volume == "" || len(volume) == 2 && filepath.IsAbs(p)) &&
		!strings.HasPrefix(p, string(os.PathSeparator)) && !strings.Contains(p[len(volume):], ":")
}

// On common macOS volumes the same directory is reachable under different
// case spellings. Apply the stricter comparison only to protected names.
func containsDevicePath(p, root string) bool {
	if runtime.GOOS == "darwin" {
		return Within(strings.ToLower(p), strings.ToLower(root))
	}
	return Within(p, root)
}

func (r *Resolver) protectedPath(path string) bool {
	for _, root := range r.protected {
		if containsDevicePath(path, root) {
			return true
		}
	}
	return false
}

// CanRelocate prevents a rename or recursive removal of a protected subtree
// by targeting its parent. The caller supplies a resolved directory entry.
func (r *Resolver) CanRelocate(path string) bool {
	if !r.devicePaths {
		return true
	}
	if filepath.Dir(path) == path {
		return false
	}
	for _, p := range r.anchors {
		if containsDevicePath(p, path) {
			return false
		}
	}
	for _, p := range r.protected {
		if containsDevicePath(p, path) {
			return false
		}
	}
	for _, rule := range r.Policy.Deny {
		if p, _, err := r.expand(rule, r.Default, map[string]bool{}); err == nil && containsDevicePath(p, path) {
			return false
		}
	}
	return true
}
