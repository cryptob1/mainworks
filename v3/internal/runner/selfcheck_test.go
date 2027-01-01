package runner

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReadSelfCheck(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, selfCheckFile)
	if got := readSelfCheck(path); got != "" {
		t.Fatalf("missing notes read %q", got)
	}
	if got := selfCheckLine(""); !strings.Contains(got, "not reported") {
		t.Fatalf("missing notes line %q", got)
	}
	notes := `{"kind":"builder self-check","status":"failed","untrusted":true}`
	if err := os.WriteFile(path, []byte(notes), 0600); err != nil {
		t.Fatal(err)
	}
	if got := readSelfCheck(path); got != notes {
		t.Fatalf("notes %q", got)
	}
	if got := selfCheckLine(notes); got != "\nBuilder self-check: failed (untrusted notes, not evidence)" {
		t.Fatalf("line %q", got)
	}
	if got := selfCheckLine(`{"status":"approved"}`); !strings.Contains(got, "unreadable") {
		t.Fatalf("an unknown status must not be copied: %q", got)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(path, link); err != nil {
		t.Fatal(err)
	}
	if got := readSelfCheck(link); got != "" {
		t.Fatalf("a link was followed: %q", got)
	}
	big := filepath.Join(dir, "big")
	if err := os.WriteFile(big, []byte(strings.Repeat("x", 3*selfCheckLimit)), 0600); err != nil {
		t.Fatal(err)
	}
	if got := readSelfCheck(big); len(got) > selfCheckLimit+len("\n[truncated]") || !strings.HasSuffix(got, "[truncated]") {
		t.Fatalf("oversized notes were not bounded: %d bytes", len(got))
	}
}
