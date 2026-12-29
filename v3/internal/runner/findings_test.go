package runner

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mainworks.local/v3/internal/ledger"
	"mainworks.local/v3/internal/pgtest"
)

// A late ten-point report reaches the next Builder and Code Reviewer requests
// with receipts across two revisions, rework, an unavailable runtime, a failed
// reviewer request and a restart. Offering the file never counts as delivered:
// a request that ignores it, exits 75, fails or acknowledges a forged receipt
// leaves the finding offered and pending, and only the request's own
// acknowledgement of the exact receipt confirms the findings it names. A
// running single-shot review never sees a finding added while it runs, its
// verdict stands and the finding stays pending for independent disposition.
// Another project's findings never travel.
func TestLateFindingsReachNextRequests(t *testing.T) {
	url := pgtest.URL(t)
	ctx := t.Context()
	p, key := fixture(t)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	open := func(project string) *ledger.Store {
		t.Helper()
		s, err := ledger.Open(ctx, url, project)
		must(err)
		return s
	}
	s := open(key)
	defer func() { s.Close() }()
	other := open(key + "-other")
	defer other.Close()
	const criteria = "Only the owner downloads an invoice"
	w, err := s.Create(ctx, "invoice", criteria, 0, 1)
	must(err)
	base, err := p.Base(ctx)
	must(err)
	var points []string
	for i := 1; i <= 10; i++ {
		points = append(points, fmt.Sprintf("%d. External report point %d", i, i))
	}
	report, err := s.AddFinding(ctx, w.ID, base, "operator", strings.Join(points, "\n"))
	must(err)
	if again, err := s.AddFinding(ctx, w.ID, base, "operator", strings.Join(points, "\n")); err != nil || again.ID != report.ID {
		t.Fatal("duplicated report", err)
	}
	if _, err = other.AddFinding(ctx, w.ID, base, "operator", "leak"); err == nil {
		t.Fatal("another project added findings to this work item")
	}
	ow, err := other.Create(ctx, "other", "private", 0, 1)
	must(err)
	_, err = other.AddFinding(ctx, ow.ID, base, "lead", "SECRET-OTHER-PROJECT")
	must(err)

	dir := t.TempDir()
	log := filepath.Join(dir, "delivered")
	capture := fmt.Sprintf(`if [ -n "${MW_LATE_FINDINGS-}" ]; then { echo "== request"; cat "$MW_LATE_FINDINGS"; } >> '%s'; fi
`, log)
	// ack confirms every delivered finding with a disposition.
	ack := `if [ -n "${MW_LATE_FINDINGS-}" ]; then
  ids=$(sed -n 's/^--- finding \([0-9]*\) .*/\1/p' "$MW_LATE_FINDINGS")
  json=""
  for i in $ids; do json="$json${json:+,}\"$i\":\"checked independently\""; done
  printf '{"receipt":"%s","dispositions":{%s}}' "$MW_LATE_FINDINGS_RECEIPT" "$json" > "$MW_LATE_FINDINGS_ACK"
fi
`
	// ackFirst names only the oldest finding as delivered: dispositions for
	// the others never count and they stay pending.
	ackFirst := `if [ -n "${MW_LATE_FINDINGS-}" ]; then
  ids=$(sed -n 's/^--- finding \([0-9]*\) .*/\1/p' "$MW_LATE_FINDINGS")
  first=$(echo "$ids" | head -n 1)
  json=""
  for i in $ids; do json="$json${json:+,}\"$i\":\"checked independently\""; done
  printf '{"receipt":"%s","delivered":[%s],"dispositions":{%s}}' "$MW_LATE_FINDINGS_RECEIPT" "$first" "$json" > "$MW_LATE_FINDINGS_ACK"
fi
`
	// ackBad acknowledges with a forged receipt: it must confirm nothing.
	ackBad := `printf '{"receipt":"forged","dispositions":{}}' > "$MW_LATE_FINDINGS_ACK"
`

	last := func() string {
		t.Helper()
		data, err := os.ReadFile(log)
		must(err)
		if strings.Contains(string(data), "SECRET-OTHER-PROJECT") {
			t.Fatal("another project's findings were delivered")
		}
		parts := strings.Split(string(data), "== request\n")
		return parts[len(parts)-1]
	}
	status := func(f ledger.Finding) ledger.FindingStatus {
		t.Helper()
		list, err := s.Findings(ctx, w.ID)
		must(err)
		for _, st := range list {
			if st.ID == f.ID {
				return st
			}
		}
		t.Fatalf("finding %d missing", f.ID)
		return ledger.FindingStatus{}
	}
	noted := func(st ledger.FindingStatus, want string) bool {
		for _, note := range st.Notes {
			if strings.Contains(note, want) {
				return true
			}
		}
		return false
	}
	header := func(f ledger.Finding) string { return fmt.Sprintf("--- finding %d \u00b7", f.ID) }
	reviewSteps := 0
	step := func(q Project, outcome, stage string) ledger.Work {
		t.Helper()
		if before, err := s.Preview(ctx, w.ID); err == nil && before.Stage == "review" {
			reviewSteps++
		}
		r, err := q.Step(ctx, s, w.ID)
		got, readErr := s.Preview(ctx, w.ID)
		if err != nil || readErr != nil || r.Outcome != outcome || got.Stage != stage {
			t.Fatalf("%v %v %s %s\n%s", err, readErr, r.Outcome, got.Stage, r.Detail)
		}
		return got
	}

	// An unavailable Builder runtime that never reads the file was only
	// offered the findings, never sent them. The resumed Builder that
	// follows still receives them.
	q := p
	q.Builder = "exit 75"
	step(q, "retry", "rework")
	if st := status(report); st.Builder.State != "offered" {
		t.Fatalf("an unavailable Builder confirmed delivery: %+v", st.Builder)
	}

	// The next Builder resumes the empty checkpoint, so it rebuilds from
	// scratch, and receives every point of the report. It reads the file but
	// never confirms the receipt, so the delivery stays offered and pending.
	q = p
	q.Builder = capture + "MW_RESUMED=\n" + p.Builder
	step(q, "passed", "queued")
	text := last()
	for _, point := range points {
		if !strings.Contains(text, "    "+point+"\n") {
			t.Fatalf("missing %q", point)
		}
	}
	if st := status(report); st.Builder.State != "offered" || st.Builder.Receipt == "" || st.Reviewer.State != "queued" {
		t.Fatalf("%+v", st)
	}
	if _, err = s.VerifyFindingsReceipt(ctx, w.ID, status(report).Builder.Receipt); err == nil {
		t.Fatal("an unconfirmed delivery verified as delivered")
	}
	if strings.Contains(text, "current revision unknown") {
		t.Fatal("bundle does not name the checked-out revision", text)
	}
	first := step(p, "passed", "review")

	// A finding arrives while a single-shot review runs.
	started, release := filepath.Join(dir, "started"), filepath.Join(dir, "release")
	blocked := p
	blocked.Review = capture + ack + fmt.Sprintf("touch '%s'\nwhile [ ! -e '%s' ]; do sleep 0.05; done\n", started, release) + p.Review
	reviewSteps++
	done := make(chan error, 1)
	go func() {
		r, err := blocked.Step(ctx, s, w.ID)
		if err == nil && r.Outcome != "passed" {
			err = fmt.Errorf("review %s: %s", r.Outcome, r.Detail)
		}
		done <- err
	}()
	for deadline := time.Now().Add(time.Minute); ; time.Sleep(20 * time.Millisecond) {
		if _, err := os.Stat(started); err == nil {
			break
		}
		select {
		case err := <-done:
			t.Fatal("review ended before the late finding", err)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatal("review never started")
		}
	}
	late, err := s.AddFinding(ctx, w.ID, first.Candidate, "lead", "11. Late point: the download link works for another customer")
	must(err)
	// Nothing is confirmed while the request runs: delivery is recorded only
	// after the request ends, from its own acknowledgement.
	if st := status(report); st.Reviewer.State != "queued" || !noted(st, "Nothing is confirmed until it ends") {
		t.Fatalf("running review not reported honestly: %+v", st)
	}
	if st := status(late); st.Reviewer.State != "queued" || !noted(st, "Nothing is confirmed until it ends") {
		t.Fatalf("late finding not pending: %+v", st)
	}
	must(os.WriteFile(release, nil, 0600))
	must(<-done)

	// The independent verdict stands and does not cover the late finding.
	reviewed := status(report)
	if reviewed.Reviewer.State != "acknowledged" || reviewed.Reviewer.Disposition != "checked independently" {
		t.Fatalf("%+v", reviewed.Reviewer)
	}
	if r, err := s.VerifyFindingsReceipt(ctx, w.ID, reviewed.Reviewer.Receipt); err != nil || r.Role != "Code Reviewer" || r.Epoch != reviewed.Reviewer.Epoch || r.Revision != first.Candidate {
		t.Fatal("receipt", r, err)
	}
	if _, err = other.VerifyFindingsReceipt(ctx, w.ID, reviewed.Reviewer.Receipt); err == nil {
		t.Fatal("another project verified this receipt")
	}
	if _, err = other.Findings(ctx, w.ID); err == nil {
		t.Fatal("another project listed these findings")
	}
	if st := status(late); st.Reviewer.State != "queued" || !noted(st, "before treating it as reviewed") {
		t.Fatalf("late finding treated as reviewed: %+v", st)
	}

	// Validation fails, the Coordinator restarts and rework receives both
	// findings. The Builder names only the oldest as delivered, so only that
	// one is confirmed; the other stays offered and pending.
	q = p
	q.Validate = "echo 'access check failed'; exit 1"
	step(q, "failed", "rework")
	s.Close()
	s = open(key)
	if st := status(late); st.Builder.State != "queued" || st.Reviewer.State != "queued" {
		t.Fatalf("restart lost the queue: %+v", st)
	}
	q = p
	q.Builder = capture + ackFirst + p.Builder
	step(q, "passed", "queued")
	text = last()
	for _, want := range []string{header(report), header(late), "observed on revision " + base, "observed on revision " + first.Candidate} {
		if !strings.Contains(text, want) {
			t.Fatalf("rework missing %q", want)
		}
	}
	if st := status(report); st.Builder.State != "acknowledged" || st.Builder.Revision == "" {
		t.Fatalf("%+v", st.Builder)
	}
	if st := status(late); st.Builder.State != "offered" || st.Builder.Disposition != "" {
		t.Fatalf("an undelivered finding was confirmed: %+v", st.Builder)
	}
	if strings.Contains(text, "current revision unknown") {
		t.Fatal("rework delivery lost the request revision", text)
	}
	step(p, "passed", "review")

	// An unavailable reviewer runtime was offered the finding but never
	// confirmed it: offered, not sent, no verifiable receipt, and the finding
	// still travels.
	q = p
	q.Review = capture + "exit 75"
	step(q, "retry", "review")
	if st := status(late); st.Reviewer.State != "offered" || !noted(st, "did not confirm receiving it") {
		t.Fatalf("%+v", st.Reviewer)
	}
	if _, err = s.VerifyFindingsReceipt(ctx, w.ID, status(late).Reviewer.Receipt); err == nil {
		t.Fatal("an unavailable runtime verified as delivered")
	}
	// A reviewer request that fails outright (exit 1) likewise never confirms.
	q = p
	q.Review = capture + "exit 1"
	step(q, "failed", "rework")
	if st := status(late); st.Reviewer.State != "offered" {
		t.Fatalf("a failed request confirmed delivery: %+v", st.Reviewer)
	}
	// Rework and review again on a fresh candidate; the finding stays offered.
	step(p, "passed", "queued")
	third := step(p, "passed", "review")
	if st := status(late); st.Reviewer.State != "offered" {
		t.Fatalf("rework lost the offered state: %+v", st.Reviewer)
	}
	// A request that never touches the file at all cannot mark it delivered.
	q = p
	q.Review = "exit 75"
	step(q, "retry", "review")
	if st := status(late); st.Reviewer.State != "offered" {
		t.Fatalf("an ignored file confirmed delivery: %+v", st.Reviewer)
	}
	// A forged acknowledgement confirms nothing, even from a request that
	// ended with a verdict.
	q = p
	q.Review = ackBad + "exit 1"
	step(q, "failed", "rework")
	if st := status(late); st.Reviewer.State != "offered" {
		t.Fatalf("a forged acknowledgement confirmed delivery: %+v", st.Reviewer)
	}
	step(p, "passed", "queued")
	third = step(p, "passed", "review")
	// A request that acknowledges and then ends without a verdict is a failed
	// launch: its acknowledgement never confirms delivery.
	q = p
	q.Review = capture + ack + "exit 75"
	step(q, "retry", "review")
	if st := status(late); st.Reviewer.State != "offered" {
		t.Fatalf("a failed launch confirmed delivery: %+v", st.Reviewer)
	}
	q = p
	q.Review = capture + ack + p.Review
	step(q, "passed", "validation")
	text = last()
	if strings.Contains(text, header(report)) || !strings.Contains(text, header(late)) || !strings.Contains(text, "current revision "+third.Candidate) {
		t.Fatal("final review delivery", text)
	}
	if st := status(late); st.Reviewer.State != "acknowledged" || st.Reviewer.Revision != third.Candidate {
		t.Fatalf("%+v", st.Reviewer)
	}
	if st := status(late); noted(st, "before treating it as reviewed") {
		t.Fatalf("a confirmed finding still asks for disposition: %+v", st)
	}
	got, err := s.Preview(ctx, w.ID)
	must(err)
	st, err := s.State(ctx)
	must(err)
	reviews := 0
	for _, e := range st.Events {
		if e.WorkID == w.ID && e.Actor == "Code Reviewer" && (e.Action == "assigned" || e.Action == "recovered") {
			reviews++
		}
	}
	// One review per step: nothing restarted or duplicated a reviewer.
	if got.Criteria != criteria || reviews == 0 || reviews != reviewSteps {
		t.Fatal("criteria changed or a reviewer was duplicated", got.Criteria, reviews, reviewSteps)
	}
}
