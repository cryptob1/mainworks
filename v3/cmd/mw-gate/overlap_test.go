//go:build unix

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// lockedBuffer is a log target the gate goroutine writes while the test
// goroutine reads it, so no test races with the run.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// The overlap lane is opt-in through MW_GATE_OVERLAP on the host. These
// fixtures prove the behaviors with disposable repositories and blocking
// synchronization, never with sleeps or measured durations.
const pairPolicy = `[
 {"check":"core","command":"sh core","selection":{"command":"sh select-tests","pattern":"^tests/[\\w./-]+\\.test\\.ts$"}},
 {"check":"ui","command":"sh ui","paths":["web/"]}
]`

func pairFixture(t *testing.T, selectTests, core, ui string) (base, revision string) {
	t.Helper()
	fixture(t, pairPolicy)
	write(t, "select-tests", selectTests)
	write(t, "core", core)
	write(t, "ui", ui)
	// The scripts belong to the base, so the candidate's only change is
	// web/page and the selector's own answer is trusted for the revision.
	base = commit(t)
	write(t, "web/page", "change")
	return base, commit(t)
}

// blockOn waits by synchronization, never by a measured duration: a suite
// records a marker and then waits for the other lane's marker. Two suites
// that both finish can only have run at the same time, so completion itself
// proves overlap; a serial run blocks until its deadline instead.
func blockOn(pair, mine, other string) string {
	return "touch \"$PAIR/" + mine + "\"\n" +
		"while [ ! -f \"$PAIR/" + other + "\" ]; do sleep 0.05; done\n"
}

