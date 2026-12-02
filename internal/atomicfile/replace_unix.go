//go:build !windows

package atomicfile

import "os"

// Replace publishes source at target, replacing an existing target.
func Replace(source, target string) error { return os.Rename(source, target) }
