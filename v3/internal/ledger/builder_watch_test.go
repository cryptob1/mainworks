package ledger

import (
	"crypto/rand"
	"errors"
	"os"
	"testing"
	"time"
)

func TestLocalBuilderLease(t *testing.T) {
	ctx := t.Context()
	url := os.Getenv("MW_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("set MW_TEST_DATABASE_URL to a disposable database")
	}
	project := rand.Text()
	s, err := Open(ctx, url, project)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(err)
	defer func() { s.Close() }()
	w, err := s.Create(ctx, "scratch", "preserve edits", 1, 0)
	must(err)
	w.Account = "pi-a"
	a, err := s.ClaimReserved(ctx, w, time.Hour, true)
	must(err)
	must(s.RenewBuilder(ctx, a, "host", "first"))
	silent := func(host string, n int) []BuilderWatch {
		t.Helper()
		list, err := s.SilentBuilders(ctx, host)
		must(err)
		if len(list) != n {
			t.Fatalf("unexpected lease count %d, want %d", len(list), n)
		}
		return list
	}
	elapse := func() {
		t.Helper()
		_, err := s.db.Exec(ctx, "UPDATE mw3_builder_watch SET heartbeat_until=clock_timestamp() WHERE work_id=$1", w.ID)
		must(err)
	}
	silent("host", 0)
	elapse()
	silent("other", 0)
	b := silent("host", 1)[0]
	must(s.RenewBuilder(ctx, a, "host", "first"))
	if err = s.ExpireStoppedBuilder(ctx, b); !errors.Is(err, ErrStale) {
		t.Fatal("racing heartbeat", err)
	}
	for i := 1; i <= 2; i++ {
		elapse()
		b = silent("host", 1)[0]
		s.Close()
		s, err = Open(ctx, url, project)
		must(err)
		must(s.Pause(ctx, true))
		if err = s.ExpireStoppedBuilder(ctx, b); !errors.Is(err, ErrStale) {
			t.Fatal("paused", err)
		}
		must(s.Pause(ctx, false))
		must(s.ExpireStoppedBuilder(ctx, b))
		if err = s.ExpireStoppedBuilder(ctx, b); !errors.Is(err, ErrStale) {
			t.Fatal("duplicate recovery", err)
		}
		if err = s.Finish(ctx, a, Result{Outcome: "passed", Head: "stale"}); !errors.Is(err, ErrStale) {
			t.Fatal("stale finish", err)
		}
		w, err = s.Preview(ctx, w.ID)
		must(err)
		if i == 2 {
			w.Account = "pi-b"
		}
		old := a
		a, err = s.ClaimReserved(ctx, w, time.Hour, true)
		must(err)
		if a.Recoveries != i || a.Epoch != old.Epoch+1 || a.Account != w.Account || a.Failures != 0 {
			t.Fatal("bad recovery", a.Work)
		}
		if err = s.RenewBuilder(ctx, old, "host", "first"); !errors.Is(err, ErrStale) {
			t.Fatal("stale heartbeat", err)
		}
		must(s.RenewBuilder(ctx, a, "host", "next"))
	}
	_, err = s.db.Exec(ctx, "UPDATE mw3_work SET expires=clock_timestamp() WHERE id=$1", w.ID)
	must(err)
	if err = s.RenewBuilder(ctx, a, "host", "next"); !errors.Is(err, ErrStale) {
		t.Fatal("extended hard deadline", err)
	}
}
