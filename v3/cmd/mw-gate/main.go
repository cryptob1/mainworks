// mw-gate runs Mainworks V2's local preMerge checks in a trusted V3
// TestRunner checkout. It never takes the command list from the proposal.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mainworks.local/v3/internal/job"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"
)

type selection struct {
	Command, Pattern, Durations string
}
type check struct {
	Check, Command, Source, Reason string
	Paths                          []string
	Selection                      *selection
}

// nestedWorker is the trusted base policy's declaration of which checks and
// suites need the operator-provisioned nested-worker host. It is read from
// mainworks.json on MW_BASE, never from the candidate, so candidate code can
// never opt into expanded permissions or a different test host.
type nestedWorker struct {
	Suites []string
	Checks []string
}

// GY-6042: when the actually resolved selection — the selector's whole
// answer, including the full-suite fallback — contains a suite or check the
// trusted base policy names, the gate asks for the nested-worker host with
// exit 79 before any check runs. Exit 79 is never a defect and never a
// retry; only the operator's wrapper (MW_GATE_NESTED) answers it in place.
const nestedNeeded = 79

type needsNested struct{ reason string }

func (n *needsNested) Error() string { return n.reason }

func main() {
	if len(os.Args) > 1 && os.Args[1] == "split" {
		splitMain()
	}
	// Cancelling the gate ends every check and selector process tree it started.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := runSuitesContext(ctx, os.Getenv("MW_BASE"), os.Getenv("MW_REVISION"), os.Getenv("MW_PROOFS"),
		os.Getenv("MW_REQUIRED_SUITES"), os.Getenv("MW_SUITE_RESULTS"), os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		var failure *failed
		if errors.As(err, &failure) {
			os.Exit(1)
		}
		var nested *needsNested
		if errors.As(err, &nested) {
			os.Exit(nestedNeeded)
		}
		os.Exit(75)
	}
}

// Only a check command's explicit exit 1 is a verdict. A missing tool,
// selector failure or unsupported policy cannot attest to the candidate.
type failed struct{ error }

func git(args ...string) (string, error) {
	return gitIn("", args...)
}

// gitIn runs git in dir so a lane can inspect its own workspace.
func gitIn(dir string, args ...string) (string, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	data, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("git %s: %w", args[0], err)
	}
	return string(data), nil
}

// gitContext is gitIn under a deadline or cancellation, for workspace setup
// that must stop when the operator cancels the gate.
func gitContext(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	data, err := cmd.CombinedOutput()
	if err != nil {
		return string(data), fmt.Errorf("git %s: %w", args[0], err)
	}
	return string(data), nil
}

func clean(dir, revision string) error {
	head, err := gitIn(dir, "rev-parse", "--verify", "HEAD")
	if err != nil || strings.TrimSpace(head) != revision {
		return errors.New("HEAD differs from MW_REVISION")
	}
	_, err = gitIn(dir, "diff", "--quiet", "--no-ext-diff", revision, "--")
	if err != nil {
		return errors.New("tracked files differ from MW_REVISION")
	}
	return nil
}

// Restrict this adapter to direct argv commands. Quoting, service setup
// and other runners need explicit support, never a silent shell fallback.
var plain = regexp.MustCompile(`^[a-zA-Z0-9_./:=,@+ -]+$`)

// command builds a direct argv command bound to ctx, so cancelling the
// gate kills the process and its whole process group through job.Run.
func command(ctx context.Context, text string, args []string) (*exec.Cmd, error) {
	argv := strings.Fields(text)
	if len(argv) == 0 || !plain.MatchString(text) {
		return nil, fmt.Errorf("expected a direct command, got %q", text)
	}
	return exec.CommandContext(ctx, argv[0], append(argv[1:], args...)...), nil
}

// runGroup starts cmd in its own process group through the shared job
// primitive: Pdeathsig ends children if the gate itself dies, WaitDelay
// bounds inherited-pipe holds, and cancellation kills the whole tree.
func runGroup(cmd *exec.Cmd) error { return job.Run(cmd) }

