//go:build !darwin && !linux && !windows

package atomicfile

import "os"

// Create publishes source at target only when target does not exist.
func Create(source, target string) error { return os.Link(source, target) }
