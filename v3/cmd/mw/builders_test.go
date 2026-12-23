package main

// TestExtendBuilders drives the real mw CLI on a disposable Git main and
// PostgreSQL with unfinished work and a fake Codex Builder account. After the
// enrollment two sessions claim work concurrently under different Builder
// accounts. Run it with
//   MW_REQUIRE_DATABASE_TESTS=1 go test -count=1 -run TestExtendBuilders -v ./cmd/mw

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"mainworks.local/v3/internal/ledger"
	"mainworks.local/v3/internal/pgtest"
	"mainworks.local/v3/internal/runner"
)

func ebKey(t *testing.T, path string) string {
	t.Helper()
	_, key, err := runner.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	return key
}

// ebBound reports whether the ledger currently accepts key for repo.
func ebBound(t *testing.T, db, repo, key string) bool {
	t.Helper()
	s, err := ledger.Open(t.Context(), db, key)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	err = s.Bind(t.Context(), repo)
	if err != nil && !strings.Contains(err.Error(), "unfinished work under a different policy") {
		t.Fatal(key, err)
	}
	return err == nil
}

// ebHistory counts recorded swaps from old to next, read through a store bound with key.
func ebHistory(t *testing.T, db, repo, key, old, next string) int {
	t.Helper()
	s, err := ledger.Open(t.Context(), db, key)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err = s.Bind(t.Context(), repo); err != nil {
		t.Fatal(err)
	}
	n, err := s.PolicyHistory(t.Context(), old, next)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

type ebSnapshot struct {
	Stage, Reason                          string
	Epoch                                  int64
	Retries, Failures, Priority, Conflicts int
	Builders                               []string
	Needs                                  []int64
}

func ebSnap(w ledger.Work) ebSnapshot {
	return ebSnapshot{Stage: w.Stage, Reason: w.Reason, Epoch: int64(w.Epoch), Retries: w.Retries, Failures: w.Failures,
		Priority: w.Priority, Conflicts: w.Conflicts, Builders: slices.Clone(w.Builders), Needs: slices.Clone(w.Needs)}
}

func ebEqual(a, b ebSnapshot) bool {
	return a.Stage == b.Stage && a.Reason == b.Reason && a.Epoch == b.Epoch && a.Retries == b.Retries && a.Failures == b.Failures &&
		a.Priority == b.Priority && a.Conflicts == b.Conflicts && slices.Equal(a.Builders, b.Builders) && slices.Equal(a.Needs, b.Needs)
}

func TestExtendBuilders(t *testing.T) {
	db := pgtest.URL(t)
	ctx := t.Context()
	dir := t.TempDir()
	goTool, err := exec.LookPath("go")
	if err != nil {
		goTool = filepath.Join(runtime.GOROOT(), "bin", "go")
	}
	bin := filepath.Join(dir, "mw")
	if out, err := exec.Command(goTool, "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build mw: %v\n%s", err, out)
	}
	home, log, adapters, seed := filepath.Join(dir, "home"), filepath.Join(dir, "log"), filepath.Join(dir, "adapters"), filepath.Join(dir, "seed")
	for _, d := range []string{home, log, adapters, seed} {
		if err = os.MkdirAll(d, 0700); err != nil {
			t.Fatal(err)
		}
	}
	cli := leadCLI{bin: bin, db: db, home: home}
	repo := filepath.Join(dir, "repo.git")
	lmGit(t, seed, "init", "-q", "-b", "main")
	lmWrite(t, filepath.Join(seed, "README"), "Builder enrollment fixture\n", 0600)
	lmGit(t, seed, "add", ".")
	lmGit(t, seed, "-c", "user.name=Seed", "-c", "user.email=seed@localhost", "-c", "commit.gpgsign=false", "commit", "-qm", "Seed")
	lmGit(t, dir, "clone", "-q", "--bare", seed, repo)
	base := lmGit(t, repo, "rev-parse", "refs/heads/main")

	current := filepath.Join(dir, "current-release")
	expand := strings.NewReplacer("@LOG@", lmQuote(log), "@CURRENT@", lmQuote(current))
	scripts := map[string]string{
		"planner": `goal=$(cat)
printf '[{"title":"%s one","criteria":"Add a marker file.","priority":1,"feature":0,"needs":[]},{"title":"%s two","criteria":"Add another marker file.","priority":2,"feature":0,"needs":[]}]\n' "$goal" "$goal"
`,
		// The fake Codex adapter: one Builder script, the account picks the harness.
		// While the rendezvous file exists, each session waits until both have started.
		"builder": `printf 'builder %s %s\n' "$MW_ACCOUNT" "${MW_HARNESS:-unknown}" >> @LOG@/accounts
if test -e @LOG@/rendezvous; then
	touch @LOG@/started-"$MW_ACCOUNT"
	i=0
	while test "$(ls @LOG@ | grep -c '^started-')" -lt 2 && test "$i" -lt 300; do
		sleep 0.1
		i=$((i + 1))
	done
	if test "$(ls @LOG@ | grep -c '^started-')" -ge 2; then
		printf '%s\n' "$MW_ACCOUNT" >> @LOG@/overlap
	fi
fi
f=$(mktemp "built-by-$MW_ACCOUNT.XXXXXX")
printf 'built by %s\n' "$MW_ACCOUNT" > "$f"
git add "$f"
git -c user.name=Builder -c user.email=builder@localhost -c commit.gpgsign=false commit -qm "$MW_TITLE"
`,
		"test-runner": `echo tests pass
`,
		"review": `printf 'review %s -\n' "$MW_ACCOUNT" >> @LOG@/accounts
`,
		"validate": `echo validated
`,
		"deploy": `git rev-parse HEAD > @CURRENT@
cat @CURRENT@ > "$MW_OBSERVED_REVISION"
`,
		"live": `cat @CURRENT@ >> @LOG@/live
cat @CURRENT@ > "$MW_OBSERVED_REVISION"
`,
	}
	for name, body := range scripts {
		lmWrite(t, filepath.Join(adapters, name), "#!/bin/sh\nset -eu\n"+expand.Replace(body), 0700)
	}
	registry := filepath.Join(dir, "status.json")
	host, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	until := time.Now().Add(2 * time.Hour)
	blue := runner.Account{Host: host, Roles: []string{"worker"}, State: "available", Slots: 1, ValidUntil: until,
		Agents: map[string]runner.AgentSetup{"worker": {Harness: "claude-code", Model: "opus"}}}
	gold := blue
	gold.Roles = []string{"reviewer"}
	gold.Agents = map[string]runner.AgentSetup{"reviewer": {Harness: "claude-code", Model: "opus"}}
	red := blue
	red.Agents = map[string]runner.AgentSetup{"worker": {Harness: "codex", Model: "gpt-5"}}
	spent := blue
	spent.State = "exhausted"
	raw, err := json.Marshal(map[string]runner.Account{"blue": blue, "gold": gold, "red": red, "spent": spent})
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(registry, raw, 0600); err != nil {
		t.Fatal(err)
	}
	config := map[string]any{"Repo": repo, "Seconds": 60, "BuilderAccounts": []string{"blue"}, "ReviewAccounts": []string{"gold"}, "Registry": registry}
	for key, name := range map[string]string{"Builder": "builder", "TestRunner": "test-runner", "Review": "review", "Validate": "validate", "Deploy": "deploy", "Live": "live"} {
		config[key] = lmQuote(filepath.Join(adapters, name))
	}
	writeProject := func(name string, builders []string, edit func(map[string]any)) string {
		c := map[string]any{}
		for k, v := range config {
			c[k] = v
		}
		c["BuilderAccounts"] = builders
		if edit != nil {
			edit(c)
		}
		data, err := json.MarshalIndent(c, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(dir, name+".json")
		lmWrite(t, path, string(data), 0600)
		return path
	}
	project := writeProject("project", []string{"blue"}, nil)
	next := writeProject("project-red", []string{"blue", "red"}, nil)
	ghost := writeProject("project-ghost", []string{"blue", "ghost"}, nil)
	exhausted := writeProject("project-spent", []string{"blue", "spent"}, nil)
	tampered := writeProject("project-tampered", []string{"blue", "red"}, func(c map[string]any) { c["Builder"] = lmQuote(filepath.Join(adapters, "test-runner")) })
	reviewerToo := writeProject("project-reviewer", []string{"blue", "red"}, func(c map[string]any) { c["ReviewAccounts"] = []string{"gold", "red"} })
	oldKey, nextKey := ebKey(t, project), ebKey(t, next)
	planner := filepath.Join(adapters, "planner")

	// Two independent planned items are unfinished work.
	var ids []int64
	if err = json.Unmarshal([]byte(cli.must(t, project, planner, "goal", "Markers")), &ids); err != nil || len(ids) != 2 {
		t.Fatalf("expected two planned items: %v %v", ids, err)
	}

	// A claimed session is in flight while the project is paused.
	store, err := ledger.Open(ctx, db, oldKey)
	if err != nil {
		t.Fatal(err)
	}
	if err = store.Bind(ctx, repo); err != nil {
		t.Fatal(err)
	}
	a, err := store.Claim(ctx, ids[0], time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	cli.must(t, project, "", "pause")
	if _, errOut, err := cli.run(t, project, "", "extend-builders", next); err == nil || !strings.Contains(errOut, "wait until no assignment is active") {
		t.Fatalf("enrolled during an active assignment: %v\n%s", err, errOut)
	}
	if err = store.Finish(ctx, a, ledger.Result{Outcome: "retry", Detail: "drained for enrollment"}); err != nil {
		t.Fatal(err)
	}
	store.Close()

	before := map[int64]ebSnapshot{}
	for _, id := range ids {
		_, w := cli.work(t, project, id)
		before[id] = ebSnap(w)
	}
	unchanged := func(path string) {
		t.Helper()
		for _, id := range ids {
			if _, w := cli.work(t, path, id); !ebEqual(ebSnap(w), before[id]) {
				t.Fatalf("work %d changed: %+v, was %+v", id, ebSnap(w), before[id])
			}
		}
	}

	// Rejections leave the binding, history and every item untouched.
	for _, c := range []struct{ path, want string }{
		{tampered, "changes more than appending BuilderAccounts"},
		{reviewerToo, "changes more than appending BuilderAccounts"},
		{ghost, "has no registry record"},
		{exhausted, "is not currently available"},
	} {
		if _, errOut, err := cli.run(t, project, "", "extend-builders", c.path); err == nil || !strings.Contains(errOut, c.want) {
			t.Fatalf("accepted %s: %v\n%s", c.path, err, errOut)
		}
	}
	if !ebBound(t, db, repo, oldKey) || ebBound(t, db, repo, nextKey) {
		t.Fatal("the binding moved on a rejected enrollment")
	}
	if n := ebHistory(t, db, repo, oldKey, oldKey, nextKey); n != 0 {
		t.Fatal("a rejected enrollment recorded history", n)
	}
	unchanged(project)

	// Enroll the fake Codex account append-only.
	out := cli.must(t, project, "", "extend-builders", next)
	if !strings.Contains(out, "Added Builder aliases red") || !strings.Contains(out, "mw resume") {
		t.Fatalf("extend-builders output %q", out)
	}
	if !ebBound(t, db, repo, nextKey) || ebBound(t, db, repo, oldKey) {
		t.Fatal("the new project is not the only bound policy")
	}
	if n := ebHistory(t, db, repo, nextKey, oldKey, nextKey); n != 1 {
		t.Fatalf("policy history rows %d", n)
	}
	unchanged(next)

	// Resume, then two sessions claim the two queued items at the same time.
	// Each holds its account until both have started, so the accounts must differ.
	cli.must(t, next, "", "resume")
	rendezvous := filepath.Join(log, "rendezvous")
	lmWrite(t, rendezvous, "", 0600)
	type outcome struct {
		out, errOut string
		err         error
	}
	results := make([]outcome, len(ids))
	var wg sync.WaitGroup
	for i, id := range ids {
		wg.Add(1)
		go func() {
			defer wg.Done()
			out, errOut, err := cli.run(t, next, "", "step", strconv.FormatInt(id, 10))
			results[i] = outcome{out, errOut, err}
		}()
	}
	wg.Wait()
	for i, r := range results {
		if r.err != nil {
			t.Fatalf("concurrent step %d: %v\n%s\n%s", ids[i], r.err, r.out, r.errOut)
		}
	}
	overlap := lmLines(t, filepath.Join(log, "overlap"))
	slices.Sort(overlap)
	if !slices.Equal(overlap, []string{"blue", "red"}) {
		t.Fatalf("the two sessions did not build at the same time under distinct accounts: %v", overlap)
	}
	if err = os.Remove(rendezvous); err != nil {
		t.Fatal(err)
	}
	for _, id := range ids {
		if _, w := cli.work(t, next, id); w.Stage == "ready" || w.Stage == "building" {
			t.Fatalf("work %d still unbuilt after its concurrent session: %+v", id, w)
		}
	}

	// Deliver the queued work and one more goal through every gate.
	var more []int64
	if err = json.Unmarshal([]byte(cli.must(t, next, planner, "goal", "More markers")), &more); err != nil || len(more) != 2 {
		t.Fatalf("second goal: %v %v", more, err)
	}
	all := append(slices.Clone(ids), more...)
	for _, id := range all {
		cli.must(t, next, "", "run", strconv.FormatInt(id, 10))
	}
	head := lmGit(t, repo, "rev-parse", "refs/heads/main")
	if head == base {
		t.Fatal("nothing merged")
	}
	for _, id := range all {
		if _, w := cli.work(t, next, id); w.Stage != "live" {
			t.Fatalf("work %d not live: %+v", id, w)
		}
	}
	// Each account built with the harness its registry record names.
	harness := map[string]string{"blue": "claude-code", "red": "codex"}
	var builders, reviewers []string
	for _, line := range lmLines(t, filepath.Join(log, "accounts")) {
		f := strings.Fields(line)
		if len(f) != 3 {
			t.Fatalf("account log line %q", line)
		}
		if f[0] != "builder" {
			reviewers = append(reviewers, f[1])
			continue
		}
		builders = append(builders, f[1])
		if want, ok := harness[f[1]]; !ok || f[2] != want {
			t.Fatalf("Builder %s ran with harness %s, want %q", f[1], f[2], want)
		}
	}
	if !slices.Contains(builders, "blue") || !slices.Contains(builders, "red") {
		t.Fatalf("the enrolled Codex account never built: %v", builders)
	}
	if len(reviewers) == 0 || slices.ContainsFunc(reviewers, func(r string) bool { return r != "gold" }) {
		t.Fatalf("review independence broken: %v", reviewers)
	}
	if live := lmLines(t, filepath.Join(log, "live")); !slices.Contains(live, head) {
		t.Fatalf("live evidence lacks the merged revision %s: %v", head, live)
	}
}
