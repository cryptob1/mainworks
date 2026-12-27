package ledger

import (
	"crypto/rand"
	"testing"
	"time"

	"mainworks.local/v3/internal/pgtest"
)

// TargetSamples keeps the full history of items active since the cut, drops
// quiet items and never returns another project's events.
func TestTargetSamplesProjectScope(t *testing.T) {
	url, ctx := pgtest.URL(t), t.Context()
	open := func(repo string) *Store {
		s, err := Open(ctx, url, "targets-"+rand.Text())
		if err == nil {
			err = s.Bind(ctx, repo)
		}
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(s.Close)
		return s
	}
	s, other := open(t.TempDir()), open(t.TempDir())
	quiet, err := s.Create(ctx, "quiet", "private", 0, 1)
	if err != nil {
		t.Fatal(err)
	}
	w, err := s.Create(ctx, "active", "private", 0, 1)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)
	cut := time.Now()
	time.Sleep(300 * time.Millisecond)
	if _, err = s.Claim(ctx, w.ID, time.Minute); err != nil {
		t.Fatal(err)
	}
	w2, err := other.Create(ctx, "other project", "private", 0, 1)
	if err == nil {
		_, err = other.Claim(ctx, w2.ID, time.Minute)
	}
	if err != nil {
		t.Fatal(err)
	}
	all, err := s.TargetSamples(ctx, cut.Add(-24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.TargetSamples(ctx, cut)
	if err != nil {
		t.Fatal(err)
	}
	count := func(es []Event) map[int64]int {
		m := map[int64]int{}
		for _, e := range es {
			m[e.WorkID]++
		}
		return m
	}
	before, since := count(all), count(got)
	if since[w.ID] == 0 || since[w.ID] != before[w.ID] || since[quiet.ID] != 0 || before[w2.ID] != 0 || since[w2.ID] != 0 {
		t.Fatalf("samples: all %v, since the cut %v", before, since)
	}
}
