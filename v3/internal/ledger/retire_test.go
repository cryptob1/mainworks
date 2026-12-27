package ledger

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"mainworks.local/v3/internal/pgtest"
)

// retireFixture is a paused project with one obsolete Doctor feedback item
// held in candidate validation and its source work live on main, in a
// disposable PostgreSQL ledger and Git repository.
type retireFixture struct {
	*deployFixture
	feedback, source int64
	goal             string
	r                ObsoleteFeedback
}

func newRetireFixture(t *testing.T, url string) *retireFixture {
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
	f := &retireFixture{deployFixture: &deployFixture{t: t, s: s, g: g}}
	parent := ""
	for i := range 3 {
		parent = g.commit(parent, fmt.Sprint("main ", i))
		f.revs = append(f.revs, parent)
	}
	g.must("update-ref", "refs/heads/main", f.revs[2])
	f.source = f.put(Work{Stage: "live", Base: f.revs[0], Head: "source-head", Candidate: f.revs[1], Epoch: 12})
	f.feedback = f.put(Work{Stage: "validation", Base: f.revs[0], Head: "feedback-head", Candidate: "feedback-candidate", Epoch: 5,
		Attention: "Interactive QA could not decide: the fixture page is missing", Reason: "held for a person"})
	f.goal = fmt.Sprintf("Doctor feedback for work %d failure %016x", f.source, 0xfeed)
	// The title reads like feedback, but only the durable goal link counts.
	f.change(f.feedback, func(w *Work) { w.Title = fmt.Sprintf("Builder feedback for work %d: fixture page", f.source) })
	if _, err = s.db.Exec(ctx, "INSERT INTO mw3_goals(project,goal,plan,ids) VALUES($1,$2,'{}',ARRAY[$3::bigint])", s.project, f.goal, f.feedback); err != nil {
		t.Fatal(err)
	}
	f.record(f.source, 8, "Code Reviewer", "failed", "rework", "")
	f.record(f.feedback, 1, "Coordinator", "assigned", "building", "")
	f.record(f.feedback, 5, "Validator", "attention", "validation", "")
	f.record(f.source, 10, "Code Reviewer", "passed", "validation", "")
	f.record(f.source, 12, "Validator", "passed", "live", f.revs[1])
	if err = s.Pause(ctx, true); err != nil {
		t.Fatal(err)
	}
	f.r = ObsoleteFeedback{Feedback: f.feedback, Epoch: 5, Head: "feedback-head", Source: f.source, Revision: f.revs[2],
		Note: "Source work fixed the rejection itself and verified live"}
	return f
}

func (f *retireFixture) record(id, epoch int64, actor, action, stage, candidate string) {
	f.t.Helper()
	if _, err := f.s.db.Exec(f.t.Context(), `INSERT INTO mw3_events(work_id,at,actor,action,stage,detail,epoch,result)
 VALUES($1,clock_timestamp(),$2,$3,$4,'fixture',$5,CASE WHEN $6::text='' THEN NULL ELSE jsonb_build_object('Candidate',$6::text) END)`, id, actor, action, stage, epoch, candidate); err != nil {
		f.t.Fatal(err)
	}
}

func (f *retireFixture) sql(query string, args ...any) {
	f.t.Helper()
	if _, err := f.s.db.Exec(f.t.Context(), query, args...); err != nil {
		f.t.Fatal(err)
	}
}

// events lists the actor and action of every event of one work item.
func (f *retireFixture) events(id int64) []string {
	f.t.Helper()
	rows, err := f.s.db.Query(f.t.Context(), "SELECT actor||' '||action FROM mw3_events WHERE work_id=$1 ORDER BY id", id)
	if err != nil {
		f.t.Fatal(err)
	}
	out, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		f.t.Fatal(err)
	}
	return out
}

func (f *retireFixture) retire(r ObsoleteFeedback) error {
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
	return f.s.RetireObsoleteFeedback(f.t.Context(), r, tip, descends)
}

// The source work fixed its own rejection, passed code review and verified
// live on main. The held feedback item is archived only: its head,
// candidate, hold and history stay, nothing is approved and the source and
// every other item are untouched.
func TestRetireObsoleteFeedback(t *testing.T) {
	f := newRetireFixture(t, pgtest.URL(t))
	before, source, history := f.get(f.feedback), f.get(f.source), f.events(f.feedback)
	if err := f.retire(f.r); err != nil {
		t.Fatal(err)
	}
	w := f.get(f.feedback)
	if w.Stage != "archived" || w.Epoch != before.Epoch+1 || w.Head != before.Head || w.Candidate != before.Candidate || w.Attention != before.Attention || w.Owner != "" {
		t.Fatalf("the feedback item was not archived as evidence: %+v", w)
	}
	if w.Held() || !strings.Contains(w.Reason, "held for a person") || !strings.Contains(w.Reason, f.r.Note) {
		t.Fatalf("the archived item lost its reason or still waits on its hold: %+v", w)
	}
	if after := f.get(f.source); after.Stage != "live" || after.Epoch != source.Epoch || after.Candidate != source.Candidate {
		t.Fatalf("the source work changed: %+v", after)
	}
	events := f.events(f.feedback)
	if len(events) != len(history)+1 || events[len(events)-1] != "Operator retired-obsolete" || strings.Join(events[:len(history)], ",") != strings.Join(history, ",") {
		t.Fatalf("expected the kept history and one operator event: %v then %v", history, events)
	}
	if held, err := f.s.HoldCandidates(t.Context()); err != nil || len(held) != 0 {
		t.Fatal("the archived item still waits on a hold", held, err)
	}
	if err := f.retire(f.r); !errors.Is(err, ErrStale) {
		t.Fatal("a retired item was retired twice", err)
	}
}

