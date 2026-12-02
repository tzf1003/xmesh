// Package atomicfile publishes whole files and reads them without blocking a
// concurrent publication.
//
// On Windows, os.Open omits FILE_SHARE_DELETE and os.Rename replaces its target
// with the classic MoveFileEx call. A reader that holds the file open makes that
// rename fail with "Access is denied", and a rename that does succeed can leave
// the name delete-pending, so new opens of it fail as well. Open and ReadFile
// share delete, and Replace and Create use POSIX rename semantics. A reader and a
// writer in one process therefore never fail each other: readers that already
// hold the old file keep its bytes, and new opens see the complete replacement.
package atomicfile

import "io"

// ReadFile reads the named file like os.ReadFile, without blocking a concurrent Replace.
func ReadFile(path string) ([]byte, error) {
	f, err := Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(f)
}
