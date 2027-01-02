package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// coreGate declares the exact Node core named-file command beside a browser
// check. A fake node on PATH stands in for the bounded runner offline.
const coreGate = `[
 {"check":"browser-tests/","command":"sh browser","paths":["web/"]},
 {"check":"test","command":"node --import tsx tests/helpers/run-tests.ts","selection":{"command":"sh select-tests","pattern":"^tests/[\\w./-]+\\.test\\.ts$"}}
]`

// fakeNode records its named files and, like the bounded runner, stops at
// the first failing file only when MAINWORKS_GATE_FAIL_FAST=1.
func fakeNode(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	script := `#!/bin/sh
test "$1 $2 $3" = "--import tsx tests/helpers/run-tests.ts" || exit 75
shift 3
printf '%s\n' "$@" > argv
status=0
for file; do
	if ! sh "$file"; then
		status=1
		test "$MAINWORKS_GATE_FAIL_FAST" = 1 && exit 1
	fi
done
exit $status
`
	if err := os.WriteFile(filepath.Join(dir, "node"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// coreFixture commits four tests on the base.
func coreFixture(t *testing.T) string {
	t.Helper()
	fixture(t, coreGate)
	write(t, "tests/c.test.ts", "echo c >> actual")
	write(t, "tests/d.test.ts", "echo d >> actual")
	return commit(t)
}

func lines(t *testing.T, name string) []string {
	t.Helper()
	data, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Fields(string(data))
}

func TestFailFastChangedTestsFirst(t *testing.T) {
	const a, b, c, d, e = "tests/a.test.ts", "tests/b.test.ts", "tests/c.test.ts", "tests/d.test.ts", "tests/e.test.ts"
	const chosen = "affected: chosen\n" + a + "\n" + b + "\n" + d
	failing := map[string]string{d: "echo d >> actual\nexit 1"}
	failingAdded := map[string]string{d: "echo d >> actual\nexit 1", e: "echo e >> actual"}
	for _, test := range []struct {
		name, selection, failFast, remove string
		edit                              map[string]string
		argv, ran                         []string
		fail, ordered                     bool
	}{
		{"full late failing changed test", "full: config", "1", "", failing, []string{d, a, b, c}, []string{"d"}, true, true},
		{"full off mode", "full: config", "", "", failing, []string{a, b, c, d}, []string{"a", "b", "c", "d"}, true, false},
		{"full other value is off", "full: config", "0", "", failing, []string{a, b, c, d}, []string{"a", "b", "c", "d"}, true, false},
		{"affected late failing changed and added tests", chosen, "1", "", failingAdded, []string{d, e, a, b}, []string{"d"}, true, true},
		{"affected off mode", chosen, "", "", failingAdded, []string{a, b, d, e}, []string{"a", "b", "d", "e"}, true, false},
		{"success with exact coverage", "full: config", "1", "", map[string]string{b: "echo b2 >> actual", e: "echo e >> actual"},
			[]string{b, e, a, c, d}, []string{"b2", "e", "a", "c", "d"}, false, true},
		{"changed non-tests and deletes", "full: config", "1", c, map[string]string{"web/page": "updated"},
			[]string{a, b, d}, []string{"browser", "a", "b", "d"}, false, false},
		{"no overlap with selection", "affected: chosen\n" + a + "\n" + b, "1", "", map[string]string{d: "echo d2 >> actual"},
			[]string{a, b}, []string{"a", "b"}, false, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			base := coreFixture(t)
			for path, content := range test.edit {
				write(t, path, content)
			}
			if test.remove != "" {
				if err := os.Remove(test.remove); err != nil {
					t.Fatal(err)
				}
			}
			head := commit(t)
			fakeNode(t)
			t.Setenv("SELECTION", test.selection)
			t.Setenv("MAINWORKS_GATE_FAIL_FAST", test.failFast)
			t.Setenv("MW_CANDIDATE_BASELINE", "")
			results := filepath.Join(t.TempDir(), "results.json")
			var log bytes.Buffer
			err := runSuites(base, head, "", `["test"]`, results, &log)
			var f *failed
			if (err != nil) != test.fail || err != nil && !errors.As(err, &f) {
				t.Fatalf("%v\n%s", err, log.String())
			}
			if got := lines(t, "argv"); !reflect.DeepEqual(got, test.argv) {
				t.Fatalf("argv %q, want %q\n%s", got, test.argv, log.String())
			}
			if got := lines(t, "actual"); !reflect.DeepEqual(got, test.ran) {
				t.Fatalf("ran %q, want %q\n%s", got, test.ran, log.String())
			}
			if strings.Contains(log.String(), "ORDER test") != test.ordered {
				t.Fatalf("ordered=%v\n%s", test.ordered, log.String())
			}
			if test.fail {
				return
			}
			var receipt struct{ Suites []suiteResult }
			data, err := os.ReadFile(results)
			if err != nil || json.Unmarshal(data, &receipt) != nil {
				t.Fatalf("receipt %s, %v", data, err)
			}
			found := false
			for _, suite := range receipt.Suites {
				found = found || (suite == suiteResult{"test", "passed", len(test.argv)})
			}
			if !found {
				t.Fatalf("receipt %s", data)
			}
		})
	}
}

// Other commands, a caller's own arguments and non-selection checks keep the
// selector's exact order, and so does off mode.
func TestFailFastOrderScope(t *testing.T) {
	selected := []string{"tests/a.test.ts", "tests/b.test.ts", "tests/c.test.ts", "tests/d.test.ts"}
	original := slices.Clone(selected)
	paths := []string{"web/page", "tests/d.test.ts", "tests/gone.test.ts", "tests/b.test.ts"}
	core := check{Check: "test", Command: coreTestCommand, Selection: &selection{Command: "sh select-tests", Pattern: "x"}}
	t.Setenv("MAINWORKS_GATE_FAIL_FAST", "1")
	got, moved := failFastOrder(core, selected, paths)
	if want := []string{"tests/b.test.ts", "tests/d.test.ts", "tests/a.test.ts", "tests/c.test.ts"}; moved != 2 || !reflect.DeepEqual(got, want) {
		t.Fatalf("got %q moved %d", got, moved)
	}
	sorted := slices.Clone(got)
	slices.Sort(sorted)
	if !reflect.DeepEqual(sorted, original) || !reflect.DeepEqual(selected, original) {
		t.Fatalf("argv multiset changed: %q from %q", got, selected)
	}
	for _, c := range []check{
		{Check: "test", Command: "sh run", Selection: core.Selection},
		{Check: "test", Command: coreTestCommand + " --shard 1/2", Selection: core.Selection},
		{Check: "test", Command: coreTestCommand},
		{Check: "browser-tests/", Command: "npm run test:browser"},
	} {
		if got, moved := failFastOrder(c, selected, paths); moved != 0 || !reflect.DeepEqual(got, original) {
			t.Fatalf("%s reordered to %q", c.Command, got)
		}
	}
	for _, changed := range [][]string{{"tests/a.test.ts"}, selected, {"web/page"}, nil} {
		if got, moved := failFastOrder(core, selected, changed); moved != 0 || !reflect.DeepEqual(got, original) {
			t.Fatalf("changed %q reordered to %q", changed, got)
		}
	}
	t.Setenv("MAINWORKS_GATE_FAIL_FAST", "")
	if got, moved := failFastOrder(core, selected, paths); moved != 0 || !reflect.DeepEqual(got, original) {
		t.Fatalf("off mode reordered to %q", got)
	}
}

// The repository's trusted policy names exactly the command that is reordered.
func TestFailFastCoreCommandMatchesPolicy(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "..", "mainworks.json"))
	if err != nil {
		t.Fatal(err)
	}
	var config struct {
		Delivery struct{ MergeGate struct{ PreMerge []check } }
	}
	if err = json.Unmarshal(data, &config); err != nil {
		t.Fatal(err)
	}
	for _, c := range config.Delivery.MergeGate.PreMerge {
		if c.Check == "test" && c.Selection != nil && c.Command == coreTestCommand {
			return
		}
	}
	t.Fatalf("no selection check runs %q", coreTestCommand)
}

