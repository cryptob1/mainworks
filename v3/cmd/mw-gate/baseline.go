// Optional diagnostic after an explicit check failure. No result from this
// comparison can turn the check into a pass or a skipped suite.
package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

var baselineTimeout = 15 * time.Minute

// The ordinary private report keeps its excerpts. Never classify from that
// truncated report: lost lines might include a timeout or another failure.
type baselineOutput struct {
	data bytes.Buffer
	over bool
}

func (b *baselineOutput) Write(p []byte) (int, error) {
	if b.over || b.data.Len()+len(p) > 8<<20 {
		b.over = true
		return len(p), nil
	}
	return b.data.Write(p)
}

var (
	ambiguous   = regexp.MustCompile(`(?i)\btimed?[ _-]?out\b|deadline exceeded|ETIMEDOUT|#\s*(?:skip|todo)\b`)
	noReason    = regexp.MustCompile(`(?i)^(?:[\d.: ()-]+(?:ms|s)?\)?|(?:test )?(?:file )?(?:failure|failed|error))$`)
	tapResult   = regexp.MustCompile(`^(not ok|ok) (?:[0-9]+ )?(?:- )?([^\s]+)(?: (.*))?$`)
	duration    = regexp.MustCompile(` \([0-9.]+ms\)$`)
	nodeError   = regexp.MustCompile(`(?m)^  (?:[A-Za-z]*Error)(?: \[[A-Z_]+\])?: [^\n]+`)
	passedCount = regexp.MustCompile(`(?m)^ℹ pass [1-9][0-9]*$`)
)

// Compare complete file-specific evidence. Keep assertion values, paths and
// hashes intact. A repeated result could be a retry and stays ambiguous.
type caseEvidence struct {
	failed, passed bool
	digest         [32]byte
}

func (e caseEvidence) comparable() bool { return e.failed && e.digest != [32]byte{} }

// Passing test titles and paths can mention timeouts. The bounded Node
// runner prints each actual timeout in the corresponding failure block.
const endMarker = "mainworks: test file ended: "

func ambiguousOutput(output *baselineOutput) bool {
	return !bytes.Contains(output.data.Bytes(), []byte(endMarker)) && ambiguous.Match(output.data.Bytes())
}

func parseCases(output *baselineOutput, selected []string, root string) map[string]caseEvidence {
	cases := map[string]caseEvidence{}
	if output == nil || output.over || !utf8.Valid(output.data.Bytes()) || ambiguousOutput(output) {
		return cases
	}
	known := map[string]bool{}
	for _, file := range selected {
		known[file] = true
	}
	record := func(file string, e caseEvidence) {
		if !known[file] {
			return
		}
		if prev, dup := cases[file]; dup {
			e = caseEvidence{failed: prev.failed || e.failed}
		}
		cases[file] = e
	}
	text := strings.ReplaceAll(output.data.String(), "\r\n", "\n")
	if !strings.Contains(text, endMarker) {
		// A supported line-oriented runner emits one complete result per
		// selected file. A bare failure header carries no failure evidence.
		var last string
		for _, line := range strings.Split(text, "\n") {
			m := tapResult.FindStringSubmatch(line)
			if m == nil {
				if last != "" && strings.TrimSpace(line) != "" {
					// A multiline report is outside the single-line contract.
					if known[last] {
						cases[last] = caseEvidence{failed: cases[last].failed}
					}
				}
				continue
			}
			reason := strings.TrimSpace(m[3])
			e := caseEvidence{failed: m[1] == "not ok", passed: m[1] == "ok" && reason == ""}
			if e.failed && reason != "" && !noReason.MatchString(reason) && reason != m[2] {
				e.digest = sha256.Sum256([]byte(reason))
			}
			record(m[2], e)
			last = m[2]
		}
		return cases
	}
	// Mainworks' bounded Node runner emits each child's complete spec
	// output immediately before the end marker, followed on failure by a
	// generic "not ok - file". That marker alone is never evidence.
	for {
		block, rest, ok := strings.Cut(text, endMarker)
		if !ok {
			break
		}
		file, after, complete := strings.Cut(rest, "\n")
		if !complete {
			break
		}
		text = after
		if !known[file] {
			continue
		}
		e := caseEvidence{}
		marker := "not ok - " + file + "\n"
		if strings.HasPrefix(after, marker) {
			e.failed = true
			_, detail, found := strings.Cut(block, "\n✖ failing tests:\n\n")
			completeFailure := strings.HasPrefix(after, marker+"  test at "+file+":1:1\n  test file failed\n")
			if found && completeFailure && !ambiguous.MatchString(detail) && strings.HasPrefix(detail, "test at "+file+":") && nodeError.MatchString(detail) {
				lines := strings.Split(detail, "\n")
				for i, line := range lines {
					if strings.HasPrefix(line, "✖ ") {
						lines[i] = duration.ReplaceAllString(line, "")
					}
					if strings.HasPrefix(line, "      at ") {
						lines[i] = strings.ReplaceAll(lines[i], root+"/", "<checkout>/")
					}
				}
				e.digest = sha256.Sum256([]byte(strings.Join(lines, "\n")))
			}
		} else if passedCount.MatchString(block) && strings.Contains(block, "\nℹ fail 0\nℹ cancelled 0\nℹ skipped 0\nℹ todo 0\n") && !strings.Contains(block, "✖") {
			e.passed = true
		}
		record(file, e)
	}
	return cases
}

