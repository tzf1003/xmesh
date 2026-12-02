//go:build !windows

package atomicfile

import "os"

// Open opens the named file for reading. POSIX rename already replaces a file
// that other handles hold open, so no share mode is needed.
func Open(path string) (*os.File, error) { return os.Open(path) }
