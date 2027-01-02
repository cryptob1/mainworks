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
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// The split tests run the real gate in helper processes over a temporary
// Git fixture. No wrapper, host, provider or network is involved.

const splitPolicy = `{"delivery":{"mergeGate":{"preMerge":[` +
	`{"check":"lint","command":"sh lint.sh"},` +
	`{"check":"test","command":"sh run.sh","selection":{"command":"sh select.sh","pattern":"^tests/[^/]+\\.t$"}}]}}}`

const splitRunner = `for f; do
  echo "mainworks: test file started: $f"
  case "$(cat "$f")" in
    fail) echo "not ok - $f"; exit 1;;
    sleep) sleep 30;;
  esac
  echo "$f" >> "$SPLIT_LOG"
done
`

var splitNames = []string{"a", "b", "c", "d", "e", "f", "g"}

type splitFixture struct{ dir, base, revision, files, lint, summary string }

// TestSplitHelperProcess is the gate inside each worker process.
func TestSplitHelperProcess(t *testing.T) {
	if os.Getenv("MW_SPLIT_HELPER") != "1" {
		t.Skip("helper process for the split tests")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	err := runSuitesContext(ctx, os.Getenv("MW_BASE"), os.Getenv("MW_REVISION"), os.Getenv("MW_PROOFS"), "", "", os.Stdout)
	code := 0
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		var failure *failed
		var nested *needsNested
		switch {
		case errors.As(err, &failure):
			code = 1
		case errors.As(err, &nested):
			code = 79
		default:
			code = 75
		}
	}
	os.Exit(code)
}

func splitGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=Split Test", "-c", "user.email=split@example.invalid", "-c", "commit.gpgsign=false"}, args...)...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
	return string(out)
}

func newSplitFixture(t *testing.T, override map[string]string) splitFixture {
	t.Helper()
	for _, tool := range []string{"git", "sh"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip(tool, " unavailable")
		}
	}
	dir := t.TempDir()
	contents := map[string]string{
		"mainworks.json": splitPolicy,
		"lint.sh":        `echo lint >> "$SPLIT_LINT"` + "\n",
		"run.sh":         splitRunner,
		"select.sh":      "echo 'full: every test'\n",
		"README":         "base\n",
	}
	for _, name := range splitNames {
		contents["tests/"+name+".t"] = "ok\n"
	}
	for name, text := range override {
		contents[name] = text
	}
	for name, text := range contents {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	splitGit(t, dir, "init", "-q")
	splitGit(t, dir, "add", "-A")
	splitGit(t, dir, "commit", "-q", "-m", "base")
	base := strings.TrimSpace(splitGit(t, dir, "rev-parse", "HEAD"))
	if err := os.WriteFile(filepath.Join(dir, "README"), []byte("candidate\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	splitGit(t, dir, "commit", "-q", "-am", "candidate")
	revision := strings.TrimSpace(splitGit(t, dir, "rev-parse", "HEAD"))
	scratch := t.TempDir()
	f := splitFixture{dir, base, revision, filepath.Join(scratch, "files.log"),
		filepath.Join(scratch, "lint.log"), filepath.Join(scratch, "summary.json")}
	previous, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(previous) })
	for name, value := range map[string]string{
		"MW_BASE": base, "MW_REVISION": revision, "MW_PROOFS": "", "MW_SPLIT_HELPER": "1",
		"SPLIT_LOG": f.files, "SPLIT_LINT": f.lint, "MW_TEST_SUMMARY": f.summary, "MW_GATE_SPLIT": "",
		"MW_REQUIRED_SUITES": "", "MW_SUITE_RESULTS": "", "MW_CANDIDATE_BASELINE": "", "MW_GATE_NESTED": "",
	} {
		t.Setenv(name, value)
	}
	return f
}

func splitHelper(t *testing.T) []string {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return []string{exe, "-test.run=^TestSplitHelperProcess$"}
}

func splitArgs(command string, shards int, extra, worker []string) []string {
	args := []string{"-check", "test", "-command-sha256", splitDigest(command), "-shards", strconv.Itoa(shards)}
	args = append(append(args, extra...), "--")
	return append(args, worker...)
}

func readSplitLog(t *testing.T, path string) map[string]int {
	t.Helper()
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return map[string]int{}
	} else if err != nil {
		t.Fatal(err)
	}
	counts := map[string]int{}
	for _, line := range strings.Split(string(data), "\n") {
		if line != "" {
			counts[line]++
		}
	}
	return counts
}

