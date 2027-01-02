package runner

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"mainworks.local/v3/internal/design"
	"mainworks.local/v3/internal/ledger"
)

// A Builder or Code Reviewer briefing for a UI change carries the principle
// through the existing guidance path; a non-UI change carries nothing extra.
func TestDesignInstruction(t *testing.T) {
	ui := "Show build progress on the dashboard"
	notUI := "Speed up the ledger claim query"

	// Plural criteria must count as UI too: a brief written in ordinary
	// plurals carries the principle like its singular form, and a plural
	// non-UI brief carries nothing extra.
	uiPlural := "Rework the item pages so the decision comes first"
	if !design.TouchesUI(uiPlural) {
		t.Fatal("plural UI criteria not recognised as UI")
	}
	notUIPlural := "Update the operator guides"
	for _, stage := range []struct{ role, base string }{
		{"Builder", builderDocs},
		{"Code Reviewer", reviewerDocs},
	} {
		got := designInstruction(stage.base, stage.role, uiPlural)
		if !strings.Contains(got, design.Principle) {
			t.Fatal(stage.role, "briefing for a plural UI change does not carry the principle")
		}
		if plain := designInstruction(stage.base, stage.role, notUIPlural); plain != stage.base {
			t.Fatal(stage.role, "briefing for a plural non-UI change carries extra text")
		}
		got = designInstruction(stage.base, stage.role, ui)
		if !strings.Contains(got, stage.base) {
			t.Fatal(stage.role, "briefing lost its docs instruction")
		}
		if !strings.Contains(got, design.Principle) || !strings.Contains(got, "No dead ends") {
			t.Fatal(stage.role, "briefing for a UI change does not carry the principle")
		}
		if !strings.Contains(got, "name the rule number") {
			t.Fatal(stage.role, "briefing does not name the broken rule in findings")
		}
		plain := designInstruction(stage.base, stage.role, notUI)
		if plain != stage.base || strings.Contains(plain, design.Principle) {
			t.Fatal(stage.role, "briefing for a non-UI change carries the principle")
		}
	}
	if uiBriefing("Visual QA", ui) == "" || !strings.Contains(design.Briefing("Visual QA"), design.Principle) {
		t.Fatal("visual QA briefing missing")
	}
}

// Browser QA receives the principle only for a UI change: the runner appends
// MW_DESIGN_PRINCIPLE to the wrapper's closed environment, and the wrapper
// forwards it to the driver. A non-UI change sets nothing.
func TestDesignPrincipleEnv(t *testing.T) {
	ui := "Fix the clipped button on the dashboard screen"
	env := designPrincipleEnv(ui, false)
	if len(env) != 1 || !strings.HasPrefix(env[0], "MW_DESIGN_PRINCIPLE=") {
		t.Fatal("browser QA briefing for a UI change misses MW_DESIGN_PRINCIPLE", env)
	}
	brief := strings.TrimPrefix(env[0], "MW_DESIGN_PRINCIPLE=")
	if !strings.Contains(brief, design.Principle) || !strings.Contains(brief, "Browser QA") || !strings.Contains(brief, "name the rule number") {
		t.Fatal("browser QA briefing lost the principle or its role")
	}
	if got := designPrincipleEnv("Speed up the ledger claim query", false); got != nil {
		t.Fatal("browser QA briefing for a non-UI change sets MW_DESIGN_PRINCIPLE", got)
	}
}

