package runner

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// These tests source the trusted v3/scripts/worker-scratch on temporary
// synthetic roots only, with a fake df reporting the free space of the
// scratch volume. They never touch an installed scratch root.

func workerScratchScript(t *testing.T) string {
	t.Helper()
	path, err := filepath.Abs(filepath.Join("..", "..", "scripts", "worker-scratch"))
	mustScratch(t, err)
	return path
}

func shellWord(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// fakeDF reports the free KiB in MW_FAKE_FREE for any volume, in the one
// df -Pk line worker-scratch reads.
const fakeDF = `df() { printf 'Filesystem 1024-blocks Used Available Capacity Mounted on\nfake 1 1 %s 1%% /\n' "$MW_FAKE_FREE"; }`

// workerScratchCommand is a Bash worker that accepts scratch under root,
// prints it and then runs after. A non-nil mounts replaces the mount
// table; an empty one stands for an unreadable table.
func workerScratchCommand(t *testing.T, root string, freeKiB uint64, mounts []string, after string) *exec.Cmd {
	t.Helper()
	shell := fakeDF + "\n. " + shellWord(workerScratchScript(t)) + "\n"
	if mounts != nil {
		shell += `_worker_scratch_mounts() { printf '%s\n' "$MW_FAKE_MOUNTS"; }` + "\n"
	}
	shell += `worker_scratch "$1" || exit $?` + "\n" + `printf '%s\n' "$work"` + "\n" + after + "\n"
	cmd := exec.Command("bash", "-c", shell, "worker", root)
	cmd.Env = append(os.Environ(), fmt.Sprintf("MW_FAKE_FREE=%d", freeKiB), "MW_FAKE_MOUNTS="+strings.Join(mounts, "\n"))
	return cmd
}

func runWorkerScratch(t *testing.T, root string, freeKiB uint64, mounts []string, after string) (string, string, int) {
	t.Helper()
	cmd := workerScratchCommand(t, root, freeKiB, mounts, after)
	var out, errOut strings.Builder
	cmd.Stdout, cmd.Stderr = &out, &errOut
	err := cmd.Run()
	var ex *exec.ExitError
	if err != nil && !errors.As(err, &ex) {
		t.Fatal(err)
	}
	return out.String(), errOut.String(), cmd.ProcessState.ExitCode()
}

// The worker-scratch floor is the runner's isolated-test scratch floor.
func TestWorkerScratchSharesFloor(t *testing.T) {
	data, err := os.ReadFile(workerScratchScript(t))
	mustScratch(t, err)
	if !strings.Contains(string(data), "local floor=$((32*1024*1024))") || workerScratchFloor != 32*1024*1024*1024 {
		t.Fatal("worker-scratch and the runner disagree on the isolated-test scratch floor")
	}
}

// Below the floor the selected worker refuses before any checkout and
// reports the measured and required bytes. At the floor it accepts a
// marked, locked directory and removes both on exit.
func TestWorkerScratchFloor(t *testing.T) {
	root := t.TempDir()
	out, errOut, code := runWorkerScratch(t, root, 33554431, nil, "")
	if code != 76 || out != "" || !strings.Contains(errOut, "34359737344 bytes available") || !strings.Contains(errOut, "34359738368 bytes required") {
		t.Fatalf("not a busy wait below the floor: %d %q %q", code, out, errOut)
	}
	if entries, _ := os.ReadDir(root); len(entries) != 0 {
		t.Fatalf("created scratch below the floor: %v", entries)
	}
	out, errOut, code = runWorkerScratch(t, root, 33554432, nil, `test -d "$work" && [[ $(cat -- "$work.owner") == "mainworks-worker-scratch ${work##*/}" ]]`)
	dir := strings.TrimSpace(out)
	if code != 0 || !strings.HasPrefix(dir, root+"/job.") {
		t.Fatalf("did not accept scratch at the floor: %d %q %q", code, out, errOut)
	}
	if scratchExists(dir) || scratchExists(dir+".owner") {
		t.Fatal("worker exit left its scratch or marker behind")
	}
}

// Only a marker of this runner naming exactly the directory, with its
// creator gone, its lock free and no mount below it, lets a worker reclaim.
func TestWorkerScratchPreserves(t *testing.T) {
	root := t.TempDir()
	own := func(name string) string { return "mainworks-worker-scratch " + name }
	tree := func(name string) string {
		dir := filepath.Join(root, name)
		mustScratch(t, os.Mkdir(dir, 0700))
		mustScratch(t, os.WriteFile(filepath.Join(dir, "payload"), []byte("x"), 0600))
		return dir
	}
	marked := func(name, marker string) string {
		dir := tree(name)
		mustScratch(t, os.WriteFile(dir+".owner", []byte(marker), 0600))
		return dir
	}
	abandoned := marked("job.9999998.abcdefgh", own("job.9999998.abcdefgh"))
	unmarked := tree("job.9999999.abcdefgh")
	orphan := filepath.Join(root, "job.9999997.abcdefgh.owner")
	mustScratch(t, os.WriteFile(orphan, []byte(own("job.9999997.abcdefgh")), 0600))
	foreign := marked("job.9999995.abcdefgh", own("job.9999990.abcdefgh"))
	mounted := marked("job.9999994.abcdefgh", own("job.9999994.abcdefgh"))
	held := marked("job.9999993.abcdefgh", own("job.9999993.abcdefgh"))
	symmarker := tree("job.9999992.abcdefgh")
	copied := filepath.Join(root, "marker-copy")
	mustScratch(t, os.WriteFile(copied, []byte(own("job.9999992.abcdefgh")), 0600))
	mustScratch(t, os.Symlink(copied, symmarker+".owner"))
	evidence := tree("evidence")
	link := filepath.Join(root, "job.9999996.abcdefgh")
	mustScratch(t, os.Symlink(evidence, link))
	mustScratch(t, os.WriteFile(link+".owner", []byte(own("job.9999996.abcdefgh")), 0600))
	database := filepath.Join(root, "ledger.db")
	mustScratch(t, os.WriteFile(database, []byte("pg"), 0600))
	lock, err := os.Open(held)
	mustScratch(t, err)
	defer lock.Close()
	mustScratch(t, syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB))
	resolved, err := filepath.EvalSymlinks(root)
	mustScratch(t, err)
	// An unreadable mount table preserves every directory.
	_, errOut, code := runWorkerScratch(t, root, 40<<20, []string{}, "")
	if code != 0 || !scratchExists(filepath.Join(abandoned, "payload")) || !strings.Contains(errOut, "preserved") {
		t.Fatalf("reclaimed without a mount table: %d %q", code, errOut)
	}
	// With a readable table the abandoned directory and an orphaned marker go.
	_, errOut, code = runWorkerScratch(t, root, 40<<20, []string{"/", filepath.Join(resolved, filepath.Base(mounted))}, "")
	if code != 0 || scratchExists(abandoned) || scratchExists(abandoned+".owner") || scratchExists(orphan) || !strings.Contains(errOut, "Reclaimed abandoned worker scratch "+abandoned) || !strings.Contains(errOut, "mount point") {
		t.Fatalf("abandoned worker scratch not reclaimed: %d %q", code, errOut)
	}
	for _, kept := range []string{filepath.Join(unmarked, "payload"), filepath.Join(foreign, "payload"), foreign + ".owner",
		filepath.Join(mounted, "payload"), mounted + ".owner", filepath.Join(held, "payload"), held + ".owner",
		filepath.Join(symmarker, "payload"), symmarker + ".owner", copied, link, link + ".owner", filepath.Join(evidence, "payload"), database} {
		if !scratchExists(kept) {
			t.Fatalf("worker-scratch removed preserved %s", kept)
		}
	}
}