func splitEveryFileOnce(t *testing.T, f splitFixture) {
	t.Helper()
	got := readSplitLog(t, f.files)
	for _, name := range splitNames {
		if got["tests/"+name+".t"] != 1 {
			t.Fatalf("tests/%s.t ran %d times: %v", name, got["tests/"+name+".t"], got)
		}
	}
	if len(got) != len(splitNames) {
		t.Fatalf("unexpected files ran: %v", got)
	}
	if lint := readSplitLog(t, f.lint); len(lint) != 1 || lint["lint"] != 1 {
		t.Fatalf("the non-split check must run exactly once: %v", lint)
	}
}

func splitSummaryText(t *testing.T, f splitFixture) string {
	t.Helper()
	data, err := os.ReadFile(f.summary)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// splitHelperRun runs one helper gate in the current directory with env.
func splitHelperRun(t *testing.T, env []string) (int, string) {
	t.Helper()
	helper := splitHelper(t)
	cmd := exec.Command(helper[0], helper[1:]...)
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	switch {
	case err == nil:
		return 0, string(out)
	case errors.As(err, &exit):
		return exit.ExitCode(), string(out)
	}
	t.Fatal(err)
	return -1, ""
}

func splitForget(t *testing.T, paths ...string) {
	t.Helper()
	for _, path := range paths {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
	}
}

// The nested V3 rehearsal (tests/v3-repository-migration.test.ts) runs go test
// ./... inside an outer split shard. A real outer assignment for another
// inventory makes an inner gate fail closed, which is why the rehearsal drops
// it; without it the same inner gate runs its own full selection.
func TestSplitOuterAssignmentNeverReachesAnInnerGate(t *testing.T) {
	f := newSplitFixture(t, map[string]string{"tests/h.t": "ok\n"})
	outer := make([]string, 2057)
	for i := range outer {
		outer[i] = fmt.Sprintf("tests/outer-%04d.test.ts", i)
	}
	data, err := json.Marshal(splitSpec{Nonce: strings.Repeat("ab", 16), Check: "test", Command: splitDigest("node --test"),
		Shards: 2, Index: 1, Files: len(outer), Digest: splitFilesDigest(outer)})
	if err != nil {
		t.Fatal(err)
	}
	if s, err := parseSplit(string(data)); s == nil || err != nil {
		t.Fatalf("the outer assignment must be a valid nonempty spec: %v", err)
	}
	inherited := append(splitDropEnv(os.Environ(), "MW_GATE_SPLIT"), "MW_GATE_SPLIT="+string(data))
	code, out := splitHelperRun(t, inherited)
	if code == 0 || !strings.Contains(out, "no longer resolves to the full named-file inventory") {
		t.Fatalf("an inherited outer assignment must fail the inner gate closed: exit %d\n%s", code, out)
	}
	if ran := readSplitLog(t, f.files); len(ran) != 0 {
		t.Fatalf("no inner test file may run under a foreign assignment: %v", ran)
	}
	splitForget(t, f.files, f.lint)

	code, out = splitHelperRun(t, splitDropEnv(os.Environ(), "MW_GATE_SPLIT"))
	if code != 0 || strings.Contains(out, "SPLIT") {
		t.Fatalf("the inner gate without the outer assignment must run unsplit: exit %d\n%s", code, out)
	}
	ran := readSplitLog(t, f.files)
	if len(ran) != len(splitNames)+1 {
		t.Fatalf("the inner gate must run its own full inventory: %v", ran)
	}
	for file, n := range ran {
		if n != 1 {
			t.Fatalf("%s ran %d times: %v", file, n, ran)
		}
	}
}

// A shard worker that runs an independent nested gate, as the V3 rehearsal
// does, keeps exactly one outer receipt and full outer coverage when the nested
// gate drops MW_GATE_SPLIT. If the assignment leaked, the run fails closed.
func TestSplitShardWithNestedGateKeepsReceiptIntegrity(t *testing.T) {
	inner := newSplitFixture(t, map[string]string{"tests/h.t": "ok\n"})
	outer := newSplitFixture(t, nil)
	exe := splitHelper(t)[0]
	for name, value := range map[string]string{
		"INNER_DIR": inner.dir, "INNER_BASE": inner.base, "INNER_REVISION": inner.revision,
		"INNER_LOG": inner.files, "INNER_LINT": inner.lint,
	} {
		t.Setenv(name, value)
	}
	script := func(launch string) string {
		return `case "$MW_GATE_SPLIT" in *'"index":-1'*) exec "$0" '-test.run=^TestSplitHelperProcess$';; esac
(cd "$INNER_DIR" && ` + launch + ` MW_BASE="$INNER_BASE" MW_REVISION="$INNER_REVISION" SPLIT_LOG="$INNER_LOG" SPLIT_LINT="$INNER_LINT" "$0" '-test.run=^TestSplitHelperProcess$') || exit $?
exec "$0" '-test.run=^TestSplitHelperProcess$'`
	}

	var out bytes.Buffer
	code := runSplit(context.Background(), splitArgs("sh run.sh", 3, nil, []string{"/bin/sh", "-c", script("env -u MW_GATE_SPLIT"), exe}), &out)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, out.String())
	}
	if !strings.Contains(out.String(), "SPLIT verified check=test files=7 shards=3 revision="+outer.revision) {
		t.Fatalf("outer receipts must verify:\n%s", out.String())
	}
	splitEveryFileOnce(t, outer)
	innerRan := readSplitLog(t, inner.files)
	if len(innerRan) != len(splitNames)+1 {
		t.Fatalf("each nested gate must run its own full inventory: %v", innerRan)
	}
	for file, n := range innerRan {
		if n != 3 {
			t.Fatalf("nested %s ran %d times, want once per shard: %v", file, n, innerRan)
		}
	}
	if lint := readSplitLog(t, inner.lint); lint["lint"] != 3 {
		t.Fatalf("each nested gate must run every check: %v", lint)
	}

	splitForget(t, outer.files, outer.lint, inner.files, inner.lint)
	out.Reset()
	code = runSplit(context.Background(), splitArgs("sh run.sh", 3, nil, []string{"/bin/sh", "-c", script("env"), exe}), &out)
	if code == 0 || strings.Contains(out.String(), "SPLIT verified") || strings.Contains(splitSummaryText(t, outer), `"status":"passed"`) {
		t.Fatalf("a leaked outer assignment must fail closed: exit %d\n%s", code, out.String())
	}
}

