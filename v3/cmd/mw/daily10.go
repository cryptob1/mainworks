package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"mainworks.local/v3/internal/dashboard"
	"mainworks.local/v3/internal/gitops"
	"mainworks.local/v3/internal/ledger"
	"mainworks.local/v3/internal/runner"
)

// Daily 10 teaches operators how their own application works. A dedicated,
// explicitly configured adapter writes ten questions from a disposable
// checkout of main once a day. Generation never touches delivery or the
// ledger, and the dashboard only ever reads the cached file.
const daily10Instruction = "Read the repository guidance, code and tests on this revision. Write ten multiple-choice questions that teach an operator how THIS application behaves in practical situations, including what recent changes changed for them. Ask about observable behaviour, not trivia or generic tooling. One answer is correct and the other options are plausible. Explain in plain language and cite the file and line that shows it. Never quote raw source, private paths, prompts or secrets. Do not modify files and never execute project code."

const daily10Output = `Print exactly one JSON object and nothing else: {"questions":[{"question":"...","options":["...","...","..."],"answer":0,"explanation":"...","sources":["path/file.go:12"]}]}. Exactly ten distinct questions, each with three or four distinct options, answer the zero-based index of the correct one, and one to three sources with a line number.`

var daily10Guidance = []string{"AGENTS.md", "CLAUDE.md", "README.md", "CHANGELOG.md", "docs"}

// Source names that may hold secrets. A question never cites them.
var daily10SecretNames = []string{".env", "secret", "credential", "password", "id_rsa", ".pem", ".p12", ".key", "token"}

// Text that would leak plumbing or secrets instead of teaching behaviour.
// Every served field is checked: the question, each option and the explanation.
var daily10TextLeaks = []string{"```", "MW_", "/home/", "/srv/", "/root/", "/tmp/", "/etc/", "/var/", "system prompt", "-----BEGIN", "password=", "secret=", "token=", "api_key", "apikey"}

const (
	daily10Count          = 10
	daily10RetryAfter     = time.Hour
	daily10KeepRecent     = 30
	daily10DefaultTimeout = 10 * time.Minute
)

type daily10Question struct {
	Question    string   `json:"question"`
	Options     []string `json:"options"`
	Answer      int      `json:"answer"`
	Explanation string   `json:"explanation"`
	Sources     []string `json:"sources"`
}

type daily10Result struct {
	Questions []daily10Question `json:"questions"`
}

type daily10Request struct {
	Mode             string   `json:"mode"`
	Day              string   `json:"day"`
	Revision         string   `json:"revision"`
	PreviousRevision string   `json:"previous_revision,omitempty"`
	ChangedPaths     []string `json:"changed_paths"`
	RecentChanges    []string `json:"recent_changes"`
	Guidance         []string `json:"guidance"`
	Guides           []string `json:"guides"`
	Exclude          []string `json:"exclude"`
	Avoid            []string `json:"avoid"`
	Count            int      `json:"count"`
	Instruction      string   `json:"instruction"`
	Output           string   `json:"output"`
}

// daily10Paths names the dedicated adapter and the private cache file.
func daily10Paths() (string, string, error) {
	adapter := os.Getenv("MW_DAILY10_ADAPTER")
	if !filepath.IsAbs(adapter) {
		return "", "", errors.New("set MW_DAILY10_ADAPTER to an absolute trusted adapter executable. Without it Daily 10 stays off")
	}
	file := os.Getenv("MW_DAILY10_FILE")
	if !filepath.IsAbs(file) {
		return "", "", errors.New("set MW_DAILY10_FILE to an absolute private cache path outside the repository")
	}
	return adapter, file, nil
}

// daily10Timeout bounds one whole generation: checkout, adapter and checks.
// MW_DAILY10_TIMEOUT takes a Go duration such as 5m.
func daily10Timeout() time.Duration {
	if d, err := time.ParseDuration(os.Getenv("MW_DAILY10_TIMEOUT")); err == nil && d > 0 {
		return d
	}
	return daily10DefaultTimeout
}