// The Builder and Code Reviewer briefings carry the principle for a
// keyword-free scoped UI change, mirroring TestDesignPrincipleForScopeWithout
// Keyword for QA: the Code Reviewer consults the full scope signal (the [UX]
// title mark or a changed path under InteractivePaths via uiScopeHit), the
// Builder at least the [UX] title mark. A non-UI change still carries
// nothing extra for either role.
func TestDesignInstructionForScopeWithoutKeyword(t *testing.T) {
	criteria := "Show invoice totals in euros"
	if design.TouchesUI(criteria) {
		t.Fatal("test criteria unexpectedly match the keyword list")
	}
	for _, stage := range []struct{ role, base string }{
		{"Builder", builderDocs},
		{"Code Reviewer", reviewerDocs},
	} {
		got := scopedInstruction(stage.base, stage.role, criteria, true)
		if !strings.Contains(got, stage.base) {
			t.Fatal(stage.role, "briefing lost its docs instruction")
		}
		if !strings.Contains(got, design.Principle) || !strings.Contains(got, "name the rule number") {
			t.Fatal(stage.role, "briefing for a scoped UI change does not carry the principle")
		}
		plain := scopedInstruction(stage.base, stage.role, criteria, false)
		if plain != stage.base || strings.Contains(plain, design.Principle) {
			t.Fatal(stage.role, "briefing without scope or keyword carries the principle")
		}
	}
}

// A UI change whose criteria carry no listed keyword still gets the
// principle when the runner's stronger scope signal says the change touches
// the interface: browser QA runs only after interactiveScope required it
// through the [UX] title mark or a changed path under InteractivePaths, and
// visual QA checks the same signal. Recorded examples: "Show invoice totals
// in euros", "Rename the Approve label". Without that scope signal the
// keyword list alone still keeps a non-UI change clear.
func TestDesignPrincipleForScopeWithoutKeyword(t *testing.T) {
	criteria := "Show invoice totals in euros"
	if design.TouchesUI(criteria) {
		t.Fatal("test criteria unexpectedly match the keyword list")
	}
	env := designPrincipleEnv(criteria, true)
	if len(env) != 1 || !strings.HasPrefix(env[0], "MW_DESIGN_PRINCIPLE=") {
		t.Fatal("browser QA briefing for a scoped UI change misses MW_DESIGN_PRINCIPLE", env)
	}
	brief := strings.TrimPrefix(env[0], "MW_DESIGN_PRINCIPLE=")
	if !strings.Contains(brief, design.Principle) || !strings.Contains(brief, "name the rule number") {
		t.Fatal("browser QA briefing lost the principle or its rule naming")
	}
	visual := scopedBriefing("Visual QA", criteria, true)
	if !strings.Contains(visual, design.Principle) || !strings.Contains(visual, "Visual QA") {
		t.Fatal("visual QA briefing for a scoped UI change misses the principle")
	}
	if got := scopedBriefing("Visual QA", criteria, false); got != "" {
		t.Fatal("visual QA briefing without scope or keyword carries the principle", got)
	}
	if got := designPrincipleEnv(criteria, false); got != nil {
		t.Fatal("browser QA briefing without scope or keyword sets MW_DESIGN_PRINCIPLE", got)
	}
}

