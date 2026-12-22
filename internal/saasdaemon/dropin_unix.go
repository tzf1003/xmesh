//go:build !windows

package saasdaemon

import (
	"bytes"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
)

var policyFile = regexp.MustCompile(`^[A-Za-z0-9_-][A-Za-z0-9_.-]*\.conf$`)

// The administrator's drop-in stays in place across uninstall and rollback.
// With no live unit, compare the same filename and bytes against the record.
func (s service) classicDropIn(props map[string]string) (string, error) {
	dir := s.path() + ".d"
	st, err := os.Lstat(dir)
	if os.IsNotExist(err) && props["DropInPaths"] == "" {
		return "", nil
	}
	if err != nil || !st.IsDir() {
		return "", errClassicChanged
	}
	files, err := os.ReadDir(dir)
	if err != nil {
		return "", errClassicChanged
	}
	var path string
	for _, file := range files {
		if !strings.HasSuffix(file.Name(), ".conf") {
			continue
		}
		if path != "" || !policyFile.MatchString(file.Name()) {
			return "", errClassicChanged
		}
		path = filepath.Join(dir, file.Name())
	}
	if props != nil && (props["DropInPaths"] != path || path != "" && props["OOMPolicy"] != "continue") {
		return "", errClassicChanged
	}
	if path == "" {
		return "", nil
	}
	if !s.protectedPolicy(path) {
		return "", errClassicChanged
	}
	raw, _, err := readDefinition(path)
	if err != nil || !onlyContinuePolicy(raw) {
		return "", errClassicChanged
	}
	return digestOf(append([]byte(path+"\x00"), raw...)), nil
}

// Ubuntu commonly uses 0664/0775 inside a private 0700 config directory.
// Allow group writes only below such a boundary and reject links throughout
// the user systemd subtree.
func (s service) protectedPolicy(file string) bool {
	config := filepath.Dir(filepath.Dir(s.directory))
	groupWritable := false
	for path := file; ; path = filepath.Dir(path) {
		st, err := os.Lstat(path)
		if err != nil || st.Mode().Perm()&0002 != 0 {
			return false
		}
		stat, ok := st.Sys().(*syscall.Stat_t)
		if !ok || stat.Uid != uint32(os.Getuid()) {
			return false
		}
		if path == file {
			if !st.Mode().IsRegular() || stat.Nlink != 1 || st.Size() > 4096 {
				return false
			}
		} else if !st.IsDir() {
			return false
		}
		if st.IsDir() && st.Mode().Perm()&0077 == 0 {
			groupWritable = false
		} else if st.Mode().Perm()&0020 != 0 {
			groupWritable = true
		}
		if path == config {
			return !groupWritable
		}
	}
}

func onlyContinuePolicy(raw []byte) bool {
	raw = bytes.ReplaceAll(raw, []byte("\r\n"), []byte("\n"))
	if bytes.ContainsAny(raw, "\x00\\\r") {
		return false
	}
	section, policy := false, false
	for line := range strings.SplitSeq(string(raw), "\n") {
		line = strings.Trim(line, " \t")
		switch {
		case line == "", strings.HasPrefix(line, "#"), strings.HasPrefix(line, ";"):
		case !section && line == "[Service]":
			section = true
		case section && !policy && line == "OOMPolicy=continue":
			policy = true
		default:
			return false
		}
	}
	return policy
}
