package runner

import (
	"encoding/json"
	"io"
	"os"
	"strings"
)

// Builder self-check notes (docs/operations.md, Builder self-check). The
// Builder launcher writes one bounded JSON object to MW_SELF_CHECK before it
// submits. The Coordinator stores it with the Builder's submission as
// untrusted notes and hands it to the Code Reviewer in MW_BUILDER_NOTES as a
// map of where to look. It is never proof, never a verdict and never reaches
// the Test Runner.
const (
	selfCheckEnv    = "MW_SELF_CHECK"
	selfCheckFile   = "self-check.json"
	builderNotesEnv = "MW_BUILDER_NOTES"
	selfCheckLimit  = 16384
)

var selfCheckStatus = map[string]bool{"passed": true, "failed": true, "incomplete": true}

// readSelfCheck returns the bounded notes a Builder left, or "" when none.
// Links, directories and unreadable files contribute nothing.
func readSelfCheck(path string) string {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return ""
	}
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, selfCheckLimit+1))
	if err != nil {
		return ""
	}
	text := string(data)
	if len(text) > selfCheckLimit {
		text = text[:runeEnd(text, selfCheckLimit)] + "\n[truncated]"
	}
	return strings.TrimSpace(strings.ToValidUTF8(strings.ReplaceAll(text, "\x00", ""), "\ufffd"))
}

// selfCheckLine is the fixed detail line recording the self-check status.
// Only a known status word is copied; the notes themselves stay private.
func selfCheckLine(notes string) string {
	if notes == "" {
		return "\nBuilder self-check: not reported"
	}
	var v struct {
		Status string `json:"status"`
	}
	status := "unreadable"
	if json.Unmarshal([]byte(notes), &v) == nil && selfCheckStatus[v.Status] {
		status = v.Status
	}
	return "\nBuilder self-check: " + status + " (untrusted notes, not evidence)"
}
