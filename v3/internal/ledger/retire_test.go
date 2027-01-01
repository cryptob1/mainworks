package ledger

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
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
		{"owned", "candidate validation", func(f *retireFixture, _ *ObsoleteFeedback) {
			f.change(f.feedback, func(w *Work) { w.Owner = "Validator" })
		}},
		{"no hold", "candidate validation", func(f *retireFixture, _ *ObsoleteFeedback) { f.change(f.feedback, func(w *Work) { w.Attention = "" }) }},
		{"queued hold", "candidate validation", func(f *retireFixture, _ *ObsoleteFeedback) {
			f.change(f.feedback, func(w *Work) { w.Stage = "queued" })
		}},
		{"investigating", "investigated", func(f *retireFixture, _ *ObsoleteFeedback) {
			f.change(f.feedback, func(w *Work) { now := time.Now(); w.HoldAt = &now })
		}},
		{"pending repair", "pending repair", func(f *retireFixture, _ *ObsoleteFeedback) {
			repair := f.put(Work{Stage: "ready"})
			f.change(f.feedback, func(w *Work) { w.HoldRepair = repair })
		}},
		{"publication", "publication", func(f *retireFixture, _ *ObsoleteFeedback) {
			f.change(f.feedback, func(w *Work) { w.PublishOrder = 3 })
		}},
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
		{"failed after live", "code review", func(f *retireFixture, _ *ObsoleteFeedback) {
			f.record(f.source, 13, "Validator", "failed", "rework", "")
		}},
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

// retireCandFixture is a paused project with one ordinary feature held in
// candidate validation and one or more verified Live replacements on main,
// in a disposable PostgreSQL ledger and Git repository.
type retireCandFixture struct {
	*deployFixture
	held, replacement, second int64
	r                         RetiredCandidate
}

func newRetireCandFixture(t *testing.T, url string) *retireCandFixture {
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
	f := &retireCandFixture{deployFixture: &deployFixture{t: t, s: s, g: g}}
	parent := ""
	for i := range 3 {
		parent = g.commit(parent, fmt.Sprint("main ", i))
		f.revs = append(f.revs, parent)
	}
	g.must("update-ref", "refs/heads/main", f.revs[2])
	f.held = f.put(Work{Stage: "validation", Base: f.revs[0], Head: "held-head", Candidate: "held-candidate", Epoch: 4, Lane: 61,
		Attention: "Interactive QA could not decide: the saved entry never renders", Reason: "held for a person"})
	f.record(f.held, 1, "Coordinator", "assigned", "building", "")
	f.record(f.held, 4, "Validator", "attention", "validation", "")
	f.replacement = f.put(Work{Stage: "live", Base: f.revs[0], Head: "replacement-head", Candidate: f.revs[1], Epoch: 2})
	f.second = f.put(Work{Stage: "live", Base: f.revs[0], Head: "second-head", Candidate: f.revs[1], Epoch: 3})
	for _, id := range []int64{f.replacement, f.second} {
		f.record(id, 1, "Code Reviewer", "failed", "rework", "")
		f.record(id, 2, "Code Reviewer", "passed", "validation", "")
		f.record(id, 3, "Validator", "passed", "live", f.revs[1])
	}
	if err = s.Pause(ctx, true); err != nil {
		t.Fatal(err)
	}
	f.r = RetiredCandidate{Held: f.held, Epoch: 4, Head: "held-head", Candidate: "held-candidate",
		Replacements: []int64{f.replacement}, Revision: f.revs[2],
		Note: "Verified Live replacement work covers the held submission on current main"}
	return f
}

func (f *retireCandFixture) record(id, epoch int64, actor, action, stage, candidate string) {
	f.t.Helper()
	if _, err := f.s.db.Exec(f.t.Context(), `INSERT INTO mw3_events(work_id,at,actor,action,stage,detail,epoch,result)
 VALUES($1,clock_timestamp(),$2,$3,$4,'fixture',$5,CASE WHEN $6::text='' THEN NULL ELSE jsonb_build_object('Candidate',$6::text) END)`, id, actor, action, stage, epoch, candidate); err != nil {
		f.t.Fatal(err)
	}
}

