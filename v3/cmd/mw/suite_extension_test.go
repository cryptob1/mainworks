package main

import (
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"mainworks.local/v3/internal/ledger"
	"mainworks.local/v3/internal/pgtest"
	"mainworks.local/v3/internal/runner"
)

func TestExtendSuites(t *testing.T) {
	ctx, db := t.Context(), pgtest.URL(t)
	_, path, key, closeStore := testLanesBoundProject(t, ctx, db)
	defer closeStore()
	t.Setenv("MW_DATABASE_URL", db)
	t.Setenv("MW_PROJECT", path)
	add := func(p *runner.Project) {
		p.TestFlows = map[string]runner.TestFlow{"go": {Suites: []string{"go-unit", "go-integration"}}}
		p.ReuseSuites = []string{"go-unit"}
	}
	next := testLanesWrite(t, path, add, nil)
	p, newKey, err := runner.Load(next)
	if err != nil {
		t.Fatal(err)
	}
	s, err := ledger.Open(ctx, db, key)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err = s.Bind(ctx, p.Repo); err != nil {
		t.Fatal(err)
	}
	admin, err := pgx.Connect(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close(ctx)
	w, err := s.Create(ctx, "parked submission", "keep its history", 0, 1)
	if err != nil {
		t.Fatal(err)
	}
	refuse := func(file, reason string) {
		t.Helper()
		err := run([]string{"extend-suites", file})
		if err == nil || !strings.Contains(err.Error(), reason) {
			t.Fatalf("expected refusal containing %q, got %v", reason, err)
		}
		if got, err := s.BoundPolicy(ctx, p.Repo); err != nil || got != key {
			t.Fatal("binding changed", got, err)
		}
		if n, err := s.PolicyHistory(ctx, key, newKey); err != nil || n != 0 {
			t.Fatal("unexpected history", n, err)
		}
	}
	refuse(next, "pause the project")
	a, err := s.Claim(ctx, w.ID, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Pause(ctx, true); err != nil {
		t.Fatal(err)
	}
	refuse(next, "no assignment is active")
	if err = s.Finish(ctx, a, ledger.Result{Outcome: "retry", Detail: "interrupted"}); err != nil {
		t.Fatal(err)
	}
	for _, change := range []func(*runner.Project){
		func(p *runner.Project) { p.Repo = t.TempDir() },
		func(p *runner.Project) { p.TestRunner = "true" },
		func(p *runner.Project) { p.Validate = "true" },
		func(p *runner.Project) { p.Review = "true" },
		func(p *runner.Project) { p.Deploy = "true" },
		func(p *runner.Project) { p.Preflight = "true" },
		func(p *runner.Project) { p.BuilderSnapshots = true },
		func(p *runner.Project) { p.TestRunnerNested = "/private/nested" },
	} {
		bad := testLanesWrite(t, path, func(p *runner.Project) { add(p); change(p) }, nil)
		refuse(bad, "changes more than")
	}
	refuse(path, "first TestFlows")
	refuse(testLanesWrite(t, path, func(p *runner.Project) {
		add(p)
		p.ReuseSuites = []string{"undeclared"}
	}, nil), "ReuseSuites")
	data, err := os.ReadFile(next)
	if err != nil {
		t.Fatal(err)
	}
	var raw map[string]any
	if err = json.Unmarshal(data, &raw); err != nil {
		t.Fatal(err)
	}
	raw["FutureProtection"] = true
	data, _ = json.Marshal(raw)
	bad := next + ".bad"
	if err = os.WriteFile(bad, data, 0600); err != nil {
		t.Fatal(err)
	}
	refuse(bad, "changes more than")
	for _, body := range []string{
		`{"stage":"verifying"}`, `{"stage":"review"}`, `{"stage":"validation"}`, `{"stage":"approved"}`,
		`{"stage":"merged"}`, `{"stage":"released"}`, `{"stage":"queued","candidate":"old"}`,
		`{"stage":"queued","attention":"QA blocked","candidate":"old"}`,
		`{"stage":"validation","attention":"QA blocked","candidate":"old"}`,
		`{"stage":"rework","failed_release":"old"}`, `{"stage":"ready","publish_order":1}`,
		`{"stage":"rework","repairs":1}`, `{"stage":"queued","recheck":true}`,
	} {
		var id int64
		if err = admin.QueryRow(ctx, `INSERT INTO mw3_work(project,body) VALUES($1,$2::jsonb) RETURNING id`, key, body).Scan(&id); err != nil {
			t.Fatal(err)
		}
		refuse(next, "pending candidates")
		if strings.Contains(body, "attention") {
			holds, err := s.HoldCandidates(ctx)
			if err != nil || len(holds) != 1 || !holds[0].Held() || holds[0].Candidate != "old" {
				t.Fatal("expected an unresolved candidate QA hold", holds, err)
			}
		}
		if _, err = admin.Exec(ctx, `UPDATE mw3_work SET body=jsonb_set(body,'{stage}','"archived"') WHERE id=$1`, id); err != nil {
			t.Fatal(err)
		}
	}
	// Match migrate.copyWork's history-only projection. Source holds and
	// heads live under legacy, never in the runnable candidate fields.
	tag, err := admin.Exec(ctx, `INSERT INTO mw3_work(project,body)
 SELECT $1,jsonb_build_object('stage',CASE WHEN n<=110 THEN 'held' ELSE 'archived' END,
   'reason','Imported history only','legacy',jsonb_build_object('key','old-'||n,
   'stage',CASE WHEN n<=110 THEN 'blocked' ELSE 'done' END,'head','old',
   'hold',CASE WHEN n<=110 THEN jsonb_build_object('reason','historical') END))
 FROM generate_series(1,5970) AS n`, key)
	if err != nil || tag.RowsAffected() != 5970 {
		t.Fatal("history fixture", tag, err)
	}
	if _, err = admin.Exec(ctx, `INSERT INTO mw3_work(project,body) VALUES
 ($1,'{"stage":"queued","attention":"parked before testing","head":"submission","failures":9,"epoch":42,"builders":["builder"]}')`, key); err != nil {
		t.Fatal(err)
	}
	holds, err := s.HoldCandidates(ctx)
	if err != nil || len(holds) != 1 || !holds[0].Held() || holds[0].Candidate != "" {
		t.Fatal("history confused with a parked QA hold", holds, err)
	}
	t.Log("PostgreSQL refused retained QA candidates, outstanding releases and repairs. Checking 5860 archived records, 110 historical holds and parked work.")
	before, err := s.State(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err = run([]string{"extend-suites", next}); err != nil {
		t.Fatal(err)
	}
	if err = run([]string{"extend-suites", next}); err == nil || !strings.Contains(err.Error(), "bound policy differs") {
		t.Fatal("stale extension", err)
	}
	if n, err := s.PolicyHistory(ctx, key, newKey); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	after, err := s.State(ctx)
	if err != nil || !after.Paused || !reflect.DeepEqual(before.Work, after.Work) || !reflect.DeepEqual(before.Events, after.Events) {
		t.Fatal("changed work, events or pause", err)
	}
	if err = s.Bind(ctx, p.Repo); err == nil {
		t.Fatal("ordinary Bind accepted the old policy")
	}
	if _, _, _, err = runner.SuiteExtension(next, path); err == nil {
		t.Fatal("removed existing suites")
	}
}
