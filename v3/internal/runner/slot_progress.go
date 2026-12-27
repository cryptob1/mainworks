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
func runTestCommand(ctx context.Context, cmd *exec.Cmd, path string, start time.Time, a ledger.Assignment, s *ledger.Store, r *ledger.Result) error {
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
		for {
			select {
			case <-done:
				return
			case <-ctx.Done():
				return
			case <-ticker.C:
				p, ok := job.ReadTestProgress(path, start.UnixMilli(), time.Now().UnixMilli())
				if !ok {
					continue
				}
				waiting := p.Waiting
				if p.Attempt != 0 {
					waiting = 0
				}
				if waiting != last && s.TestWait(ctx, a, waiting) == nil {
					last = waiting
				}
			}
		}
	}()
	err := job.Run(cmd)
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
		busy := p.Waiting != 0 && p.Attempt == 0 && ((p.Busy && errors.As(err, &exit) && exit.ExitCode() == 76) || ctx.Err() == context.DeadlineExceeded)
		// Only the first all-busy report of a fresh assignment is uncharged,
		// exactly like the custom runner guard. Later reports stay retries,
		// so a permanently full host or a leaked lock parks at the limit.
		if busy && !a.Slot && a.Retries == 0 {
			r.Outcome = "slot"
		}
		r.TestTiming = &timing
	}
	return err
}