// A worker killed before its cleanup leaves scratch whose lock its
// children still hold: overlapping workers preserve it until the last
// child exited, then the next worker reclaims it.
func TestWorkerScratchLockOutlivesShell(t *testing.T) {
	root := t.TempDir()
	owner := workerScratchCommand(t, root, 40<<20, nil, `touch "$work/started"; sleep 60; exit 0`)
	owner.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stdout, err := owner.StdoutPipe()
	mustScratch(t, err)
	mustScratch(t, owner.Start())
	t.Cleanup(func() { syscall.Kill(-owner.Process.Pid, syscall.SIGKILL); owner.Wait() })
	line, err := bufio.NewReader(stdout).ReadString('\n')
	dir := strings.TrimSpace(line)
	if err != nil || !strings.HasPrefix(dir, root+"/job.") {
		t.Fatalf("worker did not report its scratch: %q %v", line, err)
	}
	started := filepath.Join(dir, "started")
	for i := 0; i < 500 && !scratchExists(started); i++ {
		time.Sleep(10 * time.Millisecond)
	}
	if !scratchExists(started) {
		t.Fatal("worker child did not start")
	}
	// The worker shell dies without its cleanup; its child keeps the lock.
	mustScratch(t, owner.Process.Kill())
	owner.Wait()
	if _, errOut, code := runWorkerScratch(t, root, 40<<20, nil, ""); code != 0 || !scratchExists(started) {
		t.Fatalf("reclaimed scratch whose child still runs: %d %q", code, errOut)
	}
	// Once the last child exited, the next worker reclaims it.
	mustScratch(t, syscall.Kill(-owner.Process.Pid, syscall.SIGKILL))
	free := false
	for i := 0; i < 500 && !free; i++ {
		f, err := os.Open(dir)
		mustScratch(t, err)
		free = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) == nil
		f.Close()
		if !free {
			time.Sleep(10 * time.Millisecond)
		}
	}
	if _, errOut, code := runWorkerScratch(t, root, 40<<20, nil, ""); code != 0 || scratchExists(dir) || scratchExists(dir+".owner") {
		t.Fatalf("abandoned worker scratch not reclaimed: %d %q", code, errOut)
	}
}

