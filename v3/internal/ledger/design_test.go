package ledger

import (
	"context"
	"crypto/rand"
	"strings"
	"testing"

	"mainworks.local/v3/internal/design"
	"mainworks.local/v3/internal/pgtest"
)

// Observations on screens a reviewed change did not touch are filed once as
// small work items: deduplicated by screen and rule against open items,
// refiled once a fix is live, and skipped while the design audit is open.
func TestFileDesignObservations(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, pgtest.URL(t), rand.Text())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	count := func() int {
		t.Helper()
		st, err := s.State(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return len(st.Work)
	}
	source := "interactive QA of work 1 on revision abc1234"
	obs := []design.Observation{
		{Rule: 1, Screen: "Overview", Element: "Recent activity table"},
		{Rule: 1, Screen: "  overview ", Element: "Another quote of the same violation"},
		{Rule: 7, Screen: "Factory Delivery", Element: "Stage: verifying"},
		{Rule: 9, Screen: "Overview", Element: "an unknown rule"},
	}
	ids, err := s.FileDesignObservations(ctx, source, obs)
	if err != nil || len(ids) != 2 {
		t.Fatal("first filing", ids, err)
	}
	first, err := s.Preview(ctx, ids[0])
	if err != nil || first.Goal != "design-observation:overview:rule-1" || first.Title != "[UX] Overview: Presidential UX rule 1" ||
		!strings.Contains(first.Criteria, design.Rules[0]) || !strings.Contains(first.Criteria, source) || first.Priority != 2 || first.Stage != "ready" {
		t.Fatalf("filed item: %v %+v", err, first)
	}
	// A repeat run files no duplicate.
	again, err := s.FileDesignObservations(ctx, source, obs)
	if err != nil || len(again) != 0 || count() != 2 {
		t.Fatal("repeat filing", again, err, count())
	}
	// Once the fix is live, a recurring violation files a new item.
	if _, err = s.db.Exec(ctx, `UPDATE mw3_work SET body=jsonb_set(body,'{stage}','"live"') WHERE id=$1`, ids[0]); err != nil {
		t.Fatal(err)
	}
	reopened, err := s.FileDesignObservations(ctx, source, obs)
	if err != nil || len(reopened) != 1 {
		t.Fatal("recurring violation", reopened, err)
	}
	if w, err := s.Preview(ctx, reopened[0]); err != nil || w.Goal != "design-observation:overview:rule-1#2" {
		t.Fatalf("recurring goal: %v %+v", err, w)
	}
	if again, err = s.FileDesignObservations(ctx, source, obs); err != nil || len(again) != 0 {
		t.Fatal("repeat after recurrence", again, err)
	}
	// While the project's design audit item is open, its audit files the fixes.
	if _, err = s.Plan(ctx, DesignGoal, []Brief{{Title: "Adopt the Presidential UX principle", Criteria: "Audit the main screens", Priority: 0}}); err != nil {
		t.Fatal(err)
	}
	before := count()
	during, err := s.FileDesignObservations(ctx, source, []design.Observation{{Rule: 4, Screen: "Settings", Element: "Seven equal buttons"}})
	if err != nil || len(during) != 0 || count() != before {
		t.Fatal("filed while the design audit is open", during, err)
	}
	// Invalid observations file nothing and never fail.
	if none, err := s.FileDesignObservations(ctx, source, []design.Observation{{Rule: 0, Screen: "Settings", Element: "x"}}); err != nil || len(none) != 0 {
		t.Fatal("invalid observation", none, err)
	}
}
