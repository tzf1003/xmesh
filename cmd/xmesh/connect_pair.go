package main

import "github.com/tzf1003/xmesh/internal/hostclient"

type connectChallenge = hostclient.ConnectChallenge

var (
	pairConnect       = hostclient.PairCode
	connectPrintable  = hostclient.Printable
	errConnectExpired = hostclient.ErrConnectExpired
)