// Every missing proof, stale input, active assignment, protected state,
// still failing or unrelated source and ordinary QA hold refuses before
// any change.
func TestRetireObsoleteFeedbackRefusesWithoutChange(t *testing.T) {
	url := pgtest.URL(t)
	for _, c := range []struct {
		name, want string
		change     func(*retireFixture, *ObsoleteFeedback)
	}{
		{"running", "pause the project", func(f *retireFixture, _ *ObsoleteFeedback) {
			if err := f.s.Pause(f.t.Context(), false); err != nil {
				f.t.Fatal(err)
			}
		}},
		{"stale epoch", "superseded", func(_ *retireFixture, r *ObsoleteFeedback) { r.Epoch++ }},
		{"stale head", "superseded", func(_ *retireFixture, r *ObsoleteFeedback) { r.Head = "another-head" }},
		{"stale main revision", "drift", func(f *retireFixture, r *ObsoleteFeedback) { r.Revision = f.revs[1] }},
		{"drift", "drift", func(f *retireFixture, _ *ObsoleteFeedback) {
			f.g.must("update-ref", "refs/heads/main", f.g.commit(f.revs[2], "pushed outside the queue"))
		}},
		{"active assignment", "assignment", func(f *retireFixture, _ *ObsoleteFeedback) {
			f.sql("UPDATE mw3_work SET expires=clock_timestamp()+interval '1 minute' WHERE id=$1", f.put(Work{Stage: "building", Head: "other"}))
		}},
		{"dependent", "depends", func(f *retireFixture, _ *ObsoleteFeedback) { f.put(Work{Stage: "ready", After: f.feedback}) }},
		{"owned", "candidate validation", func(f *retireFixture, _ *ObsoleteFeedback) { f.change(f.feedback, func(w *Work) { w.Owner = "Validator" }) }},
		{"no hold", "candidate validation", func(f *retireFixture, _ *ObsoleteFeedback) { f.change(f.feedback, func(w *Work) { w.Attention = "" }) }},
		{"queued hold", "candidate validation", func(f *retireFixture, _ *ObsoleteFeedback) { f.change(f.feedback, func(w *Work) { w.Stage = "queued" }) }},
		{"investigating", "investigated", func(f *retireFixture, _ *ObsoleteFeedback) {
			f.change(f.feedback, func(w *Work) { now := time.Now(); w.HoldAt = &now })
		}},
		{"pending repair", "pending repair", func(f *retireFixture, _ *ObsoleteFeedback) {
			repair := f.put(Work{Stage: "ready"})
			f.change(f.feedback, func(w *Work) { w.HoldRepair = repair })
		}},
		{"publication", "publication", func(f *retireFixture, _ *ObsoleteFeedback) { f.change(f.feedback, func(w *Work) { w.PublishOrder = 3 }) }},
		{"ordinary QA hold", "Doctor feedback link", func(f *retireFixture, _ *ObsoleteFeedback) {
			f.sql("DELETE FROM mw3_goals WHERE project=$1 AND goal=$2", f.s.project, f.goal)
		}},
		{"hold repair goal", "Doctor feedback link", func(f *retireFixture, _ *ObsoleteFeedback) {
			f.sql("UPDATE mw3_goals SET goal=$3 WHERE project=$1 AND goal=$2", f.s.project, f.goal, fmt.Sprintf("QA hold repair #%d epoch 5", f.feedback))
		}},
		{"shared link", "one brief", func(f *retireFixture, _ *ObsoleteFeedback) {
			f.sql("UPDATE mw3_goals SET ids=ids||$3::bigint WHERE project=$1 AND goal=$2", f.s.project, f.goal, f.put(Work{Stage: "ready"}))
		}},
		{"unrelated source", "names source", func(f *retireFixture, r *ObsoleteFeedback) {
			r.Source = f.put(Work{Stage: "live", Head: "unrelated", Candidate: f.revs[1]})
		}},
		{"still failing source", "not cleanly live", func(f *retireFixture, _ *ObsoleteFeedback) { f.change(f.source, func(w *Work) { w.Stage = "rework" }) }},
		{"failed after live", "code review", func(f *retireFixture, _ *ObsoleteFeedback) { f.record(f.source, 13, "Validator", "failed", "rework", "") }},
		{"never reviewed", "code review", func(f *retireFixture, _ *ObsoleteFeedback) {
			f.sql("DELETE FROM mw3_events WHERE work_id=$1 AND actor='Code Reviewer' AND action='passed'", f.source)
		}},
		{"no live evidence", "Live check", func(f *retireFixture, _ *ObsoleteFeedback) {
			f.sql("UPDATE mw3_events SET result=jsonb_build_object('Candidate',$2::text) WHERE work_id=$1 AND stage='live'", f.source, f.revs[0])
		}},
		{"source off main", "not on main", func(f *retireFixture, r *ObsoleteFeedback) {
			r.Revision = f.g.commit(f.revs[0], "diverged")
			f.g.must("update-ref", "refs/heads/main", r.Revision)
		}},
		{"git unavailable", "unknown", func(f *retireFixture, _ *ObsoleteFeedback) { f.gitDown = true }},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newRetireFixture(t, url)
			r := f.r
			c.change(f, &r)
			before := f.snapshot()
			err := f.retire(r)
			if err == nil || !strings.Contains(err.Error(), c.want) || !strings.Contains(err.Error(), "nothing changed") {
				t.Fatalf("expected a refusal naming %q: %v", c.want, err)
			}
			if after := f.snapshot(); after != before {
				t.Fatalf("a refused retirement changed the ledger:\n%s\n%s", before, after)
			}
		})
	}
}
