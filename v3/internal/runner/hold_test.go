package runner

// Coordinator smoke test for automatic Lead investigation of blocked QA. It
// runs real Coordinator passes against a disposable PostgreSQL database and
// Git repository with a deterministic Lead adapter. Run it with:
//   MW_REQUIRE_DATABASE_TESTS=1 go test ./internal/runner -run TestLeadQAHold -v

import (
	"bufio"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"mainworks.local/v3/internal/ledger"
	"mainworks.local/v3/internal/pgtest"

	"github.com/jackc/pgx/v5"
)

// The adapter appends every prompt to a file and answers with the first line
// of a scripted queue, so the number of prompts is the assertion.
const leadQAAdapter = `#!/bin/sh -e
d="$(dirname "$0")"
cat >> "$d/prompts"
echo >> "$d/prompts"
answer="$(head -n1 "$d/answers")"
sed -i '1d' "$d/answers"
printf '%s' "$answer"
`

type leadPrompt struct {
	ID        int64  `json:"id"`
	Epoch     int64  `json:"epoch"`
	Revision  string `json:"revision"`
	Attention string `json:"attention"`
	Summary   string `json:"summary"`
	Next      string `json:"next"`
	Repair    *struct {
		ID    int64  `json:"id"`
		Stage string `json:"stage"`
	} `json:"repair,omitempty"`
	Evidence struct {
		Archive string   `json:"archive"`
		Files   []string `json:"files"`
	} `json:"evidence"`
	Attempts struct {
		Prior []ledger.HoldVerdict `json:"prior"`
	} `json:"attempts"`
}