func TestSplitFullSelectionAcrossWorkers(t *testing.T) {
	f := newSplitFixture(t, nil)
	var out bytes.Buffer
	code := runSplit(context.Background(), splitArgs("sh run.sh", 3, nil, splitHelper(t)), &out)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, out.String())
	}
	splitEveryFileOnce(t, f)
	for _, want := range []string{"[plan] PASS lint", "[shard 3/3] PASS test", "[shard 1/3] START test · tests/a.t",
		"split: shard 3/3 · 2 files · passed in ", "SPLIT verified check=test files=7 shards=3 revision=" + f.revision} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("missing %q in:\n%s", want, out.String())
		}
	}
	if summary := splitSummaryText(t, f); !strings.Contains(summary, `"complete":true`) || !strings.Contains(summary, `"status":"passed"`) {
		t.Fatalf("summary: %s", summary)
	}
}

func TestSplitFailureIsAVerdict(t *testing.T) {
	f := newSplitFixture(t, map[string]string{"tests/c.t": "fail\n"})
	var out bytes.Buffer
	if code := runSplit(context.Background(), splitArgs("sh run.sh", 3, nil, splitHelper(t)), &out); code != 1 {
		t.Fatalf("exit %d, want the failure verdict 1: %s", code, out.String())
	}
	if strings.Contains(out.String(), "SPLIT verified") || !strings.Contains(splitSummaryText(t, f), `"status":"failed"`) {
		t.Fatalf("a failed shard must never verify:\n%s", out.String())
	}
}

func TestSplitInterruptedRunNeverPasses(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("process-group cleanup is exercised on Linux")
	}
	f := newSplitFixture(t, map[string]string{"tests/b.t": "sleep\n"})
	var out bytes.Buffer
	start := time.Now()
	code := runSplit(context.Background(), splitArgs("sh run.sh", 3, []string{"-timeout", "4s"}, splitHelper(t)), &out)
	if elapsed := time.Since(start); elapsed > 12*time.Second {
		t.Fatalf("workers outlived the deadline: %s", elapsed)
	}
	if code != 75 {
		t.Fatalf("exit %d, want no verdict 75: %s", code, out.String())
	}
	if readSplitLog(t, f.files)["tests/b.t"] != 0 || !strings.Contains(splitSummaryText(t, f), `"status":"inconclusive"`) {
		t.Fatalf("an interrupted shard must never count:\n%s", out.String())
	}
}

