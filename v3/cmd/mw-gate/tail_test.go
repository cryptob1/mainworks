package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"unicode/utf8"
)

// tailWriteSizes deliver output whole (0) or in writes of that many bytes.
var tailWriteSizes = []int{0, 1, 13, 1024, 4096, 32768}

func writeChunks(t *testing.T, b *tail, parts ...string) {
	t.Helper()
	for _, part := range parts {
		if n, err := b.Write([]byte(part)); err != nil || n != len(part) {
			t.Fatalf("write %d bytes: %d, %v", len(part), n, err)
		}
	}
}

func writeTailSized(t *testing.T, b *tail, size int, output string) {
	t.Helper()
	if size == 0 {
		size = len(output)
	}
	for len(output) > 0 {
		n := min(size, len(output))
		writeChunks(t, b, output[:n])
		output = output[n:]
	}
}

func checkReport(t *testing.T, report string, wants ...string) {
	t.Helper()
	for _, want := range wants {
		if !strings.Contains(report, want) {
			t.Fatalf("report lacks %q:\n%s", want, report)
		}
	}
	if len(report) > tailBudget || !utf8.ValidString(report) {
		t.Fatalf("report %d bytes, valid UTF-8 %v", len(report), utf8.ValidString(report))
	}
}

// A failed case followed by more than a full budget of passing output
// must still be reported by name with its diagnostic.
func TestTailKeepsFailedCaseAfterPassingOutput(t *testing.T) {
	var b tail
	writeChunks(t, &b, "--- FAIL: TestBroken (0.00s)\n    late_test.go:9: expected 1, got 2\n", strings.Repeat("PASS TestLate ok\n", 600))
	checkReport(t, b.report(), "--- FAIL: TestBroken", "expected 1, got 2", "PASS TestLate")
}

// The Node format of the 631-file run: the failing case, its assertion
// and the runner's per-file TAP line, then many passing lines.
func TestTailKeepsNodeSpecFailure(t *testing.T) {
	for _, size := range tailWriteSizes {
		var b tail
		writeTailSized(t, &b, size, "✖ integration:conflict\n  AssertionError: missing change\nnot ok - tests/merge.test.ts\n"+strings.Repeat("ok 2 - success\n", 1000))
		checkReport(t, b.report(), "✖ integration:conflict", "missing change", "not ok - tests/merge.test.ts", "ok 2 - success")
	}
}

// The case line, its assertion, a stack longer than the excerpt budget
// and the runner's `not ok - <file>` can arrive in one write. The case
// line, not the later summary, starts the excerpt.
func TestTailKeepsCaseWithLongStackInOneWrite(t *testing.T) {
	stack := strings.Repeat("      at Object.<anonymous> (tests/merge.test.ts:12:34)\n", 45)
	block := "✖ integration:conflict\n  AssertionError: missing change\n" + stack + "not ok - tests/merge.test.ts\n  test file failed\n"
	if len(stack) <= failBudget || len(block) > writePiece {
		t.Fatalf("fixture stack %d bytes, block %d bytes", len(stack), len(block))
	}
	for _, size := range tailWriteSizes {
		var b tail
		writeTailSized(t, &b, size, block+strings.Repeat("ok 2 - success\n", 1000))
		report := b.report()
		checkReport(t, report, "AssertionError: missing change", "not ok - tests/merge.test.ts", "ok 2 - success")
		if !strings.HasPrefix(report, "✖ integration:conflict\n") {
			t.Fatalf("excerpt does not start at the case line, size %d:\n%s", size, report)
		}
	}
}

// The inline case line can fill its excerpt before the assertion, which
// only a later failing-tests block prints. A second excerpt keeps it.
func TestTailKeepsLaterAssertionBlock(t *testing.T) {
	inline := "✖ integration:conflict (1.2ms)\n" + strings.Repeat("ℹ diagnostic output from the failing case\n", 60)
	summary := "✖ failing tests:\n\ntest at tests/merge.test.ts:3:1\n✖ integration:conflict (1.2ms)\n  AssertionError: missing change\nnot ok - tests/merge.test.ts\n"
	for _, size := range tailWriteSizes {
		var b tail
		writeTailSized(t, &b, size, inline+summary+strings.Repeat("ok 2 - success\n", 1000))
		checkReport(t, b.report(), "✖ integration:conflict (1.2ms)", "✖ failing tests:", "AssertionError: missing change", "ok 2 - success")
	}
}

