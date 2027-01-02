package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"
)

// `mw-gate split` is an opt-in trusted parent that runs one full named-file
// selection across independently admitted isolated workers. The default gate
// ignores an empty MW_GATE_SPLIT, so existing TestRunner commands are
// unchanged. See docs/premerge.md.

// splitSpec is the parent's assignment to one worker. Index -1 is the plan
// run: every other check runs as usual and the split check is deferred only
// when it resolves to the full committed inventory.
type splitSpec struct {
	Nonce   string `json:"nonce"`
	Check   string `json:"check"`
	Command string `json:"command"`
	Shards  int    `json:"shards"`
	Index   int    `json:"index"`
	Files   int    `json:"files"`
	Digest  string `json:"digest"`
}

const (
	splitMaxShards  = 64
	splitLineMax    = 4096
	splitReceiptMax = 16
)

var (
	splitHexNonce  = regexp.MustCompile(`^[a-f0-9]{32}$`)
	splitHexDigest = regexp.MustCompile(`^[a-f0-9]{64}$`)
	splitWaitDelay = 10 * time.Second
)

func splitDigest(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

func splitFilesDigest(files []string) string { return splitDigest(strings.Join(files, "\x00")) }

// Receipts are exact lines; the parent compares them byte for byte.
func splitNoneReceipt(nonce, base, revision string) string {
	return fmt.Sprintf("SPLIT none %s %s %s", nonce, base, revision)
}

func splitPlanReceipt(nonce, name, base, revision string, inventory []string) string {
	return fmt.Sprintf("SPLIT plan %s %s %s %s %d %s", nonce, name, base, revision, len(inventory), splitFilesDigest(inventory))
}

func splitShardReceipt(nonce, name, base, revision string, index, shards int, slice []string) string {
	return fmt.Sprintf("SPLIT shard %s %s %s %s %d %d %d %s", nonce, name, base, revision, index, shards, len(slice), splitFilesDigest(slice))
}

func parseSplit(text string) (*splitSpec, error) {
	if text == "" {
		return nil, nil
	}
	var s splitSpec
	decoder := json.NewDecoder(strings.NewReader(text))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&s); err != nil {
		return nil, fmt.Errorf("MW_GATE_SPLIT: %w", err)
	}
	bad := !splitHexNonce.MatchString(s.Nonce) || s.Check == "" || strings.ContainsAny(s.Check, " \t\r\n") ||
		!splitHexDigest.MatchString(s.Command) || s.Shards < 2 || s.Shards > splitMaxShards ||
		s.Index < -1 || s.Index >= s.Shards
	if s.Index < 0 {
		bad = bad || s.Files != 0 || s.Digest != ""
	} else {
		bad = bad || s.Files < s.Shards || !splitHexDigest.MatchString(s.Digest)
	}
	if bad {
		return nil, errors.New("MW_GATE_SPLIT is malformed")
	}
	return &s, nil
}

// splitSlice is the deterministic strided slice of the sorted inventory for
// one shard (index, index+shards, ...), balancing lexicographically grouped
// tests while preserving exact disjoint coverage.
func splitSlice(inventory []string, index, shards int) []string {
	slice := make([]string, 0, (len(inventory)+shards-1)/shards)
	for i := index; i < len(inventory); i += shards {
		slice = append(slice, inventory[i])
	}
	return slice
}

// splitCommitted lists the committed files matching the base pattern, sorted.
func splitCommitted(pattern, revision string) ([]string, error) {
	re, err := regexp.Compile(pattern)
	if err != nil || pattern == "" {
		return nil, errors.New("invalid selection pattern")
	}
	tree, err := git("ls-tree", "-r", "--name-only", "-z", revision)
	if err != nil {
		return nil, err
	}
	var all []string
	for _, file := range strings.Split(tree, "\x00") {
		if file != "" && !strings.HasPrefix(file, "-") && re.MatchString(file) {
			all = append(all, file)
		}
	}
	sort.Strings(all)
	return all, nil
}

