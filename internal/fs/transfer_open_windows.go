package fs

import (
	"os"

	"github.com/tzf1003/xmesh/internal/atomicfile"
)

func openTransferRead(path string) (*os.File, error) { return atomicfile.Open(path) }
