package runner

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mainworks.local/v3/internal/ledger"
	"mainworks.local/v3/internal/pgtest"
)

// acceptanceProject builds a declared staging acceptance project: every item
// must prove "own-file" through the protected ScenarioProducer, whose live
// run is the post-deployment acceptance of the exact deployed release.
func acceptanceProject(t *testing.T, strategy string, titles ...string) (Project, *ledger.Store, string, []int64) {
	p, s, dir, ids, _ := acceptanceProjectURL(t, strategy, titles...)
	return p, s, dir, ids
}

// acceptanceProjectURL is acceptanceProject and also returns the ledger
// database URL, so a test can open a second store on the same database.
// Asking pgtest again would return an independently empty cluster whenever
// MW_TEST_DATABASE_URL is unset (gate mode starts one private cluster per
// test), and a ledger there would mint work IDs that collide with the
// release tags the first ledger already recorded in the shared repository.
func acceptanceProjectURL(t *testing.T, strategy string, titles ...string) (Project, *ledger.Store, string, []int64, string) {
	t.Helper()
	url := pgtest.URL(t)
	p, key := fixture(t)
	s, err := ledger.Open(t.Context(), url, key)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	s.RequiredProofs = []string{"own-file"}
	dir := t.TempDir()
	counter := filepath.Join(dir, "acceptance")
	served := filepath.Join(dir, "served")
	p.ReleaseStrategy = strategy
	p.Builder = `printf '%s' "$MW_TITLE" > "item-$MW_ID"
git add "item-$MW_ID"
git -c user.email=builder@localhost -c user.name=Builder commit -qm "$MW_TITLE"`
	p.TestRunner = `test -f "item-$MW_ID"`
	p.Review = `test -n "$MW_SUBMISSION"`
	p.Validate = `test -f "item-$MW_ID"`
	p.Deploy = `printf '%s\n' "$MW_REVISION" > '` + served + `'
printf '%s\n' "$MW_REVISION" > "$MW_OBSERVED_REVISION"`
	p.Live = `test -f "item-$MW_ID"
printf '%s\n' "$MW_REVISION" > "$MW_OBSERVED_REVISION"`
	p.ScenarioProducer = filepath.Join(dir, "operator-producer")
	// The producer records one line per execution and environment. Its live
	// run must independently read the deployed revision into its own
	// observation receipt before it reports the proof.
	producer := `#!/bin/sh -e
printf '%s\n' "$MW_ENVIRONMENT" >> '` + counter + `'
case "$MW_ENVIRONMENT" in
candidate)
  test -f "$MW_SCENARIO_TREE/README";;
live)
  served=$(cat '` + served + `')
  printf '%s\n' "$served" > "$MW_OBSERVED_REVISION"
  test "$served" = "$MW_REVISION" || exit 1;;
*) exit 75;;
esac
printf '{"revision":"%s","environment":"%s","passed":{"own-file":"present"}}\n' "$MW_REVISION" "$MW_ENVIRONMENT" > "$MW_EVIDENCE"
`
	if err := os.WriteFile(p.ScenarioProducer, []byte(producer), 0700); err != nil {
		t.Fatal(err)
	}
	var ids []int64
	for _, title := range titles {
		w, err := s.Create(t.Context(), title, "Adds its own file", 1, 1)
		if err != nil {
			t.Fatal(err)
		}
		if r, err := p.Step(t.Context(), s, w.ID); err != nil || r.Outcome != "passed" {
			t.Fatalf("%v %+v", err, r)
		}
		ids = append(ids, w.ID)
	}
	return p, s, dir, ids, url
}

func acceptanceRuns(t *testing.T, dir, environment string) int {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, "acceptance"))
	if errors.Is(err, os.ErrNotExist) {
		return 0
	}
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, line := range strings.Fields(string(data)) {
		if line == environment {
			n++
		}
	}
	return n
}

// stagingAssignment builds a direct released assignment for one deployed
// release, as the ledger would hand it to a worker.
func stagingAssignment(id int64, candidate, deployment string, proofs []string) ledger.Assignment {
	a := ledger.Assignment{Work: ledger.Work{ID: id, Stage: "released", Candidate: candidate, Deployment: deployment, Proofs: proofs}}
	expires := time.Now().Add(5 * time.Minute)
	a.Expires = &expires
	return a
}

// confirmServed builds the trusted post-suite observation a direct call
// simulates. A nil outcome observes the exact revision; a returned string
// names the revision the check finds instead, i.e. confirmed drift.
// confirmServed builds the trusted post-suite observation a direct call
// simulates. An empty drift observes the exact revision; a returned string
// names the revision the check finds instead, i.e. confirmed drift.
func confirmServed(revision, drift string) func() (string, error) {
	return func() (string, error) {
		if drift == "" {
			return revision, nil
		}
		return "", confirmDrift{errors.New("the post-acceptance served check did not confirm the revision; found " + drift)}
	}
}