func plan(ctx context.Context, base, proofs string, required, paths []string, log io.Writer) ([]check, *nestedWorker, []string, error) {
	policy, err := git("show", base+":mainworks.json")
	if err != nil {
		return nil, nil, nil, errors.New("cannot read mainworks.json on MW_BASE")
	}
	var config struct {
		Delivery struct {
			MergeGate struct {
				PreMerge     json.RawMessage
				NestedWorker *nestedWorker
			}
		}
	}
	if err = json.Unmarshal([]byte(policy), &config); err != nil {
		return nil, nil, nil, err
	}
	var declared []check
	decoder := json.NewDecoder(bytes.NewReader(config.Delivery.MergeGate.PreMerge))
	decoder.DisallowUnknownFields()
	if err = decoder.Decode(&declared); err != nil {
		return nil, nil, nil, fmt.Errorf("unsupported preMerge contract: %w", err)
	}
	nested := config.Delivery.MergeGate.NestedWorker
	if nested != nil {
		seenCheck := map[string]bool{}
		for _, c := range declared {
			seenCheck[c.Check] = true
		}
		for _, name := range nested.Checks {
			if !seenCheck[name] {
				return nil, nil, nil, fmt.Errorf("nested-worker policy names undeclared check %q", name)
			}
		}
		for _, pattern := range nested.Suites {
			if _, err = regexp.Compile(pattern); err != nil {
				return nil, nil, nil, fmt.Errorf("nested-worker policy has an invalid suite pattern: %w", err)
			}
		}
	}
	var names []string
	if proofs != "" {
		if err = json.Unmarshal([]byte(proofs), &names); err != nil {
			return nil, nil, nil, fmt.Errorf("MW_PROOFS: %w", err)
		}
	}
	forced := map[string]bool{}
	for _, name := range names {
		if key, ok := strings.CutPrefix(name, "check:"); ok {
			forced[key] = true
		}
	}
	// Suite IDs the operator declared for a journey are check names.
	for _, name := range required {
		forced[name] = true
	}
	seen := map[string]bool{}
	var selected []check
	for _, c := range declared {
		if strings.TrimSpace(c.Check) == "" || seen[c.Check] {
			return nil, nil, nil, fmt.Errorf("empty or duplicate check %q", c.Check)
		}
		seen[c.Check] = true
		if _, err := command(ctx, c.Command, nil); err != nil {
			return nil, nil, nil, fmt.Errorf("check %s: %w", c.Check, err)
		}
		needed := c.Paths == nil || forced[c.Check]
		for _, prefix := range c.Paths {
			for _, path := range paths {
				if prefix == path || strings.HasSuffix(prefix, "/") && strings.HasPrefix(path, prefix) {
					needed = true
				}
			}
		}
		if needed {
			selected = append(selected, c)
		} else {
			fmt.Fprintf(log, "SKIP %s (no matching path)\n", c.Check)
		}
	}
	for name := range forced {
		if !seen[name] {
			return nil, nil, nil, fmt.Errorf("required check %q is undeclared", name)
		}
	}
	if len(selected) == 0 {
		return nil, nil, nil, errors.New("no applicable preMerge checks")
	}
	return selected, nested, namesOf(declared), nil
}

// selectorManifests are dependency declarations every Node selector loads.
var selectorManifests = map[string]bool{
	"package.json": true, "package-lock.json": true, "npm-shrinkwrap.json": true,
	".npmrc": true, "tsconfig.json": true,
}

// selectorChange names the first changed path that belongs to the selection
// logic: a file the trusted base command names, anything in a named file's
// directory, or a dependency manifest. The command comes from the base
// policy, so the candidate cannot narrow this list.
func selectorChange(s selection, paths []string) string {
	for _, path := range paths {
		if selectorManifests[path] {
			return fmt.Sprintf("selector dependency %q changed", path)
		}
		for _, token := range strings.Fields(s.Command) {
			token = strings.TrimPrefix(token, "./")
			dir := ""
			if i := strings.LastIndex(token, "/"); i > 0 {
				dir = token[:i+1]
			}
			if path == token || dir != "" && strings.HasPrefix(path, dir) {
				return fmt.Sprintf("selector input %q changed", path)
			}
		}
	}
	return ""
}

// maxSelection bounds the selector's answer; larger output is refused.
const maxSelection = 1 << 20

// capped keeps at most maxSelection bytes and records any overflow.
type capped struct {
	data []byte
	over bool
}

func (c *capped) Write(p []byte) (int, error) {
	if c.over || len(c.data)+len(p) > maxSelection {
		c.over = true
		return len(p), nil
	}
	c.data = append(c.data, p...)
	return len(p), nil
}

// namesOf lists the declared check names in policy order.
func namesOf(declared []check) []string {
	names := make([]string, len(declared))
	for i, c := range declared {
		names[i] = c.Check
	}
	return names
}

