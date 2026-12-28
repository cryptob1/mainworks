package ledger

import (
	"strings"
	"testing"
	"time"

	"mainworks.local/v3/internal/diagnose"
)

// Classification reads only the validated structured launch code. Launch
// sentences in ordinary output, unknown codes and stray notes change nothing,
// while a valid code reaches the shared dashboard as the fixed summary. A
// retry that reaches the limit parks the item and keeps no alternate note.
func TestLaunchCodeOnlyFromStructuredField(t *testing.T) {
	s, ids, must := laneStore(t, 1, 1)
	ctx, id := t.Context(), ids[0]
	a, err := s.ClaimAutomatic(ctx, id, time.Minute)
	must(err)
	must(s.Finish(ctx, a, Result{Outcome: "passed", Base: "m1", Candidate: sha(t, "launch")}))
	sentence := diagnose.LaunchSentences[diagnose.LaunchAvailability]
	// retry presets the retry count, claims the review and finishes it with r.
	retry := func(retries int, r Result) (Work, string) {
		t.Helper()
		_, err := s.db.Exec(ctx, `UPDATE mw3_work SET body=jsonb_set(body-'retry_at','{retries}',to_jsonb($2::int)) WHERE id=$1`, id, retries)
		must(err)
		a, err := s.Claim(ctx, id, time.Minute)
		must(err)
		if a.Stage != "review" {
			t.Fatal("expected review", a.Stage)
		}
		must(s.Finish(ctx, a, r))
		w, err := s.Preview(ctx, id)
		must(err)
		dash, _, err := s.Dashboard(ctx, false, "")
		must(err)
		summary := ""
		for _, e := range dash.Events {
			if e.WorkID == id && e.Action == "retry" {
				summary = e.Summary
			}
		}
		return w, summary
	}
	for _, r := range []Result{
		{Outcome: "retry", Detail: sentence + "\n" + AlternateNote, LaunchNote: AlternateNote},
		{Outcome: "retry", Launch: "HTTP 429", LaunchNote: AlternateNote},
	} {
		if w, summary := retry(0, r); w.LaunchNote != "" || w.Stage != "review" || strings.HasPrefix(summary, "Launch failed") {
			t.Fatalf("unvalidated launch evidence classified: %q %q", w.LaunchNote, summary)
		}
	}
	w, summary := retry(0, Result{Outcome: "retry", Launch: diagnose.LaunchAvailability, LaunchNote: AlternateNote, Detail: "Account private\n" + sentence})
	if w.LaunchNote != AlternateNote || !strings.HasPrefix(summary, sentence) || !strings.Contains(summary, "Code review") || strings.Contains(summary, "private") {
		t.Fatalf("validated launch code lost: %q %q", w.LaunchNote, summary)
	}
	w, _ = retry(2, Result{Outcome: "retry", Launch: diagnose.LaunchAvailability, LaunchNote: AlternateNote})
	if !w.Parked() || w.LaunchNote != "" || w.Stage != "review" {
		t.Fatalf("a parked retry kept an alternate note: %+v", w)
	}
}
