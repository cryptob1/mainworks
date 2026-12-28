package runner

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"mainworks.local/v3/internal/ledger"
)

// shellQuote wraps path in single quotes for the host shell script.
func shellQuote(s string) string { return `'` + strings.ReplaceAll(s, `'`, `'\''`) + `'` }

// fakeAdapterHost builds the pinned image ID, a fake Docker that reports a
// ready image and gives each concurrent container its own work directory,
// and df/awk shims so the pressure and free-space checks pass on this host.
func fakeAdapterHost(t *testing.T) (bin, shim, pin string) {
	t.Helper()
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	bin = filepath.Join(dir, "mw-test")
	lock := filepath.Join(dir, "mw-test.lock")
	build := exec.Command("go", "build", "-ldflags", "-X main.admissionLock="+lock, "-o", bin, "./cmd/mw-test")
	build.Dir = root
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build mw-test: %v: %s", err, out)
	}
	shim = filepath.Join(dir, "shim")
	if err := os.MkdirAll(shim, 0700); err != nil {
		t.Fatal(err)
	}
	put := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(shim, name), []byte(body), 0700); err != nil {
			t.Fatal(err)
		}
	}
	pin = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	put("flock", `#!/bin/sh
PATH=/usr/bin:/bin flock "$@"
rc=$?
if test "$rc" = 77; then touch ` + shellQuote(filepath.Join(dir, "contended")) + `; fi
exit "$rc"
`)
	put("df", `#!/bin/sh
echo "d 1 1 99999999"
`)
	put("awk", `#!/bin/sh
case "$2" in /proc/meminfo) echo 99999999;; /proc/pressure/io) echo "${FIXTURE_PSI:-0}";; *) exec /usr/bin/awk "$@";; esac
`)
	put("docker", `#!/bin/bash
echo "$@" >> "$HOME/invocations"
case "$1" in
image) echo "${FIXTURE_IMAGE:-ready}";;
inspect) echo 'false false 0';;
rm) exit 0;;
run)
while [[ "$1" != -c ]]; do
  case "$1" in MW_REVISION=*) export "$1";; esac
  shift
done
args=("${@//\/tmp\/src/$HOME/work.$$}")
exec /bin/sh "${args[@]}";;
*) exit 2;;
esac
`)
	return bin, shim, pin
}

// The Coordinator forwards its operator-configured MW_TEST_SLOTS to the
// Test Runner adapter, so the capacity Settings reports is the capacity the
// adapter enforces. Unset keeps the adapters' default of two slots.
func TestRunnerForwardsSlots(t *testing.T) {
	for _, tc := range []struct{ env, want string }{{"2", "2"}, {"", "unset"}} {
		t.Run("env="+tc.env, func(t *testing.T) {
			p, _ := fixture(t)
			if tc.env == "" {
				os.Unsetenv("MW_TEST_SLOTS")
			} else {
				t.Setenv("MW_TEST_SLOTS", tc.env)
			}
			out := filepath.Join(t.TempDir(), "slots")
			p.TestRunner = `printf '%s\n' "$MW_REVISION"
printf '%s' "${MW_TEST_SLOTS-unset}" > ` + shellQuote(out)
			a := ledger.Assignment{Work: ledger.Work{ID: 9, Title: "Download", Criteria: "Deny Bob", Stage: "verifying", Reason: "waiting"}}
			rootCtx := context.Background()
			base, err := p.Base(rootCtx)
			if err != nil {
				t.Fatal(err)
			}
			a.Head = base
			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
			defer cancel()
			var r ledger.Result
			if err := p.execute(ctx, a, &r); err != nil {
				t.Log("execute:", err, "outcome:", r.Outcome)
			}
			b, err := os.ReadFile(out)
			if err != nil {
				t.Fatal(err)
			}
			if strings.TrimSpace(string(b)) != tc.want {
				t.Fatalf("adapter saw MW_TEST_SLOTS=%q, want %q", b, tc.want)
			}
		})
	}
}