// A different command under fail-fast keeps the selector's order end to end.
func TestFailFastLeavesOtherCommands(t *testing.T) {
	base := fixture(t, gates)
	write(t, "tests/b.test.ts", "echo b2 >> actual")
	write(t, "web/page", "updated")
	head := commit(t)
	t.Setenv("SELECTION", "full: config")
	t.Setenv("MAINWORKS_GATE_FAIL_FAST", "1")
	var log bytes.Buffer
	if err := run(base, head, "", &log); err != nil {
		t.Fatal(err, log.String())
	}
	if actual, _ := os.ReadFile("actual"); string(actual) != "browser\na\nb2\n" || strings.Contains(log.String(), "ORDER ") {
		t.Fatalf("ran %q\n%s", actual, log.String())
	}
}

// The gate's own split mode keeps the exact #6352 partition and receipts:
// each assigned lane is reordered only within its own slice, the plan and
// shard receipts are those of the unreordered slices, and the trusted parent
// still verifies exact coverage. A late failing changed test in one lane is
// reached first and is a verdict.
func TestFailFastSplitLanes(t *testing.T) {
	const a, b, c, d, e = "tests/a.test.ts", "tests/b.test.ts", "tests/c.test.ts", "tests/d.test.ts", "tests/e.test.ts"
	base := coreFixture(t)
	write(t, c, "echo c2 >> actual")
	write(t, d, "echo d2 >> actual")
	write(t, e, "echo e >> actual")
	head := commit(t)
	fakeNode(t)
	inventory := []string{a, b, c, d, e}
	t.Setenv("SELECTION", "full: config")
	t.Setenv("MW_CANDIDATE_BASELINE", "")
	t.Setenv("MW_GATE_NESTED", "")
	nonce := strings.Repeat("ab", 16)
	spec := splitSpec{Nonce: nonce, Check: "test", Command: splitDigest(coreTestCommand), Shards: 2}
	assign := func(index int) {
		s := spec
		s.Index = index
		if index >= 0 {
			s.Files, s.Digest = len(inventory), splitFilesDigest(inventory)
		}
		data, err := json.Marshal(s)
		if err != nil {
			t.Fatal(err)
		}
		t.Setenv("MW_GATE_SPLIT", string(data))
	}
	forget := func() {
		// "changed" is the selector's scratch file, like the runner's
		// "argv" and "actual". Keeping them out of commits keeps the
		// worker clean checks meaningful.
		for _, name := range []string{"argv", "actual", "changed"} {
			if err := os.Remove(name); err != nil && !errors.Is(err, os.ErrNotExist) {
				t.Fatal(err)
			}
		}
	}
	wantRan := []string{"a", "b", "c2", "d2", "e"}
	for _, mode := range []struct {
		failFast string
		lanes    [][]string
	}{
		{"1", [][]string{{c, e, a}, {d, b}}},
		{"", [][]string{{a, c, e}, {b, d}}},
	} {
		t.Setenv("MAINWORKS_GATE_FAIL_FAST", mode.failFast)
		forget()
		assign(-1)
		var log bytes.Buffer
		if err := runSuites(base, head, "", "", "", &log); err != nil {
			t.Fatalf("plan: %v\n%s", err, log.String())
		}
		if _, err := os.Stat("argv"); !os.IsNotExist(err) || strings.Contains(log.String(), "ORDER ") ||
			!strings.Contains(log.String(), splitPlanReceipt(nonce, "test", base, head, inventory)+"\n") {
			t.Fatalf("the plan run must defer the split check with its exact receipt:\n%s", log.String())
		}
		var ran []string
		var assigned [][]string
		for i, want := range mode.lanes {
			slice := splitSlice(inventory, i, 2)
			assign(i)
			log.Reset()
			if err := runSuites(base, head, "", "", "", &log); err != nil {
				t.Fatalf("shard %d: %v\n%s", i, err, log.String())
			}
			got := lines(t, "argv")
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("fail-fast=%q shard %d argv %q, want %q\n%s", mode.failFast, i, got, want, log.String())
			}
			sorted := slices.Clone(got)
			slices.Sort(sorted)
			if !reflect.DeepEqual(sorted, slice) {
				t.Fatalf("shard %d multiset %q left its slice %q", i, got, slice)
			}
			if !strings.Contains(log.String(), splitShardReceipt(nonce, "test", base, head, i, 2, slice)+"\n") {
				t.Fatalf("shard %d receipt changed or missing:\n%s", i, log.String())
			}
			if strings.Contains(log.String(), "ORDER test") != (mode.failFast == "1") {
				t.Fatalf("fail-fast=%q shard %d ORDER line:\n%s", mode.failFast, i, log.String())
			}
			assigned = append(assigned, got)
			ran = append(ran, lines(t, "actual")...)
			forget()
		}
		if err := splitPartition(inventory, assigned); err != nil {
			t.Fatalf("fail-fast=%q lanes %q: %v", mode.failFast, assigned, err)
		}
		slices.Sort(ran)
		if !reflect.DeepEqual(ran, wantRan) {
			t.Fatalf("fail-fast=%q ran %q, want %q", mode.failFast, ran, wantRan)
		}
	}

	// The trusted parent verifies every reordered lane end to end.
	t.Setenv("MAINWORKS_GATE_FAIL_FAST", "1")
	t.Setenv("MW_GATE_SPLIT", "")
	for name, value := range map[string]string{"MW_BASE": base, "MW_REVISION": head, "MW_PROOFS": "", "MW_SPLIT_HELPER": "1",
		"MW_TEST_SUMMARY": "", "MW_REQUIRED_SUITES": "", "MW_SUITE_RESULTS": ""} {
		t.Setenv(name, value)
	}
	forget()
	var out bytes.Buffer
	if code := runSplit(context.Background(), splitArgs(coreTestCommand, 2, nil, splitHelper(t)), &out); code != 0 {
		t.Fatalf("exit %d:\n%s", code, out.String())
	}
	for _, want := range []string{"[shard 1/2] ORDER test · fail-fast: 2 changed selected tests first",
		"[shard 2/2] ORDER test · fail-fast: 1 changed selected tests first",
		"SPLIT verified check=test files=5 shards=2 revision=" + head} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("missing %q in:\n%s", want, out.String())
		}
	}
	ran := lines(t, "actual")
	slices.Sort(ran)
	if !reflect.DeepEqual(ran, wantRan) {
		t.Fatalf("split ran %q, want each file once %q", ran, wantRan)
	}

	// A late failing changed test in its lane is reached first and fails.
	// The scratch files the verification run left behind must stay out of the
	// commit, or forget() below would delete tracked files and the worker's
	// clean check would refuse the revision.
	forget()
	write(t, d, "echo d >> actual\nexit 1")
	failing := commit(t)
	t.Setenv("MW_REVISION", failing)
	forget()
	out.Reset()
	if code := runSplit(context.Background(), splitArgs(coreTestCommand, 2, nil, splitHelper(t)), &out); code != 1 {
		t.Fatalf("exit %d, want the failure verdict 1:\n%s", code, out.String())
	}
	ran = lines(t, "actual")
	if strings.Contains(out.String(), "SPLIT verified") || !slices.Contains(ran, "d") || slices.Contains(ran, "b") {
		t.Fatalf("the changed failing test must run before b in its lane: ran %q\n%s", ran, out.String())
	}
}