// splitApply narrows the resolved plan inside a worker and returns the
// receipt to print once every remaining check passed.
func splitApply(s *splitSpec, base, revision string, checks []check, files [][]string) ([]check, [][]string, string, error) {
	at := -1
	for i, c := range checks {
		if c.Check == s.Check {
			at = i
		}
	}
	var inventory []string
	eligible := at >= 0 && checks[at].Selection != nil && splitDigest(checks[at].Command) == s.Command
	if eligible {
		var err error
		if inventory, err = splitCommitted(checks[at].Selection.Pattern, revision); err != nil {
			return nil, nil, "", err
		}
		// The resolved answer is a distinct subset of the inventory, so equal
		// size means the actual full selection.
		eligible = len(inventory) >= s.Shards && len(files[at]) == len(inventory)
	}
	if s.Index < 0 {
		if !eligible {
			return checks, files, splitNoneReceipt(s.Nonce, base, revision), nil
		}
		var rest []check
		var restFiles [][]string
		for i := range checks {
			if i != at {
				rest = append(rest, checks[i])
				restFiles = append(restFiles, files[i])
			}
		}
		return rest, restFiles, splitPlanReceipt(s.Nonce, s.Check, base, revision, inventory), nil
	}
	if !eligible {
		return nil, nil, "", fmt.Errorf("split shard: %s no longer resolves to the full named-file inventory", s.Check)
	}
	if len(inventory) != s.Files || splitFilesDigest(inventory) != s.Digest {
		return nil, nil, "", errors.New("split shard: inventory differs from the trusted plan")
	}
	slice := splitSlice(inventory, s.Index, s.Shards)
	return []check{checks[at]}, [][]string{slice}, splitShardReceipt(s.Nonce, s.Check, base, revision, s.Index, s.Shards, slice), nil
}

// splitTrustedInventory derives the inventory with Git from the base policy
// and the candidate tree. It never reads worker output.
func splitTrustedInventory(base, revision, name, commandSHA string) ([]string, error) {
	policy, err := git("show", base+":mainworks.json")
	if err != nil {
		return nil, errors.New("cannot read mainworks.json on MW_BASE")
	}
	var config struct {
		Delivery struct{ MergeGate struct{ PreMerge json.RawMessage } }
	}
	if err = json.Unmarshal([]byte(policy), &config); err != nil {
		return nil, err
	}
	var declared []check
	decoder := json.NewDecoder(strings.NewReader(string(config.Delivery.MergeGate.PreMerge)))
	decoder.DisallowUnknownFields()
	if err = decoder.Decode(&declared); err != nil {
		return nil, fmt.Errorf("unsupported preMerge contract: %w", err)
	}
	for _, c := range declared {
		if c.Check != name {
			continue
		}
		if c.Selection == nil || splitDigest(c.Command) != commandSHA {
			return nil, fmt.Errorf("check %s is not the pinned named-file command on MW_BASE", name)
		}
		return splitCommitted(c.Selection.Pattern, revision)
	}
	return nil, fmt.Errorf("check %s is not declared on MW_BASE", name)
}

// splitPartition proves the slices cover every inventory file exactly once.
func splitPartition(inventory []string, slices [][]string) error {
	if len(inventory) == 0 {
		return errors.New("empty inventory")
	}
	seen := make(map[string]int, len(inventory))
	for _, file := range inventory {
		if _, dup := seen[file]; dup {
			return fmt.Errorf("inventory lists %q twice", file)
		}
		seen[file] = 0
	}
	for _, slice := range slices {
		for _, file := range slice {
			n, ok := seen[file]
			if !ok {
				return fmt.Errorf("slice names %q outside the inventory", file)
			}
			if n > 0 {
				return fmt.Errorf("%q is covered twice", file)
			}
			seen[file] = 1
		}
	}
	for _, file := range inventory {
		if seen[file] != 1 {
			return fmt.Errorf("%q is not covered", file)
		}
	}
	return nil
}

// splitLines forwards worker output line by line under one lock and
// collects receipt lines. Overlong lines are forwarded but never receipts.
type splitLines struct {
	mu       *sync.Mutex
	out      io.Writer
	prefix   string
	line     []byte
	long     bool
	receipts []string
	count    int
	last     string // last file the gate reported starting
	failed   string // first file the runner reported failing
}

