package runner

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"mainworks.local/v3/internal/ledger"
)

// trialProfile is the execution path executeAssigned selects for one
// assignment, with the directories that path writes disposable data to
// and the configured disk floor that applies to them. The runner both
// creates its disposable directories and measures free space from this
// one value, so it never writes scratch to a volume it did not measure
// and never measures a volume the selected path does not use.
type trialProfile struct {
	// Name labels the profile in waits: ordinary, sandboxed or approved
	// legacy isolated.
	Name string
	// Sandboxed selects the bubblewrap source check and Test Runner path.
	Sandboxed bool
	// Home holds the job home, checkout and snapshot checks. It holds no
	// trial scratch, so it is not held to a trial floor.
	Home string
	// Scratch holds the /scratch directory of each sandboxed check. Empty
	// when the selected path mounts no /scratch.
	Scratch string
	// Floor is the free space in bytes the profile's trial scratch volume
	// must keep, the configured floor of the trial that writes there. Zero
	// means the runner writes no trial scratch for this profile: its
	// trusted adapter places the trial and enforces its own configured
	// floor on the volume it actually uses, worker-scratch on the selected
	// worker or mw-test's -min-free-gib on its hosts, and the adapter's
	// busy exit stays the authoritative wait.
	Floor int64
}

// workerScratchFloor is the configured floor of isolated-test scratch,
// shared with v3/scripts/worker-scratch: the 30 GiB validation minimum
// plus 2 GiB of working room. The runner applies it to the /scratch
// volume it owns and worker-scratch applies the same number on the
// selected worker. TestWorkerScratchSharesFloor keeps them in step.
// Never lower it to push work through; free space instead.
const workerScratchFloor int64 = (30 + 2) << 30

// selectProfile is the single routing decision executeAssigned follows. A
// verification runs sandboxed for historical work and whenever
// MigrationSandbox is configured, except a fresh candidate under the
// approved legacy isolated policy, whose trusted adapter owns its own
// isolation and never receives a /scratch under ScratchRoot.
func (p Project) selectProfile(a ledger.Assignment) trialProfile {
	historical := len(p.RehearsalChecks) > 0 || a.RehearsalBase != "" || a.ResumedFrom != ""
	legacyFresh := a.Stage == "verifying" && !historical && p.legacyIsolatedPolicy != ""
	t := trialProfile{Name: "ordinary", Home: filepath.Clean(os.TempDir())}
	switch {
	case a.Stage != "verifying":
	case historical || (p.MigrationSandbox != nil && !legacyFresh):
		t.Name, t.Sandboxed = "sandboxed", true
		if s := p.MigrationSandbox; s != nil && s.ScratchRoot != "" {
			t.Scratch, t.Floor = filepath.Clean(s.ScratchRoot), workerScratchFloor
		}
	case legacyFresh:
		// The approved adapter places the trial itself, for example on a
		// remote worker that sources worker-scratch, whose admission stays
		// authoritative whatever this host's temporary directory holds.
		t.Name = "approved legacy isolated"
	}
	return t
}

// volumes are the trial scratch volumes the runner itself writes for this
// profile and measures against its floor.
func (t trialProfile) volumes() []string {
	if t.Scratch == "" {
		return nil
	}
	return []string{t.Scratch}
}

// reclaimScratch removes abandoned runner scratch after proving no live
// owner, before any measurement, so freed space counts. It covers the
// profile's volumes and a configured ScratchRoot even when this
// assignment does not use it, because an earlier sandboxed run may have
// left scratch there. What it reclaimed and what it had to preserve stays
// visible in the result detail.
func (p Project) reclaimScratch(t trialProfile, r *ledger.Result) {
	roots := [][]string{{t.Home, checkPrefix, jobPrefix}}
	scratch := t.Scratch
	if s := p.MigrationSandbox; scratch == "" && s != nil && s.ScratchRoot != "" {
		scratch = filepath.Clean(s.ScratchRoot)
	}
	if scratch != "" && scratch != t.Home {
		roots = append(roots, []string{scratch, checkPrefix})
	}
	for _, root := range roots {
		names, err := reclaimDisposable(root[0], root[1:]...)
		if len(names) > 0 {
			r.Detail += fmt.Sprintf("\nReclaimed abandoned runner scratch in %s: %s", root[0], strings.Join(names, ", "))
		}
		if err != nil {
			r.Detail += fmt.Sprintf("\nScratch reclaim in %s preserved what it could not remove safely: %v", root[0], err)
		}
	}
}

// scratchSpaceError reports a scratch volume below the configured floor,
// measured by this runner and never inferred from candidate output.
type scratchSpaceError struct {
	Profile, Volume     string
	Available, Required uint64
}

func (e *scratchSpaceError) Error() string {
	return fmt.Sprintf("Waiting for disk space: scratch volume %s of the %s trial profile has %d bytes available, below the %d bytes required by the worker-scratch floor (30 GiB validation minimum plus 2 GiB of working room). Infrastructure wait before any checkout or test; no defect is charged and nothing is approved. Free space on that volume; never lower the floor.", e.Volume, e.Profile, e.Available, e.Required)
}

// volumeSpace reports the bytes available to this user on path's volume.
var volumeSpace = statfsSpace

func statfsSpace(path string) (uint64, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return 0, err
	}
	return uint64(st.Bavail) * uint64(st.Bsize), nil
}

// check runs before any candidate, checkout or test of a verification,
// after reclaimScratch. It measures each of the profile's volumes against
// its floor. Below the floor the outcome is a slot wait: requeued without
// a retry or defect, the submission kept, nothing approved, the measured
// and required bytes recorded. A failed measurement stays an ordinary
// infrastructure retry.
func (t trialProfile) check(r *ledger.Result) error {
	if t.Floor <= 0 {
		return nil
	}
	required := uint64(t.Floor)
	for _, volume := range t.volumes() {
		available, err := volumeSpace(volume)
		if err != nil {
			return fmt.Errorf("scratch volume %s of the %s trial profile unreadable: %w", volume, t.Name, err)
		}
		if available < required {
			r.Outcome = "slot"
			return &scratchSpaceError{Profile: t.Name, Volume: volume, Available: available, Required: required}
		}
	}
	return nil
}
