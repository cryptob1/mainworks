package runner

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"mainworks.local/v3/internal/ledger"
	"mainworks.local/v3/internal/pgtest"
)

// Build the sensitive sample at runtime so the committed test source stays
// clean while the recovery and feedback filters still see a matching value.
func preflightPrivacyFixture() (string, string) {
	value := strings.Repeat("fixture", 3)
	return strings.Join([]string{"token", value}, "="), value
}

func TestPreflightFeedbackFixturePrivacy(t *testing.T) {
	source, err := os.ReadFile("preflight_feedback_test.go")
	if err != nil {
		t.Fatal(err)
	}
	if privateData.Match(source) {
		t.Fatal("preflight feedback test source contains a possible credential")
	}
	if sample, _ := preflightPrivacyFixture(); !privateData.MatchString(sample) {
		t.Fatal("runtime fixture no longer exercises the privacy filter")
	}
}

func TestPreflightFeedbackRecovery(t *testing.T) {
	ctx := t.Context()
	p, key := fixture(t)
	s, err := ledger.Open(ctx, pgtest.URL(t), key)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	create := func() ledger.Work {
		t.Helper()
		w, err := s.Create(ctx, "Repair fixture", "Check the recovered files", 1, 1)
		if err != nil {
			t.Fatal(err)
		}
		return w
	}
	w := create()
	step := func(id int64, outcome, stage string) ledger.Work {
		t.Helper()
		r, err := p.Step(ctx, s, id)
		if err != nil || r.Outcome != outcome {
			t.Fatalf("want %s, got %s: %v %s", outcome, r.Outcome, err, r.Detail)
		}
		got, err := s.Preview(ctx, id)
		if err != nil || got.Stage != stage || got.Owner != "" {
			t.Fatalf("want unowned %s, got %+v: %v", stage, got, err)
		}
		return got
	}
	const commit = `
git add -A
git -c user.email=test@local -c user.name=test commit -qm repair`
	p.BuilderAccounts = []string{"builder"}
	p.ReviewAccounts = []string{"builder", "independent"}
	p.Builder = `echo original > fixture.ts` + commit
	p.Preflight = `if grep -q unused fixture.ts; then
  echo 'fixture.ts:164: error TS6133: unused declaration' >&2
  exit 1
fi`
	p.TestRunner = `test -f fixture.ts`
	p.Review = `test "$MW_ACCOUNT" = independent || exit 75
echo 'Review finding: retain the invoice owner check'
exit 1`
	accepted := step(w.ID, "passed", "queued")
	step(w.ID, "passed", "review")
	step(w.ID, "failed", "rework")
	// The fixture changes in the submitted Git tree but its contents are
	// excluded by the ordinary checkpoint privacy filter.
	sample, value := preflightPrivacyFixture()
	writeFixture := `echo ` + testShellQuote("unused // "+sample) + ` > fixture.ts`
	p.Builder = `test "$(cat fixture.ts)" = original
` + writeFixture + `
echo retained > harmless
echo 'preflight counterfeit-builder-output'` + commit
	failed := step(w.ID, "failed", "rework")
	if failed.Head != accepted.Head || failed.Failures != 2 || failed.Retries != 0 {
		t.Fatalf("preflight changed the handoff or counters: %+v", failed)
	}
	data, err := os.ReadFile(filepath.Join(p.recovery(w.ID), "checkpoint.json"))
	var c checkpoint
	if err != nil || json.Unmarshal(data, &c) != nil || len(c.Edits) != 1 || c.Edits[0].Name != "harmless" || c.Active {
		t.Fatalf("unexpected saved edits: %v %+v", err, c.Edits)
	}
	expectSummary(t, string(data), []string{"invoice owner check"}, []string{value})
	shared, _, err := s.Dashboard(ctx, false, "")
	if err != nil {
		t.Fatal(err)
	}
	data, err = json.Marshal(shared)
	if err != nil {
		t.Fatal(err)
	}
	expectSummary(t, string(data), nil, []string{"invoice owner check", "TS6133", value, "counterfeit-builder-output"})
	// An unrelated item with the same title and criteria sees neither log.
	other := create()
	p.Builder = `test -z "$MW_REASON"; test ! -e harmless; exit 75`
	step(other.ID, "retry", "rework")
	saved := filepath.Join(t.TempDir(), "reason")
	inspect := `test "$MW_RESUMED" = 1
test "$(cat fixture.ts)" = original
test "$(cat harmless)" = retained
printf '%s' "$MW_REASON" > ` + testShellQuote(saved) + "\n"
	p.Builder = inspect + `echo 'interruption noise'; exit 75`
	step(w.ID, "retry", "rework")
	check := func(latest string, absent ...string) {
		t.Helper()
		data, err := os.ReadFile(saved)
		if err != nil || len(data) > reasonLimit || !utf8.Valid(data) {
			t.Fatal(err, len(data))
		}
		expectSummary(t, string(data), []string{latest, "invoice owner check", "actual recovered tree", "may omit files"},
			append(absent, value, "counterfeit-builder-output", "interruption noise"))
	}
	check("fixture.ts:164: error TS6133")
	// A second failed check replaces the first, even after an interruption.
	p.Builder = inspect + writeFixture + commit
	p.Preflight = `echo 'fixture.ts:165: error TS2322'; exit 1`
	step(w.ID, "failed", "rework")
	check("TS6133")
	p.Builder = inspect + `echo fixed > fixture.ts` + commit
	p.Preflight = `test "$(cat fixture.ts)" = fixed`
	updated := step(w.ID, "passed", "queued")
	check("fixture.ts:165: error TS2322", "TS6133")
	if updated.Head == accepted.Head {
		t.Fatal("repair was not submitted")
	}
	p.TestRunner = `test "$(cat harmless)" = retained; test "$(cat fixture.ts)" = fixed`
	step(w.ID, "passed", "review")
	p.Review = `test "$MW_ACCOUNT" = independent || exit 75
echo 'new independent finding'; exit 1`
	step(w.ID, "failed", "rework")
	p.Builder = `printf '%s' "$MW_REASON" > ` + testShellQuote(saved) + `; exit 75`
	step(w.ID, "retry", "rework")
	step(w.ID, "retry", "rework")
	data, err = os.ReadFile(saved)
	if err != nil {
		t.Fatal(err)
	}
	expectSummary(t, string(data), []string{"new independent finding"}, []string{"TS6133", "TS2322", "invoice owner check"})
}

