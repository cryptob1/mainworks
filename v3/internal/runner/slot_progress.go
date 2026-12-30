package runner

import (
	"context"
	"errors"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"mainworks.local/v3/internal/job"
	"mainworks.local/v3/internal/ledger"
)

// trustedTestAdapter reports whether TestRunner is a direct invocation of an
// operator-owned mw-test binary outside the candidate repository, with no
// shell chaining or substitution that could expose MW_TEST_PROGRESS to
// candidate code.
func (p Project) trustedTestAdapter() bool {
	return isTrustedMWTest(p.TestRunner, p.Repo)
}

// containedAdapter reports whether the given stage command is a direct
// operator-owned mw-test outside the candidate repository that is also
// explicitly configured for per-job cgroup memory containment via
// -cgroup-parent. Only this operator configuration lets the Coordinator
// honor the adapter's verified-OOM wire code: a runner that ran candidate
// code directly could otherwise let that code mint a verified OOM with a
// self-chosen exit status.
func containedAdapter(script, repo string) bool {
	if !isTrustedMWTest(script, repo) {
		return false
	}
	words, ok := splitSafeShellWords(script)
	if !ok {
		return false
	}
	for i, w := range words {
		if w == "--" {
			break // everything past the separator is the job's own argument
		}
		bare := strings.TrimLeft(w, "-")
		if bare == "cgroup-parent" && i+1 < len(words) && !strings.HasPrefix(words[i+1], "-") {
			return true
		}
		if strings.HasPrefix(bare, "cgroup-parent=") && strings.TrimPrefix(bare, "cgroup-parent=") != "" {
			return true
		}
	}
	return false
}

func (p Project) containedTestAdapter() bool {
	return p.legacyTestProgress || containedAdapter(p.TestRunner, p.Repo)
}

func isTrustedMWTest(script, repo string) bool {
	words, ok := splitSafeShellWords(script)
	if !ok || len(words) == 0 {
		return false
	}
	i := 0
	for i < len(words) && strings.HasPrefix(words[i], "PATH=") {
		i++
	}
	if i < len(words) && words[i] == "exec" {
		i++
	}
	if i >= len(words) {
		return false
	}
	exe := words[i]
	if !filepath.IsAbs(exe) || filepath.Clean(exe) != exe || filepath.Base(exe) != "mw-test" {
		return false
	}
	if repo != "" {
		if rel, err := filepath.Rel(filepath.Clean(repo), exe); err == nil && filepath.IsLocal(rel) {
			return false
		}
	}
	return true
}

func splitSafeShellWords(s string) ([]string, bool) {
	var words []string
	var cur strings.Builder
	inWord := false
	i := 0
	for i < len(s) {
		c := s[i]
		if c == ' ' || c == '\t' {
			if inWord {
				words = append(words, cur.String())
				cur.Reset()
				inWord = false
			}
			i++
			continue
		}
		if c == '\'' {
			inWord = true
			i++
			closed := false
			for i < len(s) {
				if s[i] == '\'' {
					i++
					closed = true
					break
				}
				cur.WriteByte(s[i])
				i++
			}
			if !closed {
				return nil, false
			}
			continue
		}
		if c == '"' {
			inWord = true
			i++
			closed := false
			for i < len(s) {
				if s[i] == '"' {
					i++
					closed = true
					break
				}
				if s[i] == '$' || s[i] == '`' || s[i] == '\\' {
					return nil, false
				}
				cur.WriteByte(s[i])
				i++
			}
			if !closed {
				return nil, false
			}
			continue
		}
		if c == '\\' {
			if i+1 >= len(s) || s[i+1] == '\n' || s[i+1] == '\r' {
				return nil, false
			}
			inWord = true
			cur.WriteByte(s[i+1])
			i += 2
			continue
		}
		if strings.ContainsRune(";&|()<>`$\n\r#", rune(c)) {
			return nil, false
		}
		inWord = true
		cur.WriteByte(c)
		i++
	}
	if inWord {
		words = append(words, cur.String())
	}
	return words, true
}

