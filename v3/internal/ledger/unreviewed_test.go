package ledger

import (
	"errors"
	"fmt"
	"testing"
	"time"
)

// Keep fake jobs in flight until the same scripted verdict in both modes.
// Each prepared revision represents one started check, including a batch.
func TestUnreviewedComparison(t *testing.T) {
	for _, scenario := range []string{"clean", "reject", "split"} {
		// The pilot adds no reviewed gap here, so it must match the limit.
		for _, mode := range []string{"off", "limit", "pilot"} {
			t.Run(fmt.Sprintf("%s/%s", scenario, mode), func(t *testing.T) {
				unreviewedTrial(t, scenario, mode)
			})
		}
	}
}

func unreviewedTrial(t *testing.T, scenario, mode string) {
	ctx := t.Context()
	s, ids, must := laneStore(t, 6, 5)
	limit := mode != "off"
	s.LimitUnreviewed, s.LimitThroughReviewed = limit, mode == "pilot"
	start := time.Now()
	started := 0
	prepare := func(all []Assignment, base string) []Assignment {
		t.Helper()
		started++
		candidate := sha(t, fmt.Sprintf("attempt-%d", started))
		must(s.PrepareCandidates(ctx, all, base, candidate))
		for i := range all {
			all[i].Base, all[i].Candidate = base, candidate
		}
		return all
	}
	claim := func(id int64, base string) Assignment {
		t.Helper()
		a, err := s.ClaimAutomatic(ctx, id, time.Minute)
		must(err)
		if a.Stage != "verifying" || a.QueueBase != base {
			t.Fatalf("work %d entered %s on %q, want %q", id, a.Stage, a.QueueBase, base)
		}
		if base == "" {
			base = "m1"
		}
		return prepare([]Assignment{a}, base)[0]
	}
	pass := func(a Assignment) {
		t.Helper()
		must(s.Finish(ctx, a, Result{Outcome: "passed", Base: a.Base, Candidate: a.Candidate}))
	}
	lead, err := s.ClaimAutomatic(ctx, ids[0], time.Minute)
	must(err)
	members, err := s.JoinBatch(ctx, lead, time.Minute, 2)
	must(err)
	if len(members) != 1 || members[0].ID != ids[1] {
		t.Fatal("expected a shared lead candidate", members)
	}
	lead.Group = members[0].Group
	group := prepare(append([]Assignment{lead}, members...), "m1")
	if scenario != "split" {
		for _, a := range group {
			pass(a)
		}
		// bindQueue names the higher ID, which has already passed review.
		reviewWaitPass(t, s, ids[1], "review")
		waitForReviewer(t, s, ids[0], SessionsBusy)
	}
	b := claim(ids[2], group[0].Candidate)
	if b.QueueAfter != ids[1] {
		t.Fatal("wrong shared predecessor", b.QueueAfter)
	}
	pass(b)
	preview, err := s.Preview(ctx, ids[4])
	must(err)
	c := claim(ids[3], b.Candidate)
	var d Assignment
	next, err := s.Next(ctx, ids[:4]...)
	must(err)
	if limit {
		if next != 0 {
			t.Fatal("fourth candidate selected", next)
		}
		if _, err = s.ClaimReserved(ctx, preview, time.Minute, true); !errors.Is(err, ErrBusy) {
			t.Fatal("outdated selection bypassed admission", err)
		}
		if _, err = s.ClaimAutomatic(ctx, ids[4], time.Minute); !errors.Is(err, ErrBusy) {
			t.Fatal("automatic claim bypassed admission", err)
		}
		q := unstableReason(t, s, ids[4])
		stage := "review"
		if scenario == "split" {
			stage = "verifying"
		}
		if q.Reason != "unreviewed" || q.Blocker != ids[0] || q.BlockerStage != stage {
			t.Fatal("incorrect depth explanation", q)
		}
	} else {
		if next != ids[4] {
			t.Fatal("default lost parallelism", next)
		}
		d = claim(ids[4], c.Candidate)
	}
	if scenario == "clean" {
		reviewWaitPass(t, s, ids[0], "review")
		if limit {
			d = claim(ids[4], c.Candidate)
		}
		// Both members need independent validation before shared publication.
		reviewWaitPass(t, s, ids[1], "validation")
		pass(c)
		pass(d)
	} else {
		if scenario == "split" {
			for _, a := range group {
				must(s.Finish(ctx, a, Result{Outcome: "isolate", Split: true}))
			}
		} else {
			unstableFail(t, s, ids[0], "review")
		}
		for _, a := range []Assignment{c, d} {
			if a.ID == 0 {
				continue
			}
			held, err := s.Holds(ctx, a)
			must(err)
			if held || !errors.Is(s.Finish(ctx, a, Result{Outcome: "failed"}), ErrStale) {
				t.Fatal("invalidated check retained its lease", a.ID)
			}
		}
		for _, id := range ids {
			w, err := s.Preview(ctx, id)
			must(err)
			if w.Stage != "queued" || w.Candidate != "" || w.Failures != 0 || w.Group != "" {
				t.Fatal("shared failure did not restore clean submissions", w)
			}
		}
	}
	// Drain every saved submission through independent review and live QA.
	// A new ready item must still build and finish after recovery.
	fresh, err := s.CreateBrief(ctx, Brief{Title: "following", Criteria: "independent"})
	must(err)
	unstableRebuild(t, s, fresh.ID, "following-head")
	ids = append(ids, fresh.ID)
	for _, id := range ids {
		for range 7 {
			w, err := s.Preview(ctx, id)
			must(err)
			if w.Stage == "live" {
				break
			}
			if w.Stage == "queued" {
				pass(claim(id, ""))
			} else {
				reviewWaitPass(t, s, id, w.Stage)
			}
		}
	}
	finished := 0
	for _, id := range ids {
		w, err := s.Preview(ctx, id)
		must(err)
		if w.Stage != "live" || w.Failures != 0 || w.Candidate == "" {
			t.Fatal("unfinished or charged work", w)
		}
		finished++
	}
	_, invalidated := reviewWaitChecks(t, s, ids[2:])
	wantStarts, wantInvalidated := 5, 0
	if scenario != "clean" {
		wantStarts, wantInvalidated = 10, 3
		if limit {
			wantStarts, wantInvalidated = 9, 2
		}
	}
	t.Logf("mode=%s started=%d invalidated=%d finished_live=%d elapsed=%s", mode, started, invalidated, finished, time.Since(start))
	if started != wantStarts || invalidated != wantInvalidated || finished != 6 {
		t.Fatalf("want %d starts, %d invalidations and 6 live", wantStarts, wantInvalidated)
	}
}

