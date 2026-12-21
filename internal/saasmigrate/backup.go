package saasmigrate

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/tzf1003/xmesh/internal/hostwire"
	"github.com/tzf1003/xmesh/internal/privdir"
)

const (
	backupDir    = "migration-backup"
	manifestFile = "manifest.json"
	checksums    = "migration.sha256"
)

var errBackup = errors.New("迁移备份缺失或校验失败，请核对原节点与本机迁移记录")

type manifest struct {
	Result
	Version int               `json:"version"`
	Origin  string            `json:"origin"`
	Inputs  map[string]string `json:"inputs_sha256"`
}

func digest(data []byte) string { return fmt.Sprintf("%x", sha256.Sum256(data)) }

func writeNew(dir, name string, data []byte) error {
	path := filepath.Join(dir, name)
	parent := filepath.Dir(path)
	if privdir.Ensure(parent) != nil {
		return errWrite
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return errWrite
	}
	if _, err = f.Write(data); err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err != nil || closeErr != nil || syncDir(parent) != nil {
		return errWrite
	}
	return nil
}

func (f files) digests() map[string]string {
	values := make(map[string]string)
	for name, data := range f {
		values[name] = digest(data)
	}
	return values
}

// Only the identity and binding have byte-for-byte copies. The manifest
// preserves the selected workspace and hashes of the original configuration
// so the operator can check the original without duplicating other secrets.
func (f files) backup(stage string, result Result, origin string) error {
	m := manifest{Result: result, Version: 1, Origin: origin, Inputs: f.digests()}
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return errWrite
	}
	backup := filepath.Join(stage, backupDir)
	if err := writeNew(backup, manifestFile, data); err != nil {
		return err
	}
	for _, name := range []string{identityFile, bindingFile} {
		if f[name] != nil {
			if err := writeNew(backup, name, f[name]); err != nil {
				return err
			}
		}
	}
	if syncDir(backup) != nil || writeNew(stage, checksums, m.sums(data)) != nil {
		return errWrite
	}
	if _, err := verifyBackup(stage); err != nil {
		return err
	}
	return nil
}

// Compatible with shasum -a 256 -c migration.sha256 from the state directory.
func (m manifest) sums(data []byte) []byte {
	var buf bytes.Buffer
	fmt.Fprintf(&buf, "%s  %s/%s\n", digest(data), backupDir, manifestFile)
	for _, name := range []string{identityFile, bindingFile} {
		if hash, ok := m.Inputs[name]; ok {
			fmt.Fprintf(&buf, "%s  %s/%s\n", hash, backupDir, name)
		}
	}
	return buf.Bytes()
}

func (m manifest) valid(destination string) bool {
	if m.Version != 1 || !hostwire.ValidOrigin(m.Origin) || !safePath(m.Source) || clean(m.Source) != m.Source || overlaps(m.Source, destination) {
		return false
	}
	if m.Bound != (m.Inputs[bindingFile] != "") || m.Bound && m.Inputs[identityFile] == "" || !m.Bound && m.Inputs[configFile] == "" {
		return false
	}
	if m.Workspace != "" && (!safePath(m.Workspace) || m.Inputs[configFile] == "" || overlaps(m.Workspace, destination) || overlaps(m.Workspace, m.Source)) {
		return false
	}
	for name, hash := range m.Inputs {
		switch name {
		case identityFile, bindingFile, configFile, denyFile:
		default:
			return false
		}
		if raw, err := hex.DecodeString(hash); err != nil || len(raw) != sha256.Size {
			return false
		}
	}
	return true
}

// Inspect returns the verified import result, or the zero value for a fresh
// installation. Bound is historical. Use hostclient.Resume on the destination
// to determine the current binding after local unbind or first pairing.
func Inspect(destination string) (Result, error) {
	m, err := verifyBackup(destination)
	if err != nil {
		return Result{}, err
	}
	return m.Result, nil
}

func verifyBackup(destination string) (manifest, error) {
	var empty manifest
	if !safePath(destination) {
		return empty, errPath
	}
	destination = clean(destination)
	if realDirs(destination) != nil {
		return empty, errPath
	}
	dir := filepath.Join(destination, backupDir)
	_, dirErr := os.Lstat(dir)
	_, sumErr := os.Lstat(filepath.Join(destination, checksums))
	if errors.Is(dirErr, os.ErrNotExist) && errors.Is(sumErr, os.ErrNotExist) {
		return empty, nil
	}
	if dirErr != nil || sumErr != nil || !privateDir(destination) || !privateDir(dir) {
		return empty, errBackup
	}
	root, err := os.OpenRoot(destination)
	if err != nil {
		return empty, errBackup
	}
	defer root.Close()
	sums, err := readPrivate(root, checksums)
	if err != nil {
		return empty, errBackup
	}
	backup, err := root.OpenRoot(backupDir)
	if err != nil {
		return empty, errBackup
	}
	defer backup.Close()
	var m manifest
	data, err := readPrivate(backup, manifestFile)
	if err != nil || jsonv2.Unmarshal(data, &m, jsonv2.RejectUnknownMembers(true)) != nil || !m.valid(destination) || !bytes.Equal(m.sums(data), sums) || !m.matches(backup) {
		return empty, errBackup
	}
	return m, nil
}

func (m manifest) matches(root *os.Root) bool {
	for _, name := range []string{identityFile, bindingFile, receiptFile} {
		raw, err := readPrivate(root, name)
		hash, present := m.Inputs[name]
		if err != nil || present != (raw != nil) || present && digest(raw) != hash {
			return false
		}
	}
	return true
}