// The adapter alone decides whether another placement is safe. The
// Coordinator observes progress but never repeats a TestRunner command.
func (project Project) runTestCommand(ctx context.Context, cmd *exec.Cmd, path string, start time.Time, a ledger.Assignment, s *ledger.Store, r *ledger.Result) error {
	done := make(chan struct{})
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		if s == nil {
			return
		}
		ticker := time.NewTicker(200 * time.Millisecond)
		defer ticker.Stop()
		var last int64
		admitted := false
		for {
			select {
			case <-done:
				return
			case <-ctx.Done():
				return
			case <-ticker.C:
				now := time.Now().UnixMilli()
				p, ok := job.ReadTestProgress(path, start.UnixMilli(), now)
				if !ok {
					continue
				}
				waiting := p.Waiting
				if p.Attempt == 0 {
					// The adapter cleared Attempt after a host declined the
					// placement. That transient is not execution: re-arm the
					// fence so a pure capacity wait can never look admitted.
					if admitted && waiting != 0 && s.TestAdmission(ctx, a, false) == nil {
						admitted = false
					}
				} else {
					waiting = 0
					// Admit only on a trusted positive admission signal: the
					// supervisor's verified start frame. Attempt alone is a
					// timing value and a declined placement can be refused
					// arbitrarily slowly, so no delay can separate it from
					// execution. The approved migration wrapper is different:
					// its contract reports Attempt only after its own trusted
					// post-admission marker, so its live attempt is the signal.
					if !admitted && (p.Started || project.legacyTestProgress) && s.TestAdmission(ctx, a, true) == nil {
						admitted = true
					}
				}
				if waiting != last && s.TestWait(ctx, a, waiting) == nil {
					last = waiting
				}
			}
		}
	}()
	err := job.RunGrace(cmd, 6*time.Second)
	end := time.Now().UnixMilli()
	close(done)
	<-stopped
	p, ok := job.ReadTestProgress(path, start.UnixMilli(), end)
	if ok {
		var timing ledger.TestTiming
		if p.Waiting != 0 {
			timing.WaitMS = end - p.Waiting
		}
		if p.Attempt != 0 {
			if p.Waiting != 0 {
				timing.WaitMS = p.Attempt - p.Waiting
			}
			execution := end - p.Attempt
			timing.ExecutionMS = &execution
		}
		var exit *exec.ExitError
		if ctx.Err() == nil && p.Revision == r.Candidate && r.Candidate != "" && errors.As(err, &exit) {
			switch {
			case p.Cause == job.ExecutionTimeout && exit.ExitCode() == job.TestTimeoutExit:
				limit, bounded := ctx.Deadline()
				if !bounded || p.Deadline <= limit.Add(-150*time.Millisecond).UnixMilli() {
					r.Outcome = job.ExecutionTimeout
					timing.Cause = p.Cause
					execution := p.Deadline - p.Attempt
					timing.ExecutionMS = &execution
					r.Detail += "\nTest Runner execution timeout. Unfinished cases are unjudged. Review the execution budget before rerunning.\n"
				}
			case exit.ExitCode() == 75 && p.Cause == job.MemoryShortage:
				timing.Cause = p.Cause
				r.Detail += "\nInsufficient host memory before launch. No test verdict.\n"
			case (exit.ExitCode() == 75 && !project.legacyTestProgress || exit.ExitCode() == job.CgroupOOMExit && project.containedTestAdapter()) && p.Cause == job.OutOfMemory:
				timing.Cause = p.Cause
				r.Detail += "\nTest Runner OOM kill. Unfinished cases are unjudged.\n"
			}
		}
		busy := p.Waiting != 0 && p.Attempt == 0 && ((p.Busy && errors.As(err, &exit) && exit.ExitCode() == 76) || ctx.Err() == context.DeadlineExceeded)
		// Only the first all-busy report of a fresh assignment is uncharged,
		// exactly like the custom runner guard. Later reports stay retries,
		// so a permanently full host or a leaked lock parks at the limit.
		if busy && !a.Slot && a.Retries == 0 {
			r.Outcome = "slot"
		}
		r.TestTiming = &timing
	}
	if ctx.Err() == context.Canceled {
		r.Outcome = "retry"
		r.Detail += "\nTest Runner cancelled. Unfinished cases are unjudged.\n"
	} else if err != nil && r.Outcome == "retry" && (r.TestTiming == nil || r.TestTiming.Cause == "") {
		var ex *exec.ExitError
		if !errors.As(err, &ex) || ex.ExitCode() != 1 && ex.ExitCode() != 76 && ex.ExitCode() != gateNestedNeeded {
			r.Detail += "\nTest Runner interrupted. Cause unconfirmed, no test verdict.\n"
		}
	}
	return err
}

// testCollectMargin matches mw-test's post-deadline collection and cleanup
// window so the Coordinator does not SIGKILL the adapter before it records
// an attested execution timeout. Short deadlines reserve up to half of the
// remaining budget so bounded tests still have time to start and collect.
const testCollectMargin = 5 * time.Second

func testDeadlineMargin(remaining time.Duration) time.Duration {
	if remaining <= 300*time.Millisecond {
		return 150 * time.Millisecond
	}
	return min(testCollectMargin, remaining/2)
}
