//go:build !cgo

package main

// Non-cgo test build: the C-ABI entry points do not exist without cgo, but
// the pure logic (registration shape, merge, parse, intercept dispatch) is
// exercised by the tests. hostCallLive is unavailable in this mode and
// always reports the host as unavailable (fail-open).
