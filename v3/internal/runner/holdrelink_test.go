package runner

// A decided hold whose linked repair went dead and whose re-ask answer is a
// new repair must commission a fresh repair: the goal is never reused for the
// dead one, the decision is recorded as a relink instead of colliding with
// the earlier hold-repair event, and the Coordinator never loops.

import (
	"bufio"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"mainworks.local/v3/internal/ledger"
	"mainworks.local/v3/internal/pgtest"

	"github.com/jackc/pgx/v5"
)

func TestLeadQAHoldDeadRepairRelinked(t *testing.T) {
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
	s, err := ledger.Open(ctx, url, key)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	setAnswer(t, dir, `{"revision":"REV","verdict":"blocked","reason":"Preview fixture unavailable"}`)
	held := holdItem(t, p, s, "Invoice download button")

	// First ask: the Lead commissions a repair.
	answers(`{"action":"repair","diagnosis":"Missing preview fixture","repair_title":"Install the preview fixture","repair_criteria":"The preview fixture serves any candidate"}`)
	if err = p.Supervise(ctx, s); err != nil {
		t.Fatal(err)
	}
	if n := len(prompts()); n != 1 {
		t.Fatalf("the hold prompted %d times", n)
	}
	held, err = s.Preview(ctx, held.ID)
	if err != nil {
		t.Fatal(err)
	}
	dead := held.HoldRepair
	if dead == 0 {
		t.Fatal("no repair commissioned", held)
	}

	// Archive the linked repair: it can never verify live, so the next pass
	// re-asks the Lead.
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = conn.Exec(ctx, "UPDATE mw3_work SET body=jsonb_set(body,'{stage}','\"archived\"') WHERE id=$1", dead); err != nil {
		t.Fatal(err)
	}
	if err := conn.Close(ctx); err != nil {
		t.Fatal(err)
	}

	// The re-ask answers repair: a fresh repair is commissioned, the
	// decision is recorded (as a relink), and the adapter is asked exactly
	// once per pass afterwards, never in a loop.
	answers(`{"action":"repair","diagnosis":"Repair archived","repair_title":"Commission a fresh fixture repair","repair_criteria":"The fresh repair serves any candidate"}`)
	if err = p.Supervise(ctx, s); err != nil {
		t.Fatal("the relink answer could not be recorded:", err)
	}
	got := prompts()
	if n := len(got); n != 2 {
		t.Fatalf("the dead-linked repair was not re-asked exactly once: %d prompts", n)
	}
	after, err := s.Preview(ctx, held.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.HoldRepair == 0 || after.HoldRepair == dead {
		t.Fatalf("a fresh repair was not commissioned: dead %d, now %d", dead, after.HoldRepair)
	}
	var fresh string
	conn, err = pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	if err = conn.QueryRow(ctx, "SELECT body->>'stage' FROM mw3_work WHERE id=$1", after.HoldRepair).Scan(&fresh); err != nil {
		t.Fatal(err)
	}
	if fresh == "archived" {
		t.Fatal("the relinked repair is itself the archived one", after.HoldRepair)
	}
	if err := conn.Close(ctx); err != nil {
		t.Fatal(err)
	}
	// The recorded decision is a relink event at the held epoch, beside the
	// earlier hold-repair event.
	conn, err = pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	var repairs, relinks int
	var detail string
	if err = conn.QueryRow(ctx, `SELECT count(*) FILTER (WHERE action='hold-repair'),
 count(*) FILTER (WHERE action='hold-relink'),
 coalesce((SELECT detail FROM mw3_events WHERE work_id=$1 AND epoch=$2 AND action='hold-relink'),'')
 FROM mw3_events WHERE work_id=$1 AND epoch=$2 AND actor='Lead'`, held.ID, held.Epoch).Scan(&repairs, &relinks, &detail); err != nil {
		t.Fatal(err)
	}
	if err := conn.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if repairs != 1 || relinks != 1 {
		t.Fatalf("expected one hold-repair and one hold-relink event, got repair=%d relink=%d", repairs, relinks)
	}
	if !strings.Contains(detail, "Commissioned repair #"+strconv.FormatInt(after.HoldRepair, 10)) {
		t.Fatal("the relink event does not name the fresh repair:", detail)
	}
	// The hold stays decided and blocked: no further prompt, no re-claim.
	if err = p.Supervise(ctx, s); err != nil {
		t.Fatal(err)
	}
	if n := len(prompts()); n != 2 {
		t.Fatalf("the relinked hold was asked again: %d prompts", n)
	}
	if _, err = s.ClaimHold(ctx, held.ID); !errors.Is(err, ledger.ErrStale) {
		t.Fatal("a decided hold was claimed again:", err)
	}
	if after, err = s.Preview(ctx, held.ID); err != nil || after.Stage != "validation" || after.Attention == "" || after.Epoch != held.Epoch {
		t.Fatal("the validation hold did not survive the relink:", after, err)
	}

	// A second dead repair must not end the chain: archiving the relinked
	// repair and answering with a third repair must record the decision
	// under its own event action (never a uniqueness collision) and link a
	// fresh live repair, with the Coordinator still asking exactly once.
	dead2 := after.HoldRepair
	conn, err = pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = conn.Exec(ctx, "UPDATE mw3_work SET body=jsonb_set(body,'{stage}','\"archived\"') WHERE id=$1", dead2); err != nil {
		t.Fatal(err)
	}
	if err := conn.Close(ctx); err != nil {
		t.Fatal(err)
	}
	answers(`{"action":"repair","diagnosis":"Second repair archived","repair_title":"Commission a third fixture repair","repair_criteria":"The third repair serves any candidate"}`)
	if err = p.Supervise(ctx, s); err != nil {
		t.Fatal("the second relink answer could not be recorded:", err)
	}
	got = prompts()
	if n := len(got); n != 3 {
		t.Fatalf("the second dead repair was not re-asked exactly once: %d prompts", n)
	}
	if after, err = s.Preview(ctx, held.ID); err != nil {
		t.Fatal(err)
	}
	if after.HoldRepair == 0 || after.HoldRepair == dead || after.HoldRepair == dead2 {
		t.Fatalf("a third fresh repair was not commissioned: dead %d and %d, now %d", dead, dead2, after.HoldRepair)
	}
	// Every decision at this epoch kept its own append-only event; no
	// overwriting, no automatic approval, and the epoch never moved.
	conn, err = pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	var actions []string
	if err = conn.QueryRow(ctx, `SELECT array(SELECT action FROM mw3_events WHERE work_id=$1 AND epoch=$2 AND actor='Lead' AND (action='hold-repair' OR action LIKE 'hold-relink%') ORDER BY id)`, held.ID, held.Epoch).Scan(&actions); err != nil {
		t.Fatal(err)
	}
	if err := conn.Close(ctx); err != nil {
		t.Fatal(err)
	}
	want := []string{"hold-repair", "hold-relink", "hold-relink-2"}
	if !slices.Equal(actions, want) {
		t.Fatalf("decision events %v, want %v", actions, want)
	}
	// The hold stays decided and blocked after the second relink: no further
	// prompt, no re-claim, and the validation hold is intact.
	if err = p.Supervise(ctx, s); err != nil {
		t.Fatal(err)
	}
	if n := len(prompts()); n != 3 {
		t.Fatalf("the hold was asked again after the second relink: %d prompts", n)
	}
	if _, err = s.ClaimHold(ctx, held.ID); !errors.Is(err, ledger.ErrStale) {
		t.Fatal("a decided hold was claimed again:", err)
	}
	if after, err = s.Preview(ctx, held.ID); err != nil || after.Stage != "validation" || after.Attention == "" || after.Epoch != held.Epoch {
		t.Fatal("the validation hold did not survive the second relink:", after, err)
	}
}
