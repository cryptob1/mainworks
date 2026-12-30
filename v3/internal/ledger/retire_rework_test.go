package ledger

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mainworks.local/v3/internal/pgtest"
)

// coveredFixture is a paused project with one ordinary rework item parked
// after its Builder returned no submission, so it has no head, base or
// candidate, and one live work item whose revision is on main, in a
// disposable PostgreSQL ledger and Git repository.
type coveredFixture struct {
	*retireFixture
	work, replacement int64
	c                 CoveredRework
}

func newCoveredFixture(t *testing.T, url string) *coveredFixture {
	t.Helper()
	ctx := t.Context()
	s, err := Open(ctx, url, rand.Text())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	g := deployGit{t: t, repo: filepath.Join(t.TempDir(), "repo.git")}
	if out, err := exec.Command("git", "init", "-q", "--bare", g.repo).CombinedOutput(); err != nil {
		t.Fatal(err, string(out))
	}
	f := &coveredFixture{retireFixture: &retireFixture{deployFixture: &deployFixture{t: t, s: s, g: g}}}
	parent := ""
	for i := range 3 {
		parent = g.commit(parent, fmt.Sprint("main ", i))
		f.revs = append(f.revs, parent)
	}
	g.must("update-ref", "refs/heads/main", f.revs[2])
	f.work = f.put(Work{Stage: "rework", Epoch: 6, Retries: 3, Reason: "Builder exited without a submission"})
	f.replacement = f.put(Work{Stage: "live", Base: f.revs[0], Head: "replacement-head", Candidate: f.revs[1], Epoch: 9})
	f.record(f.work, 1, "Coordinator", "assigned", "building", "")
	f.record(f.work, 6, "Builder", "retry", "rework", "")
	f.record(f.replacement, 9, "Validator", "passed", "live", f.revs[1])
	if err = s.Pause(ctx, true); err != nil {
		t.Fatal(err)
	}
	f.c = CoveredRework{Work: f.work, Epoch: 6, Replacement: f.replacement, Revision: f.revs[2],
		Scope: CoveredScope(f.work, 6, f.replacement), Note: "Live work integrated the earlier change and a current browser check covers it"}
	return f
}

func (f *coveredFixture) retireCovered(r CoveredRework) error {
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
	return f.s.RetireCoveredRework(f.t.Context(), r, tip, descends)
}

// The parked rework is archived with its live replacement recorded. Its
// history, reason and failure counts stay, nothing is delivered, retried or
// passed and the replacement is untouched. Plain supersede still refuses an
// empty submission and still archives a real one.
func TestRetireCoveredRework(t *testing.T) {
	f := newCoveredFixture(t, pgtest.URL(t))
	ctx := t.Context()
	before, replacement, history := f.get(f.work), f.get(f.replacement), f.events(f.work)
	snapshot := f.snapshot()
	if err := f.s.Supersede(ctx, f.work, before.Epoch, "", f.revs[2], "covered"); err == nil || f.snapshot() != snapshot {
		t.Fatal("plain supersede accepted an empty submission", err)
	}
	if err := f.retireCovered(f.c); err != nil {
		t.Fatal(err)
	}
	w := f.get(f.work)
	if w.Stage != "archived" || w.Epoch != before.Epoch+1 || w.Head != "" || w.Base != "" || w.Candidate != "" || w.Retries != before.Retries || w.Failures != before.Failures || w.Owner != "" {
		t.Fatalf("the rework was not archived as evidence: %+v", w)
	}
	if !strings.Contains(w.Reason, before.Reason) || !strings.Contains(w.Reason, f.c.Note) || !strings.Contains(w.Reason, fmt.Sprintf("work %d", f.replacement)) || !strings.Contains(w.Reason, f.revs[1]) {
		t.Fatalf("the archive lost its reason or replacement: %q", w.Reason)
	}
	if after := f.get(f.replacement); after.Stage != "live" || after.Epoch != replacement.Epoch || after.Candidate != replacement.Candidate {
		t.Fatalf("the replacement changed: %+v", after)
	}
	events := f.events(f.work)
	if len(events) != len(history)+1 || events[len(events)-1] != "Operator retired-covered" || strings.Join(events[:len(history)], ",") != strings.Join(history, ",") {
		t.Fatalf("expected the kept history and one operator event: %v then %v", history, events)
	}
	if err := f.retireCovered(f.c); !errors.Is(err, ErrStale) {
		t.Fatal("a retired item was retired twice", err)
	}
	queued := f.put(Work{Stage: "queued", Head: "queued-head", Epoch: 2})
	if err := f.s.Supersede(ctx, queued, 2, "queued-head", f.revs[2], "covered by main"); err != nil {
		t.Fatal("plain supersede no longer archives a real submission", err)
	}
	if q := f.get(queued); q.Stage != "archived" || q.Head != "queued-head" || q.Epoch != 3 {
		t.Fatalf("plain supersede: %+v", q)
	}
}

