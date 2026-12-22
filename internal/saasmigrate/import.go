// Package saasmigrate imports one stopped local installation into a new SaaS
// state directory. It performs no enrollment or remote authorization checks.
package saasmigrate

import (
	"bytes"
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"strings"

	"github.com/tzf1003/xmesh/internal/device"
	"github.com/tzf1003/xmesh/internal/hostclient"
	"github.com/tzf1003/xmesh/internal/hostwire"
	"github.com/tzf1003/xmesh/internal/privdir"
	"github.com/tzf1003/xmesh/internal/saaswire"
)

// Result describes the import at publication time. An empty Workspace means
// the user must select a workspace using the normal SaaS startup flow.
type Result struct {
	Bound     bool   `json:"bound"`
	Workspace string `json:"workspace"`
	Source    string `json:"source"`
}

var (
	errBinding  = errors.New("本机绑定无效或与设备身份不匹配，请先在原节点确认绑定")
	errIdentity = errors.New("原设备身份无效，请检查设备密钥和证书")
	errWrite    = errors.New("无法安全写入迁移目录，请检查本地卷、空间和权限")
)

// Import requires a new destination and a confirmed HTTPS origin. With no
// source it looks for that origin's connect binding, then a unique classic
// node. Serialize startup, pairing and import with an instance lock outside
// destination. After success take LockSource before starting the new node.
func Import(ctx context.Context, source, destination, origin string) (Result, error) {
	return importNode(ctx, source, destination, origin, nil)
}

func importNode(ctx context.Context, source, destination, origin string, expected map[string]string) (Result, error) {
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	if !hostwire.ValidOrigin(origin) {
		return Result{}, errors.New("请指定完整的 HTTPS 平台源")
	}
	origin = strings.ToLower(origin)
	base, err := os.UserConfigDir()
	if err != nil || !safePath(base) || !safePath(destination) {
		return Result{}, errPath
	}
	base, destination = clean(base), clean(destination)
	if source == "" {
		source, err = discover(base, origin)
		if err != nil {
			return Result{}, err
		}
	}
	if !safePath(source) {
		return Result{}, errPath
	}
	source = clean(source)
	if filepath.Dir(source) == source || overlaps(source, destination) || overlaps(destination, filepath.Join(base, "xmesh")) || overlaps(destination, filepath.Join(base, "xmesh-connect")) {
		return Result{}, errDestination
	}
	if filepath.Base(filepath.Dir(source)) == "xmesh-connect" && filepath.Base(source) != connectKey(origin) {
		return Result{}, errServer
	}
	if _, err := os.Lstat(destination); !errors.Is(err, os.ErrNotExist) || realDirs(filepath.Dir(destination)) != nil {
		return Result{}, errDestination
	}
	g, err := lockState(ctx, source)
	if err != nil {
		return Result{}, err
	}
	defer g.close()
	input, err := snapshot(g.root)
	if err != nil {
		return Result{}, err
	}
	if input[identityFile] != nil && g.locks["identity-v2/identity.lock"] == nil {
		return Result{}, errIdentityLock
	}
	workspace, err := input.workspace(g.root, destination, base, expected != nil)
	if err != nil {
		return Result{}, err
	}
	if expected != nil && !maps.Equal(expected, input.digests()) {
		return Result{}, errChanged
	}
	result := Result{Bound: input[bindingFile] != nil, Source: source, Workspace: workspace}
	parent := filepath.Dir(destination)
	if err := os.MkdirAll(parent, 0700); err != nil || realDirs(parent) != nil {
		return Result{}, errPath
	}
	stage, err := os.MkdirTemp(parent, ".saas-import-*")
	if err != nil {
		return Result{}, errWrite
	}
	staged := true
	defer func() {
		if staged {
			os.RemoveAll(stage)
		}
	}()
	if privdir.Ensure(stage) != nil || !privateDir(stage) {
		return Result{}, errWrite
	}
	if err := input.install(ctx, stage, origin); err != nil {
		if ctx.Err() != nil {
			return Result{}, ctx.Err()
		}
		return Result{}, err
	}
	if err := input.backup(stage, result, origin); err != nil {
		return Result{}, err
	}
	// Cover edits outside the normal lock protocol, including creation of a
	// binding/receipt or a first runtime lock while the backup was written.
	if !input.unchanged(g.root) {
		return Result{}, errChanged
	}
	if err := g.check(ctx); err != nil {
		return Result{}, err
	}
	if realDirs(parent) != nil || publish(stage, destination) != nil {
		return Result{}, errDestination
	}
	staged = false
	if syncDir(parent) != nil {
		return result, errors.New("迁移已发布，父目录同步失败，请核对迁移备份后启动")
	}
	return result, nil
}

