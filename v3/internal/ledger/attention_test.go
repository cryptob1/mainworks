package ledger

import (
	"crypto/rand"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"mainworks.local/v3/internal/pgtest"
)

func TestResolveAttention(t *testing.T) {
	ctx := t.Context()
	s, err := Open(ctx, pgtest.URL(t), rand.Text())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	w, err := s.Create(ctx, "invoice button", "saves the invoice", 1, 0)
	must(err)
	for _, r := range []Result{{Outcome: "passed", Base: "base", Head: "head"}, {Outcome: "passed", Base: "base", Candidate: "tested"}, {Outcome: "passed"}} {
		a, err := s.Claim(ctx, w.ID, time.Minute)
		must(err)
		must(s.Finish(ctx, a, r))
	}
	w, err = s.Preview(ctx, w.ID)
	must(err)
	if err = s.ResolveAttention(ctx, w.ID, w.Epoch, "Nothing held"); !errors.Is(err, ErrStale) {
		t.Fatal("resolved work that was not held", err)
	}
	a, err := s.Claim(ctx, w.ID, time.Minute)
	must(err)
	if a.Stage != "validation" {
		t.Fatal(a.Work)
	}
	if err = s.Finish(ctx, a, Result{Outcome: "attention", Candidate: "tested"}); err == nil {
		t.Fatal("held without an instruction")
	}
	hold := Result{Outcome: "attention", Candidate: "tested", Attention: "Interactive QA was unavailable. Run mw qa-retry", Detail: "wrapper exit 3"}
	must(s.Finish(ctx, a, hold))
	must(s.Finish(ctx, a, hold))
	held, err := s.Preview(ctx, w.ID)
	if err != nil || held.Stage != "validation" || held.Attention != hold.Attention || held.Candidate != "tested" {
		t.Fatal(held, err)
	}
	if _, err = s.Claim(ctx, w.ID, time.Minute); !errors.Is(err, ErrBusy) {
		t.Fatal("claimed held work", err)
	}
	if _, err = s.ClaimAutomatic(ctx, w.ID, time.Minute); !errors.Is(err, ErrBusy) {
		t.Fatal("dispatched held work", err)
	}
	if id, err := s.Next(ctx); err != nil || id != 0 {
		t.Fatal("held work is next", id, err)
	}
	if err = s.ResolveAttention(ctx, w.ID, held.Epoch-1, "Restarted the preview"); !errors.Is(err, ErrStale) {
		t.Fatal("stale decision accepted", err)
	}
	if err = s.ResolveAttention(ctx, w.ID, held.Epoch, "  "); err == nil {
		t.Fatal("accepted an empty note")
	}
	must(s.ResolveAttention(ctx, w.ID, held.Epoch, "Restarted the preview"))
	if err = s.ResolveAttention(ctx, w.ID, held.Epoch, "Again"); !errors.Is(err, ErrStale) {
		t.Fatal("repeated decision accepted", err)
	}
	got, err := s.Preview(ctx, w.ID)
	if err != nil || got.Attention != "" || got.Stage != "validation" || got.Epoch != held.Epoch+1 || got.Candidate != "tested" {
		t.Fatal(got, err)
	}
	st, err := s.State(ctx)
	must(err)
	last := st.Events[len(st.Events)-1]
	if last.Actor != "Operator" || last.Action != "attention-resolved" || last.Detail != "Restarted the preview" {
		t.Fatal("missing audit event", last)
	}
	shared, _, err := s.Dashboard(ctx, false, "")
	if err != nil || shared.Events[len(shared.Events)-1].Detail != "" {
		t.Fatal("note exposed on the shared dashboard", err)
	}
	again, err := s.Claim(ctx, w.ID, time.Minute)
	if err != nil || again.Stage != "validation" || again.Candidate != "tested" {
		t.Fatal("validation does not rerun", again.Work, err)
	}
}

