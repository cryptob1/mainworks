package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Arguments and observations are validated offline, before the ledger opens,
// so a typo or a negative count never reads as met.
func TestTargetsArgsOffline(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	for _, args := range [][]string{
		{"-window", "0"}, {"-window", "-4"}, {"-window", "NaN"}, {"-window", "1e9"}, {"extra"}, {"-register", "x.json"},
		{"-config", "no/such/file.json"}, {"-config", write("bad.json", `{"Unknown":1}`)},
		{"-observations", write("neg.json", `{"criticalEscapes":-1}`)},
		{"-prev-observations", write("typo.json", `{"criticalEscape":0}`)},
		{"-observations", write("more.json", `{"seededDefects":1,"detectedDefects":2}`)},
	} {
		if _, err := parseTargetsArgs(args); err == nil {
			t.Errorf("parseTargetsArgs(%v) accepted", args)
		}
	}
	if _, err := parseTargetsArgs([]string{"-observations", dir + "/neg.json"}); err == nil || !strings.Contains(err.Error(), "criticalEscapes") {
		t.Errorf("error does not name the field: %v", err)
	}
	o, err := parseTargetsArgs([]string{"-window", "2", "-config", write("t.json", `{"mergedPerHour":4}`),
		"-observations", write("cur.json", `{"criticalEscapes":0}`), "-prev-observations", write("prev.json", `{"criticalEscapes":1}`)})
	if err != nil || o.window != 2*time.Hour || o.config.MergedPerHour != 4 || o.config.LivePerHour != 8 ||
		*o.current.CriticalEscapes != 0 || *o.previous.CriticalEscapes != 1 || o.previous.SeededDefects != nil {
		t.Fatalf("valid arguments: %+v %v", o, err)
	}
	if o, err = parseTargetsArgs(nil); err != nil || o.window != 24*time.Hour || o.config != nil {
		t.Errorf("defaults: %+v %v", o, err)
	}
}