// confirmInconclusive builds a confirmation that reaches no verdict, in the
// two shapes an operator saw: an interrupted check (exit 75) and an exit 0
// without a valid receipt.
func confirmInconclusive(exit75 bool) func() (string, error) {
	return func() (string, error) {
		if exit75 {
			return "", confirmNoVerdict{errors.New(`exit status 75`)}
		}
		return "", confirmNoVerdict{errors.New("the served check produced no valid receipt; found unknown")}
	}
}

// TestConfirmClassUnclassified pins the confirmClass contract: drift is
// reserved for a genuinely observed other revision; an unclassified error
// is no verdict ("") and must never settle a failed receipt on its own.
func TestConfirmClassUnclassified(t *testing.T) {
	if got := confirmClass(confirmDrift{errors.New("found other revision")}); got != "drift" {
		t.Fatalf("a genuinely observed other revision must be drift, got %q", got)
	}
	if got := confirmClass(confirmNoVerdict{errors.New("exit status 75")}); got != "no-verdict" {
		t.Fatalf("an interrupted check must be no-verdict, got %q", got)
	}
	if got := confirmClass(errors.New("unclassified failure")); got != "" {
		t.Fatalf("an unclassified error must not be drift, got %q", got)
	}
	if got := confirmClass(nil); got != "" {
		t.Fatalf("a passed confirmation must be empty, got %q", got)
	}
}

