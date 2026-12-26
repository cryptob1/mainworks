package runner

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestRunSuitesInterpreterStartFaults: any OS error while starting a
// framework interpreter, such as a present but non-executable file or one
// with an invalid executable format, is a runner setup fault with exit 75,
// never an uncaught traceback the Coordinator would charge to a Builder as
// a failed test (exit 1).
func TestRunSuitesInterpreterStartFaults(t *testing.T) {
	requireSuiteInterpreters(t)
	root, dir, script, config := suitesExampleLayout(t)
	if err := os.WriteFile(filepath.Join(dir, "test-suite.py"), []byte("print('ok 1 - first')\n"), 0600); err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	for name, file := range map[string]struct {
		body string
		mode os.FileMode
	}{
		"not-executable": {"#!/bin/sh\nexit 0\n", 0600},
		"wrong-format":   {"\x00\x01\x02 not an executable\n", 0700},
	} {
		t.Run(name, func(t *testing.T) {
			interpreter := filepath.Join(bin, name)
			if err := os.WriteFile(interpreter, []byte(file.body), file.mode); err != nil {
				t.Fatal(err)
			}
			broken := strings.Replace(string(config), `["python3", "{path}"]`, `["`+interpreter+`", "{path}"]`, 1)
			if broken == string(config) {
				t.Fatal("interpreter anchor not found in suites.json; update the fixture")
			}
			if err := os.WriteFile(filepath.Join(dir, "suites.json"), []byte(broken), 0600); err != nil {
				t.Fatal(err)
			}
			out, err := runSuitesExample(root, script, "MW_REVISION=b7561b9", `MW_REQUIRED_SUITES=["python:v3/tests/test-suite.py"]`, "MW_SUITE_RESULTS="+filepath.Join(t.TempDir(), "r.json"))
			if exitCode(err) != 75 || !strings.Contains(out, "interpreter cannot start") || strings.Contains(out, "Traceback") {
				t.Fatalf("interpreter start fault charged as a failed test: err=%v out=%s", err, out)
			}
		})
	}
}
