package diagnose

import (
	"strings"
	"testing"
)

// Only exact codes produce the fixed public summary with the stage and the
// no-verdict outcome. Raw text never does.
func TestLaunchVerdict(t *testing.T) {
	for _, code := range LaunchCodes {
		got := LaunchVerdict("Code Reviewer", code)
		if !strings.HasPrefix(got, LaunchSentences[code]) || !strings.Contains(got, "Code review stopped before reaching a verdict") {
			t.Fatalf("%q: %q", code, got)
		}
	}
	for _, code := range []string{"", "503", "HTTP 429", "ConnectionError", "Availability", "availability\n", "quota signin"} {
		if ValidLaunchCode(code) || LaunchVerdict("Builder", code) != "" {
			t.Fatalf("%q was classified", code)
		}
	}
	if got := Sentence("Code Reviewer", "retry", "review", LaunchSentences[LaunchQuota]); strings.HasPrefix(got, "Launch failed") {
		t.Fatal("raw output produced a launch summary:", got)
	}
}