func daily10Command(ctx context.Context, s *ledger.Store, p runner.Project, w io.Writer, args []string) error {
	adapter, file, err := daily10Paths()
	if err != nil {
		return err
	}
	switch {
	case len(args) == 0 || len(args) == 1 && args[0] == "run":
		if err := runDaily10(ctx, s, p, adapter, file, true); err != nil {
			return err
		}
	case len(args) == 1 && args[0] == "show":
	default:
		return errors.New("mw daily10 [run|show]")
	}
	f, err := dashboard.ReadDaily10(file)
	if err != nil {
		return err
	}
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(dashboard.Daily10Public(f, time.Now()))
}

// daily10Loop runs Daily 10 from mw loop. It asks at most once a day, also
// when main did not change, and retries a failed day after an hour.
func daily10Loop(stop context.Context, s *ledger.Store, p runner.Project, every time.Duration) {
	for stop.Err() == nil {
		if adapter, file, err := daily10Paths(); err == nil {
			if err := runDaily10(stop, s, p, adapter, file, false); err != nil && stop.Err() == nil {
				fmt.Fprintln(os.Stderr, "Daily 10:", err)
			}
		}
		select {
		case <-stop.Done():
			return
		case <-time.After(every):
		}
	}
}

// daily10Pauser is the pause switch Daily 10 respects. *ledger.Store
// implements it in mw loop; tests pass a stand-in so no database is needed.
type daily10Pauser interface {
	Paused(context.Context) (bool, error)
}

// runDaily10 asks the adapter at most once per day. A cached set for today
// stays. A failed or timed-out attempt is recorded, keeps the previous set
// and is retried after an hour, or at once by mw daily10. The lock is held
// for at most one bounded generation, so concurrent loops never stall.
func runDaily10(ctx context.Context, s daily10Pauser, p runner.Project, adapter, file string, force bool) error {
	unlock, err := daily10Lock(file)
	if err != nil {
		return err
	}
	defer unlock()
	f, err := dashboard.ReadDaily10(file)
	if err != nil {
		return err
	}
	now := time.Now()
	today := now.Format(time.DateOnly)
	if f.Set != nil && f.Set.Day == today && !force {
		return nil
	}
	if !force && f.Failed != nil && f.Failed.Day == today {
		if at, e := time.Parse(time.RFC3339, f.Failed.At); e == nil && now.Sub(at) < daily10RetryAfter {
			return nil
		}
	}
	if paused, err := s.Paused(ctx); err != nil || paused {
		return err
	}
	limit := daily10Timeout()
	gen, cancel := context.WithTimeout(ctx, limit)
	set, conflicts, err := generateDaily10(gen, p, adapter, f, today, daily10Avoid(f))
	timedOut := errors.Is(gen.Err(), context.DeadlineExceeded)
	cancel()
	// A conflicting guide is reported once, also on a failed day.
	if ctx.Err() == nil {
		reportDaily10Conflicts(&f, conflicts)
	}
	if err != nil {
		// A stopping loop is not a failed day.
		if ctx.Err() != nil {
			return err
		}
		if timedOut {
			err = fmt.Errorf("adapter did not finish within %s: %w", limit, err)
		}
		f.Failed = &dashboard.Daily10Failure{Day: today, At: time.Now().Format(time.RFC3339)}
		return errors.Join(err, writeDaily10(file, f))
	}
	f.Set = set
	f.Failed = nil
	f.Recent = append(f.Recent, recentIDs(set)...)
	if len(f.Recent) > daily10KeepRecent {
		f.Recent = f.Recent[len(f.Recent)-daily10KeepRecent:]
	}
	return writeDaily10(file, f)
}