func baseCheckout(ctx context.Context, cwd, tree, base string) error {
	// The sandbox mounts the candidate read-only. Register no worktree or
	// refs in it. Share only Git objects, and use the same installed packages.
	for _, args := range [][]string{
		{"clone", "--quiet", "--shared", "--no-checkout", cwd, tree},
		{"-C", tree, "checkout", "--quiet", "--detach", base},
	} {
		if err := exec.CommandContext(ctx, "git", args...).Run(); err != nil {
			return err
		}
	}
	deps := filepath.Join(cwd, "node_modules")
	if _, err := os.Stat(deps); err == nil {
		return os.Symlink(deps, filepath.Join(tree, "node_modules"))
	} else if !os.IsNotExist(err) {
		return err
	}
	return nil
}

func runBase(ctx context.Context, tree, base string, c check, files []string) (map[string]caseEvidence, string) {
	cmd, err := command(ctx, c.Command, files)
	if err != nil {
		return nil, "unsupported base command"
	}
	cmd.Dir = tree
	cmd.Env = append(cmd.Environ(), "MW_REVISION="+base)
	out := &baselineOutput{}
	cmd.Stdout, cmd.Stderr = out, out
	startProcessGroup(cmd)
	cmd.Cancel = func() error { killProcessGroup(cmd); return nil }
	cmd.WaitDelay = time.Second
	err = cmd.Run()
	switch {
	case ctx.Err() != nil:
		return nil, "the baseline run did not finish within its time limit"
	case cmd.ProcessState == nil:
		return nil, "the base check could not start"
	case err != nil && cmd.ProcessState.ExitCode() != 1:
		return nil, fmt.Sprintf("the base run exited %d without comparable results", cmd.ProcessState.ExitCode())
	case out.over:
		return nil, "the base report exceeded its size limit"
	case ambiguousOutput(out):
		return nil, "base evidence names a timeout or skipped case"
	}
	if exec.CommandContext(ctx, "git", "-C", tree, "diff", "--quiet", "--no-ext-diff", base, "--").Run() != nil {
		return nil, "base checkout changed"
	}
	parsed := parseCases(out, files, tree)
	hasFailure := false
	for _, e := range parsed {
		hasFailure = hasFailure || e.failed
	}
	if hasFailure != (err != nil) {
		return nil, "the exit code and case results disagree"
	}
	return parsed, ""
}

// Only the operator can pin a runner and its installed dependencies. Keep
// one complete run in this gate process, never in a candidate-writable
// file. A one-shot sandbox deliberately shares nothing with the next job.
// Overlap lanes run concurrently, so access is guarded by a mutex.
var lastBaseline struct {
	sync.Mutex
	key   [32]byte
	cases map[string]caseEvidence
}

