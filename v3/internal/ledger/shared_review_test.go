package ledger

import (
	"errors"
	"testing"
	"time"
)

func TestHoldSharedReview(t *testing.T) {
	for _, scenario := range []string{"off", "pass", "fail", "stalled"} {
		t.Run(scenario, func(t *testing.T) {
			ctx := t.Context()
			s, ids, must := laneStore(t, 4, 3)
			if scenario != "off" {
				s.HoldSharedReview = true
			}
			sibling, rejected, follower := ids[0], ids[1], ids[2]
			claim := func(id int64) Assignment {
				t.Helper()
				a, err := s.ClaimAutomatic(ctx, id, time.Minute)
				must(err)
				return a
			}
			lead := claim(sibling)
			members, err := s.JoinBatch(ctx, lead, time.Minute, 2)
			must(err)
			if len(members) != 1 || members[0].ID != rejected {
				t.Fatal("unexpected shared membership", members)
			}
			lead.Group = members[0].Group
			batch := []Assignment{lead, members[0]}
			shared := sha(t, "shared")
			must(s.PrepareCandidates(ctx, batch, "m1", shared))
			for _, a := range batch {
				a.Base, a.Candidate = "m1", shared
				must(s.Finish(ctx, a, Result{Outcome: "passed", Base: a.Base, Candidate: shared}))
			}
			unstableFail(t, s, rejected, "review")
			for _, id := range ids[:2] {
				w, err := s.Preview(ctx, id)
				must(err)
				gate := ""
				if id == rejected && scenario != "off" {
					gate = "review"
				}
				if w.Stage != "queued" || !w.Isolated || w.Group != "" || w.Candidate != "" ||
					w.Failures != 0 || w.LastFailure != nil || w.FailedGate != gate {
					t.Fatal("incorrect isolation, charge or gate", w)
				}
			}
			// The sibling can enter first and supply a surviving predecessor.
			base := passVerify(t, s, sibling, "m1")
			a := claim(rejected)
			if a.QueueBase != base || a.QueueAfter != sibling {
				t.Fatal("isolated submission lost its predecessor", a.Work)
			}
			candidate := sha(t, "isolated")
			must(s.PrepareCandidates(ctx, []Assignment{a}, base, candidate))
			a.Base, a.Candidate = base, candidate
			blocked := func(stage string) {
				t.Helper()
				if _, err := s.ClaimAutomatic(ctx, follower, time.Minute); !errors.Is(err, ErrBusy) {
					t.Fatalf("follower admitted during %s: %v", stage, err)
				}
				if q := unstableReason(t, s, follower); q.Reason != "unstable" || q.Blocker != rejected || q.BlockerStage != stage {
					t.Fatal("wrong ordering hold", q)
				}
			}
			wantAfter, wantBase := rejected, candidate
			if scenario != "off" {
				blocked("verifying")
				must(s.Finish(ctx, a, Result{Outcome: "passed", Base: base, Candidate: candidate}))
				blocked("review")
				switch scenario {
				case "pass":
					reviewWaitPass(t, s, rejected, "review")
				case "fail":
					unstableFail(t, s, rejected, "review")
					wantAfter, wantBase = sibling, base
				case "stalled":
					waitForReviewer(t, s, rejected, SessionsBusy)
					blocked("review")
					stallReviewWait(t, s, rejected)
					waitForReviewer(t, s, rejected, SessionsBusy)
					wantAfter, wantBase = sibling, base
				}
			}
			f := claim(follower)
			if f.Stage != "verifying" || f.QueueAfter != wantAfter || f.QueueBase != wantBase || f.Failures != 0 {
				t.Fatalf("follower got %+v, want predecessor %d on %s", f.Work, wantAfter, wantBase)
			}
		})
	}
}