func TestUnreviewedBreaksAndManualEntry(t *testing.T) {
	for _, mode := range []string{"reviewed", "stale", "parked", "manual", "disabled"} {
		t.Run(mode, func(t *testing.T) {
			s, ids, must := laneStore(t, 5, 4)
			s.LimitUnreviewed = true
			ctx := t.Context()
			base := "m1"
			for _, id := range ids[:3] {
				base = passVerify(t, s, id, base)
			}
			if q := unstableReason(t, s, ids[3]); q.Reason != "unreviewed" {
				t.Fatal(q)
			}
			var err error
			switch mode {
			case "reviewed":
				reviewWaitPass(t, s, ids[1], "review")
			case "stale":
				_, err = s.db.Exec(ctx, `UPDATE mw3_work SET body=jsonb_set(body,'{candidate}','"replacement"') WHERE id=$1`, ids[1])
			case "parked":
				_, err = s.db.Exec(ctx, `UPDATE mw3_work SET body=jsonb_set(body,'{retries}','3') WHERE id=$1`, ids[1])
			case "manual":
				_, err = s.Claim(ctx, ids[3], time.Minute)
				must(err)
				return
			case "disabled":
				s.LimitUnreviewed = false
			}
			must(err)
			a, err := s.ClaimAutomatic(ctx, ids[3], time.Minute)
			must(err)
			if a.QueueBase != base || a.QueueAfter != ids[2] {
				t.Fatal("wrong binding after release", a.QueueAfter, a.QueueBase)
			}
		})
	}
}

