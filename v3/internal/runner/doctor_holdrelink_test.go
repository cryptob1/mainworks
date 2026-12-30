package runner

// A Doctor-only project's decided hold whose linked repair went dead: the
// Doctor's own pass must not relink the dead link or commission a successor
// for the already decided hold (ClaimHold is refused, the repair verdict is
// refused as a duplicate, a resume needs a live link), exactly as the public
// hold view states when it escalates to the operator. Repeated passes never
// error, never loop and never change the hold.

import (
	"testing"

	"mainworks.local/v3/internal/ledger"
	"mainworks.local/v3/internal/pgtest"

	"github.com/jackc/pgx/v5"
)

func TestDoctorDeadRepairHoldNotRelinked(t *testing.T) {
	ctx, s, p, dir := doctorSetup(t)
	// Even a repair verdict must not commission anything: the hold is
	// already decided and its link is dead.
	doctorScript(t, dir, `{"code":"fixture","diagnosis":"the fixture is missing","action":"repair","repair_title":"Fresh fixture repair","repair_criteria":"Serve the fixture the QA check reads."}`)
	held := doctorHold(t, ctx, s, "Doctor dead repair campaign")

	// Decide the hold: commission one real repair, then archive it so the
	// link is dead and the automatic rerun can never happen.
	claimed, err := s.ClaimHold(ctx, held.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.LeadHold(ctx, claimed, ledger.HoldDecision{Action: "repair", Diagnosis: "d",
		RepairTitle: "Fix the fixture", RepairCriteria: "Serve the fixture the QA check reads."}); err != nil {
		t.Fatal(err)
	}
	w, err := s.Preview(ctx, held.ID)
	if err != nil || w.HoldRepair == 0 {
		t.Fatal("no repair commissioned", w, err)
	}
	dead := w.HoldRepair
	conn, err := pgx.Connect(ctx, pgtest.URL(t))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = conn.Exec(ctx, "UPDATE mw3_work SET body=jsonb_set(body,'{stage}','\"archived\"') WHERE id=$1", dead); err != nil {
		t.Fatal(err)
	}
	if err := conn.Close(ctx); err != nil {
		t.Fatal(err)
	}

	// Repeated Doctor passes never error, never relink the dead repair and
	// never commission a fresh one.
	doctorPasses(t, ctx, s, p, 3)
	after, err := s.Preview(ctx, held.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !after.Held() || after.Stage != "validation" || after.Attention == "" || after.Epoch != held.Epoch {
		t.Fatal("the hold did not survive the Doctor passes unchanged", after)
	}
	if after.HoldRepair != dead {
		t.Fatal("the dead link was relinked", after.HoldRepair, dead)
	}
	// No successor repair was commissioned from the scripted repair verdict.
	if n := doctorBriefs(t, ctx, s, "Fresh fixture repair"); n != 0 {
		t.Fatal("the Doctor commissioned a successor for a decided hold:", n)
	}
	// The Doctor never re-claims the decided hold: the claim marker stays
	// released across every pass, so nothing automatic moves it.
	if after.HoldAt != nil {
		t.Fatal("the Doctor claimed the decided hold", after.HoldAt)
	}
}
