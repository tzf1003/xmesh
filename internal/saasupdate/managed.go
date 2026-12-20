package saasupdate

import (
	"context"
	"io"
)

// Managed accepts no remote URLs, installation paths, signing keys or arguments.
// Pin the checked manifest's version across the download and verify again in Run.
func Managed(ctx context.Context, current string, apply bool) (map[string]any, error) {
	if !validVersion(current) {
		return nil, errManifest
	}
	if _, err := parseKey(publisherKey); err != nil {
		return nil, err
	}
	src, err := newSource("", "")
	if err != nil {
		return nil, err
	}
	m, err := src.resolve(ctx, "", publisherKey)
	if err != nil {
		return nil, err
	}
	if _, err = m.client(platform); err != nil {
		return nil, err
	}
	if compare(m.Version, current) < 0 {
		return nil, errRollback
	}
	if apply {
		if err = Run(ctx, current, []string{"--version", m.Version}, io.Discard); err != nil {
			return nil, err
		}
	}
	return map[string]any{"verified": true, "current": current, "latest": m.Version, "restarting": apply}, nil
}
