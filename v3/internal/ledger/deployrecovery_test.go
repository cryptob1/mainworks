package ledger

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"mainworks.local/v3/internal/pgtest"
)

// deployGit is a disposable bare repository with real commits.
type deployGit struct {
	t    *testing.T
	repo string
}

func (g deployGit) git(args ...string) (string, error) {
	cmd := exec.Command("git", append([]string{"--git-dir=" + g.repo}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.invalid", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.invalid")
	out, err := cmd.Output()
	return strings.TrimSpace(string(out)), err
}

func (g deployGit) must(args ...string) string {
	g.t.Helper()
	out, err := g.git(args...)
	if err != nil {
		g.t.Fatal(args, err)
	}
	return out
}

func (g deployGit) commit(parent, message string) string {
	args := []string{"commit-tree", g.must("mktree"), "-m", message}
	if parent != "" {
		args = append(args, "-p", parent)
	}
	return g.must(args...)
}

type deployFixture struct {
	t       *testing.T
	s       *Store
	g       deployGit
	revs    []string
	r       DeployRecovery
	gitDown bool

	live, parked, middle, waiting, repair, other int64
}

func newDeployFixture(t *testing.T, url string) *deployFixture {
	t.Helper()
	ctx := t.Context()
	s, err := Open(ctx, url, rand.Text())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	s.SetLanes(2)
	s.PostMerge, s.RepairLive = true, true
	g := deployGit{t: t, repo: filepath.Join(t.TempDir(), "repo.git")}
	if out, err := exec.Command("git", "init", "-q", "--bare", g.repo).CombinedOutput(); err != nil {
		t.Fatal(err, string(out))
	}
	f := &deployFixture{t: t, s: s, g: g}
	parent := ""
	for i := range 5 {
		parent = g.commit(parent, fmt.Sprint("merge ", i))
		f.revs = append(f.revs, parent)
	}
	g.must("update-ref", "refs/heads/main", f.revs[4])
	revs := f.revs
	f.live = f.put(Work{Stage: "live", Base: revs[0], Head: revs[0], Candidate: revs[0], Epoch: 9})
	// #6193: merged and checked, then its deployment refused three times.
	f.parked = f.put(Work{Stage: "merged", Head: "h1", Candidate: revs[1], CheckedRevision: revs[1], PublishOrder: 1, Retries: 3, Failures: 1, Epoch: 7})
	f.middle = f.put(Work{Stage: "merged", Head: "h2", Candidate: revs[2], CheckedRevision: revs[2], PublishOrder: 2, Epoch: 5})
	f.waiting = f.put(Work{Stage: "merged", Head: "h3", Candidate: revs[3], PublishOrder: 3, Epoch: 4})
	// #6202: the startup repair, merged last and now main.
	f.repair = f.put(Work{Stage: "merged", Head: "h4", Candidate: revs[4], CheckedRevision: revs[4], PublishOrder: 4, Epoch: 6})
	f.other = f.put(Work{Stage: "ready"})
	f.event(f.parked, 7, "Deployer", "retry")
	if err = s.Pause(ctx, true); err != nil {
		t.Fatal(err)
	}
	f.r = DeployRecovery{Parked: f.parked, Epoch: 7, Candidate: revs[1], PriorLive: revs[0], Repair: f.repair, Tip: revs[4],
		Note: "Repair #6202 fixes the dashboard startup refusal of #6193"}
	return f
}

func (f *deployFixture) put(w Work) int64 {
	f.t.Helper()
	if err := f.s.db.QueryRow(f.t.Context(), "INSERT INTO mw3_work(project,body) VALUES($1,'{}') RETURNING id", f.s.project).Scan(&w.ID); err != nil {
		f.t.Fatal(err)
	}
	w.Title, w.Criteria, w.Priority, w.Updated = fmt.Sprint("work ", w.ID), "criteria", 1, time.Now()
	f.write(w)
	return w.ID
}

func (f *deployFixture) write(w Work) {
	f.t.Helper()
	if _, err := f.s.db.Exec(f.t.Context(), "UPDATE mw3_work SET body=$1 WHERE id=$2", w, w.ID); err != nil {
		f.t.Fatal(err)
	}
}

func (f *deployFixture) get(id int64) Work {
	f.t.Helper()
	w, err := f.s.Preview(f.t.Context(), id)
	if err != nil {
		f.t.Fatal(err)
	}
	return w
}

func (f *deployFixture) change(id int64, fn func(*Work)) {
	f.t.Helper()
	w := f.get(id)
	fn(&w)
	f.write(w)
}

func (f *deployFixture) event(id, epoch int64, actor, action string) {
	f.t.Helper()
	if _, err := f.s.db.Exec(f.t.Context(), `INSERT INTO mw3_events(work_id,at,actor,action,stage,detail,epoch)
 VALUES($1,clock_timestamp(),$3,$4,'merged','dashboard refused startup, exit 75',$2)`, id, epoch, actor, action); err != nil {
		f.t.Fatal(err)
	}
}

func (f *deployFixture) attempt(r DeployRecovery) error {
	tip := func(context.Context) (string, error) { return f.g.git("rev-parse", "--verify", "refs/heads/main") }
	descends := func(_ context.Context, older, newer string) (bool, error) {
		if f.gitDown {
			return false, errors.New("git is unavailable")
		}
		_, err := f.g.git("merge-base", "--is-ancestor", older, newer)
		var exit *exec.ExitError
		if errors.As(err, &exit) && exit.ExitCode() == 1 {
			return false, nil
		}
		return err == nil, err
	}
	return f.s.RecoverDeploy(f.t.Context(), r, tip, descends)
}

// snapshot is every work row and the event count of the project.
func (f *deployFixture) snapshot() string {
	f.t.Helper()
	var rows string
	var events int64
	if err := f.s.db.QueryRow(f.t.Context(), `SELECT coalesce((SELECT string_agg(body::text||coalesce(principal,'')||coalesce(expires::text,''),E'\n' ORDER BY id) FROM mw3_work WHERE project=$1),''),
 (SELECT count(*) FROM mw3_events e JOIN mw3_work w ON w.id=e.work_id WHERE w.project=$1)`, f.s.project).Scan(&rows, &events); err != nil {
		f.t.Fatal(err)
	}
	return fmt.Sprint(events, "\n", rows)
}

// A refused deployment parks #6193 while three later merges, the last one
// the startup repair #6202 on main, wait behind it. Recovery folds them into
// the repair's deployment: the combined revision reruns post-merge checks,
// deploys once, each item checks live, and a failed Live check rolls the
// shared revision back through the normal repair path.
func TestRecoverDeployFoldsWaitingMerges(t *testing.T) {
	f := newDeployFixture(t, pgtest.URL(t))
	ctx, s, revs := t.Context(), f.s, f.revs
	if note := DeployRecoveryNote(f.get(f.parked)); !strings.Contains(note, fmt.Sprintf("mw recover-deploy %d 7 %s", f.parked, revs[1])) {
		t.Fatalf("no Lead guidance for the parked deployment: %q", note)
	}
	byRecoveries := f.get(f.parked)
	byRecoveries.Retries, byRecoveries.Recoveries = 0, 3
	if note := DeployRecoveryNote(byRecoveries); note != "" {
		t.Fatalf("guidance for an item parked by unknown outcomes: %q", note)
	}
	if err := f.attempt(f.r); err != nil {
		t.Fatal(err)
	}
	group := fmt.Sprintf("repair-%d-7", f.repair)
	for i, id := range []int64{f.parked, f.middle, f.waiting} {
		w := f.get(id)
		if w.Stage != "merged" || w.Group != group || w.Candidate != revs[4] || w.IncludedRevision != revs[i+1] || w.PublishOrder != 4 || w.Retries != 0 || w.Owner != "" {
			t.Fatalf("work %d was not folded into the repair: %+v", id, w)
		}
	}
	if p := f.get(f.parked); p.Failures != 1 || p.Epoch != 8 || p.CheckedRevision != "" || DeployRecoveryNote(p) != "" {
		t.Fatalf("the parked history changed: %+v", p)
	}
	if l := f.get(f.repair); l.Group != group || l.CheckedRevision != "" || l.Epoch != 7 || l.Candidate != revs[4] {
		t.Fatalf("repair tip: %+v", l)
	}
	if o := f.get(f.other); o.Stage != "ready" || o.Epoch != 0 {
		t.Fatalf("unrelated work changed: %+v", o)
	}
	if err := f.attempt(f.r); !errors.Is(err, ErrStale) {
		t.Fatal("a repeated recovery was accepted", err)
	}
	if err := s.Pause(ctx, false); err != nil {
		t.Fatal(err)
	}
	id, err := s.Next(ctx)
	if err != nil || !slices.Contains([]int64{f.parked, f.middle, f.waiting, f.repair}, id) {
		t.Fatal("the recovered group is not next", id, err)
	}
	a, err := s.ClaimAutomatic(ctx, id, time.Minute)
	if err != nil || a.Owner != "Test Runner" || len(a.Members) != 3 || a.LastLive != revs[0] || a.Candidate != revs[4] {
		t.Fatalf("combined post-merge check: %+v %v", a.Work, err)
	}
	if err = s.Finish(ctx, a, Result{Outcome: "checked", Candidate: revs[4], Detail: "full post-merge checks passed"}); err != nil {
		t.Fatal(err)
	}
	if a, err = s.ClaimAutomatic(ctx, id, time.Minute); err != nil || a.Owner != "Deployer" || len(a.Members) != 3 || a.LastLive != revs[0] {
		t.Fatalf("combined deployment: %+v %v", a.Work, err)
	}
	if err = s.Finish(ctx, a, Result{Outcome: "passed", Candidate: revs[4], Detail: "deployed"}); err != nil {
		t.Fatal(err)
	}
	all := []int64{f.parked, f.middle, f.waiting, f.repair}
	for _, wid := range all {
		if w := f.get(wid); w.Stage != "released" || w.Candidate != revs[4] {
			t.Fatalf("work %d did not release with the repair: %+v", wid, w)
		}
	}
	if a, err = s.Claim(ctx, id, time.Minute); err != nil || a.Owner != "Validator" {
		t.Fatalf("independent live check: %+v %v", a.Work, err)
	}
	if err = s.Finish(ctx, a, Result{Outcome: "failed", Candidate: revs[4], Detail: "live check failed"}); err != nil {
		t.Fatal(err)
	}
	if l := f.get(id); l.Stage != "rework" || l.FailedRelease != revs[4] {
		t.Fatalf("failed live check: %+v", l)
	}
	for _, wid := range all {
		if w := f.get(wid); wid != id && (w.Stage != "released" || !w.Recheck || w.After != id) {
			t.Fatalf("work %d was not rolled back with the shared revision: %+v", wid, w)
		}
	}
	if p := f.get(f.parked); p.IncludedRevision != revs[1] {
		t.Fatalf("the original revision was lost: %+v", p)
	}
}

// Every precondition refuses before any change, and a Git failure in the
// middle of the checks rolls the whole transaction back.
func TestRecoverDeployRefusesWithoutChange(t *testing.T) {
	url := pgtest.URL(t)
	for _, c := range []struct {
		name, want string
		change     func(*deployFixture, *DeployRecovery)
	}{
		{"running", "pause the project", func(f *deployFixture, _ *DeployRecovery) {
			if err := f.s.Pause(f.t.Context(), false); err != nil {
				f.t.Fatal(err)
			}
		}},
		{"stale epoch", "superseded", func(_ *deployFixture, r *DeployRecovery) { r.Epoch++ }},
		{"wrong candidate", "superseded", func(f *deployFixture, r *DeployRecovery) { r.Candidate = f.revs[2] }},
		{"changed prior Live", "prior Live", func(f *deployFixture, r *DeployRecovery) { r.PriorLive = f.revs[1] }},
		{"not the newest merge", "repair tip", func(f *deployFixture, r *DeployRecovery) { r.Repair, r.Tip = f.waiting, f.revs[3] }},
		{"drift", "drift", func(f *deployFixture, _ *DeployRecovery) {
			f.g.must("update-ref", "refs/heads/main", f.g.commit(f.revs[4], "pushed outside the queue"))
		}},
		{"owner", "assignment", func(f *deployFixture, _ *DeployRecovery) {
			if _, err := f.s.db.Exec(f.t.Context(), "UPDATE mw3_work SET expires=clock_timestamp()+interval '1 minute' WHERE id=$1", f.middle); err != nil {
				f.t.Fatal(err)
			}
		}},
		{"unrelated hold", "hold", func(f *deployFixture, _ *DeployRecovery) {
			f.change(f.other, func(w *Work) { w.Attention = "Interactive QA could not decide" })
		}},
		{"pending live check", "live check", func(f *deployFixture, _ *DeployRecovery) {
			f.put(Work{Stage: "released", Head: "h5", Candidate: f.revs[0]})
		}},
		{"partial group", "partial group", func(f *deployFixture, _ *DeployRecovery) {
			f.change(f.middle, func(w *Work) { w.Group = "shared" })
			f.put(Work{Stage: "rework", Head: "h6", Group: "shared"})
		}},
		{"unknown outcome", "deploy refusal", func(f *deployFixture, _ *DeployRecovery) { f.event(f.parked, 8, "Deployer", "recovered") }},
		{"another parked merge", "parked too", func(f *deployFixture, _ *DeployRecovery) {
			f.change(f.middle, func(w *Work) { w.Retries = 3 })
		}},
		{"not checked", "post-merge checks", func(f *deployFixture, _ *DeployRecovery) {
			f.change(f.parked, func(w *Work) { w.CheckedRevision = "" })
		}},
		{"broken ancestry", "does not descend", func(f *deployFixture, _ *DeployRecovery) {
			f.change(f.waiting, func(w *Work) { w.Candidate = f.g.commit(f.revs[0], "diverged") })
		}},
		{"git unavailable", "unknown", func(f *deployFixture, _ *DeployRecovery) { f.gitDown = true }},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newDeployFixture(t, url)
			r := f.r
			c.change(f, &r)
			before := f.snapshot()
			err := f.attempt(r)
			if err == nil || !strings.Contains(err.Error(), c.want) || !strings.Contains(err.Error(), "nothing changed") {
				t.Fatalf("expected a refusal naming %q: %v", c.want, err)
			}
			if after := f.snapshot(); after != before {
				t.Fatalf("a refused recovery changed the ledger:\n%s\n%s", before, after)
			}
		})
	}
}

