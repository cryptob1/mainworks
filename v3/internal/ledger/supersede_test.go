package ledger

import (
	"errors"
	"testing"
)

// Supersede lives beside its implementation rather than in conflict_test.go,
// so conflict verdict work and operator replacement work no longer edit the
// same file and stop producing merge conflicts against each other.
// An operator replacement needs a paused project and the exact epoch. It
// archives the submission, keeps its head and awards no gate.
func TestSupersede(t *testing.T) {
	s, ids, must := queuedStore(t, false)
	ctx := t.Context()
	w, e := s.Preview(ctx, ids[0])
	must(e)
	retire := func(epoch int64) error { return s.Supersede(ctx, w.ID, epoch, w.Head, "replacement", "covered") }
	if retire(w.Epoch) == nil {
		t.Fatal("unpaused")
	}
	must(s.Pause(ctx, true))
	if !errors.Is(retire(w.Epoch+1), ErrStale) {
		t.Fatal("stale")
	}
	must(retire(w.Epoch))
	a, e := s.Preview(ctx, w.ID)
	must(e)
	if a.Stage != "archived" || a.Head != w.Head || a.Epoch != w.Epoch+1 {
		t.Fatal(a)
	}
	if !errors.Is(retire(w.Epoch), ErrStale) {
		t.Fatal("an archived submission was superseded twice")
	}
}
