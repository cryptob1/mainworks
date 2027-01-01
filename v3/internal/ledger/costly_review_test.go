package ledger

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func TestCostlyReviewSettings(t *testing.T) {
	t.Setenv("MW_COSTLY_TEST_PATH", "one,two")
	for _, raw := range []string{`null`, `[]`, `"a"`, `[""]`, `["."]`, `["/"]`, `["../a"]`, `["a/../b"]`, `["a","/b"]`, `["a\u0000b"]`} {
		t.Setenv("MW_COSTLY_REVIEW_PATHS", raw)
		if _, err := Open(t.Context(), "invalid", "test"); err == nil || !strings.Contains(err.Error(), "MW_COSTLY_REVIEW_PATHS") {
			t.Fatal(raw, err)
		}
	}
	t.Setenv("MW_COSTLY_REVIEW_PATHS", `["dir/","a,b","dir"]`)
	s, _, _ := laneStore(t, 2, 1)
	if s.CostlyPath != "one,two" || strings.Join(s.CostlyReviewPaths, "|") != "a,b|dir" {
		t.Fatal(s.CostlyPath, s.CostlyReviewPaths)
	}
}

func TestCostlyReviewRelease(t *testing.T) {
	for _, mode := range []string{"pass", "reject", "epoch", "rollback", "paths", "manual", "detached", "parked"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			t.Setenv("MW_COSTLY_TEST_PATH", "legacy")
			t.Setenv("MW_COSTLY_REVIEW_PATHS", `["full","other"]`)
			s, ids, must := laneStore(t, 4, 3)
			base := passVerify(t, s, ids[0], "m1")
			base = passVerify(t, s, ids[1], base)
			reviewWaitPass(t, s, ids[1], "review")
			reviewWaitPass(t, s, ids[1], "validation")
			before, err := s.Preview(ctx, ids[2])
			must(err)
			a, err := s.ClaimAutomatic(ctx, ids[2], time.Minute)
			must(err)
			held, err := s.HoldCostlyReview(ctx, []Assignment{a}, base, sha(t, "expensive"))
			must(err)
			if !held || !errors.Is(s.Finish(ctx, a, Result{Outcome: "failed"}), ErrStale) {
				t.Fatal("wait retained a lease")
			}
			w, err := s.Preview(ctx, a.ID)
			must(err)
			if w.Stage != "queued" || w.Owner != "" || w.QueueBase != "" || w.Candidate != "" || w.CostBlocker != ids[0] ||
				w.Failures+w.Retries+w.Recoveries+w.Conflicts != 0 || !queueAge(w).Equal(queueAge(before)) {
				t.Fatal(w)
			}
			if q := unstableReason(t, s, a.ID); q.Reason != "costly-review" || q.Blocker != ids[0] || q.BlockerStage != "review" {
				t.Fatal(q)
			}
			for range 2 {
				next, err := s.Next(ctx, ids[:2]...)
				must(err)
				if next != 0 {
					t.Fatal("reselected unchanged wait", next)
				}
				if _, err = s.ClaimReserved(ctx, w, time.Minute, true); !errors.Is(err, ErrBusy) {
					t.Fatal("reserved claim bypassed wait", err)
				}
			}
			switch mode {
			case "pass":
				reviewWaitPass(t, s, ids[0], "review")
			case "reject":
				unstableFail(t, s, ids[0], "review")
				// The reviewed gap has retest priority and must verify fresh.
				base = passVerify(t, s, ids[1], "m1")
				reviewWaitPass(t, s, ids[1], "review")
			case "epoch":
				_, err = s.ClaimAutomatic(ctx, ids[0], time.Minute)
			case "rollback":
				s.CostlyReviewPaths = nil
			case "paths":
				s.CostlyReviewPaths = []string{"different"}
			case "manual":
				manual, err := s.Claim(ctx, a.ID, time.Minute)
				must(err)
				held, err := s.HoldCostlyReview(ctx, []Assignment{manual}, base, sha(t, "manual"))
				must(err)
				if held || manual.QueueBase != base {
					t.Fatal("manual recovery held or rebound incorrectly")
				}
				return
			case "detached":
				_, err = s.db.Exec(ctx, `UPDATE mw3_work SET body=body-'queue_after' WHERE id=$1`, ids[1])
			case "parked":
				_, err = s.db.Exec(ctx, `UPDATE mw3_work SET body=jsonb_set(body,'{retries}','3') WHERE id=$1`, ids[0])
			}
			must(err)
			fresh, err := s.ClaimAutomatic(ctx, a.ID, time.Minute)
			must(err)
			if fresh.CostWait != "" || fresh.CostBlocker != 0 || fresh.QueueBase != base || fresh.Epoch <= a.Epoch {
				t.Fatal("stale wait survived", fresh)
			}
		})
	}
}

func TestCostlyReviewVerifyingSingleton(t *testing.T) {
	t.Setenv("MW_COSTLY_REVIEW_PATHS", `["full"]`)
	ctx := t.Context()
	s, ids, must := laneStore(t, 2, 2)
	lead, err := s.ClaimAutomatic(ctx, ids[0], time.Minute)
	must(err)
	base := sha(t, "pending")
	must(s.PrepareCandidates(ctx, []Assignment{lead}, "m1", base))
	lead.Base, lead.Candidate = "m1", base
	for _, stage := range []string{"verifying", "review"} {
		a, err := s.ClaimAutomatic(ctx, ids[1], time.Minute)
		must(err)
		held, err := s.HoldCostlyReview(ctx, []Assignment{a}, base, sha(t, "next"))
		must(err)
		if q := unstableReason(t, s, a.ID); !held || q.Blocker != lead.ID || q.BlockerStage != stage {
			t.Fatal(held, q)
		}
		if stage == "verifying" {
			must(s.Finish(ctx, lead, Result{Outcome: "passed", Base: "m1", Candidate: base}))
		}
	}
	reviewWaitPass(t, s, lead.ID, "review")
	passVerify(t, s, ids[1], base)
}
