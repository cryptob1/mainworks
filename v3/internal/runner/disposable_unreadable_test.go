package runner

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"mainworks.local/v3/internal/ledger"
)

// unlockTree restores owner access below path so a failed test can clean up.
func unlockTree(t *testing.T, path string) {
	t.Cleanup(func() {
		filepath.Walk(path, func(p string, info os.FileInfo, err error) error {
			if err == nil && info.IsDir() {
				os.Chmod(p, 0700)
			}
			return nil
		})
	})
}

// sealTree does to a scratch tree what a check can do to its own /scratch:
// an empty and a non-empty directory without any owner permission, and the
// scratch root itself without them too.
func sealTree(t *testing.T, dir string) {
	t.Helper()
	deeper := filepath.Join(dir, "full", "deeper")
	mustScratch(t, os.MkdirAll(deeper, 0700))
	mustScratch(t, os.WriteFile(filepath.Join(deeper, "data"), []byte("x"), 0600))
	mustScratch(t, os.Mkdir(filepath.Join(dir, "empty"), 0700))
	for _, path := range []string{deeper, filepath.Dir(deeper), filepath.Join(dir, "empty"), dir} {
		mustScratch(t, os.Chmod(path, 0))
	}
}

func TestDisposableReclaimUnreadable(t *testing.T) {
	parent := t.TempDir()
	unlockTree(t, parent)
	sealed := abandonDisposable(t, parent)
	sealTree(t, sealed)
	got, err := reclaimDisposable(parent, checkPrefix)
	if err != nil || !slices.Equal(got, []string{filepath.Base(sealed)}) || scratchExists(sealed) || scratchExists(sealed+lockSuffix) {
		t.Fatalf("unreadable abandoned scratch kept: %v %v", got, err)
	}
}

func TestDisposableReleaseUnreadable(t *testing.T) {
	parent := t.TempDir()
	unlockTree(t, parent)
	d, err := newDisposable(parent, checkPrefix)
	mustScratch(t, err)
	sealTree(t, d.Dir)
	if err = d.Release(); err != nil || scratchExists(d.Dir) || scratchExists(d.Dir+lockSuffix) {
		t.Fatalf("release kept unreadable scratch: %v", err)
	}
}

// The ordinary profile's checkout and job home live in the temporary
// directory and are released after the run. It writes no trial scratch,
// so a nearly full temporary directory never overrides its adapter.
func TestScratchFloorMeasuresCheckoutVolume(t *testing.T) {
	p, s, dir, ids := batchProject(t, "individual", "solo")
	where := filepath.Join(dir, "where")
	p.TestRunner = "pwd -P >> '" + where + "'\n" + p.TestRunner
	var probed []string
	useVolumeSpace(t, func(path string) (uint64, error) {
		probed = append(probed, path)
		return 1, nil
	})
	r, err := p.Automatic(t.Context(), s, ids[0])
	if err != nil || r.Outcome != "passed" {
		t.Fatal(r, err)
	}
	temp, err := filepath.EvalSymlinks(os.TempDir())
	mustScratch(t, err)
	if len(probed) != 0 {
		t.Fatalf("held the job volume %v to a trial floor its adapter owns", probed)
	}
	trees := batchLines(dir, "where")
	if len(trees) != 1 || !strings.HasPrefix(trees[0], filepath.Join(temp, jobPrefix)) || scratchExists(filepath.Dir(trees[0])) {
		t.Fatalf("checkout %v not on the measured volume %s or not released", trees, temp)
	}
}

// The approved legacy isolated profile writes no trial scratch on this
// host: the stock adapter binds the job checkout read-only and gives the
// gate only an in-memory /tmp, and a remote adapter's selected worker
// enforces the worker-scratch floor itself. The runner measures nothing.
func TestLegacyAdapterScratchVolume(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "scripts", "mw-gate-isolated"))
	mustScratch(t, err)
	script := string(data)
	for _, want := range []string{"root=$(pwd -P)", `--ro-bind "$root" /work`, "--size 536870912 --tmpfs /tmp", "--remount-ro /"} {
		if !strings.Contains(script, want) {
			t.Fatalf("adapter lacks %q", want)
		}
	}
	for _, field := range strings.Fields(script) {
		switch field {
		case "--bind", "--bind-try", "--dev-bind", "--dev-bind-try", "mktemp":
			t.Fatalf("adapter writes disk outside the measured job directory: %s", field)
		}
	}
	legacy := Project{MigrationSandbox: &MigrationSandbox{ScratchRoot: t.TempDir()}, legacyIsolatedPolicy: "approved"}
	profile := legacy.selectProfile(ledger.Assignment{Work: ledger.Work{Stage: "verifying"}})
	if got := profile.volumes(); len(got) != 0 || profile.Floor != 0 {
		t.Fatalf("legacy profile measures %v against %d", got, profile.Floor)
	}
}