// selectTests runs the declared selector under ctx: a blocking selector is
// killed with its process tree on cancellation and a cancelled context
// never starts one. It runs in the gate's own disposable checkout, before
// any lane begins.
func selectTests(ctx context.Context, s selection, base, revision string, paths []string) ([]string, error) {
	pattern, err := regexp.Compile(s.Pattern)
	if err != nil || s.Pattern == "" {
		return nil, errors.New("invalid selection pattern")
	}
	cmd, err := command(ctx, s.Command, paths)
	if err != nil {
		return nil, err
	}
	tree, err := git("ls-tree", "-r", "--name-only", "-z", revision)
	if err != nil {
		return nil, err
	}
	tracked := map[string]bool{}
	var all []string
	for _, file := range strings.Split(tree, "\x00") {
		if file != "" && !strings.HasPrefix(file, "-") && pattern.MatchString(file) {
			all = append(all, file)
			tracked[file] = true
		}
	}
	if len(all) == 0 {
		return nil, errors.New("no committed tests match selection pattern")
	}
	// Selection logic and its dependencies are code. When the candidate
	// changes them, its answer cannot attest to its own coverage, so the
	// gate runs every eligible committed test without consulting it.
	if selectorChange(s, paths) != "" {
		return all, nil
	}
	cmd.Env = append(os.Environ(), "MAINWORKS_SELECTION_BASE="+base)
	output, stderr := &capped{}, &tail{}
	cmd.Stdout, cmd.Stderr = output, stderr
	if err = runGroup(cmd); err != nil {
		return nil, fmt.Errorf("selector failed: %w: %.2048s", err, stderr.data)
	}
	if output.over {
		return nil, fmt.Errorf("selector output exceeds %d bytes", maxSelection)
	}
	lines := strings.Split(strings.TrimSuffix(string(output.data), "\n"), "\n")
	mode, _, ok := strings.Cut(lines[0], ": ")
	if !ok || mode != "affected" && mode != "full" {
		return nil, errors.New("expected affected or full selection")
	}
	for _, file := range lines[1:] {
		if !tracked[file] {
			return nil, fmt.Errorf("invalid or repeated selected test %q", file)
		}
		delete(tracked, file)
	}
	// The V2 selector can return zero files for docs. Pay for a full run
	// instead of treating an unexecuted check as a pass in this pilot.
	if mode == "full" || len(lines) == 1 {
		return all, nil
	}
	// Newly tracked eligible tests always run beside the selector's
	// answer, so an old selector cannot leave a new test out.
	added, err := git("diff", "--no-renames", "--name-only", "--diff-filter=A", "-z", base, revision, "--")
	if err != nil {
		return nil, err
	}
	selected := lines[1:]
	for _, file := range strings.Split(added, "\x00") {
		if tracked[file] {
			selected = append(selected, file)
			delete(tracked, file)
		}
	}
	return selected, nil
}

func run(base, revision, proofs string, log io.Writer) error {
	return runSuitesContext(context.Background(), base, revision, proofs, "", "", log)
}

// runSuites runs the gate without cancellation, for tests and direct calls.
func runSuites(base, revision, proofs, suites, results string, log io.Writer) error {
	return runSuitesContext(context.Background(), base, revision, proofs, suites, results, log)
}

// laneEntry keeps a selected check with its declared position and resolved
// selection so the combined receipt stays in policy order across lanes.
type laneEntry struct {
	index int
	check
	files []string
}

// laneResult is a receipt entry with its declared position.
type laneResult struct {
	index  int
	result suiteResult
}

// nestedReason reports why the resolved gate needs the nested-worker host:
// the first check or actually selected suite the trusted base policy names.
// An empty answer means every profile fits. Only the base policy decides;
// candidate content can never trigger or suppress the request.
func nestedReason(checks []check, files [][]string, nested *nestedWorker) string {
	if nested == nil {
		return ""
	}
	named := map[string]bool{}
	for _, name := range nested.Checks {
		named[name] = true
	}
	patterns := make([]*regexp.Regexp, 0, len(nested.Suites))
	for _, pattern := range nested.Suites {
		patterns = append(patterns, regexp.MustCompile(pattern))
	}
	for i, c := range checks {
		if named[c.Check] {
			return fmt.Sprintf("check %s starts nested workers (named by the trusted base policy)", c.Check)
		}
		for _, file := range files[i] {
			for _, pattern := range patterns {
				if pattern.MatchString(file) {
					return fmt.Sprintf("%s starts nested workers (named by the trusted base policy)", file)
				}
			}
		}
	}
	return ""
}

// coreTestCommand is the exact Node core named-file test command declared by
// the trusted base policy. Only this command is ever reordered.
const coreTestCommand = "node --import tsx tests/helpers/run-tests.ts"