// The case and assertion may sit far before the `not ok - <file>`
// terminator, beyond the diagnostic lookback.
func TestTailKeepsCaseBeyondDiagLookback(t *testing.T) {
	stack := strings.Repeat("      at some/module.ts:12:34\n", 40)
	var b tail
	writeChunks(t, &b, "✖ integration:conflict\n  AssertionError [ERR_ASSERTION]: missing change\n"+stack+"not ok - tests/merge.test.ts\n  test file failed\n", strings.Repeat("✔ passing case (0.4ms)\n", 500))
	checkReport(t, b.report(), "✖ integration:conflict", "AssertionError", "missing change", "not ok - tests/merge.test.ts")
}

// A block longer than one write piece keeps its case name when the
// later `not ok` summary arrives in another write.
func TestTailKeepsCaseWhenSummaryExceedsBudget(t *testing.T) {
	var b tail
	writeChunks(t, &b, "✖ integration:conflict\n  AssertionError [ERR_ASSERTION]: missing change\n", strings.Repeat("      at deep/module.ts:1:2\n", 200))
	writeChunks(t, &b, "not ok - tests/merge.test.ts\n  test file failed\n")
	checkReport(t, b.report(), "✖ integration:conflict", "missing change", "not ok - tests/merge.test.ts")
}

// Later failures never displace the first one.
func TestTailKeepsFirstFailure(t *testing.T) {
	pass := strings.Repeat("--- PASS: TestFine (0.00s)\n", 120)
	var b tail
	writeChunks(t, &b, "--- FAIL: TestFirst (0.00s)\n    a_test.go:1: first assertion\n", pass,
		"--- FAIL: TestSecond (0.00s)\n    b_test.go:2: second assertion\n", pass,
		"--- FAIL: TestThird (0.00s)\n", pass, pass, pass)
	checkReport(t, b.report(), "TestFirst", "first assertion", "TestSecond", "second assertion", "--- PASS: TestFine")
}

// A bare TAP failure is recognized too.
func TestTailKeepsTapFailure(t *testing.T) {
	for _, size := range tailWriteSizes {
		var b tail
		writeTailSized(t, &b, size, "not ok 1 - conflict\n  message: missing change\n"+strings.Repeat("ok 2 - success\n", 1000))
		checkReport(t, b.report(), "not ok 1 - conflict", "missing change", "ok 2 - success")
	}
}

// Go prints the assertion before `--- FAIL: `, in the same or an
// earlier write; the excerpt keeps those preceding complete lines.
func TestTailKeepsPrecedingDiagnostic(t *testing.T) {
	output := "=== RUN   TestConflict\n    foo_test.go:10: missing change\n--- FAIL: TestConflict (0.12s)\n" + strings.Repeat("PASS ok\n", 1400)
	for _, size := range tailWriteSizes {
		var b tail
		writeTailSized(t, &b, size, output)
		checkReport(t, b.report(), "=== RUN   TestConflict", "foo_test.go:10: missing change", "--- FAIL: TestConflict", "PASS ok")
	}
}

// Markers, diagnostics and runes may arrive in arbitrary small writes.
func TestTailHandlesSplitWrites(t *testing.T) {
	output := "--- FAIL: TestSplit (0.00s)\n    x_test.go:3: é 中文 assertion failed\n" + strings.Repeat("PASS ok\n", 1400)
	for _, size := range []int{1, 2, 3, 7, 4096, 5000} {
		var b tail
		writeTailSized(t, &b, size, output)
		checkReport(t, b.report(), "--- FAIL: TestSplit", "中文 assertion failed", "PASS ok")
	}
}