func TestOverlapRunsConcurrently(t *testing.T) {
	pair := t.TempDir()
	t.Setenv("MW_GATE_OVERLAP", "ui")
	t.Setenv("PAIR", pair)
	base, revision := pairFixture(t,
		"printf 'affected: chosen\ntests/a.test.ts\n'",
		"printf g > \"$PAIR/token\"\n"+blockOn(pair, "core-ready", "ui-ready"),
		blockOn(pair, "ui-ready", "core-ready")+`cat "$PAIR/token" > "$PAIR/ui-got"`+"\n"+`cat node_modules/probe/index.js > "$PAIR/ui-dep"`)
	// The clone is Git-only; installed dependencies must be reachable in the
	// overlap lane the way the baseline checkout links them.
	if err := os.MkdirAll(filepath.Join("node_modules", "probe"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join("node_modules", "probe", "index.js"), []byte("console.log(1)\n"), 0600); err != nil {
		t.Fatal(err)
	}
	// node_modules is untracked, so the revision binding stays intact.
	results := filepath.Join(t.TempDir(), "results.json")
	// The deadline only fires if the lanes never overlap; the rendezvous
	// itself completes without timing assumptions.
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var log lockedBuffer
	if err := runSuitesContext(ctx, base, revision, "", "[]", results, &log); err != nil {
		t.Fatal(err, log.String())
	}
	for _, want := range []string{"PASS core [primary]", "PASS ui [overlap]", "== primary lane in", "== overlap lane in", "preMerge passed=2 in "} {
		if !strings.Contains(log.String(), want) {
			t.Fatalf("log misses %q: %s", want, log.String())
		}
	}
	if got, _ := os.ReadFile(filepath.Join(pair, "ui-got")); string(got) != "g" {
		t.Fatalf("ui lane did not observe the core lane token %q", got)
	}
	if got, _ := os.ReadFile(filepath.Join(pair, "ui-dep")); string(got) != "console.log(1)\n" {
		t.Fatalf("overlap lane did not see the installed dependencies through the node_modules link: %q", got)
	}
	// The receipt stays in declared policy order across lanes.
	data, err := os.ReadFile(results)
	if err != nil {
		t.Fatal(err)
	}
	var receipt struct {
		Revision string
		Suites   []suiteResult
	}
	if err = json.Unmarshal(data, &receipt); err != nil {
		t.Fatal(err)
	}
	if receipt.Revision != revision || len(receipt.Suites) != 2 ||
		receipt.Suites[0] != (suiteResult{"core", "passed", 1}) || receipt.Suites[1] != (suiteResult{"ui", "passed", 1}) {
		t.Fatalf("receipt %s", data)
	}
}

func TestOverlapPreservesFailuresAndRefusals(t *testing.T) {
	t.Setenv("MW_GATE_OVERLAP", "ui")
	dir := t.TempDir()
	results := filepath.Join(dir, "results.json")
	for _, test := range []struct {
		name, core, ui, want string
		defect               bool
	}{
		// An explicit product failure anywhere is a defect, never a retry.
		{"core fails", `exit 1`, `true`, "FAIL core [primary]", true},
		{"both fail", `exit 1`, `exit 1`, "FAIL ui [overlap]", true},
		{"ui fails", `true`, `exit 1`, "FAIL ui [overlap]", true},
		// A suite that refuses to run keeps the whole trial incomplete,
		// whichever lane refuses: a passing ui lane cannot rescue a
		// refused core lane either.
		{"ui refuses", `true`, `exit 75`, "exit status 75", false},
		{"primary refuses", `exit 75`, `true`, "exit status 75", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			base, revision := pairFixture(t, "printf 'affected: chosen\ntests/a.test.ts\n'", test.core, test.ui)
			var log lockedBuffer
			err := runSuitesContext(context.Background(), base, revision, "", "[]", results, &log)
			var f *failed
			if err == nil || errors.As(err, &f) != test.defect {
				t.Fatalf("err %v defect %v, log %s", err, f, log.String())
			}
			if !strings.Contains(log.String(), test.want) && !strings.Contains(err.Error(), test.want) {
				t.Fatalf("log misses %q: %s", test.want, log.String())
			}
			if strings.Contains(log.String(), "preMerge passed=") {
				t.Fatal("incomplete run passed", log.String())
			}
			if _, statErr := os.Stat(results); !os.IsNotExist(statErr) {
				t.Fatal("wrote results for an incomplete run")
			}
		})
	}
	t.Run("workspace without Git metadata is refused", func(t *testing.T) {
		base, revision := pairFixture(t, "printf 'affected: chosen\ntests/a.test.ts\n'", `true`, `touch "$PAIR/ui-ran"`)
		_ = base
		// Exercise the clone path itself: runOverlap called with a workspace
		// whose Git metadata is gone must refuse before any lane starts.
		pair := t.TempDir()
		t.Setenv("PAIR", pair)
		if err := os.RemoveAll(".git"); err != nil {
			t.Fatal(err)
		}
		primary := []laneEntry{{0, check{Check: "core", Command: "sh core"}, nil}}
		second := []laneEntry{{1, check{Check: "ui", Command: "sh ui"}, nil}}
		var log lockedBuffer
		if err := runOverlap(context.Background(), "", "", primary, second, revision, "", &log); err == nil {
			t.Fatal("accepted a workspace without Git metadata", log.String())
		}
		if _, err := os.Stat(filepath.Join(pair, "ui-ran")); err == nil {
			t.Fatal("ran a suite although the trial was refused")
		}
	})
}

// A selector whose stdout exceeds the old 8192-byte buffer must still be
// parsed: the header and every leading selected path survive, in serial and
// in overlap mode. This is the regression for silently keeping only the
// LAST bytes of the selection.
func TestSelectorLargeSelection(t *testing.T) {
	const count = 1200
	for _, mode := range []struct{ name, overlap string }{
		{"serial", ""},
		{"overlap", "ui"},
	} {
		t.Run(mode.name, func(t *testing.T) {
			if mode.overlap != "" {
				t.Setenv("MW_GATE_OVERLAP", mode.overlap)
			}
			fixture(t, pairPolicy)
			var names strings.Builder
			for i := 0; i < count; i++ {
				fmt.Fprintf(&names, "echo 'tests/s%d.test.ts'\n", i)
			}
			write(t, "select-tests",
				"printf 'affected: chosen\\n'\nprintf 'tests/a.test.ts\\n'\n"+names.String())
			// Commit the selector itself on the base so the candidate's
			// selection logic is unchanged and its answer is consulted.
			base := commit(t)
			for i := 0; i < count; i++ {
				write(t, fmt.Sprintf("tests/s%d.test.ts", i), "true")
			}
			write(t, "core", "for file; do test -f \"$file\" || exit 9; done")
			write(t, "ui", "true")
			write(t, "web/page", "change")
			revision := commit(t)
			results := filepath.Join(t.TempDir(), "results.json")
			var log lockedBuffer
			if err := runSuitesContext(context.Background(), base, revision, "", "[]", results, &log); err != nil {
				t.Fatal(err, log.String())
			}
			if strings.Contains(log.String(), "expected affected or full selection") {
				t.Fatal("selection header was lost", log.String())
			}
			data, err := os.ReadFile(results)
			if err != nil {
				t.Fatal(err)
			}
			var receipt struct {
				Suites []suiteResult
			}
			if err = json.Unmarshal(data, &receipt); err != nil {
				t.Fatal(err)
			}
			if len(receipt.Suites) != 2 || receipt.Suites[0] != (suiteResult{"core", "passed", count + 1}) {
				t.Fatalf("receipt %s", data)
			}
		})
	}
}