// failFastOrder stably moves already-selected tests that the trusted Git diff
// added or modified ahead of the other selected tests, so a failing changed
// test is reached early under MAINWORKS_GATE_FAIL_FAST=1. It only reorders:
// the argv multiset, the selection, receipts and every other command, a
// command with its own arguments and off mode are unchanged. It returns the
// number of changed tests moved first, or zero when the order is unchanged.
func failFastOrder(c check, selected, paths []string) ([]string, int) {
	if os.Getenv("MAINWORKS_GATE_FAIL_FAST") != "1" || c.Selection == nil || c.Command != coreTestCommand {
		return selected, 0
	}
	changed := make(map[string]bool, len(paths))
	for _, path := range paths {
		changed[path] = true
	}
	first := make([]string, 0, len(selected))
	var rest []string
	for _, file := range selected {
		if changed[file] {
			first = append(first, file)
		} else {
			rest = append(rest, file)
		}
	}
	ordered := append(first, rest...)
	if slices.Equal(ordered, selected) {
		return selected, 0
	}
	return ordered, len(first)
}

// suiteResult is one entry of the MW_SUITE_RESULTS receipt. Cases counts the
// selected test files of a selection check and one for a plain command.
type suiteResult struct {
	ID     string `json:"id"`
	Status string `json:"status"`
	Cases  int    `json:"cases"`
}

func runSuitesContext(ctx context.Context, base, revision, proofs, suites, results string, log io.Writer) error {
	sha := regexp.MustCompile(`^[a-f0-9]{40}([a-f0-9]{24})?$`)
	if !sha.MatchString(base) || !sha.MatchString(revision) {
		return errors.New("MW_BASE and MW_REVISION must be full commit IDs")
	}
	var required []string
	if (suites != "" && json.Unmarshal([]byte(suites), &required) != nil) || (suites == "") != (results == "") {
		return errors.New("MW_REQUIRED_SUITES must be a JSON array of suite IDs given with MW_SUITE_RESULTS")
	}
	split, err := parseSplit(os.Getenv("MW_GATE_SPLIT"))
	if err != nil {
		return err
	}
	if split != nil && results != "" {
		return errors.New("MW_GATE_SPLIT cannot write MW_SUITE_RESULTS")
	}
	if err := clean("", revision); err != nil {
		return err
	}
	if _, err := git("merge-base", "--is-ancestor", base, revision); err != nil {
		return errors.New("MW_REVISION must include MW_BASE")
	}
	diff, err := git("diff", "--no-renames", "--name-only", "-z", base, revision, "--")
	if err != nil {
		return err
	}
	var paths []string
	if diff != "" {
		paths = strings.Split(strings.TrimSuffix(diff, "\x00"), "\x00")
	}
	fmt.Fprintf(log, "preMerge base=%s candidate=%s changed=%d\n", base, revision, len(paths))
	checks, nested, declared, err := plan(ctx, base, proofs, required, paths, log)
	if err != nil {
		return err
	}
	// Resolve every selection first: the whole gate routes together when the
	// trusted base policy names anything in the actual resolved plan, so no
	// check may start before the answer is known for the full selection —
	// including the selector's full-suite fallback.
	files := make([][]string, len(checks))
	for i, c := range checks {
		if c.Selection == nil {
			continue
		}
		if reason := selectorChange(*c.Selection, paths); reason != "" {
			fmt.Fprintf(log, "SELECT %s · trusted full selection: %s\n", c.Check, reason)
		}
		if files[i], err = selectTests(ctx, *c.Selection, base, revision, paths); err != nil {
			return fmt.Errorf("%s: %w", c.Check, err)
		}
		if err = clean("", revision); err != nil {
			return err
		}
	}
	if reason := nestedReason(checks, files, nested); reason != "" && os.Getenv("MW_GATE_NESTED") != "1" {
		fmt.Fprintf(os.Stderr, "Nested-worker test host required: %s\n", reason)
		return &needsNested{reason}
	}
	receipt := ""
	if split != nil {
		if checks, files, receipt, err = splitApply(split, base, revision, checks, files); err != nil {
			return err
		}
	}
	primary := make([]laneEntry, 0, len(checks))
	for i, c := range checks {
		selected := files[i]
		if ordered, moved := failFastOrder(c, selected, paths); moved > 0 {
			fmt.Fprintf(log, "ORDER %s · fail-fast: %d changed selected tests first\n", c.Check, moved)
			selected = ordered
		}
		primary = append(primary, laneEntry{i, c, selected})
	}
	primary, second, err := partition(primary, declared, log)
	if err != nil {
		return err
	}
	if len(second) == 0 {
		executed, err := runChecks(ctx, base, "", "", primary, revision, log)
		if err != nil {
			return err
		}
		return finish(results, revision, receipt, executed, log)
	}
	return runOverlap(ctx, base, receipt, primary, second, revision, results, log)
}