func newSplitLines(out io.Writer, mu *sync.Mutex, prefix string) *splitLines {
	return &splitLines{mu: mu, out: out, prefix: prefix}
}

func (w *splitLines) Write(p []byte) (int, error) {
	for _, b := range p {
		if b == '\n' {
			w.end()
			continue
		}
		if len(w.line) == splitLineMax {
			w.emit()
			w.long = true
		}
		w.line = append(w.line, b)
	}
	return len(p), nil
}

func (w *splitLines) emit() {
	w.mu.Lock()
	fmt.Fprintf(w.out, "%s%s\n", w.prefix, w.line)
	w.mu.Unlock()
	w.line = w.line[:0]
}

func (w *splitLines) end() {
	if text := string(w.line); !w.long {
		if strings.HasPrefix(text, "SPLIT ") {
			w.count++
			if len(w.receipts) < splitReceiptMax {
				w.receipts = append(w.receipts, text)
			}
		}
		w.note(strings.TrimSuffix(text, "\r"))
	}
	w.emit()
	w.long = false
}

// note remembers the last file the gate reported starting (its START line)
// and the first file the bounded runner reported failing (its not ok line).
func (w *splitLines) note(text string) {
	if rest, ok := strings.CutPrefix(text, "START "); ok {
		if at := strings.LastIndex(rest, startedSeparator); at >= 0 {
			if file := strings.TrimSpace(rest[at+len(startedSeparator):]); file != "" {
				w.last = file
			}
		}
	}
	if file, ok := strings.CutPrefix(text, "not ok - "); ok && w.failed == "" {
		w.failed = strings.TrimSpace(file)
	}
}

func (w *splitLines) flush() {
	if len(w.line) > 0 {
		w.end()
	}
}

type splitRun struct {
	code       int // -1 when the worker was lost or killed
	receipts   []string
	count      int
	cleanupErr error
	last       string        // last file the worker reported starting
	failed     string        // first file the worker reported failing
	elapsed    time.Duration // worker wall time
	started    bool          // false when the worker never launched
}

func splitScratchDir() (string, error) {
	dir, err := os.MkdirTemp("", "mw-gate-split-*")
	if err != nil {
		return "", err
	}
	if cwd, err := os.Getwd(); err == nil {
		if resolved, err := filepath.EvalSymlinks(cwd); err == nil {
			cwd = resolved
		}
		dirReal := dir
		if resolved, err := filepath.EvalSymlinks(dir); err == nil {
			dirReal = resolved
		}
		if rel, err := filepath.Rel(cwd, dirReal); err == nil &&
			(rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))) {
			_ = os.RemoveAll(dir)
			return "", errors.New("temporary scratch directory is inside the checkout")
		}
	}
	return dir, nil
}

func splitRemoveAll(dir string) error {
	err := os.RemoveAll(dir)
	if err == nil {
		return nil
	}
	_ = filepath.WalkDir(dir, func(path string, d os.DirEntry, walkErr error) error {
		if d != nil && d.IsDir() {
			_ = os.Chmod(path, 0o700)
		}
		return nil
	})
	return os.RemoveAll(dir)
}

func splitWorker(ctx context.Context, argv, env []string, lines *splitLines) splitRun {
	scratch, err := splitScratchDir()
	if err != nil {
		return splitRun{code: -1, cleanupErr: err}
	}
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Env = append(splitDropEnv(env, "MW_GATE_SCRATCH_ROOT"), "MW_GATE_SCRATCH_ROOT="+scratch)
	cmd.Stdout, cmd.Stderr = lines, lines
	cmd.WaitDelay = splitWaitDelay
	splitGroup(cmd)
	begin := time.Now()
	err = cmd.Run()
	splitReap(cmd)
	elapsed := time.Since(begin)
	lines.flush()
	cleanupErr := splitRemoveAll(scratch)
	code := 0
	if err != nil {
		code = -1
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			code = exit.ExitCode()
		}
	}
	return splitRun{code: code, receipts: lines.receipts, count: lines.count, cleanupErr: cleanupErr,
		last: lines.last, failed: lines.failed, elapsed: elapsed, started: true}
}

