package runner

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"mainworks.local/v3/internal/job"
	"mainworks.local/v3/internal/ledger"
)

// abandonDisposable leaves a directory exactly as a killed runner does:
// the kernel closed its descriptors, releasing the flock, while the tree,
// the lock file and its marker stay behind.
func abandonDisposable(t *testing.T, parent string) string {
	t.Helper()
	d, err := newDisposable(parent, checkPrefix)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(d.Dir, "junk.bin"), make([]byte, 1<<16), 0600); err != nil {
		t.Fatal(err)
	}
	d.lock.Close()
	return d.Dir
}

func writeScratchMarker(t *testing.T, path, name string) {
	t.Helper()
	data, err := json.Marshal(disposableMarker{Owner: disposableOwner, Name: name, PID: 1, Created: 1})
	if err == nil {
		err = os.WriteFile(path, data, 0600)
	}
	if err != nil {
		t.Fatal(err)
	}
}

func scratchExists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

func useVolumeSpace(t *testing.T, f func(string) (uint64, error)) {
	t.Helper()
	previous := volumeSpace
	volumeSpace = f
	t.Cleanup(func() { volumeSpace = previous })
}

func mustScratch(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestDisposableReclaimProvesOwnership(t *testing.T) {
	parent := t.TempDir()
	t.Cleanup(func() {
		filepath.Walk(parent, func(path string, info os.FileInfo, err error) error {
			if err == nil && info.IsDir() {
				os.Chmod(path, 0700)
			}
			return nil
		})
	})
	abandoned := abandonDisposable(t, parent)
	// Interrupted cleanup: a half removed tree with read-only content.
	interrupted := abandonDisposable(t, parent)
	mod := filepath.Join(interrupted, "cache", "mod")
	mustScratch(t, os.MkdirAll(mod, 0700))
	mustScratch(t, os.WriteFile(filepath.Join(mod, "go.mod"), []byte("module x\n"), 0400))
	mustScratch(t, os.Remove(filepath.Join(interrupted, "junk.bin")))
	mustScratch(t, os.Chmod(mod, 0500))
	mustScratch(t, os.Chmod(filepath.Dir(mod), 0500))
	// Killed after removing the tree, before removing its lock.
	orphan := abandonDisposable(t, parent)
	mustScratch(t, os.RemoveAll(orphan))
	// An overlapping runner still owns this one.
	active, err := newDisposable(parent, checkPrefix)
	mustScratch(t, err)
	defer active.Release()
	unknown := filepath.Join(parent, "mw-check-unknown")
	mustScratch(t, os.Mkdir(unknown, 0700))
	legacy := filepath.Join(parent, "mw-check-legacy")
	mustScratch(t, os.Mkdir(legacy, 0700))
	mustScratch(t, os.WriteFile(legacy+lockSuffix, nil, 0600))
	foreign := filepath.Join(parent, "mw-check-foreign")
	mustScratch(t, os.Mkdir(foreign, 0700))
	writeScratchMarker(t, foreign+lockSuffix, "mw-check-other")
	evidence := filepath.Join(parent, "evidence")
	mustScratch(t, os.Mkdir(evidence, 0700))
	mustScratch(t, os.WriteFile(filepath.Join(evidence, "receipt.json"), []byte("{}"), 0600))
	link := filepath.Join(parent, "mw-check-link")
	mustScratch(t, os.Symlink(evidence, link))
	writeScratchMarker(t, link+lockSuffix, "mw-check-link")
	symlock := filepath.Join(parent, "mw-check-symlock")
	mustScratch(t, os.Mkdir(symlock, 0700))
	writeScratchMarker(t, filepath.Join(parent, "marker-copy"), "mw-check-symlock")
	mustScratch(t, os.Symlink(filepath.Join(parent, "marker-copy"), symlock+lockSuffix))
	database := filepath.Join(parent, "ledger.db")
	mustScratch(t, os.WriteFile(database, []byte("pg"), 0600))

	got, err := reclaimDisposable(parent, checkPrefix)
	mustScratch(t, err)
	want := []string{filepath.Base(abandoned), filepath.Base(interrupted), filepath.Base(orphan)}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("reclaimed %v, want %v", got, want)
	}
	for _, dir := range want {
		if path := filepath.Join(parent, dir); scratchExists(path) || scratchExists(path+lockSuffix) {
			t.Fatalf("%s or its lock survived reclamation", dir)
		}
	}
	for _, kept := range []string{active.Dir, active.Dir + lockSuffix, unknown, legacy, legacy + lockSuffix, foreign, foreign + lockSuffix,
		link, link + lockSuffix, filepath.Join(evidence, "receipt.json"), symlock, symlock + lockSuffix, database, filepath.Join(parent, "marker-copy")} {
		if !scratchExists(kept) {
			t.Fatalf("reclamation removed preserved %s", kept)
		}
	}
	// The owner's own exit still cleans up completely.
	mustScratch(t, active.Release())
	if scratchExists(active.Dir) || scratchExists(active.Dir+lockSuffix) {
		t.Fatal("release left the directory or its lock behind")
	}
}

