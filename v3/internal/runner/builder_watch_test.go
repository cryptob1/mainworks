package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"mainworks.local/v3/internal/ledger"
	"mainworks.local/v3/internal/pgtest"
)

type syncWatchBuf struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncWatchBuf) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncWatchBuf) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func (b *syncWatchBuf) Reset() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.buf.Reset()
}

func useWatchStubs(t *testing.T, host, gen string, genErr error, renew time.Duration) *syncWatchBuf {
	t.Helper()
	oldID, oldEvery, oldLog := localIdentity, builderRenewEvery, builderWatchLog
	buf := &syncWatchBuf{}
	localIdentity = func() (string, string, error) { return host, gen, genErr }
	builderRenewEvery = renew
	builderWatchLog = buf
	t.Cleanup(func() {
		localIdentity, builderRenewEvery, builderWatchLog = oldID, oldEvery, oldLog
	})
	return buf
}

func watchProcessAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

func readWatchPID(t *testing.T, path string) int {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || pid <= 0 {
		t.Fatalf("invalid pid in %s: %q %v", path, data, err)
	}
	return pid
}

func waitWatchCond(t *testing.T, limit time.Duration, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(limit)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func writeWatchAccounts(t *testing.T, path string, names ...string) {
	t.Helper()
	host, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	m := map[string]Account{}
	for _, name := range names {
		m[name] = Account{
			Host:       host,
			Roles:      []string{"worker", "reviewer"},
			State:      "available",
			Slots:      1,
			ValidUntil: time.Now().Add(time.Hour),
		}
	}
	data, err := json.Marshal(m)
	if err == nil {
		err = os.WriteFile(path, data, 0600)
	}
	if err != nil {
		t.Fatal(err)
	}
}

// TestLocalBuilderCrashHelper runs a single Automatic step in a separate
// Coordinator process so the parent test can SIGKILL both the Coordinator and
// its Builder worker to exercise true hard-crash recovery.
func TestLocalBuilderCrashHelper(t *testing.T) {
	if os.Getenv("MW_CRASH_HELPER") != "1" {
		return
	}
	ctx := t.Context()
	data, err := os.ReadFile(os.Getenv("MW_HELPER_PROJECT"))
	if err != nil {
		t.Fatal(err)
	}
	var p Project
	if err := json.Unmarshal(data, &p); err != nil {
		t.Fatal(err)
	}
	id, err := strconv.ParseInt(os.Getenv("MW_HELPER_WORK_ID"), 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	useWatchStubs(t, os.Getenv("MW_HELPER_HOST"), os.Getenv("MW_HELPER_GEN"), nil, 100*time.Millisecond)
	s, err := ledger.Open(ctx, os.Getenv("MW_HELPER_DB"), os.Getenv("MW_HELPER_KEY"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	_, _ = p.Automatic(ctx, s, id)
}

func TestLocalBuilderHardCrashRecovery(t *testing.T) {
	ctx := t.Context()
	url := pgtest.URL(t)
	p, key := fixture(t)
	p.Seconds = 600
	p.BuilderSnapshots = true
	p.BuilderAccounts = []string{"local-a", "local-b"}
	p.ReviewAccounts = []string{"local-a", "local-b", "rev-c"}
	p.LocalBuilderAccounts = []string{"local-a", "local-b"}
	p.Registry = filepath.Join(t.TempDir(), "accounts.json")
	writeWatchAccounts(t, p.Registry, "local-a", "local-b", "rev-c")

	// LocalBuilderAccounts and BuilderSnapshots never alter policyKey.
	if key == "" {
		t.Fatal("unexpected empty policy key")
	}
	baseCopy := p
	baseCopy.BuilderSnapshots = false
	baseCopy.LocalBuilderAccounts = nil
	if p.policyKey() != baseCopy.policyKey() {
		t.Fatal("local Builder watch settings changed policy key")
	}
	key = p.policyKey()

	s, err := ledger.Open(ctx, url, key)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if s != nil {
			s.Close()
		}
	}()
	item, err := s.Create(ctx, "hard-crash", "recover scratch edits promptly", 0, 1)
	if err != nil {
		t.Fatal(err)
	}

	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)

	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	adapter := testShellQuote(scratchAdapter(t))

	startHelper := func(gen, marks string, expectResumed bool, line string) (*exec.Cmd, chan error, *bytes.Buffer) {
		t.Helper()
		if err := os.MkdirAll(marks, 0700); err != nil {
			t.Fatal(err)
		}
		resumeCheck := "test -z \"${MW_RESUMED:-}\""
		if expectResumed {
			resumeCheck = "test \"${MW_RESUMED:-}\" = 1 && grep -q attempt-1 README"
		}
		hp := p
		hp.Builder = strings.Join([]string{
			"set -e",
			resumeCheck,
			fmt.Sprintf("printf '%%s' \"$$\" > %s", testShellQuote(filepath.Join(marks, "builder.pid"))),
			"sleep 120 &",
			fmt.Sprintf("printf '%%s' \"$!\" > %s", testShellQuote(filepath.Join(marks, "child.pid"))),
			"scratch=\"$HOME/scratch\"",
			"cp -a . \"$scratch\"",
			fmt.Sprintf("printf '%s\\n' >> \"$scratch/README\"", line),
			fmt.Sprintf("python3 -I %s --once \"$scratch\"", adapter),
			fmt.Sprintf("touch %s", testShellQuote(filepath.Join(marks, "ready"))),
			"wait",
		}, "\n")
		projPath := filepath.Join(marks, "project.json")
		data, err := json.Marshal(hp)
		if err == nil {
			err = os.WriteFile(projPath, data, 0600)
		}
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(exe, "-test.run=^TestLocalBuilderCrashHelper$")
		cmd.Env = append(os.Environ(),
			"MW_CRASH_HELPER=1",
			"MW_HELPER_PROJECT="+projPath,
			"MW_HELPER_DB="+url,
			"MW_HELPER_KEY="+key,
			"MW_HELPER_WORK_ID="+strconv.FormatInt(item.ID, 10),
			"MW_HELPER_HOST=host-1",
			"MW_HELPER_GEN="+gen,
		)
		var out bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &out
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() { done <- cmd.Wait() }()
		deadline := time.After(30 * time.Second)
		for {
			if _, err := os.Stat(filepath.Join(marks, "ready")); err == nil {
				return cmd, done, &out
			}
			select {
			case err := <-done:
				t.Fatalf("crash helper exited early: %v\n%s", err, out.String())
			case <-deadline:
				_ = cmd.Process.Kill()
				<-done
				t.Fatalf("timed out waiting for crash helper:\n%s", out.String())
			case <-time.After(50 * time.Millisecond):
			}
		}
	}

	killHelper := func(cmd *exec.Cmd, done chan error, marks string) {
		t.Helper()
		builderPID := readWatchPID(t, filepath.Join(marks, "builder.pid"))
		childPID := readWatchPID(t, filepath.Join(marks, "child.pid"))
		// Simulate service cgroup teardown: SIGKILL Builder tree and Coordinator.
		_ = syscall.Kill(-builderPID, syscall.SIGKILL)
		_ = syscall.Kill(builderPID, syscall.SIGKILL)
		_ = syscall.Kill(childPID, syscall.SIGKILL)
		_ = cmd.Process.Kill()
		<-done
		waitWatchCond(t, 10*time.Second, "builder process cleanup", func() bool {
			return !watchProcessAlive(builderPID) && !watchProcessAlive(childPID)
		})
	}

	// 1. Start Coordinator 1 + native scratch Builder (attempt 1).
	marks1 := filepath.Join(t.TempDir(), "run1")
	cmd1, done1, _ := startHelper("boot-1/1001", marks1, false, "attempt-1")

	// Verify renewable short lease (<= 60s) and independent hard deadline.
	var expires1, hb1 time.Time
	if err := conn.QueryRow(ctx, "SELECT w.expires, b.heartbeat_until FROM mw3_work w JOIN mw3_builder_watch b ON b.work_id=w.id WHERE w.id=$1", item.ID).Scan(&expires1, &hb1); err != nil {
		killHelper(cmd1, done1, marks1)
		t.Fatalf("read watch row: %v", err)
	}
	if hb1.After(expires1) || time.Until(hb1) > 65*time.Second || time.Until(expires1) < 5*time.Minute {
		killHelper(cmd1, done1, marks1)
		t.Fatalf("bad lease bounds: hb=%v expires=%v", hb1, expires1)
	}
	time.Sleep(250 * time.Millisecond)
	var expires2, hb2 time.Time
	if err := conn.QueryRow(ctx, "SELECT w.expires, b.heartbeat_until FROM mw3_work w JOIN mw3_builder_watch b ON b.work_id=w.id WHERE w.id=$1", item.ID).Scan(&expires2, &hb2); err != nil {
		killHelper(cmd1, done1, marks1)
		t.Fatalf("re-read watch row: %v", err)
	}
	if !hb2.After(hb1) || !expires2.Equal(expires1) {
		killHelper(cmd1, done1, marks1)
		t.Fatalf("renewal should advance heartbeat without extending hard deadline: hb %v->%v expires %v->%v", hb1, hb2, expires1, expires2)
	}

	// Live assignment must never be stolen by another generation.
	logBuf := useWatchStubs(t, "host-1", "boot-1/1002", nil, 20*time.Second)
	if err := p.ReapLocalBuilders(ctx, s); err != nil {
		killHelper(cmd1, done1, marks1)
		t.Fatalf("reap live: %v", err)
	}
	if _, err := s.Claim(ctx, item.ID, time.Minute); err == nil {
		killHelper(cmd1, done1, marks1)
		t.Fatal("stole live Builder assignment")
	}

	// 2. Hard crash: kill worker and coordinator, restart coordinator.
	killHelper(cmd1, done1, marks1)
	s.Close()
	s, err = ledger.Open(ctx, url, key)
	if err != nil {
		t.Fatal(err)
	}

	// Expire the 60s heartbeat while the 10m hard deadline is still far away.
	if _, err := conn.Exec(ctx, "UPDATE mw3_builder_watch SET heartbeat_until=clock_timestamp()-interval '1 second' WHERE work_id=$1", item.ID); err != nil {
		t.Fatal(err)
	}

	// Ambiguous liveness must fail closed and surface the blocker:
	// (a) Same generation.
	localIdentity = func() (string, string, error) { return "host-1", "boot-1/1001", nil }
	logBuf.Reset()
	if err := p.ReapLocalBuilders(ctx, s); err != nil {
		t.Fatalf("same-generation reap error: %v", err)
	}
	if !strings.Contains(logBuf.String(), "worker stop unconfirmed, keeping hard deadline") {
		t.Fatalf("expected unconfirmed stop notice, got %q", logBuf.String())
	}
	// (b) Work lock still held.
	localIdentity = func() (string, string, error) { return "host-1", "boot-1/1002", nil }
	heldLock, err := p.lockWork(item.ID)
	if err != nil {
		t.Fatalf("take work lock: %v", err)
	}
	logBuf.Reset()
	if err := p.ReapLocalBuilders(ctx, s); err != nil {
		heldLock.Close()
		t.Fatalf("locked reap error: %v", err)
	}
	heldLock.Close()
	if !strings.Contains(logBuf.String(), "work lock still held, keeping hard deadline") {
		t.Fatalf("expected held-lock notice, got %q", logBuf.String())
	}
	// (c) Host/cgroup identity unavailable.
	localIdentity = func() (string, string, error) { return "", "", errors.New("cgroup unavailable") }
	if err := p.ReapLocalBuilders(ctx, s); err == nil {
		t.Fatal("expected error when local identity is unavailable")
	}

	// Confirm assignment was NOT expired by any ambiguous check.
	var stillFuture bool
	if err := conn.QueryRow(ctx, "SELECT expires > clock_timestamp() + interval '5 minutes' FROM mw3_work WHERE id=$1", item.ID).Scan(&stillFuture); err != nil || !stillFuture {
		t.Fatalf("ambiguous liveness shortened hard deadline: %v %v", stillFuture, err)
	}

	// 3. Confirmed retired generation reaps promptly (well within 2m).
	detectStart := time.Now()
	localIdentity = func() (string, string, error) { return "host-1", "boot-1/1002", nil }
	if err := p.ReapLocalBuilders(ctx, s); err != nil {
		t.Fatalf("reap stopped builder: %v", err)
	}
	if time.Since(detectStart) > 2*time.Minute {
		t.Fatalf("detection exceeded 2m: %v", time.Since(detectStart))
	}
	// Reaping again is a no-op.
	if err := p.ReapLocalBuilders(ctx, s); err != nil {
		t.Fatalf("repeat reap: %v", err)
	}

	// 4. Repeated interruption on same native scratch adapter (attempt 2).
	marks2 := filepath.Join(t.TempDir(), "run2")
	cmd2, done2, _ := startHelper("boot-1/1002", marks2, true, "attempt-2")
	w2, err := s.Preview(ctx, item.ID)
	if err != nil {
		killHelper(cmd2, done2, marks2)
		t.Fatal(err)
	}
	if w2.Recoveries != 1 || w2.Failures != 0 {
		killHelper(cmd2, done2, marks2)
		t.Fatalf("expected single recovery accounting after first crash, got %+v", w2)
	}
	killHelper(cmd2, done2, marks2)
	if _, err := conn.Exec(ctx, "UPDATE mw3_builder_watch SET heartbeat_until=clock_timestamp()-interval '1 second' WHERE work_id=$1", item.ID); err != nil {
		t.Fatal(err)
	}
	localIdentity = func() (string, string, error) { return "host-1", "boot-1/1003", nil }
	if err := p.ReapLocalBuilders(ctx, s); err != nil {
		t.Fatalf("reap second crash: %v", err)
	}

	// 5. Final recovery on a DIFFERENT adapter (plain checkout Builder, no scratch-snapshot).
	p.Builder = strings.Join([]string{
		"set -e",
		"test \"${MW_RESUMED:-}\" = 1",
		"grep -q attempt-1 README",
		"grep -q attempt-2 README",
		"printf 'final-plain\\n' >> README",
		"git add README",
		"git -c user.email=b@local -c user.name=Builder commit -qm recovered",
	}, "\n")
	res, err := p.Automatic(ctx, s, item.ID)
	if err != nil || res.Outcome != "passed" {
		t.Fatalf("final recovery failed: %v %+v", err, res)
	}
	finalWork, err := s.Preview(ctx, item.ID)
	if err != nil {
		t.Fatal(err)
	}
	if finalWork.Stage != "queued" || finalWork.Recoveries != 2 || finalWork.Failures != 0 {
		t.Fatalf("unexpected final work state: %+v", finalWork)
	}
	content, err := exec.Command("git", "--git-dir="+p.Repo, "show", finalWork.Head+":README").Output()
	if err != nil {
		t.Fatalf("git show README: %v", err)
	}
	for _, want := range []string{"attempt-1", "attempt-2", "final-plain"} {
		if !strings.Contains(string(content), want) {
			t.Fatalf("recovered submission missing %q: %q", want, string(content))
		}
	}
	// Review independence preserved: Builders cannot review their own work.
	if len(finalWork.Builders) == 0 {
		t.Fatal("expected recorded Builder accounts for review independence")
	}
	reviewWork := ledger.Work{ID: item.ID, Stage: "review", Builders: finalWork.Builders}
	for reviewWork.Retries = 0; reviewWork.Retries < len(p.ReviewAccounts); reviewWork.Retries++ {
		name, slot, wait, err := p.reserve(reviewWork)
		if slot != nil {
			slot.Close()
		}
		if err != nil || name == "" || slot == nil {
			t.Fatalf("independent reviewer reservation failed: name=%q wait=%q err=%v", name, wait, err)
		}
		if slices.Contains(finalWork.Builders, name) {
			t.Fatalf("builder %q eligible to review own work (builders=%v)", name, finalWork.Builders)
		}
	}
	onlyBuilders := p
	onlyBuilders.ReviewAccounts = finalWork.Builders
	if name, slot, _, err := onlyBuilders.reserve(reviewWork); err != nil || name != "" || slot != nil {
		if slot != nil {
			slot.Close()
		}
		t.Fatalf("builder reserved to review own work: name=%q err=%v", name, err)
	}
}

// Graceful cancellation (#6107) still stops the child tree, saves edits and
// releases the assignment promptly when LocalBuilderAccounts is enabled.
func TestLocalBuilderGracefulCancel(t *testing.T) {
	ctx := t.Context()
	url := pgtest.URL(t)
	p, _ := fixture(t)
	p.Seconds = 300
	p.BuilderSnapshots = true
	p.BuilderAccounts = []string{"local-a"}
	p.ReviewAccounts = []string{"local-a", "rev-b"}
	p.LocalBuilderAccounts = []string{"local-a"}
	p.Registry = filepath.Join(t.TempDir(), "accounts.json")
	writeWatchAccounts(t, p.Registry, "local-a", "rev-b")
	useWatchStubs(t, "host-cancel", "boot-1/2001", nil, 100*time.Millisecond)

	s, err := ledger.Open(ctx, url, p.policyKey())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	item, err := s.Create(ctx, "graceful", "preserve 6107", 0, 1)
	if err != nil {
		t.Fatal(err)
	}
	marks := t.TempDir()
	childFile := filepath.Join(marks, "child.pid")
	readyFile := filepath.Join(marks, "ready")
	p.Builder = strings.Join([]string{
		"set -e",
		"sleep 120 &",
		fmt.Sprintf("printf '%%s' \"$!\" > %s", testShellQuote(childFile)),
		"printf 'graceful-edit\\n' >> README",
		fmt.Sprintf("touch %s", testShellQuote(readyFile)),
		"wait",
	}, "\n")

	runCtx, cancel := context.WithCancel(ctx)
	type stepOut struct {
		r   ledger.Result
		err error
	}
	done := make(chan stepOut, 1)
	go func() {
		r, err := p.Automatic(runCtx, s, item.ID)
		done <- stepOut{r: r, err: err}
	}()
	waitWatchCond(t, 20*time.Second, "builder start", func() bool {
		_, err := os.Stat(readyFile)
		return err == nil
	})
	childPID := readWatchPID(t, childFile)
	cancel()
	select {
	case res := <-done:
		if res.err != nil || res.r.Outcome != "retry" {
			t.Fatalf("graceful cancel result: %v %+v", res.err, res.r)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("graceful cancel did not return promptly")
	}
	waitWatchCond(t, 10*time.Second, "child cleanup", func() bool { return !watchProcessAlive(childPID) })
	st, err := s.State(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var w ledger.Work
	for _, x := range st.Work {
		if x.ID == item.ID {
			w = x
		}
	}
	if w.Stage != "rework" || w.Owner != "" || w.Expires != nil || w.Recoveries != 0 {
		t.Fatalf("graceful cancel left bad state: %+v", w)
	}
}

func TestLocalBuilderHardDeadlineAndStaleRefusal(t *testing.T) {
	ctx := t.Context()
	url := pgtest.URL(t)
	p, _ := fixture(t)
	p.Seconds = 2
	p.BuilderSnapshots = true
	p.BuilderAccounts = []string{"local-a"}
	p.ReviewAccounts = []string{"local-a", "rev-b"}
	p.LocalBuilderAccounts = []string{"local-a"}
	p.Registry = filepath.Join(t.TempDir(), "accounts.json")
	writeWatchAccounts(t, p.Registry, "local-a", "rev-b")
	useWatchStubs(t, "host-deadline", "boot-1/3001", nil, 100*time.Millisecond)

	s, err := ledger.Open(ctx, url, p.policyKey())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	item, err := s.Create(ctx, "deadline", "hard limit", 0, 1)
	if err != nil {
		t.Fatal(err)
	}

	// 1. Live Builder hits hard deadline even while heartbeats renew.
	p.Builder = "sleep 30"
	start := time.Now()
	r, err := p.Automatic(ctx, s, item.ID)
	if err != nil || r.Outcome != "retry" {
		t.Fatalf("expected timeout retry, got %v %+v", err, r)
	}
	if elapsed := time.Since(start); elapsed > 15*time.Second {
		t.Fatalf("hard deadline not enforced: took %v", elapsed)
	}

	// 2. Stale principal/epoch renewals and Finish results are refused.
	item2, err := s.Create(ctx, "stale", "refuse stale results", 0, 1)
	if err != nil {
		t.Fatal(err)
	}
	w, err := s.Preview(ctx, item2.ID)
	if err != nil {
		t.Fatal(err)
	}
	w.Account = "local-a"
	old, err := s.ClaimReserved(ctx, w, time.Hour, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.RenewBuilder(ctx, old, "host-deadline", "boot-1/3001"); err != nil {
		t.Fatal(err)
	}
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	if _, err := conn.Exec(ctx, "UPDATE mw3_builder_watch SET heartbeat_until=clock_timestamp()-interval '1 second' WHERE work_id=$1", item2.ID); err != nil {
		t.Fatal(err)
	}
	localIdentity = func() (string, string, error) { return "host-deadline", "boot-1/3002", nil }
	if err := p.ReapLocalBuilders(ctx, s); err != nil {
		t.Fatal(err)
	}
	if err := s.RenewBuilder(ctx, old, "host-deadline", "boot-1/3001"); !errors.Is(err, ledger.ErrStale) {
		t.Fatalf("expected stale renewal refusal, got %v", err)
	}
	if err := s.Finish(ctx, old, ledger.Result{Outcome: "passed", Head: "stale"}); !errors.Is(err, ledger.ErrStale) {
		t.Fatalf("expected stale finish refusal, got %v", err)
	}
}

func TestLocalBuilderFailClosed(t *testing.T) {
	ctx := t.Context()
	url := pgtest.URL(t)
	p, _ := fixture(t)
	p.Seconds = 60
	p.BuilderSnapshots = true
	p.BuilderAccounts = []string{"local-a"}
	p.ReviewAccounts = []string{"local-a", "rev-c"}
	p.LocalBuilderAccounts = []string{"local-a"}
	p.Registry = filepath.Join(t.TempDir(), "accounts.json")
	writeWatchAccounts(t, p.Registry, "local-a", "rev-c")

	s, err := ledger.Open(ctx, url, p.policyKey())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	item, err := s.Create(ctx, "fail-closed", "surface blocker", 0, 1)
	if err != nil {
		t.Fatal(err)
	}

	// Missing host/cgroup identity refuses launch and surfaces the blocker.
	useWatchStubs(t, "", "", errors.New("no cgroup v2 service"), 20*time.Second)
	marker := filepath.Join(t.TempDir(), "ran")
	p.Builder = "touch " + testShellQuote(marker)
	r, err := p.Automatic(ctx, s, item.ID)
	if err != nil || r.Outcome != "retry" || !strings.Contains(r.Detail, "no cgroup v2 service") {
		t.Fatalf("expected fail-closed blocker, got %v %+v", err, r)
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Builder launched despite missing local identity: %v", err)
	}

	// Network/DB loss during ReapLocalBuilders fails closed.
	useWatchStubs(t, "host-net", "boot-1/4002", nil, 20*time.Second)
	s.Close()
	if err := p.ReapLocalBuilders(ctx, s); err == nil {
		t.Fatal("expected error on closed store")
	}
}

func TestLocalBuilderConfig(t *testing.T) {
	dir := t.TempDir()
	repo := filepath.Join(dir, "repo.git")
	reg := filepath.Join(dir, "accounts.json")
	write := func(extra string) string {
		path := filepath.Join(dir, "project.json")
		body := fmt.Sprintf("{\"Repo\":%q,\"Seconds\":60,\"Builder\":\":\",\"TestRunner\":\":\",\"Review\":\":\",\"Validate\":\":\",\"Deploy\":\":\",\"Live\":\":\",\"BuilderAccounts\":[\"a\",\"b\"],\"ReviewAccounts\":[\"a\",\"b\",\"c\"],\"Registry\":%q%s}", repo, reg, extra)
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	_, baseKey, err := Load(write(""))
	if err != nil {
		t.Fatalf("base Load: %v", err)
	}
	_, localKey, err := Load(write(",\"BuilderSnapshots\":true,\"LocalBuilderAccounts\":[\"a\"]"))
	if err != nil {
		t.Fatalf("valid LocalBuilderAccounts Load: %v", err)
	}
	if baseKey != localKey {
		t.Fatal("LocalBuilderAccounts changed policy key")
	}
	for _, bad := range []string{
		",\"LocalBuilderAccounts\":[\"unknown\"]",
		",\"LocalBuilderAccounts\":[\"a\",\"a\"]",
		",\"LocalBuilderAccounts\":[\"bad alias\"]",
	} {
		if _, _, err := Load(write(bad)); err == nil {
			t.Fatalf("expected Load to reject %s", bad)
		}
	}
}
