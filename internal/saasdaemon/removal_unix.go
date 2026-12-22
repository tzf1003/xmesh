//go:build !windows

package saasdaemon

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

func ownedProgram(path string) bool {
	st, err := os.Lstat(path)
	if err != nil || !st.Mode().IsRegular() || st.Mode().Perm()&0022 != 0 || st.Mode().Perm()&0100 == 0 ||
		st.Mode()&(os.ModeSetuid|os.ModeSetgid) != 0 {
		return false
	}
	stat, ok := st.Sys().(*syscall.Stat_t)
	return ok && stat.Uid == uint32(os.Getuid()) && stat.Nlink == 1
}

// Check service programs including Computer Host and non-node registrations.
// An unreadable registration makes exclusivity indeterminate.
func (s service) sharedClassic(ctx context.Context, paths []string) bool {
	names, err := s.classicNames(ctx)
	if err != nil {
		return true
	}
	if s.platform == "linux" && s.sharedDropIns(paths) {
		return true
	}
	for _, name := range names {
		if name == s.name {
			continue
		}
		other := s
		other.name = name
		b, _, err := readDefinition(other.path())
		if err != nil {
			return true
		}
		if s.platform == "darwin" {
			out, err := s.run(ctx, "/usr/bin/plutil", string(b), "-convert", "json", "-o", "-", "--", "-")
			var def struct {
				Program              string
				ProgramArguments     []string
				EnvironmentVariables map[string]string
			}
			if err != nil || json.Unmarshal([]byte(out), &def) != nil {
				return true
			}
			for _, arg := range append(def.ProgramArguments, def.Program, def.EnvironmentVariables["XMESH_BIN"]) {
				if referencesClassic(arg, paths) {
					return true
				}
			}
		} else if unitReferencesClassic(b, paths) {
			return true
		}
	}
	return ctx.Err() != nil
}

// Inspect command arguments as data, including shell wrappers and aliases.
// An unresolved command named xmesh might select the current user's binary.
func referencesClassic(text string, paths []string) bool {
	if filepath.IsAbs(text) && sameProgram(text, paths) {
		return true
	}
	for _, word := range strings.FieldsFunc(text, func(r rune) bool {
		return strings.ContainsRune(" \t\r\n\"'=;&|()", r)
	}) {
		word = strings.TrimLeft(word, "-:@+!")
		if filepath.IsAbs(word) && sameProgram(word, paths) || !filepath.IsAbs(word) && filepath.Base(word) == "xmesh" {
			return true
		}
	}
	return false
}

func unitReferencesClassic(data []byte, paths []string) bool {
	for line := range strings.SplitSeq(string(data), "\n") {
		key, value, ok := strings.Cut(strings.TrimSpace(line), "=")
		if ok && (strings.HasPrefix(key, "Exec") || key == "Environment") &&
			referencesClassic(strings.ReplaceAll(value, `\x20`, " "), paths) {
			return true
		}
	}
	return false
}

// User overrides can reference the client even if the main unit was
// installed outside the user's systemd directory.
func (s service) sharedDropIns(paths []string) bool {
	entries, err := os.ReadDir(s.directory)
	if err != nil {
		return true
	}
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), ".service.d") && entry.Name() != "service.d" {
			continue
		}
		dir := filepath.Join(s.directory, entry.Name())
		if !entry.IsDir() {
			return true
		}
		files, err := os.ReadDir(dir)
		if err != nil {
			return true
		}
		for _, file := range files {
			if strings.HasSuffix(file.Name(), ".conf") {
				data, _, err := readDefinition(filepath.Join(dir, file.Name()))
				if err != nil || unitReferencesClassic(data, paths) {
					return true
				}
			}
		}
	}
	return false
}

func (s service) checkDefinition(c Classic, b []byte) error {
	if digestOf(b) != c.Digest {
		return errClassicChanged
	}
	if s.platform == "linux" {
		if sum, err := s.classicDropIn(nil); err != nil || sum != c.DropInDigest {
			return errClassicChanged
		}
	}
	return nil
}

func (s service) classicDefinition(_ context.Context, c Classic) ([]byte, os.FileMode, error) {
	b, mode, err := readDefinition(s.path())
	if err != nil || mode&0022 != 0 || s.checkDefinition(c, b) != nil {
		return nil, 0, errClassicChanged
	}
	return b, mode, nil
}

func (s service) registeredClassic(ctx context.Context, c Classic) (bool, error) {
	if _, err := os.Lstat(s.path()); os.IsNotExist(err) {
		if s.platform == "linux" {
			if sum, err := s.classicDropIn(nil); err != nil || sum != c.DropInDigest {
				return false, errClassicChanged
			}
		}
		loaded, running, err := s.query(ctx)
		if err != nil {
			return false, err
		}
		if loaded {
			// A crash can occur between removing an inactive unit and
			// daemon-reload. Only tolerate the stale, matching fragment.
			if s.platform != "linux" || running {
				return false, errClassicChanged
			}
			out, err := s.run(ctx, s.tool, "", "--user", "show", "--property=FragmentPath,DropInPaths,NeedDaemonReload,ActiveState,OOMPolicy", s.name+".service")
			props := serviceFields(out, "=")
			sum, dropErr := s.classicDropIn(props)
			if err != nil || props["FragmentPath"] != s.path() || dropErr != nil || sum != c.DropInDigest || props["NeedDaemonReload"] != "yes" || props["ActiveState"] != "inactive" {
				return false, errClassicChanged
			}
		}
		return false, nil
	}
	live, err := s.classicInfo(ctx)
	if err != nil {
		return false, err
	}
	if !c.sameRegistration(live) {
		return false, errClassicChanged
	}
	return true, nil
}

func (s service) unregisterClassic(ctx context.Context, c Classic, sum string) error {
	if sum != c.Digest {
		return errClassicChanged
	}
	live, err := s.classicInfo(ctx)
	if err != nil || live != c.suspended() {
		return errClassicChanged
	}
	if err := withdraw(s.path(), func(p string) bool {
		raw, _, err := readDefinition(p)
		return err == nil && s.checkDefinition(c, raw) == nil
	}); err != nil {
		return err
	}
	if s.platform == "linux" {
		return s.command(ctx, "--user", "daemon-reload")
	}
	return nil
}

func (s service) restoreDefinition(ctx context.Context, c Classic, b []byte, mode os.FileMode) error {
	if mode.Perm() != mode || mode&0022 != 0 || s.checkDefinition(c, b) != nil {
		return errBackup
	}
	if _, err := os.Lstat(s.path()); os.IsNotExist(err) {
		if err := writeExclusive(s.path(), b, mode); err != nil {
			return err
		}
	} else if _, _, err := s.classicDefinition(ctx, c); err != nil {
		return err
	}
	if s.platform == "linux" {
		return s.command(ctx, "--user", "daemon-reload")
	}
	return nil
}