func splitDropEnv(env []string, names ...string) []string {
	var kept []string
next:
	for _, entry := range env {
		for _, name := range names {
			if strings.HasPrefix(entry, name+"=") {
				continue next
			}
		}
		kept = append(kept, entry)
	}
	return kept
}

func splitWithSpec(env []string, s splitSpec) []string {
	data, _ := json.Marshal(s)
	return append(append([]string(nil), env...), "MW_GATE_SPLIT="+string(data))
}

func splitPassCode(code int) int {
	switch code {
	case 0, 1, 76, 79:
		return code
	}
	return 75
}

// splitShardCount is how many shards keep each at or below per files,
// between 2 and the 64-shard limit.
func splitShardCount(files, per int) int {
	return min(max((files+per-1)/per, 2), splitMaxShards)
}

// splitLastStarted names the last file a stopped worker reported starting.
func splitLastStarted(run splitRun) string {
	if run.last == "" {
		return ""
	}
	return "; last file started: " + run.last
}

// splitShardReport prints each shard's own verdict and timing.
func splitShardReport(out io.Writer, runs []splitRun, slices [][]string) {
	for i, run := range runs {
		status := "passed"
		switch {
		case !run.started:
			status = "not started"
		case run.code == 1:
			status = "failed"
		case run.code != 0:
			status = fmt.Sprintf("no verdict (exit %d)", run.code)
		}
		line := fmt.Sprintf("split: shard %d/%d · %d files · %s in %s", i+1, len(runs), len(slices[i]), status, run.elapsed.Round(time.Millisecond))
		if run.code == 1 && run.failed != "" {
			line += " · failed: " + run.failed
		}
		if run.code != 0 && run.last != "" {
			line += " · last file started: " + run.last
		}
		fmt.Fprintln(out, line)
	}
}

func splitNonce() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// splitSummary records the aggregate outcome for the trusted parent's
// MW_TEST_SUMMARY. Workers never receive that path.
func splitSummary(path, revision string, complete bool, status string) error {
	data, err := json.Marshal(map[string]any{"revision": revision, "complete": complete,
		"suites": []map[string]string{{"id": "split-gate", "status": status}}})
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".")
	if err != nil {
		return err
	}
	_, err = f.Write(append(data, '\n'))
	if err = errors.Join(err, f.Close()); err == nil {
		err = os.Rename(f.Name(), path)
	}
	if err != nil {
		os.Remove(f.Name())
	}
	return err
}

func splitMain() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := runSplit(ctx, os.Args[2:], os.Stdout)
	stop()
	os.Exit(code)
}

