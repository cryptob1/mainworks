package runner

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"mainworks.local/v3/internal/gitops"
	"mainworks.local/v3/internal/ledger"
	"mainworks.local/v3/internal/pgtest"
)

// Candidate validation on several fake validation hosts. The probe refuses
// a host while a down-HOST file exists, like an unreachable machine.
const (
	vhHostA = "mw-validation-host-a"
	vhHostB = "mw-validation-host-b"
)

func vhProbe(t *testing.T, dir string) string {
	t.Helper()
	probe := filepath.Join(dir, "probe")
	script := `#!/bin/sh
[ ! -e "` + dir + `/down-$MW_HOST" ]
`
	if err := os.WriteFile(probe, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return probe
}

func vhMachines(t *testing.T, dir string) string {
	t.Helper()
	host, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	probe := vhProbe(t, dir)
	machines := map[string]Machine{}
	machines[host] = Machine{Slots: 8, Stages: []string{"building", "verifying", "review", "approved", "merged", "released"}}
	machines[vhHostA] = Machine{Slots: 1, Stages: []string{"validation"}, Probe: probe}
	machines[vhHostB] = Machine{Slots: 1, Stages: []string{"validation"}, Probe: probe}
	machines["mw-validation-host-off"] = Machine{Slots: 1, Stages: []string{"validation"}, Disabled: true}
	data, err := json.Marshal(machines)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "machines")
	if err = os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func vhDown(t *testing.T, dir, host string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "down-"+host), nil, 0o600); err != nil {
		t.Fatal(err)
	}
}

// TestValidationLeaseSkipsBusyAndDownHosts reserves validations without a
// database: busy, down and disabled hosts are skipped, never waited on, and
// the project limit holds even with a free host.
func TestValidationLeaseSkipsBusyAndDownHosts(t *testing.T) {
	dir := t.TempDir()
	host, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	p := Project{Repo: filepath.Join(dir, "origin.git"), Machines: vhMachines(t, dir)}
	if p.ValidationLimit() != 2 {
		t.Fatal("the default limit must be two", p.ValidationLimit())
	}
	reserve := func(want string) *validationLease {
		t.Helper()
		l, err := p.reserveValidation(t.Context(), host)
		if want == "" {
			if l != nil {
				l.Close()
			}
			if !errors.Is(err, ledger.ErrBusy) {
				t.Fatalf("expected the validation to be skipped, got %v", err)
			}
			return nil
		}
		if err != nil || l.Host != want {
			t.Fatalf("got %+v %v, want host %s", l, err, want)
		}
		return l
	}
	running := func(want int) {
		t.Helper()
		if n, err := p.RunningValidations(); err != nil || n != want {
			t.Fatalf("running validations %d %v, want %d", n, err, want)
		}
	}
	running(0)
	a := reserve(vhHostA)
	b := reserve(vhHostB)
	// Both hosts busy and the limit reached: skipped at once.
	reserve("")
	running(2)
	b.Close()
	running(1)
	// A busy and B down: skipped, never waited on.
	vhDown(t, dir, vhHostB)
	reserve("")
	a.Close()
	running(0)
	// One host down falls back to the remaining host.
	a = reserve(vhHostA)
	reserve("")
	a.Close()
	if err = os.Remove(filepath.Join(dir, "down-"+vhHostB)); err != nil {
		t.Fatal(err)
	}
	// The project limit holds although a second host is free.
	p.Validations = 1
	a = reserve(vhHostA)
	reserve("")
	a.Close()
	running(0)
}

// vhProject is laneProject with two fake validation hosts. Validate logs
// its interval and the host it was given, around the middle commands.
func vhProject(t *testing.T, root, middle string) (Project, *ledger.Store) {
	t.Helper()
	p, key := laneProject(t, root, 2, "")
	p.Machines = vhMachines(t, root)
	logs := queueLogs{root}.write()
	p.Validate = fmt.Sprintf(`echo "validate $MW_ID start $(date +%%s%%N)" >> %[1]s
echo "vhost $MW_ID $MW_VALIDATION_HOST" >> %[1]s
%[2]s
echo "validate $MW_ID end $(date +%%s%%N)" >> %[1]s
`, logs, middle)
	s, err := ledger.Open(t.Context(), pgtest.URL(t), key)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	s.SetLanes(p.LaneLimit())
	return p, s
}

func vhHosts(t *testing.T, root string) map[int64]string {
	t.Helper()
	fields, ids := line(t, queueLogs{root}, "vhost")
	hosts := map[int64]string{}
	for i, f := range fields {
		parts := strings.Fields(f)
		if len(parts) > 2 {
			hosts[ids[i]] = parts[2]
		} else {
			hosts[ids[i]] = ""
		}
	}
	return hosts
}