func (f *retireCandFixture) sql(query string, args ...any) {
	f.t.Helper()
	if _, err := f.s.db.Exec(f.t.Context(), query, args...); err != nil {
		f.t.Fatal(err)
	}
}

func (f *retireCandFixture) events(id int64) []string {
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

func (f *retireCandFixture) retire(r RetiredCandidate) error {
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
	return f.s.RetireHeldCandidate(f.t.Context(), r, tip, descends)
}

// The replacement work is verified live on main. The held item is archived
// only: its head, candidate, hold and history stay, nothing is approved,
// merged, credited or retried, and every other item is untouched.
func TestRetireHeldCandidate(t *testing.T) {
	f := newRetireCandFixture(t, pgtest.URL(t))
	f.r.Replacements = []int64{f.replacement, f.second}
	before, second, history := f.get(f.held), f.get(f.second), f.events(f.held)
	if err := f.retire(f.r); err != nil {
		t.Fatal(err)
	}
	w := f.get(f.held)
	if w.Stage != "archived" || w.Epoch != before.Epoch+1 || w.Head != before.Head || w.Candidate != before.Candidate || w.Attention != before.Attention || w.Owner != "" || w.HoldRepair != 0 {
		t.Fatalf("the held item was not archived as evidence: %+v", w)
	}
	if w.Held() || !strings.Contains(w.Reason, "held for a person") || !strings.Contains(w.Reason, f.r.Note) || !strings.Contains(w.Reason, "superseded") {
		t.Fatalf("the archived item lost its reason or still waits on its hold: %+v", w)
	}
	if after := f.get(f.second); after.Stage != "live" || after.Epoch != second.Epoch || after.Candidate != second.Candidate {
		t.Fatalf("a replacement work changed: %+v", after)
	}
	events := f.events(f.held)
	if len(events) != len(history)+1 || events[len(events)-1] != "Operator retired-superseded" || strings.Join(events[:len(history)], ",") != strings.Join(history, ",") {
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
// Doctor feedback hold and unproven or partial replacement refuses before
// any change.
func TestRetireHeldCandidateRefusesWithoutChange(t *testing.T) {
	url := pgtest.URL(t)
	for _, c := range []struct {
		name, want string
		change     func(*retireCandFixture, *RetiredCandidate)
	}{
		{"running", "pause the project", func(f *retireCandFixture, _ *RetiredCandidate) {
			if err := f.s.Pause(f.t.Context(), false); err != nil {
				f.t.Fatal(err)
			}
		}},
		{"stale epoch", "superseded", func(_ *retireCandFixture, r *RetiredCandidate) { r.Epoch++ }},
		{"stale head", "superseded", func(_ *retireCandFixture, r *RetiredCandidate) { r.Head = "another-head" }},
		{"stale candidate", "superseded", func(_ *retireCandFixture, r *RetiredCandidate) { r.Candidate = "another-candidate" }},
		{"stale main revision", "drift", func(f *retireCandFixture, r *RetiredCandidate) { r.Revision = f.revs[1] }},
		{"drift", "drift", func(f *retireCandFixture, _ *RetiredCandidate) {
			f.g.must("update-ref", "refs/heads/main", f.g.commit(f.revs[2], "pushed outside the queue"))
		}},
		{"active assignment", "assignment", func(f *retireCandFixture, _ *RetiredCandidate) {
			f.sql("UPDATE mw3_work SET expires=clock_timestamp()+interval '1 minute' WHERE id=$1", f.put(Work{Stage: "building", Head: "other"}))
		}},
		{"dependent", "depends", func(f *retireCandFixture, _ *RetiredCandidate) { f.put(Work{Stage: "ready", After: f.held}) }},
		{"owned", "candidate validation", func(f *retireCandFixture, _ *RetiredCandidate) {
			f.change(f.held, func(w *Work) { w.Owner = "Validator" })
		}},
		{"no hold", "candidate validation", func(f *retireCandFixture, _ *RetiredCandidate) { f.change(f.held, func(w *Work) { w.Attention = "" }) }},
		{"queued hold", "candidate validation", func(f *retireCandFixture, _ *RetiredCandidate) {
			f.change(f.held, func(w *Work) { w.Stage = "queued" })
		}},
		{"live-stage hold", "candidate validation", func(f *retireCandFixture, _ *RetiredCandidate) { f.change(f.held, func(w *Work) { w.Stage = "live" }) }},
		{"investigating", "investigated", func(f *retireCandFixture, _ *RetiredCandidate) {
			f.change(f.held, func(w *Work) { now := time.Now(); w.HoldAt = &now })
		}},
		{"pending repair", "pending repair", func(f *retireCandFixture, _ *RetiredCandidate) {
			repair := f.put(Work{Stage: "ready"})
			f.change(f.held, func(w *Work) { w.HoldRepair = repair })
		}},
		{"publication", "publication", func(f *retireCandFixture, _ *RetiredCandidate) {
			f.change(f.held, func(w *Work) { w.PublishOrder = 3 })
		}},
		{"doctor feedback", "retire-feedback", func(f *retireCandFixture, _ *RetiredCandidate) {
			goal := fmt.Sprintf("Doctor feedback for work %d failure %016x", f.replacement, 0xfeed)
			f.sql("INSERT INTO mw3_goals(project,goal,plan,ids) VALUES($1,$2,'{}',ARRAY[$3::bigint])", f.s.project, goal, f.held)
		}},
		{"missing replacement", "missing", func(f *retireCandFixture, r *RetiredCandidate) { r.Replacements = []int64{9999} }},
		{"held named as replacement", "distinct replacement", func(f *retireCandFixture, r *RetiredCandidate) { r.Replacements = []int64{f.held} }},
		{"no replacement", "at least one", func(f *retireCandFixture, r *RetiredCandidate) { r.Replacements = nil }},
		{"duplicate replacements", "distinct replacement", func(f *retireCandFixture, r *RetiredCandidate) {
			r.Replacements = []int64{f.replacement, f.replacement}
		}},
		{"empty note", "note", func(f *retireCandFixture, r *RetiredCandidate) { r.Note = "   " }},
		{"replacement still failing", "not cleanly live", func(f *retireCandFixture, _ *RetiredCandidate) {
			f.change(f.replacement, func(w *Work) { w.Stage = "rework" })
		}},
		{"replacement never reviewed", "code review", func(f *retireCandFixture, _ *RetiredCandidate) {
			f.sql("DELETE FROM mw3_events WHERE work_id=$1 AND actor='Code Reviewer' AND action='passed'", f.replacement)
		}},
		{"replacement failed after live", "code review", func(f *retireCandFixture, _ *RetiredCandidate) {
			f.record(f.replacement, 3, "Validator", "failed", "rework", "")
		}},
		{"no live evidence", "Live check", func(f *retireCandFixture, _ *RetiredCandidate) {
			f.sql("UPDATE mw3_events SET result=jsonb_build_object('Candidate',$2::text) WHERE work_id=$1 AND stage='live'", f.replacement, f.revs[0])
		}},
		{"no hold event", "no recorded QA hold", func(f *retireCandFixture, _ *RetiredCandidate) {
			f.sql("DELETE FROM mw3_events WHERE work_id=$1 AND action='attention'", f.held)
		}},
		{"hold at an older epoch", "no recorded QA hold", func(f *retireCandFixture, _ *RetiredCandidate) {
			f.sql("DELETE FROM mw3_events WHERE work_id=$1 AND action='attention'", f.held)
			f.record(f.held, 3, "Validator", "attention", "validation", "")
		}},
		{"live before the hold", "Live check", func(f *retireCandFixture, _ *RetiredCandidate) {
			// Keep the early assignment; re-record only the QA hold after the
			// replacement's live event, so the replacement verified live
			// before the hold began. The creation ordering must not satisfy
			// the guard.
			f.sql("DELETE FROM mw3_events WHERE work_id=$1 AND action='attention'", f.held)
			f.record(f.held, 4, "Validator", "attention", "validation", "")
		}},
		{"replacement off main", "not on main", func(f *retireCandFixture, r *RetiredCandidate) {
			r.Revision = f.g.commit(f.revs[0], "diverged")
			f.g.must("update-ref", "refs/heads/main", r.Revision)
		}},
		{"git unavailable", "unknown", func(f *retireCandFixture, _ *RetiredCandidate) { f.gitDown = true }},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newRetireCandFixture(t, url)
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

// Two operators retire the same hold at once. The dispatch lock serializes
// them: exactly one archives the item, the other sees the changed epoch and
// refuses without a second event or any other change.
func TestRetireHeldCandidateConcurrent(t *testing.T) {
	f := newRetireCandFixture(t, pgtest.URL(t))
	before := f.snapshot()
	history := f.events(f.held)
	errs := make([]error, 2)
	var wg sync.WaitGroup
	for i := range errs {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			errs[i] = f.retire(f.r)
		}(i)
	}
	wg.Wait()
	won := 0
	for _, err := range errs {
		switch {
		case err == nil:
			won++
		case errors.Is(err, ErrStale):
		default:
			t.Fatal("unexpected concurrent outcome", err)
		}
	}
	if won != 1 {
		t.Fatalf("exactly one caller must win, got %d: %v", won, errs)
	}
	events := f.events(f.held)
	if len(events) != len(history)+1 || events[len(events)-1] != "Operator retired-superseded" {
		t.Fatalf("expected exactly one operator event: %v then %v", history, events)
	}
	if f.snapshot() == before {
		t.Fatal("the winning retirement changed nothing")
	}
}

// helpFixture is a paused project with the observed accidental help
// request: work planned from the exact goal -h, auto-parked in rework after
// three attempts without a submission, beside real live work, in a
// disposable PostgreSQL ledger.
type helpFixture struct {
	*retireFixture
	work, realWork int64
	h              AccidentalHelp
}

func newHelpFixture(t *testing.T, url string) *helpFixture {
	t.Helper()
	ctx := t.Context()
	s, err := Open(ctx, url, rand.Text())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	f := &helpFixture{retireFixture: &retireFixture{deployFixture: &deployFixture{t: t, s: s}}}
	f.work = f.put(Work{Stage: "rework", Epoch: 6, Retries: 3, Goal: "-h", Reason: "Builder stopped without a submission: the brief needs a clarification"})
	// The title reads like a request; only the recorded goal counts.
	f.change(f.work, func(w *Work) {
		w.Title, w.Criteria = "Ask the owner which change is meant", "Goal: -h\nAsk the owner which change is meant"
	})
	f.sql("INSERT INTO mw3_goals(project,goal,plan,ids) VALUES($1,'-h','[]',ARRAY[$2::bigint])", s.project, f.work)
	for epoch := int64(1); epoch < 6; epoch += 2 {
		f.record(f.work, epoch, "Coordinator", "assigned", "building", "")
		f.record(f.work, epoch+1, "Builder", "retry", "rework", "")
	}
	f.realWork = f.put(Work{Stage: "live", Epoch: 9, Goal: "Customers can download invoices", Head: "real-head", Candidate: "real-candidate"})
	f.sql("INSERT INTO mw3_goals(project,goal,plan,ids) VALUES($1,'Customers can download invoices','[]',ARRAY[$2::bigint])", s.project, f.realWork)
	if err = s.Pause(ctx, true); err != nil {
		t.Fatal(err)
	}
	f.h = AccidentalHelp{Work: f.work, Epoch: 6, Flag: "-h", Note: "The operator typed mw goal -h; no owner asked for this work"}
	return f
}

func (f *helpFixture) retireHelp(h AccidentalHelp) error {
	return f.s.RetireAccidentalHelp(f.t.Context(), h)
}

func (f *helpFixture) goalIDs(goal string) []int64 {
	f.t.Helper()
	var ids []int64
	if err := f.s.db.QueryRow(f.t.Context(), "SELECT ids FROM mw3_goals WHERE project=$1 AND goal=$2", f.s.project, goal).Scan(&ids); err != nil {
		f.t.Fatal(err)
	}
	return ids
}

// The observed case: the accidental -h item is archived with its goal
// record, reason and history kept, no credit and real work untouched.
func TestRetireAccidentalHelp(t *testing.T) {
	f := newHelpFixture(t, pgtest.URL(t))
	before, realBefore, history := f.get(f.work), f.get(f.realWork), f.events(f.work)
	if err := f.retireHelp(f.h); err != nil {
		t.Fatal(err)
	}
	w := f.get(f.work)
	if w.Stage != "archived" || w.Epoch != before.Epoch+1 || w.Head != "" || w.Candidate != "" || w.Retries != before.Retries || w.Failures != before.Failures || w.Owner != "" {
		t.Fatalf("the help item was not archived as evidence: %+v", w)
	}
	if !strings.Contains(w.Reason, before.Reason) || !strings.Contains(w.Reason, f.h.Note) || w.Title != before.Title || w.Criteria != before.Criteria {
		t.Fatalf("the archived item lost its reason or brief: %+v", w)
	}
	events := f.events(f.work)
	if len(events) != len(history)+1 || events[len(events)-1] != "Operator retired-accidental-help" || strings.Join(events[:len(history)], ",") != strings.Join(history, ",") {
		t.Fatalf("expected the kept history and one operator event: %v then %v", history, events)
	}
	if ids := f.goalIDs("-h"); len(ids) != 1 || ids[0] != f.work {
		t.Fatal("the goal record changed", ids)
	}
	if after := f.get(f.realWork); after.Stage != realBefore.Stage || after.Epoch != realBefore.Epoch || after.Head != realBefore.Head {
		t.Fatalf("real work changed: %+v", after)
	}
	if paused, err := f.s.Paused(t.Context()); err != nil || !paused {
		t.Fatal("the project resumed by itself", paused, err)
	}
	if err := f.retireHelp(f.h); !errors.Is(err, ErrStale) {
		t.Fatal("a retired item was retired twice", err)
	}
}

// Every missing proof, stale input, active assignment, protected state and
// real work refuses before any change.
func TestRetireAccidentalHelpRefusesWithoutChange(t *testing.T) {
	url := pgtest.URL(t)
	for _, c := range []struct {
		name, want string
		change     func(*helpFixture, *AccidentalHelp)
	}{
		{"running", "pause the project", func(f *helpFixture, _ *AccidentalHelp) {
			if err := f.s.Pause(f.t.Context(), false); err != nil {
				f.t.Fatal(err)
			}
		}},
		{"stale epoch", "superseded", func(_ *helpFixture, h *AccidentalHelp) { h.Epoch-- }},
		{"other flag", "goal", func(_ *helpFixture, h *AccidentalHelp) { h.Flag = "--help" }},
		{"not a flag", "-h or --help", func(_ *helpFixture, h *AccidentalHelp) { h.Flag = "-help" }},
		{"no note", "note", func(_ *helpFixture, h *AccidentalHelp) { h.Note = " " }},
		{"real work", "not auto-parked", func(f *helpFixture, h *AccidentalHelp) { h.Work, h.Epoch = f.realWork, 9 }},
		{"parked real work", "goal", func(f *helpFixture, h *AccidentalHelp) {
			h.Work, h.Epoch = f.put(Work{Stage: "rework", Epoch: 2, Retries: 3, Goal: "Customers can download invoices"}), 2
			f.sql("UPDATE mw3_goals SET ids=ids||$3::bigint WHERE project=$1 AND goal=$2", f.s.project, "Customers can download invoices", h.Work)
		}},
		{"title only", "exactly one goal", func(f *helpFixture, h *AccidentalHelp) {
			h.Work, h.Epoch = f.put(Work{Stage: "rework", Epoch: 2, Retries: 3}), 2
			f.change(h.Work, func(w *Work) { w.Title, w.Criteria = "-h", "Goal: -h\nAsk the owner" })
		}},
		{"goal with more text", "exactly one goal", func(f *helpFixture, _ *AccidentalHelp) {
			f.sql("UPDATE mw3_goals SET goal='-h extra' WHERE project=$1 AND goal='-h'", f.s.project)
		}},
		{"second goal", "exactly one goal", func(f *helpFixture, _ *AccidentalHelp) {
			f.sql("INSERT INTO mw3_goals(project,goal,plan,ids) VALUES($1,'--help','[]',ARRAY[$2::bigint])", f.s.project, f.work)
		}},
		{"shared goal", "only work", func(f *helpFixture, _ *AccidentalHelp) {
			f.sql("UPDATE mw3_goals SET ids=ids||$2::bigint WHERE project=$1 AND goal='-h'", f.s.project, f.put(Work{Stage: "archived"}))
		}},
		{"active assignment", "assignment", func(f *helpFixture, _ *AccidentalHelp) {
			f.sql("UPDATE mw3_work SET expires=clock_timestamp()+interval '1 minute' WHERE id=$1", f.put(Work{Stage: "building", Head: "other"}))
		}},
		{"dependent", "depends", func(f *helpFixture, _ *AccidentalHelp) { f.put(Work{Stage: "ready", After: f.work}) }},
		{"owned", "unowned", func(f *helpFixture, _ *AccidentalHelp) { f.change(f.work, func(w *Work) { w.Owner = "Builder" }) }},
		{"not parked", "not auto-parked", func(f *helpFixture, _ *AccidentalHelp) { f.change(f.work, func(w *Work) { w.Retries = 1 }) }},
		{"submission", "submission", func(f *helpFixture, _ *AccidentalHelp) { f.change(f.work, func(w *Work) { w.Head = "submitted-head" }) }},
		{"recorded submission", "submission", func(f *helpFixture, _ *AccidentalHelp) { f.record(f.work, 7, "Builder", "passed", "queued", "") }},
		{"hold", "hold", func(f *helpFixture, _ *AccidentalHelp) {
			f.change(f.work, func(w *Work) { w.Attention = "Interactive QA could not decide" })
		}},
		{"repair", "repair", func(f *helpFixture, _ *AccidentalHelp) {
			repair := f.put(Work{Stage: "ready"})
			f.change(f.work, func(w *Work) { w.HoldRepair = repair })
		}},
		{"publication", "publication", func(f *helpFixture, _ *AccidentalHelp) { f.change(f.work, func(w *Work) { w.PublishOrder = 2 }) }},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newHelpFixture(t, url)
			h := f.h
			c.change(f, &h)
			before := f.snapshot()
			err := f.retireHelp(h)
			if err == nil || !strings.Contains(err.Error(), c.want) || !strings.Contains(err.Error(), "nothing changed") {
				t.Fatalf("expected a refusal naming %q: %v", c.want, err)
			}
			if after := f.snapshot(); after != before {
				t.Fatalf("a refused retirement changed the ledger:\n%s\n%s", before, after)
			}
		})
	}
}

// A consumed early review approval counts as the reviewed evidence: manual
// recovery (retire) accepts an early approval of exactly the live candidate
// in place of a review stage passed event, and never a stale one.
func TestRetireAcceptsConsumedEarlyApproval(t *testing.T) {
	f := newRetireFixture(t, pgtest.URL(t))
	f.sql("DELETE FROM mw3_events WHERE work_id=$1 AND actor='Code Reviewer' AND action='passed'", f.source)
	f.sql("DELETE FROM mw3_events WHERE work_id=$1 AND actor='Validator' AND stage='live'", f.source)
	// Real consumed order: the early approval lands while the test runs,
	// before the Test Runner and Live check pass the same candidate.
	f.record(f.source, 10, "Code Reviewer", "early-approved", "review", f.revs[1])
	f.record(f.source, 12, "Validator", "passed", "live", f.revs[1])
	if err := f.retire(f.r); err != nil {
		t.Fatalf("a consumed early approval was not accepted as review evidence: %v", err)
	}
	// An early approval of another candidate is never accepted.
	f = newRetireFixture(t, pgtest.URL(t))
	f.sql("DELETE FROM mw3_events WHERE work_id=$1 AND actor='Code Reviewer' AND action='passed'", f.source)
	err := f.retire(f.r)
	if err == nil || !strings.Contains(err.Error(), "code review") {
		t.Fatalf("a stale early approval approved a retirement: %v", err)
	}
}
