package ci

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
)

func TestRunnerScriptBusy(t *testing.T) {
	script := filepath.Join(t.TempDir(), "config.sh")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nexit 0\n"), 0700); err != nil {
		t.Fatal(err)
	}
	writer, err := os.OpenFile(script, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()

	// A persistent writer must still surface the original exec error.
	attempts := 0
	launch := func() *exec.Cmd {
		attempts++
		return exec.Command(script)
	}
	if cmd, err := startRunnerCommand(launch); err == nil {
		_ = cmd.Wait()
		t.Fatal("started a writable script")
	} else if !errors.Is(err, syscall.ETXTBSY) || attempts < 2 {
		t.Fatalf("busy script after %d attempts: %v", attempts, err)
	}

	// Release the writer exactly between failed exec and the first retry.
	attempts = 0
	cmd, err := startRunnerCommand(func() *exec.Cmd {
		if attempts == 1 {
			if err := writer.Close(); err != nil {
				t.Fatal(err)
			}
		}
		return launch()
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err != nil || attempts != 2 {
		t.Fatalf("released script after %d attempts: %v", attempts, err)
	}

	if err := os.Chmod(script, 0600); err != nil {
		t.Fatal(err)
	}
	attempts = 0
	if cmd, err := startRunnerCommand(launch); err == nil {
		_ = cmd.Wait()
		t.Fatal("started a non-executable script")
	} else if !errors.Is(err, syscall.EACCES) || attempts != 1 {
		t.Fatalf("permission error after %d attempts: %v", attempts, err)
	}
}
