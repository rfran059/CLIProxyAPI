//go:build !windows || !cgo

package main

// Non-Windows / non-cgo builds have no TCP-table ownership proof for a
// loopback listener or connection; interception fails open (original
// response untouched).
func ownedLoopbackEndpoints(pid uint32) ([]string, bool) { return nil, false }

func establishedServerOwned(clientLocal, serverEndpoint string, pid uint32) bool { return false }
