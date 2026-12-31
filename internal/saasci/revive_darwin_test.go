package saasci

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestServiceLoaded(t *testing.T) {
	dir := t.TempDir()
	ext := external{dir: dir}
	var answer error
	ctl := func(context.Context, ...string) ([]byte, error) { return nil, answer }
	if serviceLoaded(t.Context(), ext, ctl) {
		t.Fatal("no service")
	}
	marker := filepath.Join(t.TempDir(), "actions.runner.team-build.one.plist")
	if err := os.WriteFile(filepath.Join(dir, ".service"), []byte(marker+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		err  error
		held bool
	}{{nil, true}, {launchStatus(113), false}, {errors.New("unreadable"), true}} {
		answer = c.err
		if serviceLoaded(t.Context(), ext, ctl) != c.held {
			t.Fatal("launchd answer", c.err)
		}
	}
}
