package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"mainworks.local/v3/internal/ledger"
	"mainworks.local/v3/internal/pgtest"
	"mainworks.local/v3/internal/runner"
)

// incidentTemplate is the exact installed approved snapshot-check command
// from OpenSDR 279 event 6302 (finding 137, real bytes per finding 141): the
// trusted tar / full-check /
// tee producer pipeline ends in || exit 1 under the standalone directive
// `set -euo pipefail`, identical in both snapshot checks.
// repairStatusHandler is the only accepted replacement status handler; it
// mirrors runner.checkStatusHandler so this test pins the exact text an
// operator must ship.
const incidentTemplate = `set -euo pipefail
cd "$MW_CHECKOUT" || exit 1
tar -cf - . | "$root/full-check" "$MW_ID" "$base" "$MW_REVISION" |& tee "$log" || exit 1
verify "$MW_ID" || exit 1
`
const repairStatusHandler = `|| { codes=("${PIPESTATUS[@]}"); (( codes[0] == 0 && codes[2] == 0 && codes[1] == 1 )) && exit 1; exit 75; }`

func repaired(command string) string {
	return strings.Replace(command, `"$MW_REVISION" |& tee "$log" || exit 1`,
		`"$MW_REVISION" |& tee "$log" `+repairStatusHandler, 1)
}

// repairStatusWrite derives a project file with the given snapshot checks.
func repairStatusWrite(t *testing.T, repo, preflight, name string) (file, key string) {
	t.Helper()
	p := runner.Project{
		Repo:       repo,
		Seconds:    600,
		Builder:    "exit 0",
		TestRunner: "exit 0",
		Review:     "exit 0",
		Validate:   "exit 0",
		Deploy:     "exit 0",
		Live:       "exit 0",
		RepairLive: true,
		Preflight:  preflight,
		PostMerge:  preflight,
	}
	data, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	file = filepath.Join(t.TempDir(), name+".json")
	if err = os.WriteFile(file, data, 0600); err != nil {
		t.Fatal(err)
	}
	_, key, err = runner.Load(file)
	if err != nil {
		t.Fatal(err)
	}
	return file, key
}