// runSplit is the trusted parent. It never retries a worker, so accepted
// work is never silently rerun, and only exact receipts covering the trusted
// inventory exactly once report success.
func runSplit(ctx context.Context, args []string, out io.Writer) int {
	began := time.Now()
	flags := flag.NewFlagSet("mw-gate split", flag.ContinueOnError)
	flags.SetOutput(out)
	name := flags.String("check", "", "preMerge check with a named-file selection to split")
	commandSHA := flags.String("command-sha256", "", "SHA-256 of that check's exact command on MW_BASE")
	shards := flags.Int("shards", 2, "isolated workers for the full selection, 2 to 64")
	shardFiles := flags.Int("shard-files", 0, "run shards of at most this many files, overriding -shards; a selection that fits runs unsplit (0 keeps -shards)")
	parallel := flags.Int("parallel", 0, "shards running at once, 0 for every shard")
	timeout := flags.Duration("timeout", 0, "one overall deadline for the plan and every shard")
	if flags.Parse(args) != nil {
		return 75
	}
	worker := flags.Args()
	base, revision := os.Getenv("MW_BASE"), os.Getenv("MW_REVISION")
	sha := regexp.MustCompile(`^[a-f0-9]{40}([a-f0-9]{24})?$`)
	switch {
	case len(worker) == 0 || !filepath.IsAbs(worker[0]):
		fmt.Fprintln(out, "split: expected -- followed by the absolute worker command")
		return 75
	case *name == "" || strings.ContainsAny(*name, " \t\r\n") || !splitHexDigest.MatchString(*commandSHA) ||
		*shards < 2 || *shards > splitMaxShards || *timeout < 0 || *shardFiles < 0 || *parallel < 0 || *parallel > splitMaxShards:
		fmt.Fprintln(out, "split: -check, -command-sha256 and -shards from 2 to 64 are required; -shard-files and -parallel cannot be negative")
		return 75
	case !sha.MatchString(base) || !sha.MatchString(revision):
		fmt.Fprintln(out, "split: MW_BASE and MW_REVISION must be full commit IDs")
		return 75
	}
	if *timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, *timeout)
		defer cancel()
	}
	var mu sync.Mutex
	// unsplit runs one ordinary worker with the unchanged environment: the
	// default gate, its own admission and its own verdict.
	unsplit := func(why string) int {
		fmt.Fprintln(out, "split:", why)
		run := splitWorker(ctx, worker, splitDropEnv(os.Environ(), "MW_GATE_SPLIT"), newSplitLines(out, &mu, ""))
		if ctx.Err() != nil {
			fmt.Fprintln(out, "split: interrupted before the unsplit worker finished; no verdict"+splitLastStarted(run))
			return 75
		}
		if run.cleanupErr != nil {
			fmt.Fprintln(out, "split: scratch cleanup failed:", run.cleanupErr)
			return 75
		}
		return splitPassCode(run.code)
	}
	if os.Getenv("MW_REQUIRED_SUITES") != "" || os.Getenv("MW_SUITE_RESULTS") != "" {
		return unsplit("suite receipts requested; running one unsplit worker")
	}
	if *shardFiles > 0 {
		// Size the split from the trusted inventory, counted with Git only.
		sized, err := splitTrustedInventory(base, revision, *name, *commandSHA)
		switch {
		case err != nil:
			return unsplit(fmt.Sprintf("cannot size %s (%v); not split, running one unsplit worker", *name, err))
		case len(sized) <= *shardFiles:
			return unsplit(fmt.Sprintf("%s has %d files, at most %d per shard; not split, running one unsplit worker", *name, len(sized), *shardFiles))
		}
		*shards = splitShardCount(len(sized), *shardFiles)
		fmt.Fprintf(out, "split: %s has %d files, at most %d per shard; planning %d shards\n", *name, len(sized), *shardFiles, *shards)
	}
	if err := clean("", revision); err != nil {
		fmt.Fprintln(out, "split:", err)
		return 75
	}
	summary := os.Getenv("MW_TEST_SUMMARY")
	report := func(complete bool, status string) {
		if summary == "" {
			return
		}
		if err := splitSummary(summary, revision, complete, status); err != nil {
			fmt.Fprintln(out, "split: could not record the private summary:", err)
		}
	}
	report(false, "inconclusive")
	nonce, err := splitNonce()
	if err != nil {
		fmt.Fprintln(out, "split:", err)
		return 75
	}
	env := splitDropEnv(os.Environ(), "MW_GATE_SPLIT", "MW_TEST_SUMMARY")
	spec := splitSpec{Nonce: nonce, Check: *name, Command: *commandSHA, Shards: *shards, Index: -1}
	planRun := splitWorker(ctx, worker, splitWithSpec(env, spec), newSplitLines(out, &mu, "[plan] "))
	if ctx.Err() != nil {
		fmt.Fprintln(out, "split: interrupted before the plan finished; no verdict"+splitLastStarted(planRun))
		return 75
	}
	if planRun.cleanupErr != nil {
		fmt.Fprintln(out, "split: plan worker scratch cleanup failed:", planRun.cleanupErr)
		return 75
	}
	switch planRun.code {
	case 0:
	case 1:
		report(false, "failed")
		return 1
	case 76, 79:
		return planRun.code
	default:
		fmt.Fprintf(out, "split: plan worker ended without a verdict (exit %d)\n", planRun.code)
		return 75
	}
	if planRun.count != 1 {
		fmt.Fprintf(out, "split: expected one plan receipt, got %d; no verdict\n", planRun.count)
		return 75
	}
	if planRun.receipts[0] == splitNoneReceipt(nonce, base, revision) {
		fmt.Fprintln(out, "split: selection is not the full named-file suite; the plan worker ran the unsplit gate")
		report(true, "passed")
		return 0
	}
	inventory, err := splitTrustedInventory(base, revision, *name, *commandSHA)
	if err != nil {
		fmt.Fprintln(out, "split:", err)
		return 75
	}
	if len(inventory) < *shards || planRun.receipts[0] != splitPlanReceipt(nonce, *name, base, revision, inventory) {
		fmt.Fprintln(out, "split: plan receipt does not match the trusted inventory; no verdict")
		return 75
	}
	slices := make([][]string, *shards)
	for i := range slices {
		slices[i] = splitSlice(inventory, i, *shards)
	}
	if err = splitPartition(inventory, slices); err != nil {
		fmt.Fprintln(out, "split:", err)
		return 75
	}
	fmt.Fprintf(out, "split: %s · %d files across %d isolated workers\n", *name, len(inventory), *shards)
	runs := make([]splitRun, *shards)
	shardCtx, stopShards := context.WithCancel(ctx)
	defer stopShards()
	var wg sync.WaitGroup
	limit := *parallel
	if limit == 0 || limit > len(runs) {
		limit = len(runs)
	}
	if limit < len(runs) {
		fmt.Fprintf(out, "split: at most %d of %d shards run at once\n", limit, len(runs))
	}
	slots := make(chan struct{}, limit)
	for i := range runs {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			select {
			case slots <- struct{}{}:
			case <-shardCtx.Done():
				runs[i] = splitRun{code: -1}
				return
			}
			defer func() { <-slots }()
			if shardCtx.Err() != nil {
				// A verdict or a lost worker already ended the run.
				runs[i] = splitRun{code: -1}
				return
			}
			assigned := spec
			assigned.Index, assigned.Files, assigned.Digest = i, len(inventory), splitFilesDigest(inventory)
			lines := newSplitLines(out, &mu, fmt.Sprintf("[shard %d/%d] ", i+1, len(runs)))
			runs[i] = splitWorker(shardCtx, worker, splitWithSpec(env, assigned), lines)
			if runs[i].code != 0 || runs[i].cleanupErr != nil {
				// A verdict or a lost worker ends the run; never start over.
				stopShards()
			}
		}(i)
	}
	wg.Wait()
	splitShardReport(out, runs, slices)
	if ctx.Err() != nil {
		fmt.Fprintln(out, "split: interrupted before every shard finished; no verdict")
		return 75
	}
	for i, run := range runs {
		if run.code == 1 {
			if run.failed != "" {
				fmt.Fprintf(out, "split: shard %d/%d failed: %s\n", i+1, len(runs), run.failed)
			} else {
				fmt.Fprintf(out, "split: shard %d/%d failed\n", i+1, len(runs))
			}
			report(false, "failed")
			return 1
		}
	}
	lost := false
	for i, run := range runs {
		if !run.started {
			lost = true
			fmt.Fprintf(out, "split: shard %d/%d did not start\n", i+1, len(runs))
		} else if run.code != 0 {
			lost = true
			fmt.Fprintf(out, "split: shard %d/%d ended without a verdict (exit %d)\n", i+1, len(runs), run.code)
		}
		if run.cleanupErr != nil {
			lost = true
			fmt.Fprintf(out, "split: shard %d/%d scratch cleanup failed: %v\n", i+1, len(runs), run.cleanupErr)
		}
	}
	if lost {
		// Never return 76 after accepted work; fail closed with no verdict.
		return 75
	}
	for i, run := range runs {
		if run.count != 1 || run.receipts[0] != splitShardReceipt(nonce, *name, base, revision, i, len(runs), slices[i]) {
			fmt.Fprintf(out, "split: shard %d/%d receipt is missing, repeated or does not match its slice; no verdict\n", i+1, len(runs))
			return 75
		}
	}
	if err = splitPartition(inventory, slices); err != nil {
		fmt.Fprintln(out, "split:", err)
		return 75
	}
	fmt.Fprintf(out, "split: merged %d shards · %d files · passed in %s\n", len(runs), len(inventory), time.Since(began).Round(time.Millisecond))
	fmt.Fprintf(out, "SPLIT verified check=%s files=%d shards=%d revision=%s\n", *name, len(inventory), len(runs), revision)
	report(true, "passed")
	return 0
}