// TestSplitOutOfGroupHelperProcess is a helper worker that ignores SIGTERM
// and starts a grandchild in its own process group without Pdeathsig.
func TestSplitOutOfGroupHelperProcess(t *testing.T) {
	if os.Getenv("MW_SPLIT_OUT_OF_GROUP_HELPER") != "1" {
		t.Skip("helper process for the split out-of-group test")
	}
	signal.Ignore(syscall.SIGTERM)
	cmd := exec.Command("/bin/sh", "-c", `echo $$ > "$SPLIT_WRITE_DIR/grandchild.pid"
touch "$SPLIT_READY"
i=0
while [ "$i" -lt 400 ]; do
	echo "$i" > "$SPLIT_WRITE_DIR/orphan-$i"
	sleep 0.005 2>/dev/null || true
	i=$((i + 1))
done`)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		os.Exit(75)
	}
	select {}
}

func readPID(t *testing.T, path string) int {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read pid %s: %v", path, err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || pid <= 0 {
		t.Fatalf("parse pid %q from %s: %v", string(data), path, err)
	}
	return pid
}

func assertProcessStopped(t *testing.T, pid int) {
	t.Helper()
	err := syscall.Kill(pid, 0)
	if errors.Is(err, syscall.ESRCH) {
		return
	}
	data, rerr := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if rerr != nil {
		if errors.Is(rerr, os.ErrNotExist) || errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) {
			return
		}
		t.Fatalf("process %d is still present after runSplit returned (kill=%v, stat=%v)", pid, err, rerr)
	}
	if i := bytes.LastIndexByte(data, ')'); i >= 0 && i+2 < len(data) {
		fields := strings.Fields(string(data[i+1:]))
		if len(fields) > 0 && (fields[0] == "Z" || fields[0] == "X") {
			return
		}
	}
	t.Fatalf("process %d is still alive after runSplit returned: %s", pid, strings.TrimSpace(string(data)))
}