// Every changed, owned, ambiguous, dependent, shared, repaired, legacy,
// Doctor feedback, held or published item, every unproven replacement and
// every missing confirmation refuses before any change.
func TestRetireCoveredReworkRefusesWithoutChange(t *testing.T) {
	url := pgtest.URL(t)
	for _, c := range []struct {
		name, want string
		keepScope  bool
		change     func(*coveredFixture, *CoveredRework)
	}{
		{"running", "pause the project", false, func(f *coveredFixture, _ *CoveredRework) {
			if err := f.s.Pause(f.t.Context(), false); err != nil {
				f.t.Fatal(err)
			}
		}},
		{"stale epoch", "superseded", false, func(_ *coveredFixture, r *CoveredRework) { r.Epoch++ }},
		{"wrong scope", "confirm the scope", true, func(_ *coveredFixture, r *CoveredRework) { r.Scope = "yes" }},
		{"scope of another epoch", "confirm the scope", true, func(f *coveredFixture, r *CoveredRework) { r.Scope = CoveredScope(f.work, 5, f.replacement) }},
		{"no rationale", "rationale", false, func(_ *coveredFixture, r *CoveredRework) { r.Note = " " }},
		{"self replacement", "different", false, func(_ *coveredFixture, r *CoveredRework) { r.Replacement = r.Work }},
		{"short revision", "full main revision", false, func(_ *coveredFixture, r *CoveredRework) { r.Revision = "main" }},
		{"current head", "current submission", false, func(f *coveredFixture, _ *CoveredRework) { f.change(f.work, func(w *Work) { w.Head = "head" }) }},
		{"current base", "current submission", false, func(f *coveredFixture, _ *CoveredRework) { f.change(f.work, func(w *Work) { w.Base = f.revs[0] }) }},
		{"current candidate", "current submission", false, func(f *coveredFixture, _ *CoveredRework) { f.change(f.work, func(w *Work) { w.Candidate = f.revs[1] }) }},
		{"not parked", "ordinary rework parked", false, func(f *coveredFixture, _ *CoveredRework) { f.change(f.work, func(w *Work) { w.Retries = 0 }) }},
		{"not rework", "ordinary rework parked", false, func(f *coveredFixture, _ *CoveredRework) { f.change(f.work, func(w *Work) { w.Stage = "queued" }) }},
		{"owned", "actively owned", false, func(f *coveredFixture, _ *CoveredRework) { f.change(f.work, func(w *Work) { w.Owner = "Builder" }) }},
		{"leased", "assignment", false, func(f *coveredFixture, _ *CoveredRework) {
			f.sql("UPDATE mw3_work SET principal='p',expires=clock_timestamp()+interval '1 minute' WHERE id=$1", f.work)
		}},
		{"active assignment", "assignment", false, func(f *coveredFixture, _ *CoveredRework) {
			f.sql("UPDATE mw3_work SET expires=clock_timestamp()+interval '1 minute' WHERE id=$1", f.put(Work{Stage: "building", Head: "other"}))
		}},
		{"dependent", "depends", false, func(f *coveredFixture, _ *CoveredRework) { f.put(Work{Stage: "ready", After: f.work}) }},
		{"prerequisite", "depends", false, func(f *coveredFixture, _ *CoveredRework) { f.put(Work{Stage: "ready", Needs: []int64{f.work}}) }},
		{"attention", "attention", false, func(f *coveredFixture, _ *CoveredRework) { f.change(f.work, func(w *Work) { w.Attention = "Interactive QA could not decide" }) }},
		{"account wait", "attention", false, func(f *coveredFixture, _ *CoveredRework) { f.change(f.work, func(w *Work) { w.Waiting = SessionsBusy }) }},
		{"investigating", "attention", false, func(f *coveredFixture, _ *CoveredRework) {
			f.change(f.work, func(w *Work) { now := time.Now(); w.HoldAt = &now })
		}},
		{"pending repair", "pending repair", false, func(f *coveredFixture, _ *CoveredRework) {
			repair := f.put(Work{Stage: "ready"})
			f.change(f.work, func(w *Work) { w.HoldRepair = repair })
		}},
		{"lead plan", "pending repair", false, func(f *coveredFixture, _ *CoveredRework) { f.change(f.work, func(w *Work) { w.LeadPlan = &LeadPlan{} }) }},
		{"shared", "shared group", false, func(f *coveredFixture, _ *CoveredRework) { f.change(f.work, func(w *Work) { w.Group = "batch-1" }) }},
		{"legacy", "legacy", false, func(f *coveredFixture, _ *CoveredRework) {
			f.change(f.work, func(w *Work) { w.Legacy = json.RawMessage(`{"key":"GY-1"}`) })
		}},
		{"publication", "publication", false, func(f *coveredFixture, _ *CoveredRework) { f.change(f.work, func(w *Work) { w.PublishOrder = 3 }) }},
		{"failed release", "publication", false, func(f *coveredFixture, _ *CoveredRework) { f.change(f.work, func(w *Work) { w.FailedRelease = f.revs[1] }) }},
		{"lost submission", "ambiguous", false, func(f *coveredFixture, _ *CoveredRework) {
			f.sql(`INSERT INTO mw3_events(work_id,at,actor,action,stage,detail,epoch,result)
 VALUES($1,clock_timestamp(),'Builder','passed','queued','fixture',3,jsonb_build_object('Head','lost-head'))`, f.work)
		}},
		{"doctor feedback", "Doctor feedback", false, func(f *coveredFixture, _ *CoveredRework) {
			f.sql("INSERT INTO mw3_goals(project,goal,plan,ids) VALUES($1,$2,'{}',ARRAY[$3::bigint])", f.s.project, fmt.Sprintf("Doctor feedback for work %d failure %016x", f.replacement, 0xfeed), f.work)
		}},
		{"replacement not live", "not cleanly live", false, func(f *coveredFixture, _ *CoveredRework) {
			f.change(f.replacement, func(w *Work) { w.Stage = "released" })
		}},
		{"replacement held", "not cleanly live", false, func(f *coveredFixture, _ *CoveredRework) {
			f.change(f.replacement, func(w *Work) { w.Attention = "Interactive QA could not decide" })
		}},
		{"foreign replacement", "missing from this project", false, func(f *coveredFixture, r *CoveredRework) {
			if err := f.s.db.QueryRow(f.t.Context(), "INSERT INTO mw3_work(project,body) VALUES('another project',jsonb_build_object('stage','live','candidate',$1::text)) RETURNING id", f.revs[1]).Scan(&r.Replacement); err != nil {
				f.t.Fatal(err)
			}
		}},
		{"missing replacement", "missing from this project", false, func(f *coveredFixture, r *CoveredRework) { r.Replacement = f.replacement + 1000 }},
		{"no live evidence", "Live check", false, func(f *coveredFixture, _ *CoveredRework) {
			f.sql("UPDATE mw3_events SET result=jsonb_build_object('Candidate',$2::text) WHERE work_id=$1 AND stage='live'", f.replacement, f.revs[0])
		}},
		{"shared live revision", "ambiguous", false, func(f *coveredFixture, _ *CoveredRework) {
			f.put(Work{Stage: "released", Head: "other", Candidate: f.revs[1]})
		}},
		{"stale main revision", "drift", false, func(f *coveredFixture, r *CoveredRework) { r.Revision = f.revs[1] }},
		{"drift", "drift", false, func(f *coveredFixture, _ *CoveredRework) {
			f.g.must("update-ref", "refs/heads/main", f.g.commit(f.revs[2], "pushed outside the queue"))
		}},
		{"replacement off main", "not on main", false, func(f *coveredFixture, r *CoveredRework) {
			r.Revision = f.g.commit(f.revs[0], "diverged")
			f.g.must("update-ref", "refs/heads/main", r.Revision)
		}},
		{"git unavailable", "unknown", false, func(f *coveredFixture, _ *CoveredRework) { f.gitDown = true }},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newCoveredFixture(t, url)
			r := f.c
			c.change(f, &r)
			if !c.keepScope {
				r.Scope = CoveredScope(r.Work, r.Epoch, r.Replacement)
			}
			before := f.snapshot()
			err := f.retireCovered(r)
			if err == nil || !strings.Contains(err.Error(), c.want) || !strings.Contains(err.Error(), "nothing changed") {
				t.Fatalf("expected a refusal naming %q: %v", c.want, err)
			}
			if after := f.snapshot(); after != before {
				t.Fatalf("a refused retirement changed the ledger:\n%s\n%s", before, after)
			}
		})
	}
}
