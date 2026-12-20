package saasci

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

const workMarker = ".xmesh-work-alias"

// GitHub Runner passes the path of a temporary script as a shell argument.
// A path such as macOS Application Support can split that argument. Give
// each new native slot a short absolute --work name, keeping all files
// (including caches) inside the original private slot.
func registrationWork(in request, dir string) (string, error) {
	if in.Source.Provider != "github" || in.Mode != "host" || runtime.GOOS == "windows" || !strings.ContainsAny(dir, " \t") {
		return "_work", nil
	}
	if !realDir(dir) {
		return "", errState
	}
	alias, err := workAlias(dir)
	if err != nil {
		return "", err
	}
	if saveJSON(dir, workMarker, filepath.Base(alias)) != nil {
		return "", errState
	}
	if err := linkWork(dir, alias); err != nil {
		return "", err
	}
	return alias, nil
}

func workAlias(dir string) (string, error) {
	home, err := os.UserHomeDir()
	if err != nil || !filepath.IsAbs(home) || !filepath.IsAbs(dir) || strings.ContainsAny(home, " \t\r\n") || !realDir(home) {
		return "", ErrUnavailable
	}
	hash := sha256.Sum256([]byte(filepath.Clean(dir)))
	return filepath.Join(home, fmt.Sprintf(".xmesh-saas-work-%x", hash[:16])), nil
}

func linkWork(dir, alias string) error {
	target := filepath.Join(dir, "_work")
	if err := os.Mkdir(target, 0700); err != nil && (!errors.Is(err, os.ErrExist) || !realDir(target)) {
		return errState
	}
	if err := os.Symlink(target, alias); err != nil {
		if got, readErr := os.Readlink(alias); readErr != nil || got != target {
			return errState
		}
	}
	return nil
}

// Existing and adopted registrations keep their original workFolder.
func (i *instance) managedAlias(n int) (string, error) {
	if i.Adopted || i.Request.Source.Provider != "github" || i.Request.Mode != "host" || runtime.GOOS == "windows" {
		return "", nil
	}
	dir := i.slot(n)
	path := filepath.Join(dir, workMarker)
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if !realDir(dir) || !regular(path, 128) {
		return "", errState
	}
	alias, err := workAlias(dir)
	if err != nil {
		return "", err
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != fmt.Sprintf("%q", filepath.Base(alias)) {
		return "", errState
	}
	return alias, nil
}

func (i *instance) ensureWork(n int) error {
	alias, err := i.managedAlias(n)
	if err != nil || alias == "" {
		return err
	}
	return linkWork(i.slot(n), alias)
}

func (i *instance) removeManaged() error {
	if i.Adopted || !realDir(i.dir) {
		return errState
	}
	var result error
	for n := 0; n < i.Request.Concurrency; n++ {
		alias, err := i.managedAlias(n)
		if err != nil {
			result = err
			continue
		}
		if alias == "" {
			continue
		}
		// Never follow, replace or recursively delete anything in HOME.
		if got, err := os.Readlink(alias); err == nil && got == filepath.Join(i.slot(n), "_work") {
			if err = os.Remove(alias); err != nil && !errors.Is(err, os.ErrNotExist) {
				result = errState
			}
		}
	}
	return errors.Join(result, os.RemoveAll(i.dir))
}