func TestSplitMalformedCoverageNeverPasses(t *testing.T) {
	f := newSplitFixture(t, nil)
	exe := splitHelper(t)[0]
	nonce := `n=$(printf %s "$MW_GATE_SPLIT" | sed 's/.*"nonce":"\([a-f0-9]*\)".*/\1/'); `
	for _, tc := range []struct{ name, script string }{
		{"no receipt", "exit 0"},
		{"lost worker", "kill -9 $$"},
		{"stale nonce", `echo "SPLIT none 00000000000000000000000000000000 $MW_BASE $MW_REVISION"`},
		{"wrong revision", nonce + `echo "SPLIT none $n $MW_BASE $MW_BASE"`},
		{"repeated receipt", nonce + `echo "SPLIT none $n $MW_BASE $MW_REVISION"; echo "SPLIT none $n $MW_BASE $MW_REVISION"`},
		{"forged plan count", nonce + `echo "SPLIT plan $n test $MW_BASE $MW_REVISION 6 ` + strings.Repeat("0", 64) + `"`},
		{"partial shard results", `case "$MW_GATE_SPLIT" in *'"index":-1'*) exec "$0" '-test.run=^TestSplitHelperProcess$';; esac; exit 0`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			code := runSplit(context.Background(), splitArgs("sh run.sh", 3, nil, []string{"/bin/sh", "-c", tc.script, exe}), &out)
			if code != 75 {
				t.Fatalf("exit %d, want no verdict 75:\n%s", code, out.String())
			}
			if strings.Contains(out.String(), "SPLIT verified") || !strings.Contains(splitSummaryText(t, f), `"status":"inconclusive"`) {
				t.Fatalf("malformed coverage must never pass:\n%s", out.String())
			}
		})
	}
}

func TestSplitPartitionAndReceipts(t *testing.T) {
	inventory := []string{"tests/a.t", "tests/b.t", "tests/c.t", "tests/d.t", "tests/e.t"}
	var slices [][]string
	for i := 0; i < 3; i++ {
		slices = append(slices, splitSlice(inventory, i, 3))
	}
	if err := splitPartition(inventory, slices); err != nil {
		t.Fatal(err)
	}
	// Deterministic striding balances lexicographically adjacent paths.
	wantStrides := [][]string{{"tests/a.t", "tests/d.t"}, {"tests/b.t", "tests/e.t"}, {"tests/c.t"}}
	for i := range wantStrides {
		if strings.Join(slices[i], ",") != strings.Join(wantStrides[i], ",") {
			t.Fatalf("shard %d got %v, want strided %v", i, slices[i], wantStrides[i])
		}
	}
	for name, bad := range map[string][][]string{
		"duplicate": {inventory[:3], inventory[2:]},
		"missing":   {inventory[:2], inventory[3:]},
		"foreign":   {inventory, {"tests/x.t"}},
		"none":      nil,
	} {
		if splitPartition(inventory, bad) == nil {
			t.Fatalf("%s coverage was accepted", name)
		}
	}
	nonce, base, revision := strings.Repeat("1", 32), strings.Repeat("a", 40), strings.Repeat("b", 40)
	good := splitShardReceipt(nonce, "test", base, revision, 1, 3, slices[1])
	for name, other := range map[string]string{
		"index":    splitShardReceipt(nonce, "test", base, revision, 2, 3, slices[1]),
		"slice":    splitShardReceipt(nonce, "test", base, revision, 1, 3, slices[0]),
		"nonce":    splitShardReceipt(strings.Repeat("2", 32), "test", base, revision, 1, 3, slices[1]),
		"revision": splitShardReceipt(nonce, "test", base, base, 1, 3, slices[1]),
		"check":    splitShardReceipt(nonce, "lint", base, revision, 1, 3, slices[1]),
	} {
		if other == good {
			t.Fatalf("a receipt with another %s matched", name)
		}
	}
	for _, text := range []string{
		`{`,
		`{"nonce":"` + nonce + `","check":"test","command":"` + strings.Repeat("c", 64) + `","shards":1,"index":-1}`,
		`{"nonce":"` + nonce + `","check":"test","command":"` + strings.Repeat("c", 64) + `","shards":3,"index":3,"files":5,"digest":"` + strings.Repeat("d", 64) + `"}`,
		`{"nonce":"` + nonce + `","check":"test","command":"` + strings.Repeat("c", 64) + `","shards":3,"index":-1,"files":5}`,
		`{"nonce":"` + nonce + `","check":"test","command":"` + strings.Repeat("c", 64) + `","shards":3,"index":0,"files":2,"digest":"` + strings.Repeat("d", 64) + `"}`,
		`{"nonce":"` + nonce + `","check":"test","command":"` + strings.Repeat("c", 64) + `","shards":3,"index":-1,"extra":1}`,
	} {
		if s, err := parseSplit(text); err == nil {
			t.Fatalf("malformed assignment %s accepted: %+v", text, s)
		}
	}
	if s, err := parseSplit(""); s != nil || err != nil {
		t.Fatal("an empty MW_GATE_SPLIT must keep the default gate")
	}
}

