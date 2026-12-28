package runner

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestExecutionDeadlineLedger(t *testing.T) {
	for _, tc := range []struct {
		name, cause, code, outcome, stage string
	}{
		{"hung", "execution-timeout", "78", "execution-timeout", "queued"},
		{"memory", "memory-shortage", "75", "retry", "queued"},
		{"oom", "oom", "75", "retry", "queued"},
		{"cancel", "", "75", "retry", "queued"},
		{"unknown", "", "78", "retry", "queued"},
		{"ordinary", "", "1", "failed", "rework"},
		{"progress", "", "0", "passed", "review"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, _ := fixture(t)
			adapter := filepath.Join(t.TempDir(), "mw-test")
			entered := filepath.Join(t.TempDir(), "entered")
			body := `#!/bin/sh
echo 'execution-timeout OOMKilled ALL TESTS PASSED'
now=$(date +%s%3N)
sleep .05
cause=` + shellQuote(tc.cause) + `
case "$cause" in
execution-timeout) printf '{"Attempt":%s,"Deadline":%s,"Revision":"%s","Cause":"execution-timeout"}' "$now" "$(date +%s%3N)" "$MW_REVISION" > "$MW_TEST_PROGRESS";;
memory-shortage) printf '{"Revision":"%s","Cause":"memory-shortage"}' "$MW_REVISION" > "$MW_TEST_PROGRESS";;
oom) printf '{"Attempt":%s,"Revision":"%s","Cause":"oom"}' "$now" "$MW_REVISION" > "$MW_TEST_PROGRESS";;
*) printf '{"Attempt":%s}' "$now" > "$MW_TEST_PROGRESS";;
esac
printf '{"revision":"%s","complete":true,"suites":[{"id":"unit","status":"passed","passed":1}]}' "$MW_REVISION" > "$MW_TEST_SUMMARY"
`
			if tc.name == "cancel" {
				body += ": > " + shellQuote(entered) + "; sleep 20\n"
			}
			body += "exit " + tc.code + "\n"
			if err := os.WriteFile(adapter, []byte(body), 0700); err != nil {
				t.Fatal(err)
			}
			p.TestRunner = shellQuote(adapter)
			p.Builder = `echo change > item; git add item; git -c user.name=Builder -c user.email=b@localhost commit -qm change`
			s := nestedDispatchStore(t, p)
			w, err := s.Create(t.Context(), tc.name, "verify exact candidate", 1, 1)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = p.Step(t.Context(), s, w.ID); err != nil {
				t.Fatal(err)
			}
			stepCtx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if tc.name == "cancel" {
				go func() {
					for stepCtx.Err() == nil {
						if _, err := os.Stat(entered); err == nil {
							cancel()
							return
						}
						time.Sleep(10 * time.Millisecond)
					}
				}()
			}
			r, err := p.Step(stepCtx, s, w.ID)
			if err != nil || r.Outcome != tc.outcome || r.Candidate == "" {
				t.Fatalf("result %+v error %v", r, err)
			}
			got, err := s.Preview(t.Context(), w.ID)
			if err != nil || got.Stage != tc.stage || got.Parked() != (tc.name == "hung") || (got.Failures != 0) != (tc.name == "ordinary") {
				t.Fatalf("work %+v error %v", got, err)
			}
			state, err := s.State(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			e := state.Events[len(state.Events)-1]
			if e.Action != tc.outcome || e.Revision != r.Candidate || e.TestTiming == nil || e.TestTiming.Cause != tc.cause {
				t.Fatalf("event %+v", e)
			}
			if tc.name == "hung" {
				if !strings.Contains(e.Detail, "Unfinished cases are unjudged") || !strings.Contains(e.Detail, "Outcome: INCOMPLETE") || r.Suites != nil || r.Flows != nil {
					t.Fatal(e.Detail)
				}
				if id, err := s.Next(t.Context()); err != nil || id != 0 {
					t.Fatalf("automatic repeat %d: %v", id, err)
				}
			}
			if tc.name == "cancel" {
				if !strings.Contains(e.Detail, "Test Runner cancelled. Unfinished cases are unjudged.") || !strings.Contains(e.Detail, "Outcome: INCOMPLETE") {
					t.Fatal(e.Detail)
				}
			}
			if tc.name == "unknown" && !strings.Contains(e.Detail, "Cause unconfirmed, no test verdict.") {
				t.Fatal(e.Detail)
			}
		})
	}
}

