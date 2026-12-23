package ledger

import (
	"context"
	"crypto/rand"
	"errors"
	"testing"
	"time"

	"mainworks.local/v3/internal/pgtest"
)

// Build and Review switches persist with history, refuse stale or
// unsupported changes, read back the confirmed state and fence claims
// without touching assignments already running.
func TestRoleSettings(t *testing.T) {
	ctx := context.Background()
	url := pgtest.URL(t)
	s, err := Open(ctx, url, rand.Text())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	start, err := s.Roles(ctx)
	if err != nil || start.Revision != 0 || len(start.Off) != 0 {
		t.Fatal(start, err)
	}
	off, err := s.SetRole(ctx, "blue", RoleBuild, false, 0, "test", nil)
	if err != nil || off.Revision == 0 || !off.Off[RoleKey("blue", RoleBuild)] || len(off.Off) != 1 {
		t.Fatal(off, err)
	}
	if _, err = s.SetRole(ctx, "blue", RoleBuild, true, 0, "", nil); !errors.Is(err, ErrStaleRoles) {
		t.Fatal("stale change accepted", err)
	}
	if _, err = s.SetRole(ctx, "blue", "test", true, off.Revision, "", nil); !errors.Is(err, ErrUnsupportedRole) {
		t.Fatal("test role switched", err)
	}
	refused := errors.New("floor")
	if _, err = s.SetRole(ctx, "blue", RoleBuild, true, off.Revision, "", func(current, next RoleSettings) error {
		if !current.Off[RoleKey("blue", RoleBuild)] || next.Off[RoleKey("blue", RoleBuild)] {
			t.Error("check saw the wrong settings")
		}
		return refused
	}); !errors.Is(err, refused) {
		t.Fatal(err)
	}
	if again, err := s.Roles(ctx); err != nil || again.Revision != off.Revision || !again.Off[RoleKey("blue", RoleBuild)] {
		t.Fatal("refused change was written", again, err)
	}
	// A switched-off alias cannot be claimed for building, even when reserved.
	item, err := s.Create(ctx, "switch", "criteria", 0, 1)
	if err != nil {
		t.Fatal(err)
	}
	w, err := s.Preview(ctx, item.ID)
	if err != nil {
		t.Fatal(err)
	}
	w.Account = "blue"
	if _, err = s.ClaimReserved(ctx, w, time.Minute, false); !errors.Is(err, ErrBusy) {
		t.Fatal("claimed a switched-off alias", err)
	}
	on, err := s.SetRole(ctx, "blue", RoleBuild, true, off.Revision, "", nil)
	if err != nil || len(on.Off) != 0 || on.Revision <= off.Revision {
		t.Fatal(on, err)
	}
	a, err := s.ClaimReserved(ctx, w, time.Minute, false)
	if err != nil || a.Account != "blue" {
		t.Fatal(a, err)
	}
	// Switching off again keeps the running assignment and its lease.
	if _, err = s.SetRole(ctx, "blue", RoleBuild, false, on.Revision, "", nil); err != nil {
		t.Fatal(err)
	}
	if now, err := s.Preview(ctx, item.ID); err != nil || now.Owner != "Builder" || now.Epoch != a.Epoch {
		t.Fatal("running assignment changed", now, err)
	}
	// Another project keeps its own switches.
	other, err := Open(ctx, url, rand.Text())
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	if r, err := other.Roles(ctx); err != nil || r.Revision != 0 || len(r.Off) != 0 {
		t.Fatal("switches leaked across projects", r, err)
	}
}