// The repair tip merged in a shared batch with a sibling that already passed
// post-merge checks on the same tip. Recovery clears every member's check, so
// whichever member is claimed first reruns the full post-merge checks.
func TestRecoverDeploySharedBatchTip(t *testing.T) {
	f := newDeployFixture(t, pgtest.URL(t))
	ctx, s, revs := t.Context(), f.s, f.revs
	f.change(f.repair, func(w *Work) { w.Group = "batch-6202" })
	sibling := f.put(Work{Stage: "merged", Head: "h7", Candidate: revs[4], CheckedRevision: revs[4], PublishOrder: 4, Group: "batch-6202", Epoch: 6, Retries: 1})
	f.change(sibling, func(w *Work) { w.Priority = 0 })
	f.change(f.parked, func(w *Work) {
		next := time.Now().Add(time.Hour)
		w.RetryAt, w.Slot = &next, true
	})
	if err := f.attempt(f.r); err != nil {
		t.Fatal(err)
	}
	group := fmt.Sprintf("repair-%d-7", f.repair)
	for _, id := range []int64{f.parked, f.middle, f.waiting, f.repair, sibling} {
		if w := f.get(id); w.Group != group || w.CheckedRevision != "" || w.Candidate != revs[4] || w.RetryAt != nil || w.Slot {
			t.Fatalf("work %d keeps an earlier check or backoff: %+v", id, w)
		}
	}
	if w := f.get(sibling); w.IncludedRevision != revs[4] || w.Retries != 0 {
		t.Fatalf("sibling: %+v", w)
	}
	if err := s.Pause(ctx, false); err != nil {
		t.Fatal(err)
	}
	id, err := s.Next(ctx)
	if err != nil || id != sibling {
		t.Fatal("the checked sibling is not next", id, err)
	}
	a, err := s.ClaimAutomatic(ctx, id, time.Minute)
	if err != nil || a.Owner != "Test Runner" || len(a.Members) != 4 {
		t.Fatalf("the sibling skipped the combined post-merge check: %+v %v", a.Work, err)
	}
	if err = s.Finish(ctx, a, Result{Outcome: "passed", Candidate: revs[4], Detail: "deployed"}); err == nil {
		t.Fatal("a deployment was accepted without the combined post-merge check")
	}
}