// TestOverlapCancellationCleansUp cancels explicitly once the blocked
// processes have recorded their pids, then verifies the whole process trees
// are gone and the second workspace is removed. No deadline acts as the
// cancellation trigger and no assertion measures a duration.
func TestOverlapCancellationCleansUp(t *testing.T) {
	t.Run("blocked selector during resolution", func(t *testing.T) {
		pair, out := t.TempDir(), t.TempDir()
		t.Setenv("MW_GATE_OVERLAP", "ui")
		t.Setenv("PAIR", pair)
		t.Setenv("OUT", out)
		// The selector blocks and spawns a descendant, so cancellation must
		// kill the whole selector process tree, not only check commands, and
		// no check may start afterwards.
		selector := "sh -c 'echo $$ > \"$OUT/sel-child-pid\"; while [ ! -f \"$PAIR/never\" ]; do sleep 0.05; done' &\n" +
			"echo $$ > \"$OUT/sel-pid\"\n" +
			"while [ ! -f \"$PAIR/never\" ]; do sleep 0.05; done\n" +
			"printf 'affected: chosen\ntests/a.test.ts\n'\n"
		base, revision := pairFixture(t, selector, `touch "$PAIR/core-ran"`, `touch "$PAIR/ui-ran"`)
		ctx, cancel := context.WithCancel(context.Background())
		var log lockedBuffer
		done := make(chan error, 1)
		go func() { done <- runSuitesContext(ctx, base, revision, "", "", "", &log) }()
		waitFor(t, filepath.Join(out, "sel-pid"), &log)
		waitFor(t, filepath.Join(out, "sel-child-pid"), &log)
		cancel()
		if err := <-done; err == nil {
			t.Fatal("cancelled run passed", log.String())
		}
		assertGone(t, out, "sel-pid")
		assertGone(t, out, "sel-child-pid")
		for _, marker := range []string{"core-ran", "ui-ran"} {
			if _, err := os.Stat(filepath.Join(pair, marker)); err == nil {
				t.Fatalf("%s ran although resolution was cancelled: %s", marker, log.String())
			}
		}
	})
	t.Run("both lanes and the second workspace", func(t *testing.T) {
		pair, out, workspace := t.TempDir(), t.TempDir(), t.TempDir()
		t.Setenv("MW_GATE_OVERLAP", "ui")
		t.Setenv("PAIR", pair)
		t.Setenv("OUT", out)
		t.Setenv("TMPDIR", workspace)
		block := "echo $$ > \"$OUT/MARK-pid\"\n" +
			"sh -c 'echo $$ > \"$OUT/MARK-child-pid\"; while [ ! -f \"$PAIR/never\" ]; do sleep 0.05; done' &\n" +
			blockOn(pair, "MARK-ready", "never") + `touch "$PAIR/too-late"`
		base, revision := pairFixture(t, "printf 'affected: chosen\ntests/a.test.ts\n'",
			strings.ReplaceAll(block, "MARK", "core"),
			strings.ReplaceAll(block, "MARK", "ui"))
		ctx, cancel := context.WithCancel(context.Background())
		var log lockedBuffer
		done := make(chan error, 1)
		go func() { done <- runSuitesContext(ctx, base, revision, "", "", "", &log) }()
		waitFor(t, filepath.Join(out, "core-pid"), &log)
		waitFor(t, filepath.Join(out, "core-child-pid"), &log)
		waitFor(t, filepath.Join(out, "ui-pid"), &log)
		waitFor(t, filepath.Join(out, "ui-child-pid"), &log)
		cancel()
		if err := <-done; err == nil {
			t.Fatal("cancelled run passed", log.String())
		}
		if _, err := os.Stat(filepath.Join(pair, "too-late")); err == nil {
			t.Fatal("a lane continued after cancellation")
		}
		assertGone(t, out, "core-pid")
		assertGone(t, out, "core-child-pid")
		assertGone(t, out, "ui-pid")
		assertGone(t, out, "ui-child-pid")
		entries, err := os.ReadDir(workspace)
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 0 {
			t.Fatalf("overlap workspace left behind: %v", entries)
		}
	})
}