// generateDaily10 checks out main into a disposable directory, asks the
// adapter there and keeps the set only when every check passes. Project code
// is never executed: only git reads the bare repository.
func generateDaily10(ctx context.Context, p runner.Project, adapter string, prev dashboard.Daily10File, today string, avoid []string) (*dashboard.Daily10Set, []dashboard.Daily10Conflict, error) {
	base, err := p.Base(ctx)
	if err != nil {
		return nil, nil, err
	}
	docs := readDaily10Docs(ctx, p.Repo, base)
	req := daily10Request{Mode: "daily-10", Day: today, Revision: base, ChangedPaths: []string{}, RecentChanges: []string{},
		Guidance: []string{}, Guides: []string{}, Exclude: []string{}, Avoid: avoid, Count: daily10Count, Instruction: daily10Instruction, Output: daily10Output}
	if req.Avoid == nil {
		req.Avoid = []string{}
	}
	if prev.Set != nil && prev.Set.Revision != "" && prev.Set.Revision != base {
		req.PreviousRevision = prev.Set.Revision
		req.ChangedPaths = daily10Changed(ctx, p.Repo, prev.Set.Revision, base)
	}
	for _, path := range daily10GuidancePaths(p) {
		if flowGitObject(ctx, p.Repo, base, path) != "" && (docs == nil || !docs.Excluded[path]) {
			req.Guidance = append(req.Guidance, path)
		}
	}
	var conflicts []dashboard.Daily10Conflict
	if docs != nil {
		conflicts = docs.Conflicts
		req.Guides = daily10Sorted(docs.Current)
		req.Exclude = daily10Sorted(docs.Excluded)
		if len(req.Guides) > 0 {
			req.Instruction += " " + daily10GuideInstruction
		}
	}
	if subjects, err := gitops.ReadMirror(ctx, p.Repo)("", "log", "-8", "--format=%s", base); err == nil {
		for _, line := range strings.Split(subjects, "\n") {
			if line != "" && flowText(line, 200) && len(req.RecentChanges) < 8 {
				req.RecentChanges = append(req.RecentChanges, line)
			}
		}
	}
	input, err := json.Marshal(req)
	if err != nil {
		return nil, conflicts, err
	}
	out, revision, err := runAdapter(ctx, p, adapter, base, bytes.NewReader(input), "Daily 10 failed", "MW_ADAPTER_MODE=daily-10")
	if err != nil {
		return nil, conflicts, err
	}
	if out.Len() > 1<<20 {
		return nil, conflicts, errors.New("adapter output exceeds 1 MiB")
	}
	res, err := readDaily10Result(out)
	if err != nil {
		return nil, conflicts, err
	}
	questions, err := checkDaily10Docs(ctx, p.Repo, revision, res.Questions, avoid, docs)
	if err != nil {
		return nil, conflicts, err
	}
	return &dashboard.Daily10Set{Day: today, Revision: revision, GeneratedAt: time.Now().UTC().Format(time.RFC3339), Questions: questions}, conflicts, nil
}

// readDaily10Result accepts exactly one JSON object with known fields.
func readDaily10Result(r io.Reader) (daily10Result, error) {
	var res daily10Result
	dec := json.NewDecoder(r)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&res); err != nil {
		return res, fmt.Errorf("malformed Daily 10 result: %w", err)
	}
	if dec.Decode(new(any)) != io.EOF {
		return res, errors.New("malformed Daily 10 result: expected a single JSON object")
	}
	return res, nil
}

// checkDaily10 validates the whole set. One bad question rejects the set, so
// a partial answer is never cached and the previous set stays visible.
func checkDaily10(ctx context.Context, repo, revision string, got []daily10Question, avoid []string) ([]dashboard.Daily10Question, error) {
	return checkDaily10Docs(ctx, repo, revision, got, avoid, nil)
}