func holdLane(t *testing.T, s *Store, id int64, base string) Work {
	t.Helper()
	ctx := t.Context()
	candidate := passVerify(t, s, id, base)
	for _, result := range []Result{{Outcome: "passed"}, {Outcome: "attention", Candidate: candidate, Attention: "Preview unavailable", Interactive: &QARecord{Verdict: "blocked", Reason: "No preview"}}} {
		a, err := s.ClaimAutomatic(ctx, id, time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		if err = s.Finish(ctx, a, result); err != nil {
			t.Fatal(err)
		}
	}
	w, err := s.Preview(ctx, id)
	if err != nil || !w.Held() || w.Lane == 0 || w.Candidate != candidate {
		t.Fatal(w, err)
	}
	return w
}

func TestHoldRecoveryKeepsMergeTrain(t *testing.T) {
	for _, mode := range []string{"manual", "automatic", "publishing"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			s, ids, must := laneStore(t, 3, 3)
			held := holdLane(t, s, ids[0], "m1")
			claim := func(id int64) Assignment {
				t.Helper()
				a, err := s.ClaimAutomatic(ctx, id, time.Minute)
				must(err)
				return a
			}
			pass := Result{Outcome: "passed"}
			actor, action := "Operator", "attention-resolved"
			const note = "Private preview intervention"
			recover := func(w Work) error { return s.ResolveAttention(ctx, w.ID, w.Epoch, note) }
			if mode == "automatic" {
				actor, action = "Lead", "hold-recheck"
				seen, err := s.ClaimHold(ctx, held.ID)
				must(err)
				must(s.LinkHoldRepair(ctx, seen, ids[1], "Preview repair"))
				held, err = s.Preview(ctx, held.ID)
				must(err)
				recover = func(w Work) error { return s.RecheckHold(ctx, w, note) }
				if err = recover(held); err == nil {
					t.Fatal("accepted unverified repair")
				}
				passVerify(t, s, ids[1], "m1")
				for range 5 {
					must(s.Finish(ctx, claim(ids[1]), pass))
				}
				ids = append(ids[:1], ids[2:]...)
			}
			peer := claim(ids[1])
			base, tip := "m1", sha(t, "peer")
			if mode == "automatic" {
				repair, err := s.Preview(ctx, held.HoldRepair)
				must(err)
				base = repair.Candidate
			}
			prepare := func(a *Assignment, base, candidate string) {
				must(s.PrepareCandidates(ctx, []Assignment{*a}, base, candidate))
				a.Base, a.Candidate = base, candidate
			}
			var child Assignment
			if mode != "automatic" {
				prepare(&peer, base, tip)
				must(s.Finish(ctx, peer, Result{Outcome: "passed", Base: base, Candidate: tip, Detail: "peer proof"}))
				peer = claim(peer.ID)
				if peer.TestReport != "peer proof" {
					t.Fatal("missing peer proof")
				}
				if mode == "publishing" {
					must(s.Finish(ctx, peer, pass))
					must(s.Finish(ctx, claim(peer.ID), pass))
					peer = claim(peer.ID)
				}
				child = claim(ids[2])
				if child.QueueBase != tip || child.QueueAfter != peer.ID {
					t.Fatal("wrong descendant binding", child.Work)
				}
				prepare(&child, tip, sha(t, "child"))
				tip = child.Candidate
			}
			before, err := s.State(ctx)
			must(err)
			stale := held
			stale.Epoch--
			if err = recover(stale); !errors.Is(err, ErrStale) {
				t.Fatal("stale recovery", err)
			}
			must(recover(held))
			if err = recover(held); !errors.Is(err, ErrStale) {
				t.Fatal("duplicate recovery", err)
			}
			after, err := s.State(ctx)
			must(err)
			if !reflect.DeepEqual(before.Work[1:], after.Work[1:]) || len(after.Events) != len(before.Events)+2 || !reflect.DeepEqual(before.Events, after.Events[:len(before.Events)]) {
				t.Fatal("recovery changed peer leases, proof or history")
			}
			events := after.Events[len(before.Events):]
			if events[0].Actor != actor || events[0].Action != action || events[0].Detail != note || events[1].Action != "requeued" || events[1].WorkID != held.ID {
				t.Fatal("wrong recovery audit", events)
			}
			shared, _, err := s.Dashboard(ctx, false, "")
			must(err)
			for _, e := range shared.Events {
				if strings.Contains(e.Detail+e.Summary, note) {
					t.Fatal("private resolution exposed")
				}
			}
			w := after.Work[0]
			if w.Stage != "queued" || w.Head != held.Head || w.Epoch != held.Epoch+1 || w.Candidate != "" || w.Lane != 0 || w.QueueAfter != 0 || w.QueueBase != "" || w.StalePredecessor != "" || !w.Isolated || !w.RetestFirst || w.Attention != "" || w.HoldSeen != "" || w.HoldRepair != 0 || w.Failures != held.Failures || w.Recoveries != held.Recoveries || w.Conflicts != held.Conflicts || w.Retries != 0 {
				t.Fatal("wrong recovered submission", w)
			}
			first, err := s.FirstCandidate(ctx)
			must(err)
			if first.ID != peer.ID {
				t.Fatal("recovered hold overtook peer", first.ID)
			}
			last := child
			if mode == "automatic" {
				if _, err = s.ClaimAutomatic(ctx, held.ID, time.Minute); !errors.Is(err, ErrBusy) {
					t.Fatal("entered before peer preparation", err)
				}
				prepare(&peer, base, tip)
				last = peer
			}
			fresh := claim(held.ID)
			if fresh.Stage != "verifying" || fresh.QueueAfter != last.ID || fresh.QueueBase != tip || fresh.Lane <= last.Lane || fresh.Candidate != "" {
				t.Fatal("wrong fresh binding", fresh.Work)
			}
			prepare(&fresh, tip, sha(t, "fresh"))
			must(s.Finish(ctx, fresh, Result{Outcome: "passed", Base: tip, Candidate: fresh.Candidate, Detail: "fresh proof"}))
			review := claim(held.ID)
			if review.Stage != "review" || review.TestReport != "fresh proof" || review.Candidate != fresh.Candidate {
				t.Fatal("fresh review missing", review.Work)
			}
			must(s.Finish(ctx, review, pass))
			qa := claim(held.ID)
			if qa.Stage != "validation" || qa.TestMatch != "matched" || qa.Candidate != fresh.Candidate || qa.Base != tip {
				t.Fatal("fresh validation missing", qa.Work)
			}
			must(s.Finish(ctx, qa, pass))
			if _, err = s.ClaimAutomatic(ctx, held.ID, time.Minute); !errors.Is(err, ErrBusy) {
				t.Fatal("published ahead of peer", err)
			}
			for _, a := range []Assignment{peer, child} {
				if a.ID == 0 {
					continue
				}
				for a.Stage != "approved" {
					must(s.Finish(ctx, a, Result{Outcome: "passed", Base: a.Base, Candidate: a.Candidate}))
					a = claim(a.ID)
				}
				must(s.Finish(ctx, a, pass))
			}
			must(s.Finish(ctx, claim(held.ID), pass))
		})
	}
}