// Coordinator-level capacity proof through the real adapter: two disposable
// independent assignments run through the real execute path and the real
// mw-test binary on one host, and overlap only because the Coordinator
// forwarded MW_TEST_SLOTS so the adapter's admission loop admits two slots
// at once. A removed forwarding line cannot change this default-two overlap,
// so TestRunnerForwardsSlots pins the forwarding itself; this test pins that
// two full adapter runs under the forwarded configuration really execute
// concurrently and produce exactly one container execution each.
func TestCoordinatorTwoSlotOverlap(t *testing.T) {
	p, _ := fixture(t)
	// Forwarded exactly as the Coordinator does for a configured operator.
	t.Setenv("MW_TEST_SLOTS", "2")
	bin, shim, pin := fakeAdapterHost(t)
	dir := t.TempDir()
	marks := filepath.Join(dir, "marks")
	overlap := filepath.Join(dir, "overlapped")
	inner := `echo x >> ` + shellQuote(marks) + `
for i in 1 2 3 4 5 6 7 8 9 10 11 12 13 14 15 16 17 18 19 20; do
  lines=$(wc -l < ` + shellQuote(marks) + ` 2>/dev/null || echo 0)
  test "$lines" -ge 2 && { touch ` + shellQuote(overlap) + `; exit 0; }
  sleep .05
done
exit 0`
	p.TestRunner = "PATH=" + shellQuote(shim+":/usr/local/bin:/usr/bin:/bin") + " exec " + shellQuote(bin) +
		" -hosts local -image " + pin + " -timeout 30s -- " + shellQuote(inner)
	a := ledger.Assignment{Work: ledger.Work{ID: 10, Title: "Download", Criteria: "Deny Bob", Stage: "verifying", Reason: "waiting"}}
	base, err := p.Base(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	a.Head = base
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	logs := make(chan string, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var r ledger.Result
			errs <- p.execute(ctx, a, &r)
			logs <- r.Detail
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("execute: %v", err)
		}
	}
	close(logs)
	// Each assignment ran the container exactly once on this host.
	for detail := range logs {
		if got := strings.Count(detail, "Running on local"); got != 1 {
			t.Fatalf("adapter reported %d executions: %s", got, detail)
		}
	}
	if _, err := os.Stat(overlap); err != nil {
		t.Fatalf("two independent assignments did not overlap on two forwarded slots")
	}
}

// Hold the first execution until the second has actually encountered the
// lock. Both assignments must then finish once, in separate intervals.
func TestCoordinatorOneSlotRunsSerially(t *testing.T) {
	p, _ := fixture(t)
	t.Setenv("MW_TEST_SLOTS", "1")
	bin, shim, pin := fakeAdapterHost(t)
	dir := t.TempDir()
	marks := filepath.Join(dir, "marks")
	contended := filepath.Join(filepath.Dir(bin), "contended")
	inner := `marks=` + shellQuote(marks) + `
mkdir "$marks.active"
echo start >> "$marks"
i=0
while ! test -e ` + shellQuote(contended) + `; do
  i=$((i+1))
  test "$i" -lt 500 || exit 1
  sleep .02
done
echo end >> "$marks"
rmdir "$marks.active"`

	p.TestRunner = "PATH=" + shellQuote(shim+":/usr/local/bin:/usr/bin:/bin") + " exec " + shellQuote(bin) +
		" -hosts local -image " + pin + " -timeout 30s -- " + shellQuote(inner)
	base, err := p.Base(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	assignment := func(id int64) ledger.Assignment {
		a := ledger.Assignment{Work: ledger.Work{ID: id, Title: "Download", Criteria: "Deny Bob", Stage: "verifying", Reason: "waiting"}}
		a.Head = base
		return a
	}
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	type attempt struct {
		err    error
		detail string
	}
	results := make(chan attempt, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(id int64) {
			defer wg.Done()
			var r ledger.Result
			err := p.execute(ctx, assignment(id), &r)
			results <- attempt{err: err, detail: r.Detail + " outcome=" + r.Outcome}
		}(int64(10 + i))
	}
	wg.Wait()
	close(results)
	waited := 0
	for a := range results {
		if a.err != nil || strings.Count(a.detail, "Running on local") != 1 {
			t.Fatalf("expected one execution: %v\n%s", a.err, a.detail)
		}
		if strings.Contains(a.detail, "Slot wait") {
			waited++
		}
	}
	b, err := os.ReadFile(marks)
	if err != nil || string(b) != "start\nend\nstart\nend\n" || waited != 1 {
		t.Fatalf("serial runs %q, waits %d: %v", b, waited, err)
	}
}