// checkDaily10Docs also applies a documentation review made at this exact
// revision. Without one it checks exactly like checkDaily10.
func checkDaily10Docs(ctx context.Context, repo, revision string, got []daily10Question, avoid []string, docs *daily10Docs) ([]dashboard.Daily10Question, error) {
	if docs != nil && docs.Revision != revision {
		return nil, errors.New("the guide review is for another revision than the one checked out")
	}
	if len(got) != daily10Count {
		return nil, fmt.Errorf("expected %d questions, got %d", daily10Count, len(got))
	}
	seen := map[string]bool{}
	out := make([]dashboard.Daily10Question, 0, len(got))
	for i, q := range got {
		if !flowText(q.Question, 300) || strings.ContainsAny(q.Question, "\n\r") {
			return nil, fmt.Errorf("question %d: missing or too long", i+1)
		}
		if len(q.Options) < 3 || len(q.Options) > 4 {
			return nil, fmt.Errorf("question %d: needs 3 or 4 options", i+1)
		}
		// Options are compared without case or spacing, in any order.
		distinct := map[string]bool{}
		for j, opt := range q.Options {
			if !flowText(opt, 200) || strings.ContainsAny(opt, "\n\r") {
				return nil, fmt.Errorf("question %d option %d: missing or too long", i+1, j+1)
			}
			norm := strings.ToLower(strings.Join(strings.Fields(opt), " "))
			if distinct[norm] {
				return nil, fmt.Errorf("question %d: duplicate options", i+1)
			}
			distinct[norm] = true
		}
		if q.Answer < 0 || q.Answer >= len(q.Options) {
			return nil, fmt.Errorf("question %d: answer index out of range", i+1)
		}
		if !flowText(q.Explanation, 600) {
			return nil, fmt.Errorf("question %d: missing or too long explanation", i+1)
		}
		for _, text := range append([]string{q.Question, q.Explanation}, q.Options...) {
			if daily10Unsafe(text) {
				return nil, fmt.Errorf("question %d: unsafe text", i+1)
			}
		}
		if len(q.Sources) < 1 || len(q.Sources) > 3 {
			return nil, fmt.Errorf("question %d: needs 1 to 3 sources", i+1)
		}
		sources := make([]dashboard.Daily10Source, 0, len(q.Sources))
		for _, s := range q.Sources {
			src, err := checkDaily10Source(ctx, repo, revision, s)
			if err != nil {
				return nil, fmt.Errorf("question %d source %q: %w", i+1, s, err)
			}
			sources = append(sources, src)
		}
		if err := docs.check(ctx, repo, revision, sources); err != nil {
			return nil, fmt.Errorf("question %d: %w", i+1, err)
		}
		id := daily10ID(q)
		if seen[id] || slices.Contains(avoid, id) {
			return nil, fmt.Errorf("question %d: repeats an earlier question", i+1)
		}
		seen[id] = true
		out = append(out, dashboard.Daily10Question{ID: id, Question: q.Question, Options: q.Options, Answer: q.Answer, Explanation: q.Explanation, Sources: sources})
	}
	return out, nil
}

// daily10Unsafe reports text that would leak code, private paths, prompts or
// secrets. The dashboard shows every field it is called on.
func daily10Unsafe(text string) bool {
	lower := strings.ToLower(text)
	for _, leak := range daily10TextLeaks {
		if strings.Contains(lower, strings.ToLower(leak)) {
			return true
		}
	}
	return false
}

// checkDaily10Source parses "path:line", rejects secret-looking names and
// checks the file and the line against that revision with git only.
func checkDaily10Source(ctx context.Context, repo, revision, ref string) (dashboard.Daily10Source, error) {
	path, lineStr, hasLine := strings.Cut(ref, ":")
	path = strings.TrimSuffix(path, "/")
	if !flowPathOK(path) {
		return dashboard.Daily10Source{}, errors.New("not a repository path")
	}
	base := strings.ToLower(filepath.Base(path))
	for _, bad := range daily10SecretNames {
		if strings.Contains(base, bad) {
			return dashboard.Daily10Source{}, errors.New("names a private or secret file")
		}
	}
	if flowGitObject(ctx, repo, revision, path) != "blob" {
		return dashboard.Daily10Source{}, errors.New("not a file on this revision")
	}
	line := 0
	if hasLine {
		n, err := strconv.Atoi(lineStr)
		if err != nil || n < 1 {
			return dashboard.Daily10Source{}, errors.New("line is not a positive number")
		}
		lines, err := daily10Lines(ctx, repo, revision, path)
		if err != nil {
			return dashboard.Daily10Source{}, errors.New("the file could not be read to check the line")
		}
		if n > lines {
			return dashboard.Daily10Source{}, errors.New("line is past the end of the file")
		}
		line = n
	}
	return dashboard.Daily10Source{Path: path, Line: line}, nil
}