func TestHoldRecoveryKeepsEarlierPredecessor(t *testing.T) {
	s, ids, must := laneStore(t, 3, 2)
	ctx := t.Context()
	base := passVerify(t, s, ids[0], "m1")
	held := holdLane(t, s, ids[1], base)
	must(s.ResolveAttention(ctx, held.ID, held.Epoch, "Preview restored"))
	a, err := s.ClaimAutomatic(ctx, held.ID, time.Minute)
	must(err)
	if a.Stage != "validation" || a.Candidate != held.Candidate || a.Lane != held.Lane || a.QueueAfter != ids[0] || a.QueueBase != base || a.TestMatch != "matched" {
		t.Fatal("valid predecessor displaced held candidate", a.Work)
	}
}

// A held member cannot keep its shared candidate or block its siblings.
func TestAttentionDissolvesSharedCandidate(t *testing.T) {
	s, ids, must := queuedStore(t, false, false)
	ctx := t.Context()
	lead, err := s.ClaimAutomatic(ctx, ids[0], time.Minute)
	must(err)
	members, err := s.JoinBatch(ctx, lead, time.Minute, 4)
	if err != nil || len(members) != 1 {
		t.Fatal(members, err)
	}
	pass := Result{Outcome: "passed", Base: "base", Candidate: "combined"}
	must(s.Finish(ctx, lead, pass))
	must(s.Finish(ctx, members[0], pass))
	for _, id := range []int64{ids[0], ids[0], ids[1]} {
		a, err := s.Claim(ctx, id, time.Minute)
		must(err)
		must(s.Finish(ctx, a, pass))
	}
	held, err := s.Claim(ctx, ids[1], time.Minute)
	must(err)
	if held.Stage != "validation" || held.Group == "" {
		t.Fatal(held.Work)
	}
	must(s.Finish(ctx, held, Result{Outcome: "attention", Candidate: "combined", Attention: "Interactive QA was blocked"}))
	other, err := s.Preview(ctx, ids[0])
	if err != nil || other.Stage != "queued" || other.Group != "" || other.Candidate != "" || other.Isolated || other.Failures != 0 {
		t.Fatal("sibling kept the shared candidate", other, err)
	}
	w, err := s.Preview(ctx, ids[1])
	if err != nil || w.Stage != "queued" || !w.Isolated || w.Group != "" || w.Candidate != "" || w.Attention == "" {
		t.Fatal(w, err)
	}
	if _, err = s.Claim(ctx, ids[1], time.Minute); !errors.Is(err, ErrBusy) {
		t.Fatal("claimed held work", err)
	}
	must(s.ResolveAttention(ctx, ids[1], w.Epoch, "Fixed the preview"))
	again, err := s.Claim(ctx, ids[1], time.Minute)
	if err != nil || again.Stage != "verifying" || again.Group != "" {
		t.Fatal("held member did not rerun alone", again.Work, err)
	}
}