// partition splits the opt-in overlap lane from MW_GATE_OVERLAP. Without
// the variable everything stays in the primary lane and runs serially.
// A name declared on the base but not applicable to this candidate is
// dropped with a log line instead of failing the candidate: the wrapper
// sets the overlap once per installation, so a path-gated check that a
// docs-only candidate skips must fall back to serial, not to a retry.
// A name never declared on the base stays a hard refusal, because it
// cannot be anything but a misconfiguration. Overlapping is a
// misconfiguration only when it names EVERY declared check — a candidate
// whose applicable checks all happen to sit in the overlap set still falls
// back to serial.
func partition(primary []laneEntry, declared []string, log io.Writer) ([]laneEntry, []laneEntry, error) {
	overlap := os.Getenv("MW_GATE_OVERLAP")
	if overlap == "" {
		return primary, nil, nil
	}
	names := map[string]bool{}
	for _, name := range strings.Split(overlap, ",") {
		if name = strings.TrimSpace(name); name != "" {
			names[name] = true
		}
	}
	if len(names) == 0 {
		return nil, nil, errors.New("MW_GATE_OVERLAP must name declared checks")
	}
	declaredSet := map[string]bool{}
	for _, name := range declared {
		declaredSet[name] = true
	}
	for name := range names {
		if !declaredSet[name] {
			return nil, nil, fmt.Errorf("MW_GATE_OVERLAP names undeclared check %q", name)
		}
	}
	all := len(names) == len(declaredSet)
	var second []laneEntry
	kept := make([]laneEntry, 0, len(primary))
	for _, le := range primary {
		if names[le.Check] {
			second = append(second, le)
		} else {
			kept = append(kept, le)
		}
	}
	if len(second) == 0 {
		for _, name := range strings.Split(overlap, ",") {
			if name = strings.TrimSpace(name); name != "" {
				fmt.Fprintf(log, "overlap: check %q is not applicable to this candidate; running serially\n", name)
			}
		}
		return primary, nil, nil
	}
	if all && len(second) == len(primary) {
		// Overlapping every DECLARED check is a misconfiguration; the
		// variable cannot leave the primary lane empty.
		return nil, nil, errors.New("MW_GATE_OVERLAP must leave at least one check in the primary lane")
	}
	if len(second) == len(primary) {
		// Every applicable check is in the overlap set, but the base
		// declares more: this candidate simply has only overlapped checks.
		// Run serially instead of refusing — the overlap covers a proper
		// subset of the declared policy, so nothing is misconfigured.
		fmt.Fprintln(log, "overlap: every applicable check is in the overlap lane; running serially")
		return primary, nil, nil
	}
	return kept, second, nil
}

// runChecks runs one lane's checks in order inside the workspace at dir,
// using the selections resolved up front. An empty label keeps the serial
// report format. A cancelled context stops the lane before starting any
// further command.
func runChecks(ctx context.Context, base, dir, label string, lane []laneEntry, revision string, log io.Writer) ([]laneResult, error) {
	here := ""
	if label != "" {
		here = " [" + label + "]"
	}
	var executed []laneResult
	for _, le := range lane {
		if err := ctx.Err(); err != nil {
			return nil, fmt.Errorf("%s%s: work cancelled: %w", le.Check, here, err)
		}
		c, selected := le.check, le.files
		cmd, err := command(ctx, c.Command, selected)
		if err != nil {
			return nil, err
		}
		fmt.Fprintf(log, "RUN %s%s · %s", c.Check, here, c.Command)
		if selected != nil {
			fmt.Fprintf(log, " · selected=%d", len(selected))
			for _, file := range selected[:min(len(selected), 12)] {
				fmt.Fprintf(log, " %q", file)
			}
			if len(selected) > 12 {
				fmt.Fprint(log, " …")
			}
		}
		fmt.Fprintln(log)
		// Keep verbose passing suites from displacing the coverage summary
		// in the bounded report that the Code Reviewer receives.
		output := &tail{}
		// Forward each file the bounded runner starts at once, so a long run
		// is never silent and a stopped run names the last file it started.
		starts := &startedLines{log: log, label: c.Check + here}
		var capture *baselineOutput
		var combined io.Writer = io.MultiWriter(output, starts)
		if c.Selection != nil && os.Getenv("MW_CANDIDATE_BASELINE") == "1" {
			capture = &baselineOutput{}
			combined = io.MultiWriter(output, capture, starts)
		}
		cmd.Stdout, cmd.Stderr = combined, combined
		cmd.Dir = dir
		begin := time.Now()
		err = runGroup(cmd)
		starts.flush()
		if err != nil {
			fmt.Fprintln(log, output.report())
			if cmd.ProcessState != nil && cmd.ProcessState.ExitCode() == 1 {
				if os.Getenv("MW_CANDIDATE_BASELINE") == "1" {
					baselineReport(ctx, dir, base, revision, c, selected, capture, log)
				}
				fmt.Fprintf(log, "FAIL %s%s\n", c.Check, here)
				return nil, &failed{fmt.Errorf("FAIL %s%s", c.Check, here)}
			}
			if starts.last != "" {
				fmt.Fprintf(log, "STOPPED %s%s · last file started: %s\n", c.Check, here, starts.last)
			}
			return nil, fmt.Errorf("%s%s: %w", c.Check, here, err)
		}
		if err = clean(dir, revision); err != nil {
			return nil, err
		}
		if label != "" {
			fmt.Fprintf(log, "PASS %s%s in %s\n", c.Check, here, time.Since(begin).Round(time.Millisecond))
		} else {
			fmt.Fprintln(log, "PASS", c.Check)
		}
		cases := 1
		if c.Selection != nil {
			cases = len(selected)
		}
		executed = append(executed, laneResult{le.index, suiteResult{c.Check, "passed", cases}})
	}
	return executed, nil
}