// uiScopeHit against a real repository: a changed path under the project's
// interactive prefixes is the scope signal even when the criteria carry no
// UI keyword; a change outside the prefixes has no signal.
func TestUIScopeHitFromChangedPaths(t *testing.T) {
	rev := func(t *testing.T, in, name string) string {
		t.Helper()
		out, err := exec.Command("git", "-C", in, "rev-parse", name).Output()
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(out))
	}
	dir := t.TempDir()
	repo := filepath.Join(dir, "origin.git")
	work := filepath.Join(dir, "work")
	git := func(in string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = in
		cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null",
			"GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=t@l", "GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=t@l")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatal(args, err, string(out))
		}
	}
	write := func(path, body string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(work, "server", "main.go"), "package main\n")
	write(filepath.Join(work, "web", "app.js"), "console.log('one')\n")
	git(dir, "init", "-q", "--bare", repo)
	git(dir, "init", "-q", "-b", "main", work)
	git(work, "add", ".")
	git(work, "commit", "-qm", "base")
	base := rev(t, work, "HEAD")
	// One commit touching only a file outside the interactive prefixes.
	write(filepath.Join(work, "server", "query.go"), "package main\n")
	git(work, "add", ".")
	git(work, "commit", "-qm", "server")
	server := rev(t, work, "HEAD")
	// Then one touching a file under the interactive prefixes.
	write(filepath.Join(work, "web", "app.js"), "console.log('two')\n")
	git(work, "add", ".")
	git(work, "commit", "-qm", "web")
	head := rev(t, work, "HEAD")
	git(work, "push", "-q", repo, "main")
	p := Project{Repo: repo, InteractivePaths: []string{"web/"}}
	if p.uiScopeHit(t.Context(), ledger.Assignment{Work: ledger.Work{Title: "Show invoice totals in euros", Base: base, Candidate: server}}) {
		t.Fatal("a server-only change hit the interactive scope")
	}
	if !p.uiScopeHit(t.Context(), ledger.Assignment{Work: ledger.Work{Title: "Show invoice totals in euros", Base: base, Candidate: head}}) {
		t.Fatal("a web change under InteractivePaths did not hit the scope")
	}
	// The title mark alone is enough, whatever the changed paths.
	if !p.uiScopeHit(t.Context(), ledger.Assignment{Work: ledger.Work{Title: "[UX] Rename the Approve label", Base: base, Candidate: server}}) {
		t.Fatal("the [UX] title mark did not hit the scope")
	}
	noPaths := p
	noPaths.InteractivePaths = nil
	if noPaths.uiScopeHit(t.Context(), ledger.Assignment{Work: ledger.Work{Title: "Show invoice totals in euros", Base: base, Candidate: head}}) {
		t.Fatal("no prefixes and no title mark produced a scope hit")
	}
}

// The Presidential UX review judges what the change touches: the scope rule
// and the observation format ride the Code Reviewer briefing and the browser
// QA brief. A non-UI change still carries nothing extra.
func TestDesignScopeRuleInBriefings(t *testing.T) {
	criteria := "Show invoice totals in euros"
	got := scopedInstruction(reviewerDocs, "Code Reviewer", criteria, true)
	if !strings.Contains(got, design.ScopeRule) || !strings.Contains(got, designObservationsEnv) {
		t.Fatal("reviewer briefing lost the scope rule or the observations file")
	}
	env := designPrincipleEnv(criteria, true)
	if len(env) != 1 || !strings.Contains(env[0], design.ScopeRule) || !strings.Contains(env[0], `"observations"`) {
		t.Fatal("browser QA brief lost the scope rule or the observation format", env)
	}
	if plain := designInstruction(reviewerDocs, "Code Reviewer", "Speed up the ledger claim query"); strings.Contains(plain, design.ScopeRule) {
		t.Fatal("a non-UI reviewer briefing carries the scope rule")
	}
}

// The Code Reviewer's observations file is read as bounded, untrusted data:
// valid entries are recorded beside the verdict, invalid ones are dropped,
// and the outcome never changes.
func TestReviewerDesignObservations(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, designObservationsFile)
	body := `[{"rule":2,"screen":"Settings","element":"Seven equal buttons"},{"rule":0,"screen":"Settings","element":"x"}]`
	if err := os.WriteFile(path, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	obs := readDesignObservations(path)
	if len(obs) != 1 || obs[0].Rule != 2 || obs[0].Screen != "Settings" {
		t.Fatalf("observations file not read: %+v", obs)
	}
	r := ledger.Result{Outcome: "passed"}
	addDesignObservations(&r, "Code Reviewer", obs)
	if r.Outcome != "passed" || len(r.DesignObservations) != 1 || !strings.Contains(r.Detail, "rule 2 · Settings") {
		t.Fatalf("observation not recorded beside the verdict: %+v", r)
	}
	if got := readDesignObservations(filepath.Join(dir, "missing")); got != nil {
		t.Fatal("a missing file produced observations", got)
	}
}
