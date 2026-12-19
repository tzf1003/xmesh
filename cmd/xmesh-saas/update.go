package main

import (
	"context"
	"os"

	"github.com/tzf1003/xmesh/internal/saasupdate"
)

func updateCommand(ctx context.Context, args []string) error {
	return saasupdate.Run(ctx, version, args, os.Stdout)
}