// startedMarker is the line the bounded Node runner prints as each test file
// starts (tests/helpers/bounded-tests.mjs). The gate forwards each one at once
// as "START <check> · <file>", so a long run is never silent and a stopped run
// names the last file it started.
const (
	startedMarker    = "mainworks: test file started: "
	startedSeparator = " · "
	startedLineMax   = 4096
)

// startedLines watches one check's output for startedMarker lines.
type startedLines struct {
	log   io.Writer
	label string
	line  []byte
	long  bool
	last  string
}

// Write never fails; a line longer than startedLineMax is never a marker.
func (s *startedLines) Write(p []byte) (int, error) {
	for _, b := range p {
		if b == '\n' {
			s.end()
			continue
		}
		if len(s.line) >= startedLineMax {
			s.long = true
			continue
		}
		s.line = append(s.line, b)
	}
	return len(p), nil
}

func (s *startedLines) end() {
	file, ok := strings.CutPrefix(strings.TrimSuffix(string(s.line), "\r"), startedMarker)
	if ok && !s.long && file != "" {
		s.last = file
		fmt.Fprintf(s.log, "START %s%s%s\n", s.label, startedSeparator, file)
	}
	s.line, s.long = s.line[:0], false
}

// flush handles a final line without a newline.
func (s *startedLines) flush() {
	if len(s.line) > 0 {
		s.end()
	}
}

