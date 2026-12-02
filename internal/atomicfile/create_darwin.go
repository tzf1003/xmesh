package atomicfile

import "golang.org/x/sys/unix"

// Create publishes source at target only when target does not exist.
func Create(source, target string) error {
	return unix.RenamexNp(source, target, unix.RENAME_EXCL)
}
