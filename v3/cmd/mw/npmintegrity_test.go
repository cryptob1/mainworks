package main

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"
)

func TestNpmIntegrityCommand(t *testing.T) {
	var out bytes.Buffer
	if code := npmIntegrityCommand(&out, nil); code != 75 || !strings.Contains(out.String(), "usage: mw npm-integrity-check") {
		t.Fatalf("usage must exit 75: %d %s", code, out.String())
	}
	out.Reset()
	missing := filepath.Join(t.TempDir(), "deps.tgz")
	if code := npmIntegrityCommand(&out, []string{strings.Repeat("0", 64), "package-lock.json", missing}); code != 75 || !strings.Contains(out.String(), "repair:") {
		t.Fatalf("missing bundle must exit 75 with repair guidance: %d %s", code, out.String())
	}
}