func TestSplitDefaultCompatibility(t *testing.T) {
	f := newSplitFixture(t, nil)
	var out bytes.Buffer
	if err := runSuites(f.base, f.revision, "", "", "", &out); err != nil {
		t.Fatalf("%v: %s", err, out.String())
	}
	splitEveryFileOnce(t, f)
	if strings.Contains(out.String(), "SPLIT") || !strings.Contains(out.String(), "selected=7") {
		t.Fatalf("the default gate changed:\n%s", out.String())
	}
	for _, path := range []string{f.files, f.lint} {
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
	out.Reset()
	// Another pinned command is not the known splittable command: the plan
	// worker runs the ordinary unsplit gate and its exit is the verdict.
	if code := runSplit(context.Background(), splitArgs("sh other.sh", 3, nil, splitHelper(t)), &out); code != 0 {
		t.Fatalf("exit %d: %s", code, out.String())
	}
	splitEveryFileOnce(t, f)
	if strings.Contains(out.String(), "SPLIT verified") || !strings.Contains(out.String(), "not the full named-file suite") {
		t.Fatalf("an unsplittable selection must run unsplit:\n%s", out.String())
	}
}

func TestSplitWrappersForwardTheAssignment(t *testing.T) {
	for _, name := range []string{"mw-gate-isolated", "mw-gate-nested"} {
		data, err := os.ReadFile(filepath.Join("..", "..", "scripts", name))
		if err != nil {
			t.Fatal(err)
		}
		text := string(data)
		if !strings.Contains(text, `--setenv MW_GATE_SPLIT "${MW_GATE_SPLIT-}"`) {
			t.Fatalf("%s does not forward MW_GATE_SPLIT", name)
		}
		if strings.Contains(text, `--setenv MW_GATE_SCRATCH_ROOT`) {
			t.Fatalf("%s must never expose MW_GATE_SCRATCH_ROOT inside the sandbox", name)
		}
		if name == "mw-gate-nested" && !strings.Contains(text, `MW_GATE_SCRATCH_ROOT`) {
			t.Fatalf("%s does not honor MW_GATE_SCRATCH_ROOT", name)
		}
	}
}

func TestSplitWrapperScratchCleanupOnKill(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("process-group cleanup is exercised on Linux")
	}
	_ = newSplitFixture(t, nil)
	exe := splitHelper(t)[0]

	t.Run("timeout", func(t *testing.T) {
		scratchParent := t.TempDir()
		t.Setenv("TMPDIR", scratchParent)
		recorded := filepath.Join(t.TempDir(), "scratch.log")
		t.Setenv("SPLIT_SCRATCH_LOG", recorded)
		script := `[ -n "${MW_GATE_SCRATCH_ROOT-}" ] || exit 75
scratch=$(mktemp -d "$MW_GATE_SCRATCH_ROOT/mw-gate-nested.XXXXXXXX") || exit 75
trap 'rm -rf "$scratch"' EXIT HUP INT TERM PIPE
mkdir -p "$scratch/mainworks" "$scratch/dist" "$scratch/pg" || exit 75
echo x > "$scratch/dist/artifact"
echo "$scratch" >> "$SPLIT_SCRATCH_LOG"
sleep 30`
		var out bytes.Buffer
		start := time.Now()
		code := runSplit(context.Background(), splitArgs("sh run.sh", 2, []string{"-timeout", "400ms"}, []string{"/bin/sh", "-c", script}), &out)
		if elapsed := time.Since(start); elapsed > 10*time.Second {
			t.Fatalf("worker outlived the deadline: %s", elapsed)
		}
		if code != 75 {
			t.Fatalf("exit %d, want 75:\n%s", code, out.String())
		}
		logData, err := os.ReadFile(recorded)
		if err != nil || !strings.Contains(string(logData), "mw-gate-nested.") {
			t.Fatalf("expected wrapper to create scratch: err=%v log=%q", err, string(logData))
		}
		entries, err := os.ReadDir(scratchParent)
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 0 {
			t.Fatalf("scratch leaked after SIGKILL timeout: %v", entries)
		}
	})

	t.Run("sibling cancelled on failure", func(t *testing.T) {
		scratchParent := t.TempDir()
		t.Setenv("TMPDIR", scratchParent)
		recorded := filepath.Join(t.TempDir(), "scratch.log")
		ready := filepath.Join(t.TempDir(), "ready")
		t.Setenv("SPLIT_SCRATCH_LOG", recorded)
		t.Setenv("SPLIT_READY", ready)
		script := `case "$MW_GATE_SPLIT" in
  *'"index":-1'*) exec "$0" '-test.run=^TestSplitHelperProcess$';;
  *'"index":0'*) until [ -e "$SPLIT_READY" ]; do sleep 0.01 2>/dev/null || true; done; exit 1;;
esac
[ -n "${MW_GATE_SCRATCH_ROOT-}" ] || exit 75
scratch=$(mktemp -d "$MW_GATE_SCRATCH_ROOT/mw-gate-nested.XXXXXXXX") || exit 75
trap 'rm -rf "$scratch"' EXIT HUP INT TERM PIPE
mkdir -p "$scratch/mainworks" "$scratch/dist" "$scratch/pg" || exit 75
echo x > "$scratch/pg/data"
echo "$scratch" >> "$SPLIT_SCRATCH_LOG"
touch "$SPLIT_READY"
sleep 30`
		var out bytes.Buffer
		code := runSplit(context.Background(), splitArgs("sh run.sh", 2, nil, []string{"/bin/sh", "-c", script, exe}), &out)
		if code != 1 {
			t.Fatalf("exit %d, want 1:\n%s", code, out.String())
		}
		logData, err := os.ReadFile(recorded)
		if err != nil || !strings.Contains(string(logData), "mw-gate-nested.") {
			t.Fatalf("expected cancelled sibling to create scratch: err=%v log=%q", err, string(logData))
		}
		entries, err := os.ReadDir(scratchParent)
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 0 {
			t.Fatalf("sibling scratch leaked after cancellation: %v", entries)
		}
	})
}