func TestDisposableReclaimPreservesMountedTargets(t *testing.T) {
	parent := t.TempDir()
	dir := abandonDisposable(t, parent)
	data := filepath.Join(dir, "pgdata")
	mustScratch(t, os.Mkdir(data, 0700))
	mustScratch(t, os.WriteFile(filepath.Join(data, "PG_VERSION"), []byte("17\n"), 0600))
	kept := []string{dir + lockSuffix, filepath.Join(dir, "junk.bin"), filepath.Join(data, "PG_VERSION")}
	for _, table := range [][]string{{"/", data}, {"/", dir}} {
		// The ownership is proven, so preserving it is reported, not silent.
		got, err := reclaimWith(parent, func() ([]string, error) { return table, nil }, checkPrefix)
		if err == nil || !strings.Contains(err.Error(), "mount point") || len(got) != 0 {
			t.Fatalf("reclaimed a mounted target: %v %v", got, err)
		}
		for _, path := range kept {
			if !scratchExists(path) {
				t.Fatalf("touched %s inside a mounted target", path)
			}
		}
	}
	// An unreadable mount table preserves everything rather than guessing.
	if got, err := reclaimWith(parent, func() ([]string, error) { return nil, errors.New("no /proc") }, checkPrefix); err == nil || len(got) != 0 || !scratchExists(kept[2]) {
		t.Fatal("reclaimed without a mount table", got, err)
	}
	// Once unmounted, the next run reclaims it.
	if got, err := reclaimWith(parent, func() ([]string, error) { return []string{"/"}, nil }, checkPrefix); err != nil || len(got) != 1 || scratchExists(dir) {
		t.Fatalf("unmounted abandoned scratch not reclaimed: %v %v", got, err)
	}
}

func TestMountInfoParse(t *testing.T) {
	table := "36 35 98:0 /mnt1 /mnt/with\\040space rw,noatime master:1 - ext3 /dev/root rw\n22 1 0:21 / /proc rw - proc proc rw\n"
	if got := parseMountInfo(table); !slices.Equal(got, []string{"/mnt/with space", "/proc"}) {
		t.Fatalf("%q", got)
	}
}

// The producer holds the lock while its child runs, also after the child
// is interrupted, and gives it up only when it releases the directory.
func TestDisposableLockHeldThroughChildExit(t *testing.T) {
	parent := t.TempDir()
	d, err := newDisposable(parent, checkPrefix)
	mustScratch(t, err)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	started := filepath.Join(d.Dir, "started")
	done := make(chan error, 1)
	go func() {
		done <- job.Run(exec.CommandContext(ctx, "/bin/sh", "-c", `touch "$1"; exec sleep 60`, "child", started))
	}()
	for i := 0; i < 500 && !scratchExists(started); i++ {
		time.Sleep(10 * time.Millisecond)
	}
	if !scratchExists(started) {
		t.Fatal("child did not start")
	}
	if got, _ := reclaimDisposable(parent, checkPrefix); len(got) != 0 {
		t.Fatal("reclaimed scratch while its child ran")
	}
	cancel()
	if err = <-done; err == nil {
		t.Fatal("interrupted child reported success")
	}
	if got, _ := reclaimDisposable(parent, checkPrefix); len(got) != 0 || !scratchExists(started) {
		t.Fatal("lock dropped at child exit before the producer released it")
	}
	mustScratch(t, d.Release())
	if scratchExists(d.Dir) || scratchExists(d.Dir+lockSuffix) {
		t.Fatal("release left scratch behind")
	}
}