func TestRepairCheckStatus(t *testing.T) {
	db := pgtest.URL(t)
	ctx := t.Context()
	repo := filepath.Join(t.TempDir(), "repo.git")
	if out, err := exec.Command("git", "init", "--bare", "-b", "main", repo).CombinedOutput(); err != nil {
		t.Fatalf("git init: %s %v", out, err)
	}
	incidentPath, incidentKey := repairStatusWrite(t, repo, incidentTemplate, "incident")
	nextPath, newKey := repairStatusWrite(t, repo, repaired(incidentTemplate), "repaired")
	if incidentKey == newKey {
		t.Fatal("fixture keys must differ")
	}
	t.Setenv("MW_DATABASE_URL", db)
	t.Setenv("MW_PROJECT", incidentPath)

	s, err := ledger.Open(ctx, db, incidentKey)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err = s.Bind(ctx, repo); err != nil {
		t.Fatal(err)
	}
	admin, err := pgx.Connect(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close(ctx)
	project := func() string {
		t.Helper()
		var project string
		if err = admin.QueryRow(ctx, "SELECT project FROM mw3_projects WHERE repo=$1", repo).Scan(&project); err != nil {
			t.Fatal(err)
		}
		return project
	}
	refuse := func(file, reason string) {
		t.Helper()
		err := run([]string{"repair-check-status", file})
		if err == nil || !strings.Contains(err.Error(), reason) {
			t.Fatalf("expected refusal containing %q, got %v", reason, err)
		}
		if got, err := s.BoundPolicy(ctx, repo); err != nil || got != incidentKey {
			t.Fatal("binding changed", got, err)
		}
		if n, err := s.PolicyHistory(ctx, incidentKey, newKey); err != nil || n != 0 {
			t.Fatal("unexpected history", n, err)
		}
	}

	// Unpaused refusal: the migration is refused while the project is live,
	// before any ledger touch, and the binding stays on the incident key.
	refuse(nextPath, "pause the project first")

	// The paused, idle and fully drained safeguards apply.
	if err = s.Pause(ctx, true); err != nil {
		t.Fatal(err)
	}

	// Unrelated template rewrites and a one-sided transition stay refused
	// before any ledger touch.
	badPath, _ := repairStatusWrite(t, repo, repaired(incidentTemplate)+"\necho tuned", "bad")
	refuse(badPath, "only the reviewed snapshot-check status-handler transition")
	singlePath, _, _, _ := oneSided(t, repo)
	refuse(singlePath, "only the reviewed snapshot-check status-handler transition")

	var workID int64
	if err = admin.QueryRow(ctx, `INSERT INTO mw3_work(project,body,expires)
 VALUES($1,'{"stage":"queued"}',clock_timestamp()+interval '1 minute') RETURNING id`, project()).Scan(&workID); err != nil {
		t.Fatal(err)
	}
	if err = s.RepairCheckStatus(ctx, repo, incidentKey, newKey); err == nil || !strings.Contains(err.Error(), "no assignment is active") {
		t.Fatal("migration during an active lease", err)
	}
	if _, err = admin.Exec(ctx, `UPDATE mw3_work SET expires=clock_timestamp()-interval '1 hour' WHERE id=$1`, workID); err != nil {
		t.Fatal(err)
	}
	if _, err = admin.Exec(ctx, `INSERT INTO mw3_work(project,body) VALUES($1,'{"stage":"verifying"}')`, project()); err != nil {
		t.Fatal(err)
	}
	if err = s.RepairCheckStatus(ctx, repo, incidentKey, newKey); err == nil || !strings.Contains(err.Error(), "pending candidates") {
		t.Fatal("migration with unfinished work", err)
	}
	if _, err = admin.Exec(ctx, `UPDATE mw3_work SET body=jsonb_set(body,'{stage}','"archived"') WHERE body->>'stage'='verifying'`); err != nil {
		t.Fatal(err)
	}
	// Archived-only history never holds the drain.
	if _, err = admin.Exec(ctx, `INSERT INTO mw3_work(project,body) VALUES($1,'{"stage":"archived","reason":"imported"}')`, project()); err != nil {
		t.Fatal(err)
	}
	before, err := s.State(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err = run([]string{"repair-check-status", nextPath}); err != nil {
		t.Fatal(err)
	}
	if err = run([]string{"repair-check-status", nextPath}); err == nil || !strings.Contains(err.Error(), "bound policy differs") {
		t.Fatal("stale migration replayed", err)
	}
	if got, err := s.BoundPolicy(ctx, repo); err != nil || got != newKey {
		t.Fatal("binding not swapped", got, err)
	}
	if n, err := s.PolicyHistory(ctx, incidentKey, newKey); err != nil || n != 1 {
		t.Fatal("history not recorded", n, err)
	}
	var note string
	if err = admin.QueryRow(ctx, `SELECT note FROM mw3_policy_history WHERE old_policy=$1 AND new_policy=$2`, incidentKey, newKey).Scan(&note); err != nil || note != "repair-check-status" {
		t.Fatal("note", note, err)
	}
	after, err := s.State(ctx)
	if err != nil || !after.Paused || !reflect.DeepEqual(before.Work, after.Work) || !reflect.DeepEqual(before.Events, after.Events) {
		t.Fatal("changed work, events or pause", err)
	}
	// extend-checks keeps refusing replacements of existing checks under the
	// extended policy: the bound project already carries both checks.
	againPath, _ := repairStatusWrite(t, repo, repaired(incidentTemplate)+"\necho more", "again")
	t.Setenv("MW_PROJECT", nextPath)
	if err = run([]string{"extend-checks", againPath}); err == nil || !strings.Contains(err.Error(), "only new Preflight or PostMerge checks may be added") {
		t.Fatal("extend-checks accepted a replacement", err)
	}

	// CLI rollback on the same paused, drained ledger: the exact reverse
	// swap is accepted through the same command, records its own history
	// row naming both digests, and leaves work, events and pause untouched.
	rbw := func(file string) string {
		t.Helper()
		state, err := s.State(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err = run([]string{"repair-check-status", file}); err != nil {
			t.Fatal(err)
		}
		after, err := s.State(ctx)
		if err != nil || !after.Paused || !reflect.DeepEqual(state.Work, after.Work) || !reflect.DeepEqual(state.Events, after.Events) {
			t.Fatal("rollback changed work, events or pause", err)
		}
		got, err := s.BoundPolicy(ctx, repo)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	t.Setenv("MW_PROJECT", nextPath)
	if got := rbw(incidentPath); got != incidentKey {
		t.Fatal("CLI rollback did not restore the incident binding", got)
	}
	if n, err := s.PolicyHistory(ctx, newKey, incidentKey); err != nil || n != 1 {
		t.Fatal("rollback history not recorded", n, err)
	}
	var rbNote string
	if err = admin.QueryRow(ctx, `SELECT note FROM mw3_policy_history WHERE old_policy=$1 AND new_policy=$2`, newKey, incidentKey).Scan(&rbNote); err != nil || rbNote != "repair-check-status" {
		t.Fatal("rollback note", rbNote, err)
	}
	// Roll forward again: the migration is exact and repeatable in both
	// directions on the drained ledger. The current process file is the
	// restored incident policy after the rollback.
	t.Setenv("MW_PROJECT", incidentPath)
	if got := rbw(nextPath); got != newKey {
		t.Fatal("re-migration did not restore the repaired binding", got)
	}
}

// oneSided builds a proposal that repairs only the Preflight check.
func oneSided(t *testing.T, repo string) (string, string, string, string) {
	t.Helper()
	p := runner.Project{Repo: repo, Seconds: 600, Builder: "exit 0", TestRunner: "exit 0", Review: "exit 0", Validate: "exit 0", Deploy: "exit 0", Live: "exit 0", RepairLive: true, Preflight: repaired(incidentTemplate), PostMerge: incidentTemplate}
	data, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "onesided.json")
	if err = os.WriteFile(file, data, 0600); err != nil {
		t.Fatal(err)
	}
	_, key, err := runner.Load(file)
	if err != nil {
		t.Fatal(err)
	}
	return file, key, "", ""
}