func TestSplitSuiteFallbackEnforcesDeadline(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("process-group cleanup is exercised on Linux")
	}
	for _, envName := range []string{"MW_REQUIRED_SUITES", "MW_SUITE_RESULTS"} {
		t.Run(envName, func(t *testing.T) {
			_ = newSplitFixture(t, nil)
			scratchParent := t.TempDir()
			t.Setenv("TMPDIR", scratchParent)
			if envName == "MW_REQUIRED_SUITES" {
				t.Setenv(envName, `["core"]`)
			} else {
				t.Setenv(envName, filepath.Join(t.TempDir(), "results.json"))
			}
			script := `scratch=$(mktemp -d "$MW_GATE_SCRATCH_ROOT/mw-gate-nested.XXXXXXXX") || exit 75
mkdir -p "$scratch/dist" || exit 75
sleep 30`
			var out bytes.Buffer
			start := time.Now()
			code := runSplit(context.Background(), splitArgs("sh run.sh", 2, []string{"-timeout", "400ms"}, []string{"/bin/sh", "-c", script}), &out)
			if elapsed := time.Since(start); elapsed > 10*time.Second {
				t.Fatalf("suite fallback outlived the deadline: %s", elapsed)
			}
			if code != 75 {
				t.Fatalf("exit %d, want 75:\n%s", code, out.String())
			}
			entries, err := os.ReadDir(scratchParent)
			if err != nil {
				t.Fatal(err)
			}
			if len(entries) != 0 {
				t.Fatalf("scratch leaked on suite fallback timeout: %v", entries)
			}
		})
	}
}

type splitMatchWriter struct {
	buf     bytes.Buffer
	needle  string
	onMatch func()
	fired   bool
}

