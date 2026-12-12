package main

import "testing"

// quota_stub_test.go keeps the package testable before the ABI child lands
// main.go: `go test` on this directory without a main function fails to
// link a test binary for package main. This file only provides the
// conventional empty TestMain-free placeholder; real tests live in
// quota_config_test.go and quota_collection_test.go.

func TestQuotaHarnessPlaceholder(t *testing.T) {
	// Intentionally empty: presence proves the synthetic harness compiled.
}