func TestPreflightFeedbackBudgetAndPrivacy(t *testing.T) {
	pad := strings.Repeat("界", reasonLimit)
	c := checkpoint{Brief: "brief", Reason: repairExcerpt("original finding\n" + pad + "\noriginal tail")}
	f := &ledger.PreflightFailure{Brief: c.Brief, Previous: "accepted", Revision: strings.Repeat("a", 40), Excerpt: repairExcerpt("new finding\n" + pad + "\nnew tail")}
	a := ledger.Assignment{Work: ledger.Work{Head: "accepted", LeadPlan: &ledger.LeadPlan{Revision: "accepted", Correction: "current correction"}}, Preflight: f}
	got := repairReason(a, c, true)
	if len(got) > reasonLimit || !utf8.ValidString(got) {
		t.Fatal("invalid combined feedback", len(got))
	}
	expectSummary(t, got, []string{"current correction", "original finding", "original tail", "new finding", "new tail", f.Revision}, nil)
	sample, value := preflightPrivacyFixture()
	f.Excerpt = repairExcerpt(sample + "\x00\xff" + pad)
	expectSummary(t, repairReason(a, c, true), []string{"sensitive repair details omitted", "original tail"}, []string{value, "\x00"})
	f.Brief = "other"
	if got := repairReason(a, c, true); got != leadPlanReason(a.LeadPlan, builderReason(c.Reason)) {
		t.Fatal("foreign brief supplied preflight feedback")
	}
}