// daily10Lines counts the lines of a file on a revision as editors number
// them: a final newline ends the last line and an empty file has none. The
// blob is streamed from git, so a large file is counted too, never skipped.
func daily10Lines(ctx context.Context, repo, revision, path string) (int, error) {
	cmd := exec.CommandContext(ctx, "git", "--no-replace-objects", "--git-dir="+repo, "cat-file", "blob", revision+":"+path)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "LC_ALL=C", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null"}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return 0, err
	}
	if err = cmd.Start(); err != nil {
		return 0, err
	}
	lines, last := 0, byte('\n')
	buf := make([]byte, 64<<10)
	for {
		n, rerr := out.Read(buf)
		if n > 0 {
			lines += bytes.Count(buf[:n], []byte{'\n'})
			last = buf[n-1]
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			cmd.Wait()
			return 0, rerr
		}
	}
	if err = cmd.Wait(); err != nil {
		return 0, err
	}
	if last != '\n' {
		lines++
	}
	return lines, nil
}

// daily10Changed lists paths that changed since the previous set, capped
// like discovery.
func daily10Changed(ctx context.Context, repo, old, revision string) []string {
	paths := []string{}
	if old == "" || old == revision {
		return paths
	}
	out, err := gitops.ReadMirror(ctx, repo)("", "diff", "--name-only", "--no-renames", old, revision, "--")
	if err != nil {
		return paths
	}
	for _, line := range strings.Split(out, "\n") {
		if line != "" && len(paths) < 200 {
			paths = append(paths, line)
		}
	}
	return paths
}

// daily10Avoid is the avoid list for the next request: recent questions and
// the set being replaced, which is the likeliest repeat on an unchanged day
// and on a forced same-day run.
func daily10Avoid(f dashboard.Daily10File) []string {
	avoid := slices.Clone(f.Recent)
	if f.Set != nil {
		for _, id := range recentIDs(f.Set) {
			if !slices.Contains(avoid, id) {
				avoid = append(avoid, id)
			}
		}
	}
	return avoid
}

// daily10ID depends only on the question content, so a repeated question
// keeps its id and stays on the avoid list.
func daily10ID(q daily10Question) string {
	data, _ := json.Marshal([]any{strings.ToLower(q.Question), q.Options})
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:8])
}

func recentIDs(set *dashboard.Daily10Set) []string {
	ids := make([]string, 0, len(set.Questions))
	for _, q := range set.Questions {
		ids = append(ids, q.ID)
	}
	return ids
}

// daily10Lock serializes generation across concurrent loops.
func daily10Lock(file string) (func(), error) {
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(file+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		f.Close()
		return nil, err
	}
	return func() { f.Close() }, nil
}

// writeDaily10 replaces the cache atomically with mode 0600.
func writeDaily10(file string, f dashboard.Daily10File) error {
	data, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	if old, err := os.ReadFile(file); err == nil && bytes.Equal(old, data) {
		return nil
	}
	tmp, err := os.CreateTemp(filepath.Dir(file), ".mw-daily10-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err = tmp.Write(data); err == nil {
		err = tmp.Chmod(0o600)
	}
	if err == nil {
		err = tmp.Sync()
	}
	if e := tmp.Close(); err == nil {
		err = e
	}
	if err != nil {
		return err
	}
	return os.Rename(tmp.Name(), file)
}