// TestFailFastSplitLanesDelayedFakeLane is the -count=200 stress case for
// fail-fast split cancellation: a fake sibling lane traps SIGTERM to keep
// writing briefly on exit while a non-leader child ignores SIGTERM and keeps
// writing into the temp directory. runSplit must wait for both before
// returning so testing.T's TempDir RemoveAll cleanup never races.
func TestFailFastSplitLanesDelayedFakeLane(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("process-group cleanup is exercised on Linux")
	}
	base := coreFixture(t)
	exe := splitHelper(t)[0]
	ready := filepath.Join(t.TempDir(), "ready")
	writeDir := filepath.Join(t.TempDir(), "lane-writes")
	if err := os.MkdirAll(writeDir, 0700); err != nil {
		t.Fatal(err)
	}
	for name, value := range map[string]string{
		"SELECTION": "full: config", "MAINWORKS_GATE_FAIL_FAST": "1",
		"MW_BASE": base, "MW_REVISION": base, "MW_PROOFS": "", "MW_SPLIT_HELPER": "1",
		"MW_TEST_SUMMARY": "", "MW_REQUIRED_SUITES": "", "MW_SUITE_RESULTS": "",
		"MW_CANDIDATE_BASELINE": "", "MW_GATE_NESTED": "", "MW_GATE_SPLIT": "",
		"SPLIT_READY": ready, "SPLIT_WRITE_DIR": writeDir,
	} {
		t.Setenv(name, value)
	}
	script := `case "$MW_GATE_SPLIT" in
  *'"index":-1'*) exec "$0" '-test.run=^TestSplitHelperProcess$';;
  *'"index":0'*) until [ -e "$SPLIT_READY" ]; do sleep 0.005 2>/dev/null || true; done; exit 1;;
esac
trap 'i=0; while [ "$i" -lt 3 ]; do echo "$i" > "$SPLIT_WRITE_DIR/delayed-$i"; sleep 0.005 2>/dev/null || true; i=$((i + 1)); done; exit 143' TERM
/bin/sh -c 'trap "" TERM; echo $$ > "$SPLIT_WRITE_DIR/child.pid"; touch "$SPLIT_READY"; i=0; while [ "$i" -lt 200 ]; do echo "$i" > "$SPLIT_WRITE_DIR/child-$i"; sleep 0.005 2>/dev/null || true; i=$((i + 1)); done' >/dev/null 2>&1 &
sleep 30`
	var out bytes.Buffer
	if code := runSplit(context.Background(), splitArgs(coreTestCommand, 2, nil, []string{"/bin/sh", "-c", script, exe}), &out); code != 1 {
		t.Fatalf("exit %d, want 1:\n%s", code, out.String())
	}
	if _, err := os.Stat(filepath.Join(writeDir, "delayed-2")); err != nil {
		t.Fatalf("runSplit returned before the stopped fake lane finished its exit writes: %v\n%s", err, out.String())
	}
	childPID := readPID(t, filepath.Join(writeDir, "child.pid"))
	assertProcessStopped(t, childPID)
	if err := os.RemoveAll(writeDir); err != nil {
		t.Fatalf("cleanup raced with stopped fake lane: %v", err)
	}
}