// vhLaneOrder checks that every item is live, deployed once in lane order
// and that main ends at the last published candidate.
func vhLaneOrder(t *testing.T, s *ledger.Store, p Project, root string, ids []int64) {
	t.Helper()
	ctx := t.Context()
	lane, candidate := map[int64]int64{}, map[int64]string{}
	for _, id := range ids {
		w, err := s.Preview(ctx, id)
		if err != nil || w.Stage != "live" {
			t.Fatalf("work %d is not live: %s %v", id, w.Stage, err)
		}
		lane[id], candidate[id] = w.Lane, w.Candidate
	}
	order := append([]int64{}, ids...)
	sort.Slice(order, func(i, j int) bool { return lane[order[i]] < lane[order[j]] })
	if _, deployed := line(t, queueLogs{root}, "deploy"); fmt.Sprint(deployed) != fmt.Sprint(order) {
		t.Fatalf("publication order %v, want lane order %v", deployed, order)
	}
	tip, err := gitops.Base(ctx, p.Repo)
	last := candidate[order[len(order)-1]]
	if err != nil || tip != last {
		t.Fatalf("main is %s (%v), want the last published candidate %s", tip, err, last)
	}
	for _, id := range order[:len(order)-1] {
		if ok, err := gitops.Ancestor(ctx, p.Repo, candidate[id], tip); err != nil || !ok {
			t.Fatalf("work %d is missing from main: %v", id, err)
		}
	}
}

// Two independent candidates validate at once on different hosts and both land.
func TestValidationHostsParallel(t *testing.T) {
	root := filepath.Join(t.TempDir(), "parallel")
	barrier := filepath.Join(root, "barrier")
	// Each validation waits until both started, bounded well inside Seconds.
	middle := `mkdir -p "` + barrier + `"
touch "` + barrier + `/$MW_ID"
i=0
while [ "$(ls "` + barrier + `" | wc -l)" -lt 2 ] && [ "$i" -lt 150 ]; do sleep 0.1; i=$((i+1)); done`
	p, s := vhProject(t, root, middle)
	ids := laneItems(t, s, 2)
	runToLive(t, t.Context(), s, p)
	logs := queueLogs{root}
	hosts := vhHosts(t, root)
	for _, id := range ids {
		if h := hosts[id]; h != vhHostA && h != vhHostB {
			t.Fatalf("work %d validated on %q, want a validation host", id, h)
		}
		if n := countLines(t, logs, "validate", id); n != 1 {
			t.Fatalf("work %d validated %d times, want 1", id, n)
		}
	}
	if hosts[ids[0]] == hosts[ids[1]] {
		t.Fatal("both validations used one host", hosts)
	}
	aStart, aEnd := stageInterval(t, logs, "validate", ids[0])
	bStart, bEnd := stageInterval(t, logs, "validate", ids[1])
	if !aStart.Before(bEnd) || !bStart.Before(aEnd) {
		t.Fatal("the two validations did not run at the same time")
	}
	vhLaneOrder(t, s, p, root, ids)
}

// A stacked pair lands in order: the later candidate finishes validating
// first but merges only after the earlier one lands.
func TestValidationHostsStackedOrder(t *testing.T) {
	root := filepath.Join(t.TempDir(), "stacked")
	p, s := vhProject(t, root, `if [ "$MW_TITLE" = first ]; then sleep 3; fi`)
	ctx := t.Context()
	ids := laneItems(t, s, 2, "first", "second")
	for i, id := range ids {
		for _, step := range []string{"build", "test"} {
			if r, err := p.Automatic(ctx, s, id); err != nil || r.Outcome != "passed" {
				t.Fatal(id, step, err, r)
			}
		}
		w, err := s.Preview(ctx, id)
		if err != nil || w.Stage != "review" || (i > 0 && w.QueueAfter != ids[i-1]) {
			t.Fatalf("work %d did not stack: stage %s after %d, error %v", id, w.Stage, w.QueueAfter, err)
		}
	}
	runToLive(t, ctx, s, p)
	logs := queueLogs{root}
	_, firstEnd := stageInterval(t, logs, "validate", ids[0])
	_, secondEnd := stageInterval(t, logs, "validate", ids[1])
	if !secondEnd.Before(firstEnd) {
		t.Fatal("the later candidate did not finish validating first")
	}
	vhLaneOrder(t, s, p, root, ids)
}

// With one host down validation falls back to one at a time on the other.
func TestValidationHostsOneDown(t *testing.T) {
	root := filepath.Join(t.TempDir(), "down")
	p, s := vhProject(t, root, "sleep 0.5")
	vhDown(t, root, vhHostB)
	ids := laneItems(t, s, 2)
	runToLive(t, t.Context(), s, p)
	logs := queueLogs{root}
	for id, h := range vhHosts(t, root) {
		if h != vhHostA {
			t.Fatalf("work %d validated on %q with %s down", id, h, vhHostB)
		}
	}
	aStart, aEnd := stageInterval(t, logs, "validate", ids[0])
	bStart, bEnd := stageInterval(t, logs, "validate", ids[1])
	if aStart.Before(bEnd) && bStart.Before(aEnd) {
		t.Fatal("validations overlapped on a single available host")
	}
	vhLaneOrder(t, s, p, root, ids)
}
