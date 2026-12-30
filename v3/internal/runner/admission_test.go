package runner

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"mainworks.local/v3/internal/ledger"
	"mainworks.local/v3/internal/pgtest"
)

// Slot-wait admission at the trusted-adapter sampler level. The adapter
// mirrors the real mw-test placement loop: it reports Attempt before each
// placement and clears it after the host declines, with no report while the
// refusal round-trip is in flight. A capacity wait must never look admitted,
// while a real accepted placement must release the overlap.

func admissionRepo(t *testing.T, root string) string {
	t.Helper()
	repo := filepath.Join(root, "origin.git")
	seed := filepath.Join(root, "seed")
	if err := os.MkdirAll(seed, 0o700); err != nil {
		t.Fatal(err)
	}
	git := func(args ...string) {
		t.Helper()
		out, err := exec.Command("git", append([]string{"-C", seed}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %s", args, out)
		}
	}
	git("init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(seed, "README"), []byte("admission fixture\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	git("add", "README")
	git("-c", "user.email=b@l", "-c", "user.name=B", "commit", "-qm", "seed")
	git("clone", "-q", "--bare", seed, repo)
	return repo
}

func admissionProject(t *testing.T, root, adapter string) (Project, string) {
	t.Helper()
	repo := admissionRepo(t, root)
	config := map[string]any{
		"Repo":      repo,
		"TestLanes": 2,
		"Seconds":   60,
		"Builder": `echo "change $MW_ID" >> "change-$MW_ID.txt"
git add -A
git -c user.email=b@l -c user.name=B commit -qm "work $MW_ID"`,
		"TestRunner": adapter,
		"Review":     "exit 0",
		"Validate":   "exit 0",
		"Deploy":     "exit 0",
		"Live":       "exit 0",
	}
	path := filepath.Join(root, "project.json")
	data, err := json.Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	p, key, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	return p, key
}

// decliningAdapter mirrors mw-test's declining placement loop: Attempt is
// written before each placement and cleared after the host declines, and the
// final report is a Busy capacity wait. No test ever launches.
const decliningAdapter = `#!/bin/sh
test -n "${MW_TEST_PROGRESS-}" || exit 98
now=$(date +%s%3N)
printf '{"Waiting":%s}' "$now" > "$MW_TEST_PROGRESS"
n=0
while [ "$n" -lt 8 ]; do
  a=$(date +%s%3N)
  printf '{"Waiting":%s,"Attempt":%s}' "$now" "$a" > "$MW_TEST_PROGRESS"
  sleep 0.3
  printf '{"Waiting":%s}' "$now" > "$MW_TEST_PROGRESS"
  n=$((n+1))
done
printf '{"Waiting":%s,"Busy":true}' "$now" > "$MW_TEST_PROGRESS"
echo 'Every eligible Test Runner host has all its slots busy' >&2
exit 76
`

func TestDecliningTrustedAdapterKeepsFollowersOff(t *testing.T) {
	root := t.TempDir()
	bin := filepath.Join(root, "bin")
	adapter := filepath.Join(bin, "mw-test")
	if err := os.MkdirAll(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(adapter, []byte(decliningAdapter), 0o700); err != nil {
		t.Fatal(err)
	}
	p, key := admissionProject(t, root, shellQuote(adapter)+" -hosts local -- 'true'")
	if !p.trustedTestAdapter() {
		t.Fatal("the fake adapter must take the trusted path")
	}
	ctx := context.Background()
	s, err := ledger.Open(ctx, pgtest.URL(t), key)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	s.SetLanes(p.LaneLimit())
	w1, err := s.Create(ctx, "lead", "Independent change", 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	w2, err := s.Create(ctx, "follower", "Independent change", 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	// Both items build; each next claim is the verifying claim that binds a
	// speculative base.
	for _, id := range []int64{w1.ID, w2.ID} {
		if _, err := p.Step(ctx, s, id); err != nil {
			t.Fatalf("build %d: %v", id, err)
		}
	}
	done := make(chan error, 1)
	go func() {
		// The lead's whole declining slot wait: the first placement refusal
		// round-trip lasts 300 ms and repeats, so the 200 ms sampler observes
		// the {Waiting, Attempt} transient throughout. Nothing launches.
		_, err := p.Step(ctx, s, w1.ID)
		done <- err
	}()
	// While the lead only shows placement transients, the follower must stay
	// queued and the lead must stay unadmitted.
	samples := 0
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("lead verify: %v", err)
			}
			// The lead ended in a slot outcome without any test launch. A
			// bound follower would now be discarded as a canceled run.
			if samples == 0 {
				t.Fatal("the lead's slot wait produced no guarded sample")
			}
			st, err := s.State(ctx)
			if err != nil {
				t.Fatal(err)
			}
			var follower *ledger.Work
			for i := range st.Work {
				if st.Work[i].ID == w2.ID {
					follower = &st.Work[i]
				}
			}
			if follower == nil || follower.Stage != "queued" || follower.TestAdmitted != nil {
				t.Fatalf("follower left the queue during the slot wait: %+v", follower)
			}
			// The slot outcome discards only the lead's own candidate; the
			// follower starts fresh on main instead of binding a dead base.
			a, err := s.ClaimAutomatic(ctx, w2.ID, time.Minute)
			if err != nil {
				t.Fatalf("follower claim after the slot outcome: %v", err)
			}
			if a.QueueBase != "" || a.QueueAfter != 0 {
				t.Fatalf("follower must not bind the discarded candidate: base %q after %d", a.QueueBase, a.QueueAfter)
			}
			return
		default:
		}
		lead, err := s.Preview(ctx, w1.ID)
		if err != nil {
			t.Fatal(err)
		}
		if lead.Stage == "verifying" {
			if lead.TestAdmitted != nil && *lead.TestAdmitted {
				t.Fatal("a declined placement transient must never latch admission")
			}
			if _, err := s.ClaimAutomatic(ctx, w2.ID, time.Minute); err == nil {
				t.Fatalf("follower bound while the lead only showed placement transients (samples guarded: %d)", samples)
			}
			samples++
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal("the lead's slot wait did not finish in time")
}

// acceptedAdapter takes one placement and runs: the trusted supervisor's
// start frame is reported only after the placement round-trip completes,
// execution outlives it, and the tests pass.
const acceptedAdapter = `#!/bin/sh
test -n "${MW_TEST_PROGRESS-}" || exit 98
now=$(date +%s%3N)
printf '{"Waiting":%s}' "$now" > "$MW_TEST_PROGRESS"
a=$(date +%s%3N)
printf '{"Waiting":%s,"Attempt":%s}' "$now" "$a" > "$MW_TEST_PROGRESS"
sleep 0.8
printf '{"Waiting":%s,"Attempt":%s,"Started":true}' "$now" "$a" > "$MW_TEST_PROGRESS"
sleep 2
exit 0
`

func TestAcceptedPlacementRestoresOverlap(t *testing.T) {
	root := t.TempDir()
	bin := filepath.Join(root, "bin")
	adapter := filepath.Join(bin, "mw-test")
	if err := os.MkdirAll(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(adapter, []byte(acceptedAdapter), 0o700); err != nil {
		t.Fatal(err)
	}
	p, key := admissionProject(t, root, shellQuote(adapter)+" -hosts local -- 'true'")
	ctx := context.Background()
	s, err := ledger.Open(ctx, pgtest.URL(t), key)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	s.SetLanes(p.LaneLimit())
	w1, err := s.Create(ctx, "lead", "Independent change", 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	w2, err := s.Create(ctx, "follower", "Independent change", 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []int64{w1.ID, w2.ID} {
		if _, err := p.Step(ctx, s, id); err != nil {
			t.Fatalf("build %d: %v", id, err)
		}
	}
	done := make(chan error, 1)
	go func() {
		_, err := p.Step(ctx, s, w1.ID)
		done <- err
	}()
	defer func() {
		if err := <-done; err != nil {
			t.Fatalf("lead verify: %v", err)
		}
	}()
	// Early in the placement the start frame has not arrived: the hold is
	// still up even though Attempt has been reported for a while.
	time.Sleep(400 * time.Millisecond)
	if _, err := s.ClaimAutomatic(ctx, w2.ID, time.Minute); err == nil {
		t.Fatal("the follower must not bind before the trusted start frame")
	}
	// Once the attempt outlives a placement, real execution releases the
	// overlap and the follower binds the lead's candidate.
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		a, err := s.ClaimAutomatic(ctx, w2.ID, time.Minute)
		if err == nil {
			if a.QueueBase == "" || a.QueueAfter != w1.ID {
				t.Fatalf("follower must bind the executing lead: base %q after %d", a.QueueBase, a.QueueAfter)
			}
			return
		}
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("lead verify: %v", err)
			}
			t.Fatal("the lead finished before the follower could overlap")
		case <-time.After(100 * time.Millisecond):
		}
	}
	t.Fatal("the follower never bound during real execution")
}

// An adapter without a trusted progress report keeps the compatibility hold
// absent: its candidate binds followers immediately, unadmitted or not.
func TestUnsupportedAdapterKeepsImmediateBinding(t *testing.T) {
	root := t.TempDir()
	p, key := admissionProject(t, root, "sleep 1")
	if p.progressAdapter(ledger.Assignment{Work: ledger.Work{Stage: "verifying"}}, false) {
		t.Fatal("a custom runner must carry no trusted admission signal")
	}
	ctx := context.Background()
	s, err := ledger.Open(ctx, pgtest.URL(t), key)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	s.SetLanes(p.LaneLimit())
	w1, err := s.Create(ctx, "lead", "Independent change", 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	w2, err := s.Create(ctx, "follower", "Independent change", 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []int64{w1.ID, w2.ID} {
		if _, err := p.Step(ctx, s, id); err != nil {
			t.Fatalf("build %d: %v", id, err)
		}
	}
	done := make(chan error, 1)
	go func() {
		_, err := p.Step(ctx, s, w1.ID)
		done <- err
	}()
	defer func() {
		if err := <-done; err != nil {
			t.Fatalf("lead verify: %v", err)
		}
	}()
	deadline := time.Now().Add(900 * time.Millisecond)
	for time.Now().Before(deadline) {
		a, err := s.ClaimAutomatic(ctx, w2.ID, time.Minute)
		if err == nil {
			if a.QueueBase == "" || a.QueueAfter != w1.ID {
				t.Fatalf("unsupported adapter must keep the old binding: base %q after %d", a.QueueBase, a.QueueAfter)
			}
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal("the follower never bound behind an unsupported adapter")
}

// slowDeclineAdapter mirrors finding 44: one placement reports Waiting and
// Attempt, then withholds the host's reply for well over any plausible
// round-trip bound (SSH connect timeout 3s, locked probe deadline 6s)
// without starting anything, and finally reports a capacity wait. A declined
// placement can be arbitrarily slow, so only a positive start frame — which
// never arrives — may admit.
const slowDeclineAdapter = `#!/bin/sh
test -n "${MW_TEST_PROGRESS-}" || exit 98
now=$(date +%s%3N)
printf '{"Waiting":%s}' "$now" > "$MW_TEST_PROGRESS"
a=$(date +%s%3N)
printf '{"Waiting":%s,"Attempt":%s}' "$now" "$a" > "$MW_TEST_PROGRESS"
sleep 3.6
printf '{"Waiting":%s,"Busy":true}' "$now" > "$MW_TEST_PROGRESS"
echo 'Every eligible Test Runner host has all its slots busy' >&2
exit 76
`

func TestSlowDeclinedPlacementNeverAdmits(t *testing.T) {
	root := t.TempDir()
	bin := filepath.Join(root, "bin")
	adapter := filepath.Join(bin, "mw-test")
	if err := os.MkdirAll(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(adapter, []byte(slowDeclineAdapter), 0o700); err != nil {
		t.Fatal(err)
	}
	p, key := admissionProject(t, root, shellQuote(adapter)+" -hosts local -- 'true'")
	ctx := context.Background()
	s, err := ledger.Open(ctx, pgtest.URL(t), key)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	s.SetLanes(p.LaneLimit())
	w1, err := s.Create(ctx, "lead", "Independent change", 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	w2, err := s.Create(ctx, "follower", "Independent change", 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []int64{w1.ID, w2.ID} {
		if _, err := p.Step(ctx, s, id); err != nil {
			t.Fatalf("build %d: %v", id, err)
		}
	}
	done := make(chan error, 1)
	go func() {
		_, err := p.Step(ctx, s, w1.ID)
		done <- err
	}()
	// Throughout the 3.6s refusal the follower must stay queued: a timer on
	// Attempt would admit here and irreversibly bind it.
	held := 0
	var finished error
	for finished == nil {
		select {
		case err := <-done:
			finished = err
			if err != nil {
				t.Fatalf("lead verify: %v", err)
			}
			if held == 0 {
				t.Fatal("the sampler never guarded the slow decline")
			}
			lead, err := s.Preview(ctx, w1.ID)
			if err != nil {
				t.Fatal(err)
			}
			if lead.TestAdmitted != nil && *lead.TestAdmitted {
				t.Fatal("a slow declined placement must never latch admission")
			}
			// The slot outcome leaves the follower queued and unbound; it
			// starts fresh on main instead of a discarded candidate.
			a, err := s.ClaimAutomatic(ctx, w2.ID, time.Minute)
			if err != nil {
				t.Fatalf("follower claim after the slot outcome: %v", err)
			}
			if a.QueueBase != "" || a.QueueAfter != 0 {
				t.Fatalf("follower must not bind the discarded candidate: base %q after %d", a.QueueBase, a.QueueAfter)
			}
			return
		default:
		}
		lead, err := s.Preview(ctx, w1.ID)
		if err != nil {
			t.Fatal(err)
		}
		if lead.Stage == "verifying" {
			if lead.TestAdmitted != nil && *lead.TestAdmitted {
				t.Fatal("a slow declined placement must never latch admission")
			}
			if _, err := s.ClaimAutomatic(ctx, w2.ID, time.Minute); err == nil {
				t.Fatalf("follower bound during the slow declined placement (guarded samples: %d)", held)
			}
			held++
		}
		time.Sleep(100 * time.Millisecond)
	}
}
