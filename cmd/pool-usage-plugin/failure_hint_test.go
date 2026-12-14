//go:build cgo

package main

import "testing"

// TestFailureHint pins the descriptive warning wording (v0.2.34):
// each standard 5xx and each Cloudflare-edge 52x code gets its own
// plain-English hint, while 530 (an envelope whose cause is a 1xxx
// code in the body) and any other 5xx stay the generic fallback.
// Pre-existing non-5xx hints are unchanged. All hints must be
// distinct per code so the user can tell warnings apart by text,
// and none may assert Cloudflare (520-526 wordings stay about the
// upstream itself).
func TestFailureHint(t *testing.T) {
	cases := map[int]string{
		429: "upstream rate limit or quota exhausted",
		400: "request rejected as invalid",
		401: "upstream authentication rejected",
		403: "upstream authentication rejected",
		404: "upstream model or route not found",
		500: "upstream internal error",
		501: "upstream does not implement this request",
		502: "upstream sent an invalid response to the gateway",
		503: "upstream temporarily unavailable (overloaded or in maintenance)",
		504: "upstream gateway timed out waiting for a response",
		520: "upstream returned an unknown or malformed response",
		521: "upstream is down or refusing connections",
		522: "timed out connecting to the upstream",
		523: "upstream is unreachable",
		524: "connection to the upstream succeeded, but the upstream took too long to respond",
		525: "upstream SSL handshake failed",
		526: "upstream SSL certificate is invalid",
		530: "upstream server error",
		505: "upstream server error",
		418: "upstream error",
	}
	for code, want := range cases {
		if got := failureHint(code); got != want {
			t.Errorf("failureHint(%d) = %q, want %q", code, got, want)
		}
	}
	// Every 5xx warning must be distinguishable: the named codes'
	// hints are pairwise distinct (401/403 intentionally share, and
	// the deliberately generic fallback codes share by design).
	seen := map[string]int{}
	for code := 500; code <= 504; code++ {
		h := failureHint(code)
		if prev, dup := seen[h]; dup {
			t.Errorf("failureHint(%d) %q duplicates failureHint(%d); 5xx hints must differ", code, h, prev)
		}
		seen[h] = code
	}
	for code := 520; code <= 526; code++ {
		h := failureHint(code)
		if prev, dup := seen[h]; dup {
			t.Errorf("failureHint(%d) %q duplicates failureHint(%d); 5xx hints must differ", code, h, prev)
		}
		seen[h] = code
	}
	if failureHint(530) != "upstream server error" {
		t.Errorf("failureHint(530) = %q, want the honest generic fallback", failureHint(530))
	}
}
