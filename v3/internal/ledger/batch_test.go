package ledger

import (
	"crypto/rand"
	"errors"
	"fmt"
	"testing"
	"time"

	"mainworks.local/v3/internal/pgtest"
)

func queuedStore(t *testing.T, solo ...bool) (*Store, []int64, func(error)) {
	t.Helper()
	url := pgtest.URL(t)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	s, err := Open(t.Context(), url, rand.Text())
	must(err)
	t.Cleanup(s.Close)
	var ids []int64
	for i, alone := range solo {
		priority := 1
		if i == 3 {
			priority = 0
		}
		w, err := s.CreateBrief(t.Context(), Brief{Title: fmt.Sprint("item ", i), Criteria: "independent", Priority: priority, Solo: alone})
		must(err)
		a, err := s.Claim(t.Context(), w.ID, time.Minute)
		must(err)
		must(s.Finish(t.Context(), a, Result{Outcome: "passed", Base: "base", Head: fmt.Sprint("head", i)}))
		ids = append(ids, w.ID)
	}
	return s, ids, must
}

func TestBatchMembership(t *testing.T) {
	s, ids, must := queuedStore(t, false, false, true, false, false)
	ctx := t.Context()
	lead, err := s.ClaimAutomatic(ctx, ids[0], time.Minute)
	must(err)
	members, err := s.JoinBatch(ctx, lead, time.Minute, 3)
	if err != nil || len(members) != 2 || members[0].ID != ids[3] || members[1].ID != ids[1] || members[0].Group == "" {
		t.Fatal("expected priority order without solo work", members, err)
	}
	if again, err := s.JoinBatch(ctx, lead, time.Minute, 3); err != nil || len(again) != 0 {
		t.Fatal("formed a second group", again, err)
	}
	if _, err = s.ClaimAutomatic(ctx, ids[4], time.Minute); !errors.Is(err, ErrBusy) {
		t.Fatal("overtook the shared candidate", err)
	}
	must(s.Finish(ctx, members[0], Result{Outcome: "isolate", Detail: "conflict"}))
	w, err := s.Preview(ctx, ids[3])
	if err != nil || w.Stage != "queued" || !w.Isolated || w.Group != "" || w.Failures != 0 {
		t.Fatal(w, err)
	}
	must(s.Finish(ctx, lead, Result{Outcome: "retry"}))
	must(s.Finish(ctx, members[1], Result{Outcome: "retry"}))
	w, err = s.Preview(ctx, ids[1])
	if err != nil || w.Stage != "queued" || w.Isolated || w.Group != "" || w.Retries != 1 {
		t.Fatal("transient fault isolated the member", w, err)
	}
	alone, err := s.ClaimAutomatic(ctx, ids[3], time.Minute)
	must(err)
	if more, err := s.JoinBatch(ctx, alone, time.Minute, 3); err != nil || len(more) != 0 {
		t.Fatal("isolated item formed a group", more, err)
	}
}

func TestGroupFailureIsolatesMembers(t *testing.T) {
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
	for range 2 {
		a, err := s.Claim(ctx, ids[0], time.Minute)
		must(err)
		must(s.Finish(ctx, a, pass))
	}
	if _, err = s.Claim(ctx, ids[0], time.Minute); !errors.Is(err, ErrBusy) {
		t.Fatal("merged before every member passed", err)
	}
	a, err := s.Claim(ctx, ids[1], time.Minute)
	must(err)
	must(s.Finish(ctx, a, Result{Outcome: "failed", Detail: "finding"}))
	for _, id := range ids {
		w, err := s.Preview(ctx, id)
		if err != nil || w.Stage != "queued" || !w.Isolated || w.Group != "" || w.Candidate != "" || w.Failures != 0 {
			t.Fatal("expected isolation without blame", w, err)
		}
	}
}

func TestRecoveredMemberDissolvesGroup(t *testing.T) {
	s, ids, must := queuedStore(t, false, false, false)
	ctx := t.Context()
	lead, err := s.ClaimAutomatic(ctx, ids[0], time.Minute)
	must(err)
	members, err := s.JoinBatch(ctx, lead, time.Minute, 4)
	if err != nil || len(members) != 2 || members[1].ID != ids[2] {
		t.Fatal(members, err)
	}
	// The lead records the shared Test Runner pass, then the process dies.
	pass := Result{Outcome: "passed", Base: "base", Candidate: "combined"}
	must(s.Finish(ctx, lead, pass))
	_, err = s.db.Exec(ctx, "UPDATE mw3_work SET expires=clock_timestamp() WHERE id=ANY($1)", ids[1:])
	must(err)
	recovered, err := s.ClaimAutomatic(ctx, ids[1], time.Minute)
	must(err)
	if recovered.Stage != "verifying" || recovered.Group != "" {
		t.Fatal("recovered into the shared run", recovered.Work)
	}
	for _, id := range []int64{ids[0], ids[2]} {
		w, err := s.Preview(ctx, id)
		if err != nil || w.Stage != "queued" || w.Group != "" || w.Candidate != "" || w.Isolated || w.Failures != 0 {
			t.Fatal("member kept the shared candidate", w, err)
		}
	}
	if err = s.Finish(ctx, members[1], pass); !errors.Is(err, ErrStale) {
		t.Fatal("dissolved member recorded a verdict", err)
	}
	must(s.Finish(ctx, recovered, Result{Outcome: "passed", Base: "base", Candidate: "alone"}))
	w, err := s.Preview(ctx, ids[1])
	if err != nil || w.Stage != "review" || w.Candidate != "alone" || w.Group != "" {
		t.Fatal(w, err)
	}
}

func TestGroupDeployLeasesMembers(t *testing.T) {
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
	for _, id := range ids {
		for range 2 {
			a, err := s.Claim(ctx, id, time.Minute)
			must(err)
			must(s.Finish(ctx, a, pass))
		}
	}
	publish, err := s.Claim(ctx, ids[0], time.Minute)
	must(err)
	must(s.Finish(ctx, publish, Result{Outcome: "passed", Detail: "published"}))
	leased := func(id int64) bool {
		t.Helper()
		work, err := s.FollowUp(ctx)
		must(err)
		for _, w := range work {
			if w.ID == id {
				return w.Expires != nil && w.Expires.After(time.Now())
			}
		}
		t.Fatal("missing work", id)
		return false
	}
	for attempt := range 2 {
		deploy, err := s.Claim(ctx, ids[0], time.Minute)
		must(err)
		if deploy.Stage != "merged" || len(deploy.Members) != 1 || deploy.Members[0].ID != ids[1] || !leased(ids[1]) {
			t.Fatal("deployment does not hold the group", deploy.Work, deploy.Members)
		}
		if _, err = s.Claim(ctx, ids[1], time.Minute); !errors.Is(err, ErrBusy) {
			t.Fatal("second deployer claimed a member", err)
		}
		if attempt == 0 {
			must(s.Finish(ctx, deploy, Result{Outcome: "retry", Detail: "outage"}))
			if leased(ids[1]) {
				t.Fatal("unfinished deployment kept the member leased")
			}
			continue
		}
		must(s.Finish(ctx, deploy, Result{Outcome: "passed", Detail: "deployed"}))
	}
	for _, id := range ids {
		w, err := s.Preview(ctx, id)
		if err != nil || w.Stage != "released" || w.Candidate != "combined" || w.Owner != "" {
			t.Fatal(w, err)
		}
	}
	if leased(ids[1]) {
		t.Fatal("released member kept a lease")
	}
}
