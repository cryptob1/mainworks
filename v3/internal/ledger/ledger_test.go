package ledger

import (
	"context"
	"crypto/rand"
	"errors"
	"os"
	"strings"
	"testing"
	"time"
)

func TestRecovery(t *testing.T) {
	ctx := context.Background()
	url := os.Getenv("MW_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("set MW_TEST_DATABASE_URL to a disposable database")
	}
	project := rand.Text()
	open := func() *Store {
		s, err := Open(ctx, url, project)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	s := open()
	defer func() { s.Close() }()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	w, err := s.Create(ctx, "invoice", "a second customer cannot download", 1, 0)
	must(err)
	a, err := s.Claim(ctx, w.ID, time.Minute)
	must(err)
	handoff := Result{Outcome: "passed", Base: "base", Head: "head"}
	must(s.Finish(ctx, a, handoff))
	s.Close()
	s = open()
	must(s.Finish(ctx, a, handoff))
	old, err := s.Claim(ctx, w.ID, time.Minute)
	must(err)
	if old.Stage != "verifying" || old.Head != "head" {
		t.Fatal(old)
	}
	if _, err = s.Claim(ctx, w.ID, time.Minute); !errors.Is(err, ErrBusy) {
		t.Fatal(err)
	}
	_, err = s.db.Exec(ctx, "UPDATE mw3_work SET expires=clock_timestamp() WHERE id=$1", w.ID)
	must(err)
	s.Close()
	s = open()
	fresh, err := s.Claim(ctx, w.ID, time.Minute)
	must(err)
	if fresh.Epoch <= old.Epoch {
		t.Fatal("epoch not advanced")
	}
	if err = s.Finish(ctx, old, Result{Outcome: "passed", Base: "b", Candidate: "c"}); !errors.Is(err, ErrStale) {
		t.Fatal(err)
	}
	spoof := fresh
	spoof.principal = "somebody else"
	if err = s.Finish(ctx, spoof, Result{Outcome: "failed"}); !errors.Is(err, ErrStale) {
		t.Fatal(err)
	}
	fail := Result{Outcome: "failed", Detail: strings.Repeat("failure", 1000)}
	must(s.Finish(ctx, fresh, fail))
	must(s.Finish(ctx, fresh, fail))
	if err = s.Finish(ctx, fresh, Result{Outcome: "passed"}); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	st, err := s.State(ctx)
	must(err)
	if len(st.Events) != 6 || st.Work[0].Reason != fail.Detail || st.Work[0].Stage != "rework" || st.Events[4].Action != "recovered" {
		t.Fatalf("unexpected history %d", len(st.Events))
	}
	for _, r := range []Result{handoff, {Outcome: "passed", Base: "base", Candidate: "tested"}, {Outcome: "passed"}} {
		assignment, err := s.Claim(ctx, w.ID, time.Minute)
		must(err)
		must(s.Finish(ctx, assignment, r))
	}
	validation, err := s.Claim(ctx, w.ID, time.Minute)
	must(err)
	verdict := Result{Outcome: "failed", Candidate: validation.Candidate}
	must(s.Finish(ctx, validation, verdict))
	must(s.Finish(ctx, validation, verdict))
	verdict.Candidate = "different"
	if err = s.Finish(ctx, validation, verdict); !errors.Is(err, ErrConflict) {
		t.Fatal("conflicting validation accepted", err)
	}
}

func TestConcurrentClaims(t *testing.T) {
	url := os.Getenv("MW_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("set MW_TEST_DATABASE_URL to a disposable database")
	}
	ctx := context.Background()
	s, err := Open(ctx, url, rand.Text())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err = s.Create(ctx, "empty", " ", 0, 1); err == nil {
		t.Fatal("accepted empty criteria")
	}
	w, err := s.Create(ctx, "report", "show report", 0, 1)
	if err != nil {
		t.Fatal(err)
	}
	start := make(chan struct{})
	results := make(chan error, 8)
	for range 8 {
		go func() { <-start; _, err := s.Claim(ctx, w.ID, time.Minute); results <- err }()
	}
	close(start)
	winners := 0
	for range 8 {
		err := <-results
		if err == nil {
			winners++
		} else if !errors.Is(err, ErrBusy) {
			t.Fatal(err)
		}
	}
	if winners != 1 {
		t.Fatal(winners)
	}
}

func TestDashboardRevalidation(t *testing.T) {
	url := os.Getenv("MW_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("requires disposable database")
	}
	ctx := context.Background()
	s, err := Open(ctx, url, rand.Text())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var tag string
	changed := func() State {
		t.Helper()
		state, next, err := s.Dashboard(ctx, true, tag)
		if err != nil || next == tag {
			t.Fatalf("stamp did not advance %q %v", next, err)
		}
		tag = next
		cached, same, err := s.Dashboard(ctx, true, tag)
		if err != nil || same != tag || len(cached.Work) != 0 || len(cached.Events) != 0 {
			t.Fatal("unchanged poll fetched history", err)
		}
		return state
	}
	changed()
	w, err := s.Create(ctx, "demo", "works", 0, 1)
	if err != nil {
		t.Fatal(err)
	}
	changed()
	a, err := s.Claim(ctx, w.ID, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if changed().Work[0].Expires == nil {
		t.Fatal("lease missing")
	}
	if err = s.Finish(ctx, a, Result{Outcome: "retry", Detail: "private diagnostic"}); err != nil {
		t.Fatal(err)
	}
	st := changed()
	if st.Work[0].Reason != "" || st.Work[0].Expires != nil || st.Events[2].Detail != "" {
		t.Fatal("unexpected shared data", st)
	}
	full, err := s.State(ctx)
	if err != nil || full.Events[2].Detail != "private diagnostic" {
		t.Fatal("operator lost detail", err)
	}
	if err = s.Pause(ctx, true); err != nil || !changed().Paused {
		t.Fatal("pause invisible", err)
	}
}