// holdItem runs a new item until interactive QA holds it.
func holdItem(t *testing.T, p Project, s *ledger.Store, title string) ledger.Work {
	t.Helper()
	ctx := t.Context()
	w, err := s.Create(ctx, title, "The download button saves the invoice", 1, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, outcome := range []string{"passed", "passed", "passed", "attention"} {
		r, err := p.Step(ctx, s, w.ID)
		if err != nil || r.Outcome != outcome {
			t.Fatalf("%s: %+v %v", outcome, r, err)
		}
	}
	held, err := s.Preview(ctx, w.ID)
	if err != nil || !held.Held() || !strings.Contains(held.Attention, "mw qa-retry") {
		t.Fatal("blocked QA did not hold the item", held, err)
	}
	return held
}

// holdProject is a project whose interactive QA can block, with fixed commands.
func holdProject(t *testing.T) (Project, string, string) {
	t.Helper()
	p, key := fixture(t)
	dir := interactiveWrapper(t, &p)
	p.InteractivePaths = []string{"web/"}
	p.Builder = `mkdir -p web
printf '%s' "$MW_TITLE" > web/app.js
git add web/app.js
git -c user.email=builder@localhost -c user.name=Builder commit -qm "$MW_TITLE"`
	p.TestRunner, p.Review, p.Validate = "true", "true", "true"
	return p, key, dir
}

func TestLeadQAHoldCoordination(t *testing.T) {
	url := pgtest.URL(t)
	p, key, dir := holdProject(t)
	ctx := t.Context()
	validated := filepath.Join(dir, "validated")
	active := filepath.Join(dir, "active")
	p.Validate = "touch " + validated
	p.Deploy = `echo "$MW_REVISION" > ` + active + ` && cp ` + active + ` "$MW_OBSERVED_REVISION"`
	p.Live = `cp ` + active + ` "$MW_OBSERVED_REVISION"`
	adapter := filepath.Join(dir, "lead-qa")
	if err := os.WriteFile(adapter, []byte(leadQAAdapter), 0700); err != nil {
		t.Fatal(err)
	}
	p.LeadQA = adapter
	answers := func(lines ...string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, "answers"), []byte(strings.Join(lines, "\n")+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	prompts := func() []leadPrompt {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(dir, "prompts"))
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			t.Fatal(err)
		}
		var got []leadPrompt
		scan := bufio.NewScanner(strings.NewReader(string(data)))
		scan.Buffer(make([]byte, 1<<20), 1<<20)
		for scan.Scan() {
			var q leadPrompt
			if err := json.Unmarshal(scan.Bytes(), &q); err != nil {
				t.Fatal(err, scan.Text())
			}
			got = append(got, q)
		}
		return got
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	supervise := func(loops ...*ledger.Store) {
		t.Helper()
		done := make(chan error, len(loops))
		for _, s := range loops {
			go func() { done <- p.Supervise(ctx, s) }()
		}
		for range loops {
			must(<-done)
		}
	}
	s, err := ledger.Open(ctx, url, key)
	must(err)
	defer s.Close()

	// A blocked interactive QA run holds the item and says the Lead investigates.
	setAnswer(t, dir, `{"revision":"REV","verdict":"blocked","reason":"Sign-in page unavailable"}`)
	held := holdItem(t, p, s, "Invoice download button")
	if !strings.Contains(held.Attention, "asks the Lead") {
		t.Fatal("the hold does not mention automatic investigation", held.Attention)
	}

	// The first pass asks the Lead at once, without parked limits, and records the diagnosis.
	answers(`{"action":"wait","diagnosis":"Preview server is not installed"}`)
	supervise(s)
	got := prompts()
	if len(got) != 1 {
		t.Fatalf("prompted %d times", len(got))
	}
	q := got[0]
	if q.ID != held.ID || q.Epoch != held.Epoch || q.Revision != held.Candidate || q.Summary == "" || q.Attention == "" || !strings.Contains(q.Next, "repair") {
		t.Fatalf("incomplete prompt: %+v", q)
	}
	if len(q.Attempts.Prior) != 1 || q.Attempts.Prior[0].Verdict != "blocked" {
		t.Fatalf("prior attempts missing: %+v", q.Attempts)
	}
	if q.Evidence.Archive == "" || !slices.Contains(q.Evidence.Files, "interactive-1.png") {
		t.Fatalf("prompt lost the evidence references: %+v", q.Evidence)
	}
	waited, err := s.Preview(ctx, held.ID)
	must(err)
	if waited.Attention == "" || waited.Stage != "validation" || waited.Epoch != held.Epoch {
		t.Fatal("waiting changed the hold", waited)
	}
	if note := s.NoteHold(ctx, waited); !strings.Contains(note, "Preview server is not installed") || !strings.Contains(note, "mw qa-retry") {
		t.Fatal("mw attention lacks the decision and next action", note)
	}

	// Concurrent loops and a restarted Coordinator ask about one hold once.
	restarted, err := ledger.Open(ctx, url, key)
	must(err)
	defer restarted.Close()
	supervise(s, restarted, restarted)
	if n := len(prompts()); n != 1 {
		t.Fatalf("a decided hold was asked about again: %d prompts", n)
	}

	// A person resolves the hold. The rerun blocks again: a new hold, asked at once.
	must(s.ResolveAttention(ctx, held.ID, held.Epoch, "Restarted the preview server"))
	r, err := p.Step(ctx, s, held.ID)
	if err != nil || r.Outcome != "attention" {
		t.Fatalf("validation did not block again: %+v %v", r, err)
	}
	held, err = s.Preview(ctx, held.ID)
	must(err)
	answers(`{"action":"repair","diagnosis":"The wrapper needs a preview fixture that is missing on this host","repair_title":"Install the preview fixture","repair_criteria":"The preview fixture serves any candidate"}`)
	supervise(s, restarted)
	if n := len(prompts()); n != 2 {
		t.Fatalf("the new hold prompted %d times", n)
	}
	held, err = restarted.Preview(ctx, held.ID)
	must(err)
	if held.HoldRepair == 0 || held.Attention == "" || held.Stage != "validation" {
		t.Fatal("repair not commissioned", held)
	}
	repairID := held.HoldRepair
	supervise(restarted, s)
	if n := len(prompts()); n != 2 {
		t.Fatalf("a hold waiting for its repair was asked again: %d prompts", n)
	}
	st, err := restarted.State(ctx)
	must(err)
	repairs := 0
	for _, item := range st.Work {
		if item.Title == "Install the preview fixture" {
			repairs++
		}
	}
	if repairs != 1 {
		t.Fatalf("%d repairs commissioned", repairs)
	}

	// A decision about a moved candidate is stale: no repair, hold intact.
	if _, err = restarted.ClaimHold(ctx, held.ID); !errors.Is(err, ledger.ErrStale) {
		t.Fatal("a decided hold was claimed again", err)
	}
	moved := held
	moved.Candidate = strings.Repeat("0", 40)
	if err = restarted.LeadHold(ctx, moved, ledger.HoldDecision{Action: "repair", Diagnosis: "stale", RepairTitle: "x", RepairCriteria: "y"}); !errors.Is(err, ledger.ErrStale) {
		t.Fatal("stale candidate decision accepted", err)
	}
	if err = restarted.RecheckHold(ctx, held, "too early"); err == nil || errors.Is(err, ledger.ErrStale) {
		t.Fatal("rechecked before the repair verified live", err)
	}

	// Remediation: the repair passes every independent gate to live.
	setAnswer(t, dir, `{"revision":"REV","verdict":"pass","reason":"Preview serves the candidate"}`)
	for range 8 {
		r, err := p.Step(ctx, restarted, repairID)
		if err != nil || r.Outcome != "passed" {
			t.Fatalf("repair step: %+v %v", r, err)
		}
		if fixed, err := restarted.Preview(ctx, repairID); err == nil && fixed.Stage == "live" {
			break
		}
	}
	fixed, err := restarted.Preview(ctx, repairID)
	must(err)
	if fixed.Stage != "live" {
		t.Fatalf("repair did not verify live: %+v", fixed)
	}

	// Only now does the Coordinator recheck the held item, without a person.
	supervise(restarted)
	rechecked, err := s.Preview(ctx, held.ID)
	must(err)
	if rechecked.Attention != "" || rechecked.Stage != "validation" || rechecked.Candidate != held.Candidate || rechecked.Epoch != held.Epoch+1 {
		t.Fatal("hold not rechecked after verified remediation", rechecked)
	}
	if n := len(prompts()); n != 2 {
		t.Fatalf("the recheck asked the Lead again: %d prompts", n)
	}

	// The recheck approves nothing: every held check reruns on a fresh
	// candidate. Main moved with the repair, so the stale candidate first
	// requeues for verification before interactive QA can block again.
	must(os.Remove(validated))
	setAnswer(t, dir, `{"revision":"REV","verdict":"blocked","reason":"Preview fixture broken again"}`)
	r, err = p.Step(ctx, s, held.ID)
	if err != nil || r.Outcome != "base-moved" {
		t.Fatalf("recheck did not requeue the stale candidate: %+v %v", r, err)
	}
	for range 12 {
		w, err := s.Preview(ctx, held.ID)
		must(err)
		if w.Held() {
			break
		}
		// A requeued stale candidate can conflict with the repair and return
		// to rework before it reaches interactive QA again.
		r, err = p.Step(ctx, s, held.ID)
		if err != nil {
			t.Fatalf("rerun did not hold again: %+v %v", r, err)
		}
	}
	if _, err = os.Stat(validated); err != nil {
		t.Fatal("the recheck skipped the held checks", err)
	}
	reheld, err := s.Preview(ctx, held.ID)
	must(err)
	if reheld.Stage != "validation" || reheld.Attention == "" || reheld.Candidate == "" {
		t.Fatal("rerun state wrong", reheld)
	}
	// Approval needs a fresh passing interactive QA run on the candidate.
	must(s.ResolveAttention(ctx, held.ID, reheld.Epoch, "Fixed the fixture"))
	setAnswer(t, dir, `{"revision":"REV","verdict":"pass","reason":"Download saves the invoice"}`)
	r, err = p.Step(ctx, s, held.ID)
	if err != nil || r.Outcome != "passed" {
		t.Fatalf("fresh passing run failed: %+v %v", r, err)
	}
	st, err = s.State(ctx)
	must(err)
	var approval ledger.Event
	for _, e := range st.Events {
		if e.WorkID == held.ID && e.Action == "passed" && e.Stage == "approved" {
			approval = e
		}
	}
	if approval.Interactive == nil || approval.Interactive.Verdict != "pass" || !slices.Contains(approval.Interactive.Files, "interactive-1.png") || approval.Revision != reheld.Candidate {
		t.Fatal("approval lacks fresh interactive evidence", approval)
	}
	for _, e := range st.Events {
		if e.WorkID == held.ID && e.Action == "passed" && e.Stage == "approved" && e.ID != approval.ID {
			t.Fatal("approved more than once", e)
		}
	}
}

// A decided hold whose linked repair is archived or missing can never
// trigger the automatic rerun: the Coordinator asks the Lead QA again to
// relink a live repair, exactly once per hold and pass, with the original
// validation hold intact. Same for a repair id that points nowhere.
func TestLeadQAHoldDeadRepairReinvestigated(t *testing.T) {
	url := pgtest.URL(t)
	p, key, dir := holdProject(t)
	ctx := t.Context()
	validated := filepath.Join(dir, "validated")
	active := filepath.Join(dir, "active")
	p.Validate = "touch " + validated
	p.Deploy = `echo "$MW_REVISION" > ` + active + ` && cp ` + active + ` "$MW_OBSERVED_REVISION"`
	p.Live = `cp ` + active + ` "$MW_OBSERVED_REVISION"`
	adapter := filepath.Join(dir, "lead-qa")
	if err := os.WriteFile(adapter, []byte(leadQAAdapter), 0700); err != nil {
		t.Fatal(err)
	}
	p.LeadQA = adapter
	answers := func(lines ...string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, "answers"), []byte(strings.Join(lines, "\n")+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	prompts := func() []leadPrompt {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(dir, "prompts"))
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			t.Fatal(err)
		}
		var got []leadPrompt
		scan := bufio.NewScanner(strings.NewReader(string(data)))
		scan.Buffer(make([]byte, 1<<20), 1<<20)
		for scan.Scan() {
			var q leadPrompt
			if err := json.Unmarshal(scan.Bytes(), &q); err != nil {
				t.Fatal(err, scan.Text())
			}
			got = append(got, q)
		}
		return got
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	supervise := func(loops ...*ledger.Store) {
		t.Helper()
		done := make(chan error, len(loops))
		for _, s := range loops {
			go func() { done <- p.Supervise(ctx, s) }()
		}
		for range loops {
			must(<-done)
		}
	}
	s, err := ledger.Open(ctx, url, key)
	must(err)
	defer s.Close()
	restarted, err := ledger.Open(ctx, url, key)
	must(err)
	defer restarted.Close()
	setAnswer(t, dir, `{"revision":"REV","verdict":"blocked","reason":"Preview fixture unavailable"}`)
	held := holdItem(t, p, s, "Invoice download button")

	// The Lead commissions a repair on the first ask.
	answers(`{"action":"repair","diagnosis":"Missing preview fixture","repair_title":"Install the preview fixture","repair_criteria":"The preview fixture serves any candidate"}`)
	supervise(s, restarted)
	if n := len(prompts()); n != 1 {
		t.Fatalf("the hold prompted %d times", n)
	}
	held, err = restarted.Preview(ctx, held.ID)
	must(err)
	if held.HoldRepair == 0 || held.Stage != "validation" || held.Attention == "" {
		t.Fatal("repair not commissioned", held)
	}
	repairID := held.HoldRepair

	// A live pending repair: the decided hold is never asked about again.
	supervise(restarted, s)
	if n := len(prompts()); n != 1 {
		t.Fatalf("a hold waiting for its live repair was asked again: %d prompts", n)
	}

	// Archive the linked repair. It cannot verify live, so the automatic
	// rerun never happens: the next pass asks the Lead QA exactly once to
	// relink a live repair, across concurrent loops and a restart.
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal("connect for the archive update:", err)
	}
	if _, err = conn.Exec(ctx, "UPDATE mw3_work SET body=jsonb_set(body,'{stage}','\"archived\"') WHERE id=$1", repairID); err != nil {
		t.Fatal("archive the linked repair:", err)
	}
	if err := conn.Close(ctx); err != nil {
		t.Fatal("close after the archive update:", err)
	}
	answers(`{"action":"wait","diagnosis":"Repair archived, relink a live one"}`)
	supervise(s)
	supervise(restarted)
	got := prompts()
	if n := len(got); n != 2 {
		t.Fatalf("a dead linked repair was not re-asked exactly once: %d prompts", n)
	}
	if got[1].ID != held.ID || got[1].Epoch != held.Epoch || got[1].Repair == nil || got[1].Repair.ID != repairID || got[1].Repair.Stage != "archived" {
		t.Fatalf("relink prompt lost the dead repair: %+v", got[1])
	}
	// The wait decision cleared the dead link: no further prompt on the
	// next pass, and the original validation hold stays intact.
	if _, err = restarted.ClaimHold(ctx, held.ID); !errors.Is(err, ledger.ErrStale) {
		t.Fatal("a decided hold was claimed again", err)
	}
	after, err := restarted.Preview(ctx, held.ID)
	must(err)
	if after.Stage != "validation" || after.Attention == "" || after.Epoch != held.Epoch {
		t.Fatal("the validation hold did not survive the relink ask", after)
	}

	// A repair id that points nowhere reads the same way: a blocked run
	// whose hold names a missing repair is asked about exactly once, and
	// the wait decision clears the dead link again.
	must(s.ResolveAttention(ctx, held.ID, held.Epoch, "Reblocked to point at a missing repair"))
	setAnswer(t, dir, `{"revision":"REV","verdict":"blocked","reason":"Preview fixture unavailable again"}`)
	r, err := p.Step(ctx, s, held.ID)
	if err != nil || r.Outcome != "attention" {
		t.Fatalf("validation did not block again: %+v %v", r, err)
	}
	held, err = restarted.Preview(ctx, held.ID)
	must(err)
	conn, err = pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal("connect for the missing-repair update:", err)
	}
	if _, err = conn.Exec(ctx, `UPDATE mw3_work SET body=jsonb_set(jsonb_set(jsonb_set(jsonb_set(body,'{hold_repair}','424242'),'{hold_seen}',to_jsonb($2::text)),'{hold_at}','null'),'{hold_retry_at}','null') WHERE id=$1`, held.ID, held.HoldKey()); err != nil {
		t.Fatal("point the hold at a missing repair:", err)
	}
	if err := conn.Close(ctx); err != nil {
		t.Fatal("close after the missing-repair update:", err)
	}
	// The hold_seen mark means NeedsHoldReview is already false: only the
	// DeadLinkedRepair path can ask again, and it does exactly once.
	if after, err = restarted.Preview(ctx, held.ID); err != nil || after.NeedsHoldReview(time.Now()) {
		t.Fatal("the missing-repair hold should need no routine review", after, err)
	}
	answers(`{"action":"wait","diagnosis":"Repair missing, relink a live one"}`)
	supervise(restarted)
	supervise(s)
	got = prompts()
	if n := len(got); n != 3 {
		t.Fatalf("a missing linked repair was not re-asked exactly once: %d prompts", n)
	}
	if got[2].ID != held.ID || got[2].Epoch != held.Epoch {
		t.Fatalf("missing-repair prompt lost the hold: %+v", got[2])
	}
	supervise(restarted)
	if n := len(prompts()); n != 3 {
		t.Fatalf("the decided hold was asked about again: %d prompts", n)
	}
}