// Seam handling never duplicates or drops bytes between writes.
func TestTailSeamDoesNotDuplicate(t *testing.T) {
	var b tail
	writeChunks(t, &b, "prefix --", "done\n")
	if got := string(b.data); got != "prefix --done\n" {
		t.Fatalf("seam corrupted bytes: %q", got)
	}
	writeChunks(t, &b, strings.Repeat("line --- ok\n", 300), "end --", "x\n")
	if want := "prefix --done\n" + strings.Repeat("line --- ok\n", 300) + "end --x\n"; string(b.data) != want {
		t.Fatalf("data is %d bytes, want %d", len(b.data), len(want))
	}
}

// A failure marker split across writes is still recognized.
func TestTailMarkerSplitAcrossWrites(t *testing.T) {
	for _, parts := range [][]string{
		{"--- FA", "IL: TestSeam\ndetail\n"},
		{"✖ 中", "文 case\nAssertionError: bad\n"},
		{"\xe2\x9c", "\x96 case\nAssertionError: bad\n"},
		{"not o", "k 1 - split\n"},
	} {
		var b tail
		writeChunks(t, &b, parts...)
		if want := strings.Join(parts, ""); b.count != 1 || string(b.found[0].text) != want {
			t.Fatalf("split marker %q: %d excerpts, first %q", parts[0], b.count, b.found[0].text)
		}
	}
}

// Excerpts start and end on rune boundaries, even mid-line.
func TestTailExcerptStaysRuneAligned(t *testing.T) {
	output := strings.Repeat("中", 300) + "\n--- FAIL: TestWide (0.00s)\n    wide_test.go:4: " + strings.Repeat("文", 1000) + "\n" + strings.Repeat("PASS ok\n", 1400)
	for _, size := range tailWriteSizes {
		var b tail
		writeTailSized(t, &b, size, output)
		checkReport(t, b.report(), "--- FAIL: TestWide", "wide_test.go:4: 文", "PASS ok")
	}
}

// A line far longer than every budget, before or after the failure, is
// cut on rune boundaries and never grows the retained buffers.
func TestTailLongLines(t *testing.T) {
	long := strings.Repeat("é", 100_000)
	for _, size := range []int{0, 4096, 32768} {
		var b tail
		writeTailSized(t, &b, size, long+"\n--- FAIL: TestLong (0.00s)\n    long_test.go:5: mismatch\n"+long+"\n")
		checkReport(t, b.report(), "--- FAIL: TestLong", "long_test.go:5: mismatch")
		if b.count != 1 || cap(b.data) > 4*tailBudget || cap(b.found[0].text) > failBudget {
			t.Fatalf("%d excerpts, data cap %d, excerpt cap %d", b.count, cap(b.data), cap(b.found[0].text))
		}
	}
}

// Long writes and repeated markers never grow the retained buffers.
func TestTailStaysBounded(t *testing.T) {
	var b tail
	writeChunks(t, &b, strings.Repeat("x", 10_000_000))
	if len(b.data) > tailBudget || cap(b.data) > 4*tailBudget {
		t.Fatalf("unbounded data: %d (cap %d)", len(b.data), cap(b.data))
	}
	writeChunks(t, &b, "--- FAIL: TestOne\none\n", strings.Repeat("y", 9000), "--- FAIL: TestTwo\ntwo\n", strings.Repeat("--- FAIL: TestMore\n", 2000))
	for _, e := range b.found[:b.count] {
		if len(e.text) > failBudget || cap(e.text) > failBudget {
			t.Fatalf("unbounded excerpt: %d (cap %d)", len(e.text), cap(e.text))
		}
	}
	checkReport(t, b.report(), "TestOne", "TestTwo")
}

// Output without a recognized failure marker keeps the final bytes as before.
func TestTailFallbackWithoutMarker(t *testing.T) {
	var b tail
	trailer := strings.Repeat("n", tailBudget) + "lost\n"
	writeChunks(t, &b, "--- PASS: nothing here\n", trailer)
	if report := b.report(); b.count != 0 || report != trailer[len(trailer)-tailBudget:] {
		t.Fatalf("fallback changed: %d bytes, %d excerpts", len(report), b.count)
	}
}

