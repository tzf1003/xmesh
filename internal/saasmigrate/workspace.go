package saasmigrate

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"

	"github.com/tzf1003/xmesh/internal/config"
	"github.com/tzf1003/xmesh/internal/cwd"
	"go.yaml.in/yaml/v3"
)

var errWorkspace = errors.New("原工作区或目录策略无法安全迁移，请检查工作区与禁止目录")

// A SaaS profile grants one directory. In particular an unrestricted classic
// allow list is not a workspace selection. connect keeps its choice in memory.
func (f files) workspace(root *os.Root, destination, base string) (string, error) {
	if f[configFile] == nil {
		return "", nil
	}
	cfg, err := config.Parse(f[configFile])
	if err != nil {
		return "", errors.New("原节点配置无效，请核对 xmesh.yaml")
	}
	a := cfg.Agent
	policy := a.CWDPolicy
	if !cfg.HasRole("agent") || len(policy.Allow) == 0 {
		return "", nil
	}
	if policy.DenyFile != "" {
		// Read only the setup-owned file, directly from this snapshot. A
		// cached policy or a file supplied by another tree is not authoritative.
		if !safePath(policy.DenyFile) || clean(policy.DenyFile) != filepath.Join(root.Name(), denyFile) {
			return "", errWorkspace
		}
		raw, err := readPrivate(root, denyFile)
		if err != nil || raw == nil {
			return "", errWorkspace
		}
		f[denyFile] = raw
		decoder := yaml.NewDecoder(bytes.NewReader(raw))
		var extra []any
		if decoder.Decode(&extra) != nil || extra == nil || decoder.Decode(new(any)) != io.EOF {
			return "", errWorkspace
		}
		for _, item := range extra {
			rule, ok := item.(string)
			if !ok {
				return "", errWorkspace
			}
			policy.Deny = append(policy.Deny, rule)
		}
		policy.DenyFile = ""
	}
	r, err := cwd.New(a.DefaultCWD, a.Workspaces, policy)
	if err != nil {
		return "", errWorkspace
	}
	selected := r.Default
	if selected == r.Home && len(policy.Allow) == 1 {
		selected = policy.Allow[0]
	}
	resolved, err := r.Directory(selected)
	if err != nil || selected == r.Default && clean(selected) != resolved.Path {
		return "", errWorkspace
	}
	workspace := resolved.Path
	if err := checkWorkspace(workspace, root.Name(), destination, base); err != nil {
		return "", err
	}
	// SaaS has no nested deny list. A directory containing a denied subtree
	// cannot be represented as one grant, even if that subtree is absent now.
	r.Policy = cwd.Policy{}
	for _, rule := range policy.Deny {
		path, err := r.Resolve(rule, "", cwd.Parents)
		if err != nil || overlaps(workspace, path.Path) {
			return "", errWorkspace
		}
	}
	return workspace, nil
}

func checkWorkspace(workspace, source, destination, base string) error {
	home, err := os.UserHomeDir()
	if err != nil || !safePath(home) || !safePath(workspace) || filepath.Dir(workspace) == workspace || cwd.Within(clean(home), workspace) {
		return errWorkspace
	}
	for _, dir := range []string{source, destination, base} {
		if overlaps(workspace, dir) {
			return errWorkspace
		}
	}
	for _, sensitive := range []string{".ssh", ".gnupg", ".aws", ".config/gcloud", ".azure", ".kube", ".docker"} {
		if overlaps(workspace, filepath.Join(clean(home), sensitive)) {
			return errWorkspace
		}
	}
	if info, err := os.Lstat(workspace); err != nil || !info.IsDir() || realDirs(workspace) != nil {
		return errWorkspace
	}
	return nil
}