// Replay six submissions on ten lanes. The lead stays in review while two
// followers pass review and validation, then the lead passes or is rejected.
// The limit stops counting at the approved tip, the pilot counts through it.
func TestUnreviewedPilotReviewedGap(t *testing.T) {
	for _, outcome := range []string{"pass", "fail"} {
		for _, mode := range []string{"off", "limit", "pilot"} {
			t.Run(outcome+"/"+mode, func(t *testing.T) {
				ctx := t.Context()
				s, ids, must := laneStore(t, 6, 10)
				s.LimitUnreviewed, s.LimitThroughReviewed = mode != "off", mode == "pilot"
				started := 0
				verify := func(id int64, base string) string {
					t.Helper()
					started++
					return passVerify(t, s, id, base)
				}
				base := verify(ids[0], "m1")
				for _, id := range ids[1:3] {
					base = verify(id, base)
					reviewWaitPass(t, s, id, "review")
					reviewWaitPass(t, s, id, "validation")
				}
				next, err := s.Next(ctx, ids[:3]...)
				must(err)
				if mode == "pilot" {
					if next != 0 {
						t.Fatal("fourth candidate selected behind a pending ancestor", next)
					}
					if _, err = s.ClaimAutomatic(ctx, ids[3], time.Minute); !errors.Is(err, ErrBusy) {
						t.Fatal("automatic claim bypassed the reviewed gap", err)
					}
					if q := unstableReason(t, s, ids[3]); q.Reason != "unreviewed" || q.Blocker != ids[0] || q.BlockerStage != "review" {
						t.Fatal("explanation does not name the pending ancestor", q)
					}
				} else {
					if next != ids[3] {
						t.Fatal("approved tip held admission", next)
					}
					base = verify(ids[3], base)
				}
				if outcome == "pass" {
					reviewWaitPass(t, s, ids[0], "review")
					if mode == "pilot" {
						a, err := s.ClaimAutomatic(ctx, ids[3], time.Minute)
						must(err)
						if a.QueueAfter != ids[2] || a.QueueBase != base {
							t.Fatal("wrong binding after review", a.QueueAfter, a.QueueBase)
						}
					}
				} else {
					unstableFail(t, s, ids[0], "review")
					for _, id := range ids[1:4] {
						w, err := s.Preview(ctx, id)
						must(err)
						if w.Stage != "queued" || w.Candidate != "" || w.Failures != 0 {
							t.Fatal("rejection did not restore clean submissions", w)
						}
					}
				}
				var lost int
				must(s.db.QueryRow(ctx, `SELECT count(*) FROM mw3_events WHERE work_id=ANY($1) AND action='requeued'`, ids[1:4]).Scan(&lost))
				wantStarts, wantLost := 4, 3
				if mode == "pilot" {
					wantStarts, wantLost = 3, 2
				}
				if outcome == "pass" {
					wantLost = 0
				}
				t.Logf("outcome=%s mode=%s started=%d lost=%d", outcome, mode, started, lost)
				if started != wantStarts || lost != wantLost {
					t.Fatalf("want %d starts and %d lost candidates", wantStarts, wantLost)
				}
			})
		}
	}
}

// The pilot follows only exact links in strictly descending lanes. Each
// break releases admission, while a reviewed gap still holds it.
func TestUnreviewedPilotBreaks(t *testing.T) {
	for _, mode := range []string{"gap", "oldest", "stale", "detached", "lanes", "parked", "manual", "limit", "disabled"} {
		t.Run(mode, func(t *testing.T) {
			s, ids, must := laneStore(t, 5, 4)
			s.LimitUnreviewed, s.LimitThroughReviewed = true, true
			ctx := t.Context()
			base := "m1"
			for _, id := range ids[:3] {
				base = passVerify(t, s, id, base)
			}
			if q := unstableReason(t, s, ids[3]); q.Reason != "unreviewed" || q.Blocker != ids[0] {
				t.Fatal(q)
			}
			var err error
			switch mode {
			case "gap":
				reviewWaitPass(t, s, ids[1], "review")
				if _, err = s.ClaimAutomatic(ctx, ids[3], time.Minute); !errors.Is(err, ErrBusy) {
					t.Fatal("reviewed gap released the pending ancestor", err)
				}
				if q := unstableReason(t, s, ids[3]); q.Reason != "unreviewed" || q.Blocker != ids[0] || q.BlockerStage != "review" {
					t.Fatal(q)
				}
				return
			case "oldest":
				reviewWaitPass(t, s, ids[0], "review")
			case "stale":
				_, err = s.db.Exec(ctx, `UPDATE mw3_work SET body=jsonb_set(body,'{candidate}','"replacement"') WHERE id=$1`, ids[1])
			case "detached":
				_, err = s.db.Exec(ctx, `UPDATE mw3_work SET body=body-'queue_after' WHERE id=$1`, ids[2])
			case "lanes":
				_, err = s.db.Exec(ctx, `UPDATE mw3_work SET body=jsonb_set(body,'{lane}',(SELECT body->'lane' FROM mw3_work WHERE id=$2)) WHERE id=$1`, ids[0], ids[1])
			case "parked":
				_, err = s.db.Exec(ctx, `UPDATE mw3_work SET body=jsonb_set(body,'{retries}','3') WHERE id=$1`, ids[1])
			case "manual":
				_, err = s.Claim(ctx, ids[3], time.Minute)
				must(err)
				return
			case "limit":
				s.LimitThroughReviewed = false
				reviewWaitPass(t, s, ids[1], "review")
			case "disabled":
				s.LimitUnreviewed = false
			}
			must(err)
			a, err := s.ClaimAutomatic(ctx, ids[3], time.Minute)
			must(err)
			if a.QueueBase != base || a.QueueAfter != ids[2] {
				t.Fatal("wrong binding after release", mode, a.QueueAfter, a.QueueBase)
			}
		})
	}
}