func (w *splitMatchWriter) Write(p []byte) (int, error) {
	n, err := w.buf.Write(p)
	if !w.fired && strings.Contains(string(p), w.needle) {
		w.fired = true
		w.onMatch()
	}
	return n, err
}

func TestSplitInterruptedShardPrecedence(t *testing.T) {
	f := newSplitFixture(t, nil)
	exe := splitHelper(t)[0]
	ready := filepath.Join(t.TempDir(), "ready")
	done := filepath.Join(t.TempDir(), "done")
	t.Setenv("SPLIT_READY", ready)
	t.Setenv("SPLIT_DONE", done)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	out := &splitMatchWriter{
		needle: "HOLD",
		onMatch: func() {
			deadline := time.Now().Add(5 * time.Second)
			for time.Now().Before(deadline) {
				if _, err := os.Stat(done); err == nil {
					break
				}
				time.Sleep(10 * time.Millisecond)
			}
			time.Sleep(50 * time.Millisecond)
			cancel()
		},
	}
	script := `case "$MW_GATE_SPLIT" in
  *'"index":-1'*) exec "$0" '-test.run=^TestSplitHelperProcess$';;
  *'"index":0'*) until [ -e "$SPLIT_READY" ]; do sleep 0.01 2>/dev/null || true; done; touch "$SPLIT_DONE"; exit 1;;
  *) touch "$SPLIT_READY"; echo HOLD; sleep 30;;
esac`
	code := runSplit(ctx, splitArgs("sh run.sh", 2, nil, []string{"/bin/sh", "-c", script, exe}), out)
	if code != 75 {
		t.Fatalf("exit %d, want 75 when parent context is cancelled:\n%s", code, out.buf.String())
	}
	if !strings.Contains(splitSummaryText(t, f), `"status":"inconclusive"`) {
		t.Fatalf("interrupted run must record inconclusive summary: %s", splitSummaryText(t, f))
	}
}

func TestSplitShardSlotRefusalFailsClosed(t *testing.T) {
	f := newSplitFixture(t, nil)
	exe := splitHelper(t)[0]
	for _, tc := range []struct {
		name   string
		script string
		want   int
	}{
		{"plan slot refusal passes 76", "exit 76", 76},
		{"all shards refused after plan fails closed 75", `case "$MW_GATE_SPLIT" in *'"index":-1'*) exec "$0" '-test.run=^TestSplitHelperProcess$';; esac; exit 76`, 75},
		{"partial shard accepted then sibling refused fails closed 75", `case "$MW_GATE_SPLIT" in *'"index":-1'*|*'"index":0'*) exec "$0" '-test.run=^TestSplitHelperProcess$';; esac; exit 76`, 75},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			code := runSplit(context.Background(), splitArgs("sh run.sh", 2, nil, []string{"/bin/sh", "-c", tc.script, exe}), &out)
			if code != tc.want {
				t.Fatalf("exit %d, want %d:\n%s", code, tc.want, out.String())
			}
			if strings.Contains(out.String(), "SPLIT verified") || !strings.Contains(splitSummaryText(t, f), `"status":"inconclusive"`) {
				t.Fatalf("slot refusal must never verify:\n%s", out.String())
			}
		})
	}
}

// splitMany brings the inventory to total files by adding tests/nNNNN.t,
// with fail naming one added file that fails.
func splitMany(total int, fail string) map[string]string {
	files := map[string]string{}
	for i := 0; len(splitNames)+i < total; i++ {
		files[fmt.Sprintf("tests/n%04d.t", i)] = "ok\n"
	}
	if fail != "" {
		files[fail] = "fail\n"
	}
	return files
}

// splitRanOnce checks that want files ran exactly once and lint once.
func splitRanOnce(t *testing.T, f splitFixture, want int) {
	t.Helper()
	ran := readSplitLog(t, f.files)
	if len(ran) != want {
		t.Fatalf("%d files ran, want %d", len(ran), want)
	}
	for file, n := range ran {
		if n != 1 {
			t.Fatalf("%s ran %d times", file, n)
		}
	}
	if lint := readSplitLog(t, f.lint); len(lint) != 1 || lint["lint"] != 1 {
		t.Fatalf("the non-split check must run exactly once: %v", lint)
	}
}

func TestSplitShardCount(t *testing.T) {
	for _, c := range []struct{ files, per, want int }{
		{2062, 600, 4}, {2000, 600, 4}, {601, 600, 2}, {1200, 600, 2}, {1201, 600, 3}, {100000, 600, 64},
	} {
		if got := splitShardCount(c.files, c.per); got != c.want {
			t.Errorf("%d files at %d per shard: %d shards, want %d", c.files, c.per, got, c.want)
		}
	}
}

