//go:build windows

package exec

import (
	"github.com/tzf1003/xmesh/internal/toolerr"
	"github.com/tzf1003/xmesh/internal/winjob"
)

func checkManagedCommand(path string) error {
	if winjob.IsAppExecLink(path) {
		return toolerr.AppExecAlias("cmd", path)
	}
	return nil
}