// Root cause of the TestFailFastSplitLanes TempDir RemoveAll cleanup flake:
// when fail-fast cancelled the sibling split lane, descendants of that
// cancelled lane (the check runner fakeNode and its child shell processes in a
// child process group writing argv/actual/changed into t.TempDir()) could
// still be running after runSplit returned, because splitReap sent SIGKILL
// without waiting or draining child process groups in the lane's session.
//
// These tests verify that runSplit waits for every stopped lane and all of its
// descendants — a real gate worker's child process group, a delayed fake lane
// with a non-leader child ignoring SIGTERM (including 200 consecutive
// -count=200 runs), and an out-of-group descendant past the grace window —
// before returning.
func TestFailFastSplitLanesWaitsForStoppedLane(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("process-group cleanup is exercised on Linux")
	}

	t.Run("stopped gate worker reaps child process group", func(t *testing.T) {
		const c, d, e = "tests/c.test.ts", "tests/d.test.ts", "tests/e.test.ts"
		base := coreFixture(t)
		write(t, c, `echo $$ > "$SPLIT_WRITE_DIR/writer.pid"
touch "$SPLIT_READY"
i=0
while [ "$i" -lt 200 ]; do
	echo "$i" > "$SPLIT_WRITE_DIR/late-$i"
	sleep 0.005 2>/dev/null || true
	i=$((i + 1))
done`)
		write(t, d, `until [ -e "$SPLIT_READY" ]; do sleep 0.005 2>/dev/null || true; done
echo d >> actual
exit 1`)
		write(t, e, "echo e >> actual")
		head := commit(t)
		fakeNode(t)
		ready := filepath.Join(t.TempDir(), "ready")
		writeDir := filepath.Join(t.TempDir(), "lane-writes")
		if err := os.MkdirAll(writeDir, 0700); err != nil {
			t.Fatal(err)
		}
		for name, value := range map[string]string{
			"SELECTION": "full: config", "MAINWORKS_GATE_FAIL_FAST": "1",
			"MW_BASE": base, "MW_REVISION": head, "MW_PROOFS": "", "MW_SPLIT_HELPER": "1",
			"MW_TEST_SUMMARY": "", "MW_REQUIRED_SUITES": "", "MW_SUITE_RESULTS": "",
			"MW_CANDIDATE_BASELINE": "", "MW_GATE_NESTED": "", "MW_GATE_SPLIT": "",
			"SPLIT_READY": ready, "SPLIT_WRITE_DIR": writeDir,
		} {
			t.Setenv(name, value)
		}
		var out bytes.Buffer
		if code := runSplit(context.Background(), splitArgs(coreTestCommand, 2, nil, splitHelper(t)), &out); code != 1 {
			t.Fatalf("exit %d, want 1:\n%s", code, out.String())
		}
		if strings.Contains(out.String(), "SPLIT verified") {
			t.Fatalf("a failed split run must never verify:\n%s", out.String())
		}
		pid := readPID(t, filepath.Join(writeDir, "writer.pid"))
		assertProcessStopped(t, pid)
		if err := os.RemoveAll(writeDir); err != nil {
			t.Fatalf("cleanup raced with stopped gate worker descendant: %v", err)
		}
		if _, err := os.Stat(writeDir); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("stopped gate worker descendant recreated write dir: %v", err)
		}
	})

	t.Run("delayed fake lane after stop signal", func(t *testing.T) {
		base := coreFixture(t)
		write(t, "tests/e.test.ts", "echo e >> actual")
		head := commit(t)
		fakeNode(t)
		exe := splitHelper(t)[0]
		ready := filepath.Join(t.TempDir(), "ready")
		writeDir := filepath.Join(t.TempDir(), "lane-writes")
		if err := os.MkdirAll(writeDir, 0700); err != nil {
			t.Fatal(err)
		}
		for name, value := range map[string]string{
			"SELECTION": "full: config", "MAINWORKS_GATE_FAIL_FAST": "1",
			"MW_BASE": base, "MW_REVISION": head, "MW_PROOFS": "", "MW_SPLIT_HELPER": "1",
			"MW_TEST_SUMMARY": "", "MW_REQUIRED_SUITES": "", "MW_SUITE_RESULTS": "",
			"MW_CANDIDATE_BASELINE": "", "MW_GATE_NESTED": "", "MW_GATE_SPLIT": "",
			"SPLIT_READY": ready, "SPLIT_WRITE_DIR": writeDir,
		} {
			t.Setenv(name, value)
		}
		script := `case "$MW_GATE_SPLIT" in
  *'"index":-1'*) exec "$0" '-test.run=^TestSplitHelperProcess$';;
  *'"index":0'*) until [ -e "$SPLIT_READY" ]; do sleep 0.005 2>/dev/null || true; done; exit 1;;
esac
trap 'i=0; while [ "$i" -lt 5 ]; do echo "$i" > "$SPLIT_WRITE_DIR/delayed-$i"; sleep 0.005 2>/dev/null || true; i=$((i + 1)); done; exit 143' TERM
/bin/sh -c 'trap "" TERM; echo $$ > "$SPLIT_WRITE_DIR/child.pid"; touch "$SPLIT_READY"; i=0; while [ "$i" -lt 200 ]; do echo "$i" > "$SPLIT_WRITE_DIR/child-$i"; sleep 0.005 2>/dev/null || true; i=$((i + 1)); done' >/dev/null 2>&1 &
sleep 30`
		var out bytes.Buffer
		if code := runSplit(context.Background(), splitArgs(coreTestCommand, 2, nil, []string{"/bin/sh", "-c", script, exe}), &out); code != 1 {
			t.Fatalf("exit %d, want 1:\n%s", code, out.String())
		}
		if _, err := os.Stat(filepath.Join(writeDir, "delayed-4")); err != nil {
			t.Fatalf("runSplit returned before the stopped fake lane finished its exit writes: %v\n%s", err, out.String())
		}
		childPID := readPID(t, filepath.Join(writeDir, "child.pid"))
		assertProcessStopped(t, childPID)
		if err := os.RemoveAll(writeDir); err != nil {
			t.Fatalf("cleanup raced with stopped fake lane: %v", err)
		}
	})

	t.Run("out-of-group descendant after grace timeout", func(t *testing.T) {
		prevWaitDelay := splitWaitDelay
		splitWaitDelay = 50 * time.Millisecond
		t.Cleanup(func() { splitWaitDelay = prevWaitDelay })
		base := coreFixture(t)
		write(t, "tests/e.test.ts", "echo e >> actual")
		head := commit(t)
		fakeNode(t)
		exe := splitHelper(t)[0]
		ready := filepath.Join(t.TempDir(), "ready")
		writeDir := filepath.Join(t.TempDir(), "lane-writes")
		if err := os.MkdirAll(writeDir, 0700); err != nil {
			t.Fatal(err)
		}
		for name, value := range map[string]string{
			"SELECTION": "full: config", "MAINWORKS_GATE_FAIL_FAST": "1",
			"MW_BASE": base, "MW_REVISION": head, "MW_PROOFS": "", "MW_SPLIT_HELPER": "1",
			"MW_SPLIT_OUT_OF_GROUP_HELPER": "1",
			"MW_TEST_SUMMARY": "", "MW_REQUIRED_SUITES": "", "MW_SUITE_RESULTS": "",
			"MW_CANDIDATE_BASELINE": "", "MW_GATE_NESTED": "", "MW_GATE_SPLIT": "",
			"SPLIT_READY": ready, "SPLIT_WRITE_DIR": writeDir,
		} {
			t.Setenv(name, value)
		}
		script := `case "$MW_GATE_SPLIT" in
  *'"index":-1'*) exec "$0" '-test.run=^TestSplitHelperProcess$';;
  *'"index":0'*) until [ -e "$SPLIT_READY" ]; do sleep 0.005 2>/dev/null || true; done; exit 1;;
esac
exec "$0" '-test.run=^TestSplitOutOfGroupHelperProcess$'`
		var out bytes.Buffer
		if code := runSplit(context.Background(), splitArgs(coreTestCommand, 2, nil, []string{"/bin/sh", "-c", script, exe}), &out); code != 1 {
			t.Fatalf("exit %d, want 1:\n%s", code, out.String())
		}
		pid := readPID(t, filepath.Join(writeDir, "grandchild.pid"))
		assertProcessStopped(t, pid)
		if err := os.RemoveAll(writeDir); err != nil {
			t.Fatalf("cleanup raced with out-of-group descendant: %v", err)
		}
	})

	t.Run("delayed fake lane 200 consecutive runs", func(t *testing.T) {
		exe, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(exe, "-test.v", "-test.count=200", "-test.run=^TestFailFastSplitLanesDelayedFakeLane$")
		cmd.Env = splitDropEnv(splitDropEnv(os.Environ(), "MW_SPLIT_HELPER"), "MW_SPLIT_OUT_OF_GROUP_HELPER")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("-count=200 stress run failed: %v\n%s", err, out)
		}
		if got := strings.Count(string(out), "--- PASS: TestFailFastSplitLanesDelayedFakeLane "); got != 200 {
			t.Fatalf("got %d passes in -count=200 stress run, want 200:\n%s", got, out)
		}
	})
}