// A 2,000-file full selection under -shard-files 600 runs as four shards of
// 500, each with its own verdict and timing, merged into one verified result.
func TestSplitLargeSelectionRunsAsShards(t *testing.T) {
	f := newSplitFixture(t, splitMany(2000, ""))
	var out bytes.Buffer
	code := runSplit(context.Background(), splitArgs("sh run.sh", 2, []string{"-shard-files", "600"}, splitHelper(t)), &out)
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, out.String())
	}
	wants := []string{"split: test has 2000 files, at most 600 per shard; planning 4 shards",
		"split: merged 4 shards · 2000 files · passed in ",
		"SPLIT verified check=test files=2000 shards=4 revision=" + f.revision}
	for i := 1; i <= 4; i++ {
		wants = append(wants, fmt.Sprintf("split: shard %d/4 · 500 files · passed in ", i))
	}
	for _, want := range wants {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("missing %q in:\n%s", want, out.String())
		}
	}
	splitRanOnce(t, f, 2000)
	if summary := splitSummaryText(t, f); !strings.Contains(summary, `"status":"passed"`) {
		t.Fatalf("summary: %s", summary)
	}
}

// One failing file fails the whole run and the run names it.
func TestSplitLargeSelectionFailureNamesFile(t *testing.T) {
	const bad = "tests/n1234.t"
	f := newSplitFixture(t, splitMany(2000, bad))
	var out bytes.Buffer
	if code := runSplit(context.Background(), splitArgs("sh run.sh", 2, []string{"-shard-files", "600"}, splitHelper(t)), &out); code != 1 {
		t.Fatalf("exit %d, want the failure verdict 1:\n%s", code, out.String())
	}
	if !strings.Contains(out.String(), "failed: "+bad) || strings.Contains(out.String(), "SPLIT verified") {
		t.Fatalf("a failing shard must fail the run naming %s:\n%s", bad, out.String())
	}
	if !strings.Contains(splitSummaryText(t, f), `"status":"failed"`) {
		t.Fatalf("summary: %s", splitSummaryText(t, f))
	}
}

// A selection within one shard's size runs unsplit, exactly as before.
func TestSplitSmallSelectionIsNotSplit(t *testing.T) {
	f := newSplitFixture(t, splitMany(12, ""))
	var out bytes.Buffer
	if code := runSplit(context.Background(), splitArgs("sh run.sh", 2, []string{"-shard-files", "600"}, splitHelper(t)), &out); code != 0 {
		t.Fatalf("exit %d:\n%s", code, out.String())
	}
	text := out.String()
	if !strings.Contains(text, "split: test has 12 files, at most 600 per shard; not split") ||
		strings.Contains(text, "SPLIT ") || strings.Contains(text, "[shard ") {
		t.Fatalf("a 12-file selection must run unsplit:\n%s", text)
	}
	splitRanOnce(t, f, 12)
}

// -parallel bounds how many shards run at once; the rest start as slots free.
func TestSplitParallelLimit(t *testing.T) {
	f := newSplitFixture(t, nil)
	var out bytes.Buffer
	if code := runSplit(context.Background(), splitArgs("sh run.sh", 3, []string{"-parallel", "1"}, splitHelper(t)), &out); code != 0 {
		t.Fatalf("exit %d:\n%s", code, out.String())
	}
	for _, want := range []string{"split: at most 1 of 3 shards run at once", "SPLIT verified check=test files=7 shards=3 revision=" + f.revision} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("missing %q in:\n%s", want, out.String())
		}
	}
	splitEveryFileOnce(t, f)
}

// A run stopped by its deadline names the last file each stopped shard started.
func TestSplitStoppedRunReportsLastFileStarted(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("process-group cleanup is exercised on Linux")
	}
	_ = newSplitFixture(t, map[string]string{"tests/b.t": "sleep\n"})
	var out bytes.Buffer
	code := runSplit(context.Background(), splitArgs("sh run.sh", 3, []string{"-timeout", "6s"}, splitHelper(t)), &out)
	if code != 75 || !strings.Contains(out.String(), "last file started: tests/b.t") {
		t.Fatalf("exit %d, want 75 naming the last file started:\n%s", code, out.String())
	}
}
