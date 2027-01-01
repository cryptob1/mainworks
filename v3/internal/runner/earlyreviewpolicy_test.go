package runner

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mainworks.local/v3/internal/ledger"
	"mainworks.local/v3/internal/pgtest"
)

// The approved legacy isolated policy includes EarlyReview in its digest, so
// the opt-in needs the same explicit, operator-supplied approval of the
// proposed policy that extend-suites already accepts: MW_LEGACY_ISOLATED_POLICY
// pins the current bound digest and MW_LEGACY_ISOLATED_NEXT_POLICY the
// proposed one. Nothing else may change, the swap stays paused, atomic and
// recorded in the policy history, and the same extension with EarlyReview
// false restores the previous digest and its approval.
func TestLegacyIsolatedEarlyReviewExtension(t *testing.T) {
	ctx, db := t.Context(), pgtest.URL(t)
	p, _ := fixture(t)
	root := t.TempDir()
	p.Registry = filepath.Join(root, "accounts")
	p.ScenarioProducer = filepath.Join(root, "producer")
	p.BuilderAccounts, p.ReviewAccounts = []string{"b"}, []string{"r"}
	p.MigrationChecks = map[string]string{"old": "exit 1"}
	p.MigrationSandbox = &MigrationSandbox{TempMiB: 512}
	p.TestRunner = `if [ "$PWD" = /work ]; then echo historical; else exec /private/isolated-test full; fi`
	write := func(name string, project Project) string {
		t.Helper()
		path := filepath.Join(root, name)
		data, err := json.Marshal(project)
		if err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	bound := write("bound.json", p)
	q := p
	q.EarlyReview = true
	staged := write("staged.json", q)
	old, next := p.policyKey(), q.policyKey()
	s, err := ledger.Open(ctx, db, old)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err = s.Bind(ctx, p.Repo); err != nil {
		t.Fatal(err)
	}
	w, err := s.Create(ctx, "unfinished", "keeps its state across the swap", 0, 1)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("MW_LEGACY_TEST_PROGRESS_POLICY", "")

	// Missing or wrong pins are refused before anything swaps, including the
	// unchanged behaviour without any legacy approval at all.
	for _, pins := range [][2]string{{}, {old, ""}, {"", next}, {old, old}, {next, old}, {old, "inspect"}} {
		t.Setenv("MW_LEGACY_ISOLATED_POLICY", pins[0])
		t.Setenv("MW_LEGACY_ISOLATED_NEXT_POLICY", pins[1])
		if _, _, _, _, err := EarlyReviewExtension(bound, staged); err == nil ||
			(pins == [2]string{} && !strings.Contains(err.Error(), "branches on the working directory")) ||
			(pins == [2]string{old, "inspect"} && !strings.Contains(err.Error(), next)) {
			t.Fatalf("unexpected result for pins %v: %v", pins, err)
		}
	}
	// An approval must name the proposed file by its full digest: a proposal
	// that also changes the Test Runner is refused even when the operator
	// pins that changed file's digest, and a pin of any other digest never
	// decodes the proposal.
	changed := q
	changed.TestRunner += "\ntrue"
	changedPath := write("changed.json", changed)
	for _, pins := range [][2]string{{old, old}, {old, changed.policyKey()}} {
		t.Setenv("MW_LEGACY_ISOLATED_POLICY", pins[0])
		t.Setenv("MW_LEGACY_ISOLATED_NEXT_POLICY", pins[1])
		if _, _, _, _, err := EarlyReviewExtension(bound, changedPath); err == nil {
			t.Fatalf("accepted a Test Runner change with pins %v", pins)
		} else if pins[1] == changed.policyKey() && !strings.Contains(err.Error(), "changes more than EarlyReview") {
			t.Fatalf("unexpected refusal for the changed proposal: %v", err)
		}
	}
	// Ordinary loading still rejects the legacy proposal, and the legacy
	// Test Runner progress pin must stay on the current approved policy.
	t.Setenv("MW_LEGACY_ISOLATED_POLICY", old)
	t.Setenv("MW_LEGACY_ISOLATED_NEXT_POLICY", next)
	if _, _, err = Load(staged); err == nil {
		t.Fatal("ordinary Load accepted a legacy proposal")
	}
	t.Setenv("MW_LEGACY_TEST_PROGRESS_POLICY", next)
	if _, _, _, _, err = EarlyReviewExtension(bound, staged); err == nil {
		t.Fatal("accepted premature progress approval")
	}
	t.Setenv("MW_LEGACY_TEST_PROGRESS_POLICY", old)
	boundRepo, early, from, to, err := EarlyReviewExtension(bound, staged)
	if err != nil || !early || boundRepo != p.Repo || from != old || to != next {
		t.Fatal(boundRepo, early, from, to, err)
	}
	// An active assignment refuses the swap until it finishes.
	a, err := s.Claim(ctx, w.ID, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Pause(ctx, true); err != nil {
		t.Fatal(err)
	}
	if err = s.ExtendEarlyReview(ctx, boundRepo, from, to, "extend-early-review on"); err == nil || !strings.Contains(err.Error(), "no assignment is active") {
		t.Fatalf("swapped during an active assignment: %v", err)
	}
	if err = s.Finish(ctx, a, ledger.Result{Outcome: "retry", Detail: "interrupted"}); err != nil {
		t.Fatal(err)
	}
	if err = s.Pause(ctx, true); err != nil {
		t.Fatal(err)
	}
	if err = s.ExtendEarlyReview(ctx, boundRepo, from, to, "extend-early-review on"); err != nil {
		t.Fatal(err)
	}
	if n, err := s.PolicyHistory(ctx, old, next); err != nil || n != 1 {
		t.Fatalf("unexpected policy history after the opt-in: %d %v", n, err)
	}
	// The old runtime pin no longer opens the swapped binding.
	if _, reopened, err := OpenBound(ctx, staged, db); err == nil {
		reopened.Close()
		t.Fatal("opted-in policy ran under the old runtime pin")
	}
	t.Setenv("MW_LEGACY_ISOLATED_POLICY", next)
	t.Setenv("MW_LEGACY_ISOLATED_NEXT_POLICY", "")
	t.Setenv("MW_LEGACY_TEST_PROGRESS_POLICY", "")
	loaded, reopened, err := OpenBound(ctx, staged, db)
	if err != nil {
		t.Fatal(err)
	}
	state, err := reopened.State(ctx)
	if err != nil || !state.Paused || len(state.Work) != 1 || state.Work[0].ID != w.ID ||
		!loaded.EarlyReview || loaded.legacyIsolatedPolicy != next {
		t.Fatalf("lost pause, work or the early review switch: paused=%v n=%d id=%d/%d early=%v pin=%s err=%v",
			state.Paused, len(state.Work), state.Work[0].ID, w.ID, loaded.EarlyReview, loaded.legacyIsolatedPolicy, err)
	}
	if boundPolicy, err := reopened.BoundPolicy(ctx, p.Repo); err != nil || boundPolicy != next {
		t.Fatalf("unexpected bound policy after the opt-in: %q %v", boundPolicy, err)
	}
	// Roll back with EarlyReview false: the previous digest and its
	// approval are restored and recorded.
	offPath := write("off.json", p)
	t.Setenv("MW_LEGACY_ISOLATED_NEXT_POLICY", old)
	if repoOff, earlyOff, from, to, err := EarlyReviewExtension(staged, offPath); err != nil || earlyOff || repoOff != p.Repo || from != next || to != old {
		t.Fatal(repoOff, earlyOff, from, to, err)
	}
	if err = reopened.ExtendEarlyReview(ctx, boundRepo, next, old, "extend-early-review off"); err != nil {
		t.Fatal(err)
	}
	reopened.Close()
	if n, err := s.PolicyHistory(ctx, next, old); err != nil || n != 1 {
		t.Fatalf("unexpected policy history after the roll back: %d %v", n, err)
	}
	t.Setenv("MW_LEGACY_ISOLATED_POLICY", old)
	t.Setenv("MW_LEGACY_ISOLATED_NEXT_POLICY", "")
	restored, restoredDB, err := OpenBound(ctx, bound, db)
	if err != nil {
		t.Fatal(err)
	}
	defer restoredDB.Close()
	if restored.EarlyReview || restored.legacyIsolatedPolicy != old || restored.checkSandboxRunner() != nil {
		t.Fatalf("roll back did not restore the approved policy: %+v", restored)
	}
	if boundPolicy, err := restoredDB.BoundPolicy(ctx, p.Repo); err != nil || boundPolicy != old {
		t.Fatalf("unexpected bound policy after the roll back: %q %v", boundPolicy, err)
	}
	if n, err := restoredDB.PolicyHistory(ctx, old, next); err != nil || n != 1 {
		t.Fatalf("opt-in history lost: %d %v", n, err)
	}
	t.Log("PostgreSQL verified the legacy early review swap: pin refusals, changed Test Runner refusal, active assignment refusal, opt-in and roll back with policy history.")
}