// The selected worker's busy exit is the authoritative wait through the
// ledger, whatever this host's temporary directory holds: no retry or
// defect, nothing run, the measured and required bytes recorded. Above the
// floor the work resumes unchanged, and a real failure, here a candidate
// that only prints device-full text, is still charged.
func TestWorkerScratchWaitsThroughLedger(t *testing.T) {
	for _, defect := range []bool{false, true} {
		t.Run(map[bool]string{false: "resumes", true: "defect"}[defect], func(t *testing.T) {
			p, s, dir, ids := batchProject(t, "individual", "solo")
			ctx := t.Context()
			command := p.TestRunner
			if defect {
				command = "echo 'No space left on device (ENOSPC)' >&2\nexit 1"
			}
			inner := filepath.Join(dir, "inner.sh")
			mustScratch(t, os.WriteFile(inner, []byte("echo run >> "+shellWord(filepath.Join(dir, "runs"))+"\n"+command+"\n"), 0600))
			free := filepath.Join(dir, "free-kib")
			root := filepath.Join(dir, "worker-scratch")
			mustScratch(t, os.Mkdir(root, 0700))
			worker := filepath.Join(dir, "remote-worker")
			df := strings.Replace(fakeDF, `"$MW_FAKE_FREE"`, `"$(cat `+shellWord(free)+`)"`, 1)
			mustScratch(t, os.WriteFile(worker, []byte(df+"\n. "+shellWord(workerScratchScript(t))+"\nworker_scratch "+shellWord(root)+" || exit $?\n/bin/sh -e "+shellWord(inner)+"\n"), 0600))
			p.TestRunner = "bash " + shellWord(worker)
			// The coordinator's own temporary directory is nearly full and is
			// never consulted for this adapter-placed trial.
			useVolumeSpace(t, func(string) (uint64, error) { return 1, nil })
			mustScratch(t, os.WriteFile(free, []byte("28515625"), 0600))
			r, err := p.Automatic(ctx, s, ids[0])
			if err != nil || r.Outcome != "slot" {
				t.Fatal(r, err)
			}
			w, err := s.Preview(ctx, ids[0])
			if err != nil || w.Stage != "queued" || w.Failures != 0 || w.Retries != 0 || w.Owner != "" || !w.Slot || w.RetryAt == nil {
				t.Fatalf("not a clean infrastructure wait: %+v %v", w, err)
			}
			for _, want := range []string{"29200000000 bytes available", "34359738368 bytes required"} {
				if !strings.Contains(w.Reason, want) {
					t.Fatalf("wait does not record %q: %s", want, w.Reason)
				}
			}
			if n := len(batchLines(dir, "runs")); n != 0 {
				t.Fatal("the Test Runner started below the floor", n)
			}
			mustScratch(t, os.WriteFile(free, []byte("33554432"), 0600))
			if r, err = p.Step(ctx, s, ids[0]); err != nil {
				t.Fatal(err)
			}
			w, err = s.Preview(ctx, ids[0])
			switch {
			case err != nil:
				t.Fatal(err)
			case defect && (r.Outcome != "failed" || w.Stage != "rework" || w.Failures != 1):
				t.Fatalf("a real failure was not charged: %+v %+v", r, w)
			case !defect && (r.Outcome != "passed" || w.Stage != "review" || w.Failures != 0 || w.Candidate == ""):
				t.Fatalf("did not resume above the floor: %+v %+v", r, w)
			}
			if n := len(batchLines(dir, "runs")); n != 1 {
				t.Fatal("expected one Test Runner run", n)
			}
			if entries, _ := os.ReadDir(root); len(entries) != 0 {
				t.Fatalf("worker scratch left behind: %v", entries)
			}
		})
	}
}

// The kernel writes a space in a mount point as \040. A mount below a
// proven abandoned directory whose path holds a space still preserves it,
// and the next worker reclaims it once that mount is gone.
func TestWorkerScratchEscapedMount(t *testing.T) {
	root := filepath.Join(t.TempDir(), "with space")
	mustScratch(t, os.Mkdir(root, 0700))
	name := "job.9999991.abcdefgh"
	dir := filepath.Join(root, name)
	mustScratch(t, os.Mkdir(dir, 0700))
	mustScratch(t, os.WriteFile(filepath.Join(dir, "payload"), []byte("x"), 0600))
	mustScratch(t, os.WriteFile(dir+".owner", []byte("mainworks-worker-scratch "+name), 0600))
	resolved, err := filepath.EvalSymlinks(dir)
	mustScratch(t, err)
	inner := strings.ReplaceAll(filepath.Join(resolved, "inner"), " ", `\040`)
	_, errOut, code := runWorkerScratch(t, root, 40<<20, []string{"/", inner}, "")
	if code != 0 || !scratchExists(filepath.Join(dir, "payload")) || !scratchExists(dir+".owner") || !strings.Contains(errOut, "mount point") {
		t.Fatalf("removed abandoned scratch holding an escaped mount point: %d %q", code, errOut)
	}
	_, errOut, code = runWorkerScratch(t, root, 40<<20, []string{"/"}, "")
	if code != 0 || scratchExists(dir) || scratchExists(dir+".owner") || !strings.Contains(errOut, "Reclaimed abandoned worker scratch "+dir) {
		t.Fatalf("unmounted abandoned scratch not reclaimed: %d %q", code, errOut)
	}
}