// A runner that opened a lock file before its owner released it locks a
// dead inode afterwards. It must never take that as ownership of the path,
// even when a later runner already created a new lock under the same name.
func TestDisposableStaleLockDescriptor(t *testing.T) {
	parent := t.TempDir()
	d, err := newDisposable(parent, checkPrefix)
	mustScratch(t, err)
	path := d.Dir + lockSuffix
	stale, err := os.Open(path)
	mustScratch(t, err)
	defer stale.Close()
	if syscall.Flock(int(stale.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) == nil {
		t.Fatal("the producer does not hold its lifetime lock")
	}
	if !sameFile(stale, path) {
		t.Fatal("an open lock file is not the inode at its path")
	}
	mustScratch(t, d.Release())
	if err = syscall.Flock(int(stale.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal("released lock is still held", err)
	}
	if sameFile(stale, path) {
		t.Fatal("an unlinked lock file still matches its path")
	}
	mustScratch(t, os.Mkdir(d.Dir, 0700))
	writeScratchMarker(t, path, filepath.Base(d.Dir))
	if sameFile(stale, path) {
		t.Fatal("a stale descriptor matches a new lock under the same name")
	}
	// A fresh look at the abandoned replacement still reclaims it.
	if got, err := reclaimDisposable(parent, checkPrefix); err != nil || !slices.Equal(got, []string{filepath.Base(d.Dir)}) {
		t.Fatalf("replacement not reclaimed: %v %v", got, err)
	}
}

// TestDisposableHelperProcess is a runner killed in the middle of a check.
// It does nothing unless TestDisposableOwnerKilled starts it.
func TestDisposableHelperProcess(t *testing.T) {
	parent := os.Getenv("MW_DISPOSABLE_HELPER")
	if parent == "" {
		return
	}
	d, err := newDisposable(parent, checkPrefix)
	if err != nil {
		os.Stdout.WriteString("error " + err.Error() + "\n")
		os.Exit(2)
	}
	_ = os.WriteFile(filepath.Join(d.Dir, "payload"), make([]byte, 1<<20), 0600)
	os.Stdout.WriteString(d.Dir + "\n")
	_ = job.Run(exec.CommandContext(context.Background(), "/bin/sh", "-c", "sleep 60"))
	_ = d.Release()
	os.Exit(0)
}

func TestDisposableOwnerKilled(t *testing.T) {
	parent := t.TempDir()
	helper := exec.Command(os.Args[0], "-test.run=^TestDisposableHelperProcess$", "-test.count=1")
	helper.Env = append(os.Environ(), "MW_DISPOSABLE_HELPER="+parent)
	out, err := helper.StdoutPipe()
	mustScratch(t, err)
	mustScratch(t, helper.Start())
	t.Cleanup(func() { helper.Process.Kill(); helper.Wait() })
	var dir string
	for lines := bufio.NewScanner(out); dir == "" && lines.Scan(); {
		if line := strings.TrimSpace(lines.Text()); strings.HasPrefix(line, parent+string(os.PathSeparator)) {
			dir = line
		}
	}
	if dir == "" {
		t.Fatal("helper runner did not report its scratch")
	}
	// Two overlapping runners: neither reclaims what the other owns.
	mine, err := newDisposable(parent, checkPrefix)
	mustScratch(t, err)
	defer mine.Release()
	if got, err := reclaimDisposable(parent, checkPrefix); err != nil || len(got) != 0 || !scratchExists(filepath.Join(dir, "payload")) {
		t.Fatalf("reclaimed a live runner's scratch: %v %v", got, err)
	}
	// Killed before its cleanup ran: the next run proves no live owner.
	mustScratch(t, helper.Process.Kill())
	helper.Wait()
	// The helper can be killed while it forks its sleep child. Until that
	// child execs it still shares the close-on-exec lock descriptor, so the
	// lock can stay held for a moment after the helper itself exited. Wait
	// for that, bounded; the reclaimed set must still be exactly this dir.
	got, err := reclaimDisposable(parent, checkPrefix)
	for deadline := time.Now().Add(5 * time.Second); err == nil && len(got) == 0 && time.Now().Before(deadline); {
		time.Sleep(20 * time.Millisecond)
		got, err = reclaimDisposable(parent, checkPrefix)
	}
	if err != nil || !slices.Equal(got, []string{filepath.Base(dir)}) || scratchExists(dir) || scratchExists(dir+lockSuffix) {
		t.Fatalf("abandoned scratch not reclaimed: %v %v", got, err)
	}
	if !scratchExists(mine.Dir) {
		t.Fatal("reclaimed the surviving runner's scratch")
	}
}

func TestScratchFloorWaitsBeforeAnyCheckout(t *testing.T) {
	disk := t.TempDir()
	space, probeErr := map[string]uint64{}, error(nil)
	var probed []string
	useVolumeSpace(t, func(path string) (uint64, error) {
		probed = append(probed, path)
		if free, ok := space[path]; ok {
			return free, probeErr
		}
		return 29_200_000_000, probeErr
	})
	started := filepath.Join(t.TempDir(), "started")
	p := Project{Repo: filepath.Join(t.TempDir(), "missing.git"), TestRunner: "touch '" + started + "'; exit 1"}
	run := func(w ledger.Work) (ledger.Result, error) {
		probed = nil
		r := ledger.Result{Outcome: "retry"}
		err := p.execute(t.Context(), ledger.Assignment{Work: w}, &r)
		return r, err
	}
	var short *scratchSpaceError
	// The ordinary profile writes no trial scratch: its adapter places the
	// trial and enforces its own floor, so the runner measures nothing.
	// Without a repository this fixture stops at the candidate as a retry.
	r, err := run(ledger.Work{Stage: "verifying", Head: "unbuilt"})
	if err == nil || errors.As(err, &short) || r.Outcome != "retry" || len(probed) != 0 {
		t.Fatalf("ordinary profile measured a volume its adapter owns: %v %+v %v", err, r, probed)
	}
	// With ScratchRoot every candidate runs sandboxed and writes /scratch
	// there. After reclaiming what a killed run left there, the runner holds
	// that volume to the worker-scratch floor before any candidate.
	abandoned := abandonDisposable(t, disk)
	p.MigrationSandbox = &MigrationSandbox{ScratchRoot: disk}
	r, err = run(ledger.Work{Stage: "verifying", Head: "unbuilt"})
	if !errors.As(err, &short) || r.Outcome != "slot" || r.Candidate != "" || r.Base != "" || !slices.Equal(probed, []string{disk}) {
		t.Fatalf("not a wait before the candidate: %v %+v %v", err, r, probed)
	}
	if short.Volume != disk || short.Profile != "sandboxed" || short.Available != 29_200_000_000 || short.Required != uint64(workerScratchFloor) {
		t.Fatalf("wrong measurement: %+v", short)
	}
	for _, want := range []string{"29200000000 bytes available", "34359738368 bytes required"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("wait does not report %q: %v", want, err)
		}
	}
	if scratchExists(abandoned) || !strings.Contains(r.Detail, "Reclaimed abandoned runner scratch in "+disk+": "+filepath.Base(abandoned)) {
		t.Fatalf("abandoned scratch not reclaimed and reported: %q", r.Detail)
	}
	// The resumed migration profile measures the same volume.
	migration := ledger.Work{Stage: "verifying", Head: "unbuilt", ResumedFrom: "GY-1", SourceChecks: []string{"test"}}
	if r, err = run(migration); !errors.As(err, &short) || r.Outcome != "slot" || short.Volume != disk || !slices.Equal(probed, []string{disk}) {
		t.Fatalf("sandboxed profile: %v %+v %v", err, r, probed)
	}
	// One byte short still waits. At the floor the work proceeds, and this
	// fixture without a repository stops at the candidate as a retry.
	space[disk] = uint64(workerScratchFloor) - 1
	if r, err = run(ledger.Work{Stage: "verifying", Head: "unbuilt"}); !errors.As(err, &short) || r.Outcome != "slot" {
		t.Fatalf("one byte below the floor did not wait: %v %+v", err, r)
	}
	space[disk] = uint64(workerScratchFloor)
	if r, err = run(ledger.Work{Stage: "verifying", Head: "unbuilt"}); err == nil || errors.As(err, &short) || r.Outcome != "retry" || !slices.Equal(probed, []string{disk}) {
		t.Fatalf("did not pass the probe at the floor: %v %+v %v", err, r, probed)
	}
	if scratchExists(started) {
		t.Fatal("the Test Runner started without a candidate")
	}
	// A failed measurement is an ordinary infrastructure retry, never a wait.
	probeErr = errors.New("statfs failed")
	if r, err = run(migration); err == nil || errors.As(err, &short) || r.Outcome != "retry" {
		t.Fatalf("unreadable volume: %v %+v", err, r)
	}
}

// A run whose working directory sits inside abandoned scratch, for example
// a test binary started in a checkout another runner left behind, keeps it
// and reports why. Once it moved away, the next run reclaims the scratch.
func TestDisposableReclaimSparesWorkingDirectory(t *testing.T) {
	parent := t.TempDir()
	dir := abandonDisposable(t, parent)
	inner := filepath.Join(dir, "tree", "internal", "runner")
	mustScratch(t, os.MkdirAll(inner, 0700))
	wd, err := os.Getwd()
	mustScratch(t, err)
	mustScratch(t, os.Chdir(inner))
	t.Cleanup(func() { os.Chdir(wd) })
	got, err := reclaimDisposable(parent, checkPrefix)
	if err == nil || !strings.Contains(err.Error(), "working directory") || len(got) != 0 || !scratchExists(inner) || !scratchExists(dir+lockSuffix) {
		t.Fatalf("reclaimed the working directory of this run: %v %v", got, err)
	}
	mustScratch(t, os.Chdir(wd))
	got, err = reclaimDisposable(parent, checkPrefix)
	if err != nil || !slices.Equal(got, []string{filepath.Base(dir)}) || scratchExists(dir) || scratchExists(dir+lockSuffix) {
		t.Fatalf("abandoned scratch not reclaimed after leaving it: %v %v", got, err)
	}
}