// runOverlap clones the candidate revision into a second disposable
// workspace and runs the two lanes together on the SAME revision. It awaits
// both lanes before any verdict, keeps their private diagnostics labelled
// with elapsed times, and removes the workspace afterwards.
func runOverlap(ctx context.Context, base, receipt string, primary, second []laneEntry, revision, results string, log io.Writer) error {
	started := time.Now()
	root, err := os.Getwd()
	if err != nil {
		return err
	}
	work, err := os.MkdirTemp("", "mw-gate-overlap-")
	if err != nil {
		return fmt.Errorf("overlap workspace: %w", err)
	}
	defer os.RemoveAll(work)
	dir := filepath.Join(work, "suite")
	// A local shared clone pins the same objects without touching the
	// candidate checkout, which may be read-only. Refusing here keeps the
	// whole trial incomplete even if the primary lane would pass.
	if out, err := gitContext(ctx, "", "clone", "--shared", "--quiet", "--no-checkout", root, dir); err != nil {
		return fmt.Errorf("overlap workspace: cannot clone %s: %w: %s", root, err, strings.TrimSpace(out))
	}
	// Workspace setup honors cancellation, like the lanes it precedes.
	if _, err := gitContext(ctx, dir, "checkout", "--detach", "--quiet", revision); err != nil {
		return fmt.Errorf("overlap workspace: %w", err)
	}
	if err := clean(dir, revision); err != nil {
		return fmt.Errorf("overlap workspace: %w", err)
	}
	// The clone is Git-only: it carries no installed dependencies. Link the
	// candidate checkout's read-only node_modules when present, exactly like
	// the baseline checkout does, so suites that load installed packages
	// find them instead of failing with a module-not-found defect. Suites
	// needing wrapper-managed scratch overlays are out of overlap scope.
	deps := filepath.Join(root, "node_modules")
	if _, err := os.Stat(deps); err == nil {
		if err := os.Symlink(deps, filepath.Join(dir, "node_modules")); err != nil {
			return fmt.Errorf("overlap workspace: %w", err)
		}
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("overlap workspace: %w", err)
	}
	lanes := [][]laneEntry{primary, second}
	dirs := []string{"", dir}
	names := []string{"primary", "overlap"}
	type outcome struct {
		results []laneResult
		elapsed time.Duration
		detail  []byte
		err     error
	}
	outcomes := make([]outcome, 2)
	var wg sync.WaitGroup
	for i := range lanes {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			var buf bytes.Buffer
			begin := time.Now()
			res, err := runChecks(ctx, base, dirs[i], names[i], lanes[i], revision, &buf)
			outcomes[i] = outcome{res, time.Since(begin), append([]byte(nil), buf.Bytes()...), err}
		}(i)
	}
	wg.Wait()
	var ordered []laneResult
	for i, o := range outcomes {
		if o.err != nil {
			fmt.Fprintf(log, "== %s lane in %s == error: %v\n", names[i], o.elapsed.Round(time.Millisecond), o.err)
		} else {
			fmt.Fprintf(log, "== %s lane in %s ==\n", names[i], o.elapsed.Round(time.Millisecond))
		}
		log.Write(o.detail)
		ordered = append(ordered, o.results...)
	}
	slices.SortFunc(ordered, func(a, b laneResult) int { return a.index - b.index })
	// Await both lanes, then decide once: an explicit product failure wins
	// over an infrastructure fault, and neither writes a receipt.
	var defect, fault error
	for _, o := range outcomes {
		if o.err == nil {
			continue
		}
		var f *failed
		if errors.As(o.err, &f) {
			if defect == nil {
				defect = o.err
			}
		} else if fault == nil {
			fault = o.err
		}
	}
	if defect != nil {
		return defect
	}
	if fault != nil {
		return fault
	}
	if results != "" {
		var suites []suiteResult
		for _, lr := range ordered {
			suites = append(suites, lr.result)
		}
		if err := writeResults(results, revision, suites); err != nil {
			return fmt.Errorf("MW_SUITE_RESULTS: %w", err)
		}
	}
	if receipt != "" {
		fmt.Fprintln(log, receipt)
	}
	fmt.Fprintf(log, "preMerge passed=%d in %s\n", len(ordered), time.Since(started).Round(time.Millisecond))
	return nil
}

// finish writes the receipt and the summary for a serial run.
func finish(results, revision, receipt string, executed []laneResult, log io.Writer) error {
	if results != "" {
		var suites []suiteResult
		for _, lr := range executed {
			suites = append(suites, lr.result)
		}
		if err := writeResults(results, revision, suites); err != nil {
			return fmt.Errorf("MW_SUITE_RESULTS: %w", err)
		}
	}
	if receipt != "" {
		fmt.Fprintln(log, receipt)
	}
	fmt.Fprintf(log, "preMerge passed=%d\n", len(executed))
	return nil
}

func writeResults(path, revision string, suites []suiteResult) error {
	data, err := json.Marshal(struct {
		Revision string        `json:"revision"`
		Suites   []suiteResult `json:"suites"`
	}{revision, suites})
	if err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	return errors.Join(err, f.Close())
}

// tail bounds the private report of a failed check's output. data
// always holds the final tailBudget bytes, so output without a
// recognized failure keeps the previous tail-only report. A recognized
// failure line (Go's `--- FAIL: `, the Node spec reporter's `✖ ` case,
// or TAP's `not ok `, including the `not ok - <file>` that the bounded
// Node runner appends) starts an excerpt of at most failBudget bytes,
// beginning with up to diagBudget bytes of complete preceding lines.
// Every marker is considered in output order, so the first failure's
// case line wins even when its block and a later summary arrive in one
// write. Once that excerpt is full, the next recognized line after it
// starts a second excerpt, which keeps an assertion printed only in a
// later failing-tests block. Writes are processed in bounded pieces, a
// marker may be split across writes, and every cut lands on a UTF-8
// rune boundary, so no retained buffer grows with long lines or writes.
const (
	tailBudget = 8192
	failBudget = 2048
	diagBudget = 512
	// Largest piece of one write processed at a time.
	writePiece  = 4096
	maxExcerpts = 2
	// A search reaches this far into the previous write, so a marker
	// split across two writes is still found: the longest marker less one.
	markerSeam = len("--- FAIL: ") - 1
)