type files map[string][]byte

func snapshot(root *os.Root) (files, error) {
	data := make(files)
	for _, name := range []string{receiptFile, bindingFile, identityFile, configFile} {
		raw, err := readPrivate(root, name)
		if err != nil {
			return nil, err
		}
		if raw != nil {
			data[name] = raw
		}
	}
	if data[receiptFile] != nil {
		return nil, errors.New("原节点存在待处理绑定收据，请先完成恢复或解绑")
	}
	if data[bindingFile] != nil && data[identityFile] == nil {
		return nil, errBinding
	}
	if data[bindingFile] == nil && data[configFile] == nil {
		return nil, errMissing
	}
	return data, nil
}

func (f files) unchanged(root *os.Root) bool {
	for _, name := range []string{receiptFile, bindingFile, identityFile, configFile, denyFile} {
		if name == denyFile && f[name] == nil {
			continue
		}
		data, err := readPrivate(root, name)
		if err != nil || !bytes.Equal(data, f[name]) {
			return false
		}
	}
	return true
}

// LoadIdentity may renew a certificate, and Resume takes persistent locks.
// Perform both on staged files. Strict decoding also prevents foreign fields
// or duplicate keys from being carried into either the node or its backup.
func (f files) install(ctx context.Context, stage, origin string) error {
	if raw := f[identityFile]; raw != nil {
		var key struct {
			Version     int    `json:"version"`
			PrivateKey  []byte `json:"private_key"`
			Certificate []byte `json:"certificate"`
		}
		if jsonv2.Unmarshal(raw, &key, jsonv2.RejectUnknownMembers(true)) != nil {
			return errIdentity
		}
		if err := writeNew(stage, identityFile, raw); err != nil {
			return err
		}
		if _, err := device.LoadIdentity(ctx, stage); err != nil {
			return errIdentity
		}
	}
	raw := f[bindingFile]
	if raw == nil {
		return nil
	}
	var record struct {
		hostwire.Binding
		Generation string `json:"generation"`
		Enabled    bool   `json:"enabled"`
	}
	if jsonv2.Unmarshal(raw, &record, jsonv2.RejectUnknownMembers(true)) != nil || strings.TrimSpace(record.Generation) == "" {
		return errBinding
	}
	if !strings.EqualFold(record.Server, origin) {
		return errServer
	}
	// The SaaS CLI compares the normalized server byte for byte. Keep the
	// original spelling in the backup and use the canonical host here.
	if record.Server != origin {
		if !hostwire.ValidOrigin(record.Server) {
			return errServer
		}
		record.Server = origin
		var err error
		raw, err = json.Marshal(record)
		if err != nil {
			return errBinding
		}
	}
	if err := writeNew(stage, bindingFile, raw); err != nil {
		return err
	}
	binding, err := hostclient.Resume(ctx, stage)
	if err != nil {
		return errBinding
	}
	settings := saaswire.Config{Revision: 1, Directory: ".", Access: "readonly", RetentionDays: 30}
	data, err := json.Marshal(settings)
	if err != nil || !settings.Valid() {
		return errWrite
	}
	return writeNew(stage, filepath.Join(binding.TenantID, "agent.json"), data)
}
