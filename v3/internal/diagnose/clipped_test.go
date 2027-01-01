package diagnose

import (
	"strings"
	"testing"
)

const clippedFull = "tests/e2e-tailscale-tokenless-login-pinned.test.ts"

// clippedEvent mirrors events 32921 and 32950: the complete file outcome and
// its location, then a later TAP line cut before the extension.
func clippedEvent(located bool, extra, label string) string {
	s := runnerHeader + "... output omitted ...\n"
	if located {
		s += "  test at " + clippedFull + ":1:1\n"
	}
	return s + "  AssertionError [ERR_ASSERTION]: saved setting\n  expected: 'tokenless'\n  actual: 'token'\n" +
		"mainworks: first failure: " + clippedFull + " failed.\n" + extra + "not ok - " + label + "\n"
}

// #6363 and #6364: both clipped labels keep the complete failing path.
func TestClippedTapLabelKeepsFullPath(t *testing.T) {
	for _, label := range []string{"tests/e2e-tailscale-tokenless-login", "tests/e2e-tailscale-tokenless-login-"} {
		reason := clippedEvent(true, "", label)
		f := Parse("", reason)
		if f.Kind != Assertion || f.Test != clippedFull || f.Location != clippedFull+":1:1" || f.Failed != 1 {
			t.Fatalf("%q: wrong attribution: %+v", label, f)
		}
		if got := Summary(reason, 2048); !strings.Contains(got, "Failing test: "+clippedFull+"\n") || strings.Contains(got, "Failing tests:") {
			t.Fatalf("%q: summary lost the full path:\n%s", label, got)
		}
		public(t, Sentence("Test Runner", "failed", "rework", reason))
	}
}

func TestClippedTapLabelNegativeControls(t *testing.T) {
	const clipped = "tests/e2e-tailscale-tokenless-login"
	passingLocation := "# Subtest: tests/quiet.test.ts\nok 1 - tests/quiet.test.ts\n  ---\n  location: '" + clippedFull + ":1:1'\n  ...\n"
	for _, c := range []struct {
		name, reason, test string
	}{
		{"later different complete failure", clippedEvent(true, "", "tests/other.test.ts"), "tests/other.test.ts"},
		{"similar complete file stays distinct", clippedEvent(true, "", "tests/e2e-tailscale-tokenless-login.test.ts"), "tests/e2e-tailscale-tokenless-login.test.ts"},
		{"merely similar clipped file", clippedEvent(true, "", "tests/e2e-tailscale-tokenless-logout"), "tests/e2e-tailscale-tokenless-logout"},
		{"ambiguous complete files", clippedEvent(true, "mainworks: concurrent failure: tests/e2e-tailscale-tokenless-login-unpinned.test.ts failed.\n", clipped), clipped},
		{"prefix alone without location", clippedEvent(false, "", clipped), clipped},
		{"location only in passing noise", strings.Replace(clippedEvent(false, "", clipped), "... output omitted ...\n", "... output omitted ...\n"+passingLocation, 1), clipped},
		{"timeout keeps precedence", clippedEvent(true, "mainworks: concurrent failure: tests/slow.test.ts timed out after 300000ms.\n", clipped), "tests/slow.test.ts"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if f := Parse("", c.reason); f.Test != c.test {
				t.Fatalf("got %q, want %q: %+v", f.Test, c.test, f)
			}
		})
	}
}