// End to end through the gate with the repository's real bounded Node
// runner: a failing file whose assertion carries a stack longer than the
// excerpt budget, then more passing output than the private budget
// holds. Every file is mapped in COMPILED_LAUNCH_TESTS, so no child
// loads tsx or any package from node_modules; the runner's two preload
// helpers are copied beside it. Without those helpers the fixture runs
// each file with plain `node --test` and the TAP reporter, which needs
// no dependencies either. It is skipped only when Node is absent.
func TestFailedCaseSurvivesLatePassingOutput(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node is not installed:", err)
	}
	_, thisFile, _, _ := runtime.Caller(0)
	helpers := filepath.Join(filepath.Dir(thisFile), "..", "..", "..", "tests", "helpers")
	runner := map[string][]byte{}
	for _, name := range []string{"bounded-tests.mjs", "closed-stdin.cjs", "file-host-accounts.cjs"} {
		data, err := os.ReadFile(filepath.Join(helpers, name))
		if err != nil {
			t.Logf("bounded runner unavailable, using plain node --test: %v", err)
			runner = nil
			break
		}
		runner[name] = data
	}
	files := []string{"fail.test.mjs"}
	for i := 0; i < 12; i++ {
		files = append(files, fmt.Sprintf("pass%02d.test.mjs", i))
	}
	command := "sh node-each " + strings.Join(files, " ")
	if runner != nil {
		command = "node tests/helpers/bounded-tests.mjs --file-timeout=60000 --test-concurrency=1 " + strings.Join(files, " ")
	}
	base := fixture(t, `[{"check":"late","command":"`+command+`"}]`)
	if err := os.MkdirAll(filepath.Join("tests", "helpers"), 0700); err != nil {
		t.Fatal(err)
	}
	for name, data := range runner {
		write(t, filepath.Join("tests", "helpers", name), string(data))
	}
	write(t, "node-each", `status=0
for file; do node --test --test-reporter=tap "$file" || status=1; done
exit $status`)
	write(t, "fail.test.mjs", `import { test } from 'node:test';
import assert from 'node:assert/strict';
test('integration:conflict', () => {
  const error = new assert.AssertionError({ message: 'missing change', actual: 1, expected: 2, operator: 'strictEqual' });
  const frames = [];
  for (let i = 0; i < 60; i++) frames.push('    at frame' + i + ' (file:///fixture/deep/module.mjs:' + i + ':2)');
  error.stack = 'AssertionError [ERR_ASSERTION]: missing change\n' + frames.join('\n');
  throw error;
});
`)
	for _, name := range files[1:] {
		write(t, name, "import { test } from 'node:test';\nfor (let i = 0; i < 40; i++) test(`passing case ${i}`, () => {});\n")
	}
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	resolved, err := filepath.EvalSymlinks(wd)
	if err != nil {
		t.Fatal(err)
	}
	// Every file maps to itself, the failing file included, so the runner
	// never resolves tsx for any child.
	compiled := map[string]string{}
	for _, dir := range []string{wd, resolved} {
		for _, name := range files {
			compiled[filepath.Join(dir, name)] = name
		}
	}
	env, err := json.Marshal(compiled)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("COMPILED_LAUNCH_TESTS", string(env))
	revision := commit(t)
	var log bytes.Buffer
	err = run(base, revision, "", &log)
	var f *failed
	if !errors.As(err, &f) || !strings.Contains(err.Error(), "FAIL late") {
		t.Fatalf("expected the defect verdict FAIL late, got %v:\n%s", err, log.String())
	}
	report := log.String()
	split := strings.LastIndex(report, "\n…\n")
	if split < 0 {
		t.Fatalf("no failure excerpt:\n%s", report)
	}
	// The final context alone, the old report, no longer names the case.
	for _, want := range []string{"integration:conflict", "missing change"} {
		if !strings.Contains(report[:split], want) || strings.Contains(report[split:], want) {
			t.Fatalf("excerpt should carry %q that the final context lost:\n%s", want, report)
		}
	}
	if !strings.Contains(report[split:], "passing case 39") || strings.Contains(report, "preMerge passed=") || !utf8.ValidString(report) {
		t.Fatalf("final context or verdict wrong:\n%s", report)
	}
}