func baselineCompare(ctx context.Context, cwd, base, revision string, c check, failed []string) (map[string]caseEvidence, string) {
	if len(failed) == 0 {
		return nil, "no comparable failure evidence"
	}
	if cwd == "" {
		var err error
		if cwd, err = os.Getwd(); err != nil || clean("", revision) != nil {
			return nil, "candidate checkout changed"
		}
	} else if clean(cwd, revision) != nil {
		return nil, "candidate checkout changed"
	}
	pin := os.Getenv("MW_BASELINE_RUNNER")
	inputs := []string{cwd, base, c.Check, c.Command, pin}
	for _, env := range os.Environ() {
		if !strings.HasPrefix(env, "MW_REVISION=") {
			inputs = append(inputs, env)
		}
	}
	inputs = append(inputs, "", strings.Join(failed, "\x00"))
	key := sha256.Sum256([]byte(strings.Join(inputs, "\x00")))
	lastBaseline.Lock()
	hit := lastBaseline.key == key
	cached := lastBaseline.cases
	lastBaseline.Unlock()
	if pin != "" && hit {
		return cached, ""
	}
	// The baseline inherits the gate's cancellation: cancelling the gate
	// stops an active baseline run and releases the overlap workspace.
	ctx, cancel := context.WithTimeout(ctx, baselineTimeout)
	defer cancel()
	home, err := os.MkdirTemp("", "mw-baseline-")
	if err != nil {
		return nil, "cannot prepare a disposable checkout"
	}
	defer os.RemoveAll(home)
	tree := filepath.Join(home, "base")
	if baseCheckout(ctx, cwd, tree, base) != nil {
		return nil, "cannot check out the recorded base with installed dependencies"
	}
	// Selection was already validated against the trusted policy. Only
	// rerun failures that actually exist in this exact checkout.
	var files []string
	for _, file := range failed {
		if info, err := os.Lstat(filepath.Join(tree, file)); err == nil && info.Mode().IsRegular() {
			files = append(files, file)
		}
	}
	if len(files) == 0 {
		return nil, "the base has none of the failed files"
	}
	cases, why := runBase(ctx, tree, base, c, files)
	if pin != "" && why == "" && len(cases) == len(failed) {
		for _, e := range cases {
			if !e.passed && !e.comparable() {
				return cases, why
			}
		}
		lastBaseline.Lock()
		lastBaseline.key, lastBaseline.cases = key, cases
		lastBaseline.Unlock()
	}
	return cases, why
}

// baselineReport labels a lane's private failure evidence. dir is the lane's
// own workspace so stack paths normalize against the lane, not the gate's
// working directory.
func baselineReport(ctx context.Context, dir, base, revision string, c check, selected []string, output *baselineOutput, log io.Writer) {
	cwd := dir
	if cwd == "" {
		cwd, _ = os.Getwd()
	}
	cases := parseCases(output, selected, cwd)
	var failed []string
	for _, file := range selected {
		if cases[file].comparable() {
			failed = append(failed, file)
		}
	}
	baseCases, why := baselineCompare(ctx, cwd, base, revision, c, failed)
	switch {
	case output == nil:
		why = "no test selection, no baseline run"
	case output.over:
		why = "the candidate report exceeded its size limit"
	case ambiguousOutput(output):
		why = "candidate evidence names a timeout or skipped case"
	}
	// Only the private assignment feedback receives labels. Never repeat the
	// baseline's raw assertions, command errors or any unselected case name.
	counts := map[string]int{}
	for _, name := range selected {
		e := cases[name]
		if !e.failed {
			continue
		}
		atBase := baseCases[name]
		verdict := "unknown"
		switch {
		case e.comparable() && atBase.comparable() && e.digest == atBase.digest:
			verdict = "pre-existing"
		case e.comparable() && atBase.passed:
			verdict = "new"
		}
		counts[verdict]++
		fmt.Fprintf(log, "BASELINE base=%.12s check=%s case=%s verdict=%s\n", base, c.Check, name, verdict)
	}
	if len(counts) == 0 {
		fmt.Fprintf(log, "BASELINE base=%.12s check=%s verdict=unknown: %s\n", base, c.Check, why)
		return
	}
	fmt.Fprintf(log, "BASELINE base=%.12s check=%s summary pre-existing=%d new=%d unknown=%d %s\n", base, c.Check, counts["pre-existing"], counts["new"], counts["unknown"], why)
	fmt.Fprintln(log, "Repair new failures in the candidate. Track pre-existing failures on main. Investigate unknown cases before assigning a cause.")
}