func TestStagingAcceptanceSoloRelease(t *testing.T) {
	p, s, dir, ids := acceptanceProject(t, "", "solo")
	batchDrain(t, p, s)
	w, err := s.Preview(t.Context(), ids[0])
	if err != nil || w.Stage != "live" || w.Deployment == "" {
		t.Fatalf("solo release did not deliver with a deployment identity: %+v %v", w, err)
	}
	// One declared suite execution against the deployed release, after the
	// Live adapter confirmed the served revision.
	if got := acceptanceRuns(t, dir, "live"); got != 1 {
		t.Fatalf("expected exactly one live acceptance execution, got %d", got)
	}
	state, err := s.State(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, e := range state.Events {
		if e.WorkID == ids[0] && e.Actor == "Validator" && e.Action == "passed" && e.Stage == "live" {
			found = true
			if e.Evidence == nil || e.Evidence.Deployment != w.Deployment || e.Evidence.Environment != "live" || e.Evidence.Passed["own-file"] != "" {
				// Proof values stay private in snapshots; the binding fields
				// and the bounded detail carry the verified observation.
				t.Fatalf("live evidence is not bound to the deployed release: %+v detail=%s", e.Evidence, e.Detail)
			}
		}
	}
	if !found {
		t.Fatal("missing passed live event with evidence")
	}
}

func TestStagingAcceptanceBatchRunsOnce(t *testing.T) {
	p, s, dir, ids := acceptanceProject(t, "adaptive", "first", "second")
	batchDrain(t, p, s)
	if got := acceptanceRuns(t, dir, "live"); got != 1 {
		t.Fatalf("a batched deployment must run the declared suite once, got %d executions", got)
	}
	deployments := map[string]bool{}
	for _, id := range ids {
		w, err := s.Preview(t.Context(), id)
		if err != nil || w.Stage != "live" || w.Candidate == "" {
			t.Fatalf("batch member did not deliver: %+v %v", w, err)
		}
		if w.Deployment == "" {
			t.Fatalf("member %d carries no deployment identity", id)
		}
		deployments[w.Deployment] = true
	}
	if len(deployments) != 1 {
		t.Fatalf("members of one release must share the deployment identity: %v", deployments)
	}
	state, err := s.State(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	bound := map[string]bool{}
	for _, e := range state.Events {
		if e.Actor == "Validator" && e.Action == "passed" && e.Stage == "live" && e.Evidence != nil {
			bound[e.Evidence.Deployment] = true
		}
	}
	if len(bound) != 1 {
		t.Fatalf("every member's live evidence must bind to the one deployment: %v", bound)
	}
}

func TestStagingAcceptanceAssertionFailure(t *testing.T) {
	p, s, dir, ids := acceptanceProject(t, "", "broken")
	// A genuine failed assertion on the deployed release: the second customer
	// saw the file. The producer exits 1 after the Live observation passed.
	producer, err := os.ReadFile(p.ScenarioProducer)
	if err != nil {
		t.Fatal(err)
	}
	broken := strings.Replace(string(producer), `printf '{"revision":"%s"`, "test \"$MW_ENVIRONMENT\" = candidate || exit 1\nprintf '{\"revision\":\"%s\"", 1)
	if err := os.WriteFile(p.ScenarioProducer, []byte(broken), 0700); err != nil {
		t.Fatal(err)
	}
	batchDrain(t, p, s)
	w, err := s.Preview(t.Context(), ids[0])
	if err != nil || w.Stage == "live" {
		state, _ := s.State(t.Context())
		for _, e := range state.Events {
			if e.WorkID == ids[0] {
				t.Logf("event %s %s %s: %s", e.Actor, e.Action, e.Stage, e.Detail)
			}
		}
		t.Fatalf("a failed acceptance must not deliver: %+v %v", w, err)
	}
	if got := acceptanceRuns(t, dir, "live"); got != 1 {
		t.Fatalf("expected one failed execution, got %d", got)
	}
	// A repeated request on the same deployment reads the failed receipt and
	// never repeats the suite blindly.
	a := stagingAssignment(w.ID, w.Candidate, w.Deployment, []string{"own-file"})
	r := ledger.Result{Outcome: "retry"}
	if _, err := p.stagingAcceptance(t.Context(), s, a, &r, confirmServed(w.Candidate, "")); err == nil || r.Outcome != "failed" {
		t.Fatalf("the failed receipt must fail the release without rerunning: %v %+v", err, r)
	}
	if got := acceptanceRuns(t, dir, "live"); got != 1 {
		t.Fatalf("the failed suite must not rerun on the same deployment, got %d executions", got)
	}
}

func TestStagingAcceptanceRevisionMove(t *testing.T) {
	p, s, dir, ids := acceptanceProject(t, "", "moved")
	// The deployment moved under the release after the Live adapter's own
	// check: the producer's independent read sees another served revision.
	producer, err := os.ReadFile(p.ScenarioProducer)
	if err != nil {
		t.Fatal(err)
	}
	moved := strings.Replace(string(producer),
		"served=$(cat '", "served=0123456789012345678901234567890123456789; unused=$(cat '", 1)
	if err := os.WriteFile(p.ScenarioProducer, []byte(moved), 0700); err != nil {
		t.Fatal(err)
	}
	batchDrain(t, p, s)
	w, err := s.Preview(t.Context(), ids[0])
	if err != nil || w.Stage == "live" {
		t.Fatalf("a moved served revision must not deliver: %+v %v", w, err)
	}
	// The failed attempt is settled for this deployment and is not repeated.
	a := stagingAssignment(w.ID, w.Candidate, w.Deployment, []string{"own-file"})
	r := ledger.Result{Outcome: "retry"}
	if _, err := p.stagingAcceptance(t.Context(), s, a, &r, confirmServed(w.Candidate, "")); err == nil || r.Outcome != "failed" {
		t.Fatalf("the moved revision must fail closed: %v %+v", err, r)
	}
	if got := acceptanceRuns(t, dir, "live"); got != 1 {
		t.Fatalf("a settled failure must not rerun on the same deployment, got %d", got)
	}
}

func TestStagingAcceptanceDuplicateRequests(t *testing.T) {
	p, s, dir, ids := acceptanceProject(t, "adaptive", "first", "second")
	batchDrain(t, p, s)
	// Two concurrent requests for the same deployed release — the shape a
	// batch produces when members reach released together — must yield one
	// execution and one shared bound receipt.
	w, err := s.Preview(t.Context(), ids[0])
	if err != nil || w.Deployment == "" {
		t.Fatalf("%+v %v", w, err)
	}
	if err := os.Remove(filepath.Join(dir, "acceptance")); err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	// A fresh deployment identity for the same revision: exactly the shape
	// of two concurrent requests before any receipt exists.
	deployment := "duplicate-" + w.Deployment
	const workers = 2
	results := make(chan error, workers)
	receipts := make(chan *ledger.Evidence, workers)
	for i := range workers {
		a := stagingAssignment(w.ID, w.Candidate, deployment, []string{"own-file"})
		go func() {
			r := ledger.Result{Outcome: "retry"}
			e, err := p.stagingAcceptance(t.Context(), s, a, &r, confirmServed(w.Candidate, ""))
			results <- err
			receipts <- e
		}()
		_ = i
	}
	var evidence *ledger.Evidence
	for range workers {
		if err := <-results; err != nil {
			t.Fatalf("duplicate request failed: %v", err)
		}
		e := <-receipts
		if e == nil || e.Deployment != deployment || e.Passed["own-file"] != "present" {
			t.Fatalf("receipt not bound to the deployed release: %+v", e)
		}
		if evidence == nil {
			evidence = e
		} else if e.Deployment != evidence.Deployment || e.Passed["own-file"] != evidence.Passed["own-file"] {
			t.Fatalf("members received different receipts: %+v vs %+v", evidence, e)
		}
	}
	if got := acceptanceRuns(t, dir, "live"); got != 1 {
		t.Fatalf("duplicate requests must share one execution, got %d", got)
	}
}

func TestStagingAcceptanceNoVerdictReleasesClaim(t *testing.T) {
	p, s, dir, ids := acceptanceProject(t, "", "stalled")
	batchDrain(t, p, s)
	w, err := s.Preview(t.Context(), ids[0])
	if err != nil || w.Deployment == "" {
		t.Fatalf("%+v %v", w, err)
	}
	if err := os.Remove(filepath.Join(dir, "acceptance")); err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	// An attempt that reaches no verdict releases its claim: the next request
	// reruns fresh instead of trusting anything partial.
	deployment := "no-verdict-" + w.Deployment
	a := stagingAssignment(w.ID, w.Candidate, deployment, []string{"own-file"})
	r := ledger.Result{Outcome: "retry"}
	p.ScenarioProducer = filepath.Join(dir, "inconclusive")
	if err := os.WriteFile(p.ScenarioProducer, []byte("#!/bin/sh -e\nexit 75\n"), 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := p.stagingAcceptance(t.Context(), s, a, &r, confirmServed(w.Candidate, "")); err == nil || r.Outcome == "failed" {
		t.Fatalf("an inconclusive attempt must carry no verdict: %v %+v", err, r)
	}
	// Restore the real producer: the fresh rerun proves the release.
	if err := os.WriteFile(p.ScenarioProducer, []byte("#!/bin/sh -e\nprintf '%s\\n' \"$MW_ENVIRONMENT\" >> '"+filepath.Join(dir, "acceptance")+"'\nprintf '%s\\n' \"$MW_REVISION\" > \"$MW_OBSERVED_REVISION\"\nprintf '{\"revision\":\"%s\",\"environment\":\"%s\",\"passed\":{\"own-file\":\"present\"}}\\n' \"$MW_REVISION\" \"$MW_ENVIRONMENT\" > \"$MW_EVIDENCE\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	r = ledger.Result{Outcome: "retry"}
	e, err := p.stagingAcceptance(t.Context(), s, a, &r, confirmServed(w.Candidate, ""))
	if err != nil || e == nil || e.Deployment != deployment || e.Passed["own-file"] != "present" {
		t.Fatalf("the released claim must rerun fresh: %v %+v", err, e)
	}
	if got := acceptanceRuns(t, dir, "live"); got != 1 {
		t.Fatalf("the inconclusive attempt must not count as an execution, got %d", got)
	}
}

func TestStagingAcceptanceUndeclaredProject(t *testing.T) {
	p, s, dir, ids := acceptanceProject(t, "", "plain")
	// The declared release still runs the suite once...
	batchDrain(t, p, s)
	if w, err := s.Preview(t.Context(), ids[0]); err != nil || w.Stage != "live" {
		t.Fatalf("declared release did not deliver: %+v %v", w, err)
	}
	if got := acceptanceRuns(t, dir, "live"); got != 1 {
		t.Fatalf("expected one declared execution, got %d", got)
	}
	// Without declared proofs the project is untouched: new work carries no
	// proofs, no producer run and no binding requirement anywhere in the
	// release.
	s.RequiredProofs = nil
	plain, err := s.Create(t.Context(), "plain", "Adds its own file", 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	ids = append(ids, plain.ID)
	batchDrain(t, p, s)
	w, err := s.Preview(t.Context(), plain.ID)
	if err != nil || w.Stage != "live" || len(w.Proofs) != 0 {
		t.Fatalf("undeclared release did not deliver without proofs: %+v %v", w, err)
	}
	if got := acceptanceRuns(t, dir, "live"); got != 1 {
		t.Fatalf("an undeclared project must not run the suite, got %d executions", got)
	}
}

func TestStagingAcceptanceWaitsForRunningAttempt(t *testing.T) {
	p, s, dir, ids := acceptanceProject(t, "", "waiter")
	batchDrain(t, p, s)
	w, err := s.Preview(t.Context(), ids[0])
	if err != nil || w.Deployment == "" {
		t.Fatalf("%+v %v", w, err)
	}
	if err := os.Remove(filepath.Join(dir, "acceptance")); err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	// A slow live attempt holds the claim. A duplicate request waits, then
	// reports a bounded wait with no verdict instead of running a second
	// suite on the same deployment.
	deployment := "waiting-" + w.Deployment
	holder := stagingAssignment(w.ID, w.Candidate, deployment, []string{"own-file"})
	_, lease, wait, err := s.ClaimAcceptance(t.Context(), ledger.StagingTarget, deployment, w.Candidate, holder.Proofs, acceptanceLease(holder))
	if err != nil || wait || lease == "" {
		t.Fatalf("holder claim: lease=%q err=%v", lease, err)
	}
	dup := stagingAssignment(w.ID, w.Candidate, deployment, []string{"own-file"})
	expires := time.Now().Add(3 * time.Second)
	dup.Expires = &expires
	r := ledger.Result{Outcome: "retry"}
	if _, err := p.stagingAcceptance(t.Context(), s, dup, &r, confirmServed(w.Candidate, "")); err == nil || r.Outcome == "failed" || !strings.Contains(err.Error(), "no verdict") {
		t.Fatalf("the duplicate must wait and time out with no verdict: %v %+v", err, r)
	}
	if got := acceptanceRuns(t, dir, "live"); got > 0 {
		t.Fatalf("the duplicate must not run its own suite, got %d executions", got)
	}
	// Settle the holder: the suite ran once and the next request reuses it.
	e := &ledger.Evidence{Revision: w.Candidate, Environment: "live", Deployment: deployment,
		Passed: map[string]string{"own-file": "present"}}
	if err := s.FinishAcceptance(t.Context(), ledger.StagingTarget, deployment, w.Candidate, lease, "passed", "", w.Candidate, w.Candidate, e); err != nil {
		t.Fatal(err)
	}
	r = ledger.Result{Outcome: "retry"}
	e, err = p.stagingAcceptance(t.Context(), s, dup, &r, confirmServed(w.Candidate, ""))
	if err != nil || e == nil || e.Deployment != deployment {
		t.Fatalf("reuse after the holder settled: %v %+v", err, e)
	}
	if got := acceptanceRuns(t, dir, "live"); got != 0 {
		t.Fatalf("the reused receipt must come from the holder's execution, got %d", got)
	}
}

func TestStagingAcceptanceLateRevisionMove(t *testing.T) {
	p, s, dir, ids := acceptanceProject(t, "", "later")
	served := filepath.Join(dir, "served")
	// The deployed target actually serves the new revision on the first
	// check: the trusted Live adapter reports whatever is served.
	p.Live = `cat '` + served + `' > "$MW_OBSERVED_REVISION"`
	b, err := os.ReadFile(p.ScenarioProducer)
	if err != nil {
		t.Fatal(err)
	}
	// Change the fake service DURING the suite, after its first observation.
	other := "0123456789012345678901234567890123456789"
	script := strings.Replace(string(b), " || exit 1;;", " || exit 1\n  echo "+other+" > '"+served+"';;", 1)
	if err := os.WriteFile(p.ScenarioProducer, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	batchDrain(t, p, s)
	w, err := s.Preview(t.Context(), ids[0])
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(served)
	if err != nil || strings.TrimSpace(string(got)) != other {
		t.Fatalf("invalid control: %v", err)
	}
	if w.Stage == "live" {
		t.Fatal("staging advanced to live after the served revision changed during acceptance")
	}
	// The drift is settled for this deployment and never repeated blindly.
	a := stagingAssignment(w.ID, w.Candidate, w.Deployment, []string{"own-file"})
	r := ledger.Result{Outcome: "retry"}
	if _, err := p.stagingAcceptance(t.Context(), s, a, &r, confirmServed(w.Candidate, "")); err == nil || r.Outcome != "failed" {
		t.Fatalf("the drifted deployment must fail closed without rerunning: %v %+v", err, r)
	}
	if got := acceptanceRuns(t, dir, "live"); got != 1 {
		t.Fatalf("a settled drift must not rerun the suite, got %d", got)
	}
}

// TestStagingAcceptanceMissingPrerequisite covers a setup fault and an
// unavailable credential: neither is a genuine assertion, so both stay no
// verdict and release the claim for a fresh rerun.
func TestStagingAcceptanceMissingPrerequisite(t *testing.T) {
	p, s, dir, ids := acceptanceProject(t, "", "unready")
	batchDrain(t, p, s)
	w, err := s.Preview(t.Context(), ids[0])
	if err != nil || w.Deployment == "" {
		t.Fatalf("%+v %v", w, err)
	}
	if err := os.Remove(filepath.Join(dir, "acceptance")); err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	good, err := os.ReadFile(p.ScenarioProducer)
	if err != nil {
		t.Fatal(err)
	}
	deployment := "unready-" + w.Deployment
	for _, class := range []struct{ code, name string }{{"77", "missing-prerequisite"}, {"78", "unavailable-credentials"}} {
		deployment += "-" + class.name
		a := stagingAssignment(w.ID, w.Candidate, deployment, []string{"own-file"})
		if err := os.WriteFile(p.ScenarioProducer, []byte("#!/bin/sh -e\nexit "+class.code+"\n"), 0700); err != nil {
			t.Fatal(err)
		}
		r := ledger.Result{Outcome: "retry"}
		_, err := p.stagingAcceptance(t.Context(), s, a, &r, confirmServed(w.Candidate, ""))
		if err == nil || r.Outcome == "failed" || !strings.Contains(err.Error(), class.name) {
			t.Fatalf("exit %s must stay a no-verdict %s attempt: %v %+v", class.code, class.name, err, r)
		}
		if got := acceptanceRuns(t, dir, "live"); got != 0 {
			t.Fatalf("a %s attempt never reaches the suite, got %d executions", class.name, got)
		}
		// The claim was released, so a healed environment reruns fresh and
		// proves the release instead of inheriting the no-verdict attempt.
		if err := os.WriteFile(p.ScenarioProducer, good, 0700); err != nil {
			t.Fatal(err)
		}
		e, err := p.stagingAcceptance(t.Context(), s, a, &r, confirmServed(w.Candidate, ""))
		if err != nil || e == nil || e.Deployment != deployment || e.Passed["own-file"] != "present" {
			t.Fatalf("the released %s claim must rerun fresh: %v %+v", class.name, err, e)
		}
		if got := acceptanceRuns(t, dir, "live"); got != 1 {
			t.Fatalf("the healed rerun must execute the suite once, got %d", got)
		}
		if err := os.Remove(filepath.Join(dir, "acceptance")); err != nil {
			t.Fatal(err)
		}
	}
}

// acceptanceDrainBounded dispatches at most rounds assignments, mirroring
// batchDrain for scenarios where an assignment is expected to retry without
// ever settling.
func acceptanceDrainBounded(t *testing.T, p Project, s *ledger.Store, rounds int) {
	t.Helper()
	var skipped []int64
	for range rounds {
		id, err := s.Next(t.Context(), skipped...)
		if err != nil || id == 0 {
			if err != nil {
				t.Fatal(err)
			}
			return
		}
		if _, err = p.Automatic(t.Context(), s, id); err != nil {
			if !errors.Is(err, ledger.ErrBusy) && !errors.Is(err, ledger.ErrStale) {
				t.Fatal(id, err)
			}
			skipped = append(skipped, id)
			continue
		}
		skipped = nil
	}
}

// TestStagingAcceptanceConfirmNeedsFreshObservation pins finding 100.1: a
// post-acceptance served observation must read a fresh empty destination and
// a new valid exact SHA every time. An adapter that exits 0 without writing
// a receipt must never pass on the populated observation path of the earlier
// release check, on fresh or reused receipts.
func TestStagingAcceptanceConfirmNeedsFreshObservation(t *testing.T) {
	p, s, dir, ids, url := acceptanceProjectURL(t, "", "first", "second")
	live := filepath.Join(dir, "live-calls")
	// The adapter writes the right SHA on its first call only; later calls
	// exit 0 without writing MW_OBSERVED_REVISION.
	p.Live = `test -f "item-$MW_ID"
n=$(cat '` + live + `' 2>/dev/null || echo 0); n=$((n+1)); printf '%s\n' "$n" > '` + live + `'
[ "$n" = 1 ] && printf '%s\n' "$MW_REVISION" > "$MW_OBSERVED_REVISION"
exit 0`
	acceptanceDrainBounded(t, p, s, 60)
	for _, id := range ids {
		w, err := s.Preview(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}
		if w.Stage == "live" {
			t.Fatalf("work %d reached Live although the served check wrote no fresh receipt", id)
		}
	}
	// Control: an adapter that reports a valid fresh SHA every time lets a
	// release deliver, on a fresh ledger so the stalled releases above stay
	// parked behind their retry backoff.
	p.Live = `test -f "item-$MW_ID"
printf '%s\n' "$MW_REVISION" > "$MW_OBSERVED_REVISION"`
	_, key := fixture(t)
	cs, err := ledger.Open(t.Context(), url, key)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cs.Close)
	cs.RequiredProofs = []string{"own-file"}
	control, err := cs.Create(t.Context(), "control", "Adds its own file", 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	batchDrain(t, p, cs)
	if w, err := cs.Preview(t.Context(), control.ID); err != nil || w.Stage != "live" {
		t.Fatalf("the control release did not deliver with a valid served receipt: %+v %v", w, err)
	}
}

// TestStagingAcceptanceConfirmNoVerdictKeepsLiveSemantics pins finding 100.2:
// an inconclusive served observation (exit 75, or a receiptless/unknown
// report) is no verdict on fresh and reused receipts alike — never a failed
// deployment receipt, never a failed outcome, never a rollback — while a
// genuinely observed wrong revision still fails closed.
func TestStagingAcceptanceConfirmNoVerdictKeepsLiveSemantics(t *testing.T) {
	p, s, dir, ids := acceptanceProject(t, "", "quiet")
	batchDrain(t, p, s)
	w, err := s.Preview(t.Context(), ids[0])
	if err != nil || w.Deployment == "" {
		t.Fatalf("%+v %v", w, err)
	}
	if err := os.Remove(filepath.Join(dir, "acceptance")); err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	deployment := "nv-" + w.Deployment
	a := stagingAssignment(w.ID, w.Candidate, deployment, []string{"own-file"})
	// Fresh claim with an interrupted (exit 75) confirmation: no verdict.
	r := ledger.Result{Outcome: "retry"}
	if _, err := p.stagingAcceptance(t.Context(), s, a, &r, confirmInconclusive(true)); err == nil || r.Outcome == "failed" {
		t.Fatalf("exit 75 after the suite must stay no verdict: %v %+v", err, r)
	}
	// The claim was released, so a healed environment reruns fresh. The
	// suite executed in the interrupted attempt (only the confirmation was
	// inconclusive) and executes once more on the fresh run.
	e, err := p.stagingAcceptance(t.Context(), s, a, &r, confirmServed(w.Candidate, ""))
	if err != nil || e == nil || e.Deployment != deployment {
		t.Fatalf("the released claim must rerun fresh: %v %+v", err, e)
	}
	if got := acceptanceRuns(t, dir, "live"); got != 2 {
		t.Fatalf("the fresh rerun must execute the suite once more, got %d", got)
	}
	// Reused receipt with a receiptless confirmation ("unknown", exit 0):
	// still no verdict, the passed receipt stays authoritative.
	r = ledger.Result{Outcome: "retry"}
	if _, err := p.stagingAcceptance(t.Context(), s, a, &r, confirmInconclusive(false)); err == nil || r.Outcome == "failed" {
		t.Fatalf("an unknown served receipt on reuse must stay no verdict: %v %+v", err, r)
	}
	// The same reused receipt is delivered again against a fresh
	// confirmation without repeating the suite.
	r = ledger.Result{Outcome: "retry"}
	if e, err = p.stagingAcceptance(t.Context(), s, a, &r, confirmServed(w.Candidate, "")); err != nil || e == nil || e.Deployment != deployment {
		t.Fatalf("reuse after a no-verdict confirmation: %v %+v", err, e)
	}
	if got := acceptanceRuns(t, dir, "live"); got != 2 {
		t.Fatalf("reuse must not rerun the suite, got %d executions", got)
	}
	// A genuinely observed wrong revision on reuse still fails closed.
	r = ledger.Result{Outcome: "retry"}
	if _, err := p.stagingAcceptance(t.Context(), s, a, &r, confirmServed(w.Candidate, "9999999999999999999999999999999999999999")); err == nil || r.Outcome != "failed" {
		t.Fatalf("confirmed drift on reuse must fail closed: %v %+v", err, r)
	}
}

// TestStagingAcceptanceSkipEvidenceRefused pins finding 104 end to end: a
// producer that reports a verdict-word reason for a case instead of a
// genuine observation leaves no passed receipt. The claim is released so a
// healed producer reruns fresh, and nothing delivers on refused evidence.
func TestStagingAcceptanceSkipEvidenceRefused(t *testing.T) {
	p, s, dir, ids := acceptanceProject(t, "", "skipper")
	batchDrain(t, p, s)
	w, err := s.Preview(t.Context(), ids[0])
	if err != nil || w.Deployment == "" {
		t.Fatalf("%+v %v", w, err)
	}
	if err := os.Remove(filepath.Join(dir, "acceptance")); err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	good, err := os.ReadFile(p.ScenarioProducer)
	if err != nil {
		t.Fatal(err)
	}
	deployment := "skip-evidence-" + w.Deployment
	a := stagingAssignment(w.ID, w.Candidate, deployment, []string{"own-file"})
	// The producer reports the case as skipped with a reason: no verdict,
	// refused evidence, claim released.
	skipping := strings.Replace(string(good),
		`"passed":{"own-file":"present"}`,
		`"passed":{"own-file":"NOT RUN"}`, 1)
	if err := os.WriteFile(p.ScenarioProducer, []byte(skipping), 0700); err != nil {
		t.Fatal(err)
	}
	r := ledger.Result{Outcome: "retry"}
	e, err := p.stagingAcceptance(t.Context(), s, a, &r, confirmServed(w.Candidate, ""))
	if err == nil || e != nil || r.Outcome == "failed" {
		t.Fatalf("skipped evidence must be refused with no verdict, not stored: %v %+v %+v", err, e, r)
	}
	// The passed row must not exist for this deployment; the claim left by
	// this probe is released so the healed rerun does not wait for its lease.
	receipt, claim, _, err := s.ClaimAcceptance(t.Context(), ledger.StagingTarget, deployment, w.Candidate, a.Proofs, time.Minute)
	if err != nil || receipt.State != "running" {
		t.Fatalf("the refused attempt must leave a rerunnable claim, not a passed receipt: %+v err=%v", receipt, err)
	}
	if err := s.ReleaseAcceptance(t.Context(), ledger.StagingTarget, deployment, w.Candidate, claim); err != nil {
		t.Fatal(err)
	}
	// A genuine producer reruns fresh and now proves the release with the
	// bound receipt carrying both observed SHAs.
	if err := os.WriteFile(p.ScenarioProducer, good, 0700); err != nil {
		t.Fatal(err)
	}
	r = ledger.Result{Outcome: "retry"}
	e, err = p.stagingAcceptance(t.Context(), s, a, &r, confirmServed(w.Candidate, ""))
	if err != nil || e == nil || e.Deployment != deployment || e.Passed["own-file"] != "present" {
		t.Fatalf("the healed producer must prove the release fresh: %v %+v", err, e)
	}
	receipt, _, _, err = s.ClaimAcceptance(t.Context(), ledger.StagingTarget, deployment, w.Candidate, a.Proofs, time.Minute)
	if err != nil || receipt.State != "passed" || receipt.ObservedPre != w.Candidate || receipt.ObservedPost != w.Candidate {
		t.Fatalf("the passed receipt must carry both observed SHAs: %+v err=%v", receipt, err)
	}
}

// TestStagingAcceptancePassedReceiptKeepsNoRawOutput pins finding 112: a
// passed receipt stores no raw producer output. A disposable producer that
// emits a sentinel on stderr alongside a valid proof must still leave a
// receipt whose detail carries no sentinel; the classified evidence binding
// and both served observations stay intact.
func TestStagingAcceptancePassedReceiptKeepsNoRawOutput(t *testing.T) {
	p, s, dir, ids := acceptanceProject(t, "", "sentinel")
	batchDrain(t, p, s)
	w, err := s.Preview(t.Context(), ids[0])
	if err != nil || w.Deployment == "" {
		t.Fatalf("%+v %v", w, err)
	}
	if err := os.Remove(filepath.Join(dir, "acceptance")); err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	const sentinel = "SENTINEL-raw-producer-output"
	deployment := "sentinel-" + w.Deployment
	a := stagingAssignment(w.ID, w.Candidate, deployment, []string{"own-file"})
	// A producer that emits a sentinel on stderr and then reports a valid
	// proof with both served observations intact.
	if err := os.WriteFile(p.ScenarioProducer, []byte("#!/bin/sh -e\nprintf '%s\\n' \""+sentinel+"\" >&2\nprintf '%s\\n' \"$MW_REVISION\" > \"$MW_OBSERVED_REVISION\"\nprintf '{\"revision\":\"%s\",\"environment\":\"%s\",\"passed\":{\"own-file\":\"present\"}}\\n' \"$MW_REVISION\" \"$MW_ENVIRONMENT\" > \"$MW_EVIDENCE\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	r := ledger.Result{Outcome: "retry"}
	e, err := p.stagingAcceptance(t.Context(), s, a, &r, confirmServed(w.Candidate, ""))
	if err != nil || e == nil || e.Deployment != deployment || e.Passed["own-file"] != "present" {
		t.Fatalf("the valid producer must pass with bound evidence: %v %+v", err, e)
	}
	receipt, _, wait, err := s.ClaimAcceptance(t.Context(), ledger.StagingTarget, deployment, w.Candidate, a.Proofs, time.Minute)
	if err != nil || wait || receipt.State != "passed" {
		t.Fatalf("passed receipt: %+v wait=%v err=%v", receipt, wait, err)
	}
	if strings.Contains(receipt.Detail, sentinel) {
		t.Fatalf("the passed receipt must not carry raw producer output: %q", receipt.Detail)
	}
	if receipt.ObservedPre != w.Candidate || receipt.ObservedPost != w.Candidate || receipt.Evidence == nil {
		t.Fatalf("receipt must keep both served observations and the bound evidence: %+v", receipt)
	}
}