var failMarkers = [][]byte{[]byte("--- FAIL: "), []byte("✖ "), []byte("not ok ")}

// excerpt is a fixed-capacity copy of the output around one failure.
// end is the output offset just past its last captured byte.
type excerpt struct {
	text []byte
	end  int
	open bool
}

type tail struct {
	data  []byte // final tailBudget bytes at most, rune aligned
	total int    // bytes written so far
	found [maxExcerpts]excerpt
	count int
}

// Write never fails and never retains more than the budgets.
func (b *tail) Write(p []byte) (int, error) {
	full := len(p)
	for len(p) > 0 {
		n := min(len(p), writePiece)
		b.write(p[:n])
		p = p[n:]
	}
	return full, nil
}

func (b *tail) write(p []byte) {
	prev := len(b.data)
	b.data = append(b.data, p...)
	b.total += len(p)
	if b.count > 0 && b.found[b.count-1].open {
		e := &b.found[b.count-1]
		n := min(len(p), failBudget-len(e.text))
		e.text = append(e.text, p[:n]...)
		e.end += n
		e.open = len(e.text) < failBudget
	}
	// Search before trimming. The window overlaps the seam with the
	// previous write without carrying or duplicating bytes.
	b.scan(max(0, prev-markerSeam))
	if over := len(b.data) - tailBudget; over > 0 {
		b.data = b.data[:copy(b.data, trimStart(b.data[over:]))]
	}
}

// scan starts excerpts at recognized markers in data[from:], in order,
// never inside or before an earlier excerpt.
func (b *tail) scan(from int) {
	start := b.total - len(b.data)
	for b.count < maxExcerpts {
		if b.count > 0 {
			last := b.found[b.count-1]
			if last.open {
				return
			}
			from = max(from, last.end-start)
		}
		if from >= len(b.data) {
			return
		}
		at := nextFailure(b.data[from:])
		if at < 0 {
			return
		}
		b.begin(start, from+at)
	}
}

// nextFailure returns the offset of the first recognized marker in s, or -1.
func nextFailure(s []byte) int {
	first := -1
	for _, m := range failMarkers {
		if i := bytes.Index(s, m); i >= 0 && (first < 0 || i < first) {
			first = i
		}
	}
	return first
}

// begin captures an excerpt for the marker at data[at], where data
// starts at output offset start. Go prints an assertion before its
// `--- FAIL: ` line, so up to diagBudget bytes of complete preceding
// lines are kept, never reaching into an earlier excerpt.
func (b *tail) begin(start, at int) {
	from := max(at-diagBudget, 0)
	if b.count > 0 {
		from = max(from, b.found[b.count-1].end-start)
	}
	if from < at && ((from > 0 && b.data[from-1] != '\n') || (from == 0 && start > 0)) {
		if nl := bytes.IndexByte(b.data[from:at], '\n'); nl >= 0 {
			from += nl + 1
		} else {
			from = at
		}
	}
	end := min(len(b.data), from+failBudget)
	text := append(make([]byte, 0, failBudget), trimStart(b.data[from:end])...)
	b.found[b.count] = excerpt{text, start + end, end == len(b.data) && len(text) < failBudget}
	b.count++
}

// report returns at most tailBudget bytes: each failure excerpt, then
// the final output after the last excerpt as context. Without a
// recognized failure it is the final output, as before.
func (b *tail) report() string {
	if b.count == 0 {
		return string(b.data)
	}
	const sep = "\n…\n"
	var out []byte
	for _, e := range b.found[:b.count] {
		out = append(append(out, trimEnd(e.text)...), sep...)
	}
	start := b.total - len(b.data)
	context := b.data[min(len(b.data), max(0, b.found[b.count-1].end-start)):]
	if room := max(0, tailBudget-len(out)); room < len(context) {
		context = context[len(context)-room:]
	}
	return string(append(out, trimStart(context)...))
}

// trimStart drops partial runes from the head of a cut buffer.
func trimStart(s []byte) []byte {
	for len(s) > 0 && s[0]&0xC0 == 0x80 {
		s = s[1:]
	}
	return s
}

// trimEnd drops a rune cut in half at the tail of a bounded buffer.
func trimEnd(s []byte) []byte {
	for len(s) > 0 {
		r, size := utf8.DecodeLastRune(s)
		if r != utf8.RuneError || size != 1 {
			break
		}
		s = s[:len(s)-1]
	}
	return s
}
