package runner

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"mainworks.local/v3/internal/ledger"
)

// The scratch volumes come from the profile the assignment actually runs
// under, the same value that later chooses where scratch is created.
func TestTrialProfileSelection(t *testing.T) {
	temp := filepath.Clean(os.TempDir())
	root := t.TempDir()
	sandbox := &MigrationSandbox{ScratchRoot: root + "/"}
	verify := ledger.Assignment{Work: ledger.Work{Stage: "verifying"}}
	resumed := ledger.Assignment{Work: ledger.Work{Stage: "verifying", ResumedFrom: "GY-1"}}
	build := ledger.Assignment{Work: ledger.Work{Stage: "building"}}
	legacy := Project{MigrationSandbox: sandbox, legacyIsolatedPolicy: "approved"}
	for _, c := range []struct {
		name      string
		p         Project
		a         ledger.Assignment
		profile   string
		sandboxed bool
		volumes   []string
	}{
		{"ordinary", Project{}, verify, "ordinary", false, nil},
		{"sandbox without scratch root", Project{MigrationSandbox: &MigrationSandbox{}}, verify, "sandboxed", true, nil},
		{"sandbox", Project{MigrationSandbox: sandbox}, verify, "sandboxed", true, []string{root}},
		{"rehearsal default sandbox", Project{RehearsalChecks: map[string]string{"check": "true"}}, verify, "sandboxed", true, nil},
		{"legacy fresh", legacy, verify, "approved legacy isolated", false, nil},
		{"legacy historical", legacy, resumed, "sandboxed", true, []string{root}},
		{"builder", Project{MigrationSandbox: sandbox}, build, "ordinary", false, nil},
	} {
		got := c.p.selectProfile(c.a)
		floor := int64(0)
		if len(c.volumes) > 0 {
			floor = workerScratchFloor
		}
		if got.Name != c.profile || got.Sandboxed != c.sandboxed || got.Home != temp || got.Floor != floor || !slices.Equal(got.volumes(), c.volumes) {
			t.Errorf("%s: %+v volumes %v", c.name, got, got.volumes())
		}
	}
}

// A trial its adapter places keeps the adapter's admission: a nearly
// full temporary directory never makes the approved legacy adapter wait,
// while the sandboxed profile holds its ScratchRoot to the floor.
func TestScratchFloorFollowsSelectedProfile(t *testing.T) {
	disk := t.TempDir()
	var probed []string
	// Every local volume is nearly full.
	useVolumeSpace(t, func(path string) (uint64, error) {
		probed = append(probed, path)
		return 1, nil
	})
	p := Project{Repo: filepath.Join(t.TempDir(), "missing.git"),
		MigrationSandbox: &MigrationSandbox{ScratchRoot: disk}, legacyIsolatedPolicy: "approved"}
	run := func(w ledger.Work) (ledger.Result, error) {
		probed = nil
		r := ledger.Result{Outcome: "retry"}
		err := p.execute(t.Context(), ledger.Assignment{Work: w}, &r)
		return r, err
	}
	var short *scratchSpaceError
	// The approved legacy isolated adapter places the trial itself, for
	// example on a remote worker whose worker-scratch admission decides.
	// Without a repository this fixture then stops at the candidate as a retry.
	r, err := run(ledger.Work{Stage: "verifying", Head: "unbuilt"})
	if err == nil || errors.As(err, &short) || r.Outcome != "retry" || len(probed) != 0 {
		t.Fatalf("legacy profile overrode its adapter's admission: %v %+v %v", err, r, probed)
	}
	// Its historical checks run sandboxed with /scratch there, so they wait.
	r, err = run(ledger.Work{Stage: "verifying", Head: "unbuilt", ResumedFrom: "GY-1", SourceChecks: []string{"test"}})
	if !errors.As(err, &short) || r.Outcome != "slot" || short.Volume != disk || short.Profile != "sandboxed" || short.Available != 1 || short.Required != uint64(workerScratchFloor) || !slices.Equal(probed, []string{disk}) || !strings.Contains(err.Error(), "sandboxed trial profile") {
		t.Fatalf("sandboxed historical profile did not wait on its scratch volume: %v %+v %v", err, r, probed)
	}
}

// Tests never depend on the free disk space of the host running them:
// each sees ample space unless it installs its own measurement with
// useVolumeSpace. TestStatfsSpace covers the real measurement.
func init() {
	volumeSpace = func(string) (uint64, error) { return 1 << 62, nil }
	// Every execute reclaims abandoned scratch in the temporary directory.
	// Give this test binary a private one, so it never touches the scratch
	// of the runner or checkout it was started from.
	if dir, err := os.MkdirTemp("", "mwt"); err == nil {
		os.Setenv("TMPDIR", dir)
	}
}

func TestStatfsSpace(t *testing.T) {
	if _, err := statfsSpace(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	if _, err := statfsSpace(filepath.Join(t.TempDir(), "missing")); err == nil {
		t.Fatal("measured a missing volume")
	}
}
