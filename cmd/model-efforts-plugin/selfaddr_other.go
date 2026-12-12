//go:build !windows || !cgo

package main

// Non-Windows / non-cgo builds have no loopback self-discovery; the twin
// fetch fails open (original response untouched).
func selfAddressWin(pid uint32) string { return "" }