func waitFor(t *testing.T, path string, log *lockedBuffer) {
	t.Helper()
	for i := 0; ; i++ {
		if _, err := os.Stat(path); err == nil {
			return
		} else if i == 600 {
			t.Fatalf("%s never appeared: %s", path, log.String())
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// assertGone proves the recorded process did not survive cancellation as a
// live process. A killed process may linger as a zombie until reaped, so a
// zombie state counts as gone; a live descendant does not. The loop gives
// the kernel time to finish the kill, without timing-dependent assertions.
func assertGone(t *testing.T, out, name string) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(out, name))
	if err != nil {
		t.Fatal(err)
	}
	pid := 0
	for _, digit := range strings.TrimSpace(string(data)) {
		pid = pid*10 + int(digit-'0')
	}
	if pid <= 1 {
		t.Fatalf("implausible pid %d", pid)
	}
	for i := 0; ; i++ {
		if err := syscall.Kill(pid, 0); err == syscall.ESRCH {
			return
		}
		if state, readErr := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat"); readErr == nil {
			fields := strings.Fields(string(state))
			if len(fields) > 2 && fields[2] == "Z" {
				return
			}
		}
		if i == 300 {
			t.Fatalf("pid %d survived cancellation", pid)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// A cancelled context never starts a selector and never runs new checks.
func TestPreCancelledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	base := fixture(t, gates)
	write(t, "web/page", "change")
	revision := commit(t)
	var log bytes.Buffer
	if err := runSuitesContext(ctx, base, revision, "", "", "", &log); err == nil {
		t.Fatal("cancelled trial passed", log.String())
	}
	if _, err := os.ReadFile("changed"); err == nil {
		t.Fatal("selector ran although the context was already cancelled")
	}
}

func TestOverlapConfiguration(t *testing.T) {
	for _, test := range []struct {
		name, env, want string
		serial, change  bool
	}{
		{"unset stays serial", "", "", true, true},
		{"undeclared name", "missing", "undeclared check", false, true},
		{"cannot overlap everything", "core,ui", "at least one check", false, true},
		// The wrapper sets the overlap once per installation, so a path-gated
		// check that this candidate skips falls back to serial with a log
		// line instead of failing a docs-only change.
		{"skipped name falls back to serial", "ui", "running serially", true, false},
		// When MW_GATE_OVERLAP happens to cover every check applicable to
		// this candidate — although it names only a proper subset of the
		// declared policy — the candidate still runs serially with exit 0.
		{"every applicable check overlapped falls back to serial", "core", "every applicable check is in the overlap lane", true, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			if test.env != "" {
				t.Setenv("MW_GATE_OVERLAP", test.env)
			}
			base, revision := pairFixture(t, "printf 'affected: chosen\ntests/a.test.ts\n'", `true`, `true`)
			if !test.change {
				write(t, "web/page", "original")
				revision = commit(t)
			}
			var log bytes.Buffer
			err := runSuitesContext(context.Background(), base, revision, "", "", "", &log)
			if test.serial {
				if err != nil || strings.Contains(log.String(), "== primary lane in") {
					t.Fatalf("err %v, log %s", err, log.String())
				}
				if test.want != "" && !strings.Contains(log.String(), test.want) {
					t.Fatalf("log misses %q: %s", test.want, log.String())
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("err %v, want %q, log %s", err, test.want, log.String())
			}
		})
	}
}