// Regression for the Coordinator-bound deadline path: when the project time
// limit binds ahead of the adapter's -timeout and Docker CLI calls add real
// latency, the trusted mw-test adapter still attests execution-timeout through
// the ledger and cleans up the container and all descendants.
func TestCoordinatorDeadlineLatencyTimeout(t *testing.T) {
	p, _ := fixture(t)
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, "mw-test")
	lock := filepath.Join(dir, "mw-test.lock")
	build := exec.Command("go", "build", "-ldflags", "-X main.admissionLock="+lock, "-o", bin, "./cmd/mw-test")
	build.Dir = root
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build mw-test: %v: %s", err, out)
	}
	shim := filepath.Join(dir, "shim")
	if err := os.MkdirAll(shim, 0700); err != nil {
		t.Fatal(err)
	}
	stateDir := filepath.Join(dir, "state")
	if err := os.MkdirAll(stateDir, 0700); err != nil {
		t.Fatal(err)
	}
	invocations := filepath.Join(stateDir, "invocations")
	childLock := filepath.Join(stateDir, "child.lock")
	put := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(shim, name), []byte(body), 0700); err != nil {
			t.Fatal(err)
		}
	}
	put("df", "#!/bin/sh\necho \"d 1 1 99999999\"\n")
	put("awk", "#!/bin/sh\ncase \"$2\" in /proc/meminfo) echo 99999999;; /proc/pressure/io) echo 0;; *) exec /usr/bin/awk \"$@\";; esac\n")
	put("docker", `#!/bin/bash
sleep 0.05
echo "$@" >> `+shellQuote(invocations)+`
state=`+shellQuote(stateDir)+`
case "$1" in
image) echo ready;;
inspect)
  cat "$state/${!#}.state";;
kill)
  name=${!#}
  kill -KILL -- "-$(cat "$state/$name.pid")" || exit 1;;
rm)
  name=${!#}
  if [[ -f "$state/$name.pid" ]]; then kill -KILL -- "-$(cat "$state/$name.pid")" 2>/dev/null || :; fi
  exit 0;;
run)
  while [[ "$1" != -c ]]; do
    if [[ "$1" == --name ]]; then name=$2; fi
    case "$1" in MW_REVISION=*|MW_REUSED_SUITES=*) export "$1";; esac
    shift
  done
  args=("${@//\/tmp\/src/$state/work}")
  echo 'true false 0' > "$state/$name.state"
  exec 3<&0
  setsid /bin/sh "${args[@]}" <&3 &
  child=$!
  echo "$child" > "$state/$name.pid"
  wait "$child"
  rc=$?
  echo "false false $rc" > "$state/$name.state"
  exit "$rc";;
*) exit 2;;
esac
`)
	pin := "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	hung := "flock " + shellQuote(childLock) + " sleep 60 & wait"
	p.Seconds = 3
	p.Builder = `echo change > item; git add item; git -c user.name=Builder -c user.email=b@localhost commit -qm change`
	p.TestRunner = "PATH=" + shellQuote(shim+":/usr/local/bin:/usr/bin:/bin") + " exec " + shellQuote(bin) +
		" -hosts local -image " + pin + " -timeout 30s -- " + shellQuote(hung)
	if !p.trustedTestAdapter() {
		t.Fatal("real mw-test adapter must take the trusted path")
	}
	s := nestedDispatchStore(t, p)
	w, err := s.Create(t.Context(), "coordinator deadline", "verify exact candidate", 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = p.Step(t.Context(), s, w.ID); err != nil {
		t.Fatal(err)
	}
	r, err := p.Step(t.Context(), s, w.ID)
	if err != nil || r.Outcome != "execution-timeout" || r.Candidate == "" {
		t.Fatalf("result %+v error %v", r, err)
	}
	if r.Suites != nil || r.Flows != nil {
		t.Fatalf("unexpected suites/flows on timeout: %+v %+v", r.Suites, r.Flows)
	}
	got, err := s.Preview(t.Context(), w.ID)
	if err != nil || got.Stage != "queued" || !got.Parked() || got.Failures != 0 {
		t.Fatalf("work %+v error %v", got, err)
	}
	if id, err := s.Next(t.Context()); err != nil || id != 0 {
		t.Fatalf("automatic repeat %d: %v", id, err)
	}
	state, err := s.State(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	e := state.Events[len(state.Events)-1]
	if e.Action != "execution-timeout" || e.Revision != r.Candidate || e.TestTiming == nil ||
		e.TestTiming.Cause != "execution-timeout" || e.TestTiming.ExecutionMS == nil || *e.TestTiming.ExecutionMS <= 0 {
		t.Fatalf("event %+v", e)
	}
	if !strings.Contains(e.Detail, "Unfinished cases are unjudged") ||
		strings.Contains(e.Detail, "Cause unconfirmed") {
		t.Fatalf("unexpected timeout report: detail=%s", e.Detail)
	}
	dash, _, err := s.Dashboard(t.Context(), false, "")
	if err != nil {
		t.Fatal(err)
	}
	if de := dash.Events[len(dash.Events)-1]; !strings.Contains(de.Summary, "Unfinished cases are unjudged") {
		t.Fatalf("unexpected dashboard timeout summary: %+v", de)
	}
	calls, err := os.ReadFile(invocations)
	if err != nil || !bytes.Contains(calls, []byte("rm --force mw-test-")) {
		t.Fatalf("missing forced container removal: err=%v calls=%s", err, calls)
	}
	if err := exec.Command("flock", "-w", "1", childLock, "true").Run(); err != nil {
		t.Fatalf("surviving test descendant: %v", err)
	}
}
