package main

// Offline tests for mw docs plan: disposable Git repositories only, no
// provider, account, database or network.

import (
	"encoding/json"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func docsGitT(t *testing.T, repo string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", repo, "-c", "commit.gpgsign=false"}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=Test", "GIT_AUTHOR_EMAIL=test@localhost", "GIT_COMMITTER_NAME=Test", "GIT_COMMITTER_EMAIL=test@localhost")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %s: %v", args, out, err)
	}
	return strings.TrimSpace(string(out))
}

// docsFixture commits files and symlinks to a new repository and returns it
// with the commit of main.
func docsFixture(t *testing.T, files, links map[string]string) (string, string) {
	t.Helper()
	repo := filepath.Join(t.TempDir(), "source")
	if err := os.MkdirAll(repo, 0o700); err != nil {
		t.Fatal(err)
	}
	docsGitT(t, repo, "init", "-q", "-b", "main")
	for name, body := range files {
		target := filepath.Join(repo, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(target, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for name, dest := range links {
		target := filepath.Join(repo, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(dest, target); err != nil {
			t.Fatal(err)
		}
	}
	docsGitT(t, repo, "add", "-A")
	docsGitT(t, repo, "commit", "-q", "--allow-empty", "-m", "fixture")
	return repo, docsGitT(t, repo, "rev-parse", "main")
}

// docsOutput reads every output file and checks that the plan is private.
func docsOutput(t *testing.T, dir string) map[string]string {
	t.Helper()
	all := map[string]string{}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		want := os.FileMode(0o600)
		if d.IsDir() {
			want = 0o700
		}
		if info.Mode().Perm() != want {
			t.Errorf("%s has mode %v, want %v", rel, info.Mode().Perm(), want)
		}
		if d.IsDir() {
			return nil
		}
		data, err := os.ReadFile(p)
		all[filepath.ToSlash(rel)] = string(data)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return all
}

func docsEntryOf(t *testing.T, plan docsPlan, key string) docsEntry {
	t.Helper()
	for _, e := range plan.Documents {
		if e.Key == key {
			return e
		}
	}
	t.Fatalf("no %s entry", key)
	return docsEntry{}
}

func docsContains(t *testing.T, text, name string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(text, w) {
			t.Errorf("%s lacks %q:\n%s", name, w, text)
		}
	}
}

func docsSame(t *testing.T, a, b map[string]string) {
	t.Helper()
	if len(a) != len(b) {
		t.Fatalf("%d files, then %d", len(a), len(b))
	}
	for name, text := range a {
		if b[name] != text {
			t.Errorf("%s differs between runs", name)
		}
	}
}

// An empty project gets a draft for every guide, with its unknowns marked.
func TestDocsPlanEmptyProject(t *testing.T) {
	repo, rev := docsFixture(t, nil, nil)
	out := filepath.Join(t.TempDir(), "plan")
	plan, _, err := planDocs(t.Context(), repo, rev, out)
	if err != nil {
		t.Fatal(err)
	}
	all := docsOutput(t, out)
	for _, name := range []string{"plan.md", "plan.json", "drafts/AGENTS.md", "drafts/docs/product.md", "drafts/docs/DESIGN.md", "drafts/docs/SECURITY.md", "drafts/docs/architecture.md", "drafts/docs/workflows.md", "drafts/docs/invariants.md", "drafts/docs/decisions/README.md"} {
		if _, ok := all[name]; !ok {
			t.Errorf("missing %s", name)
		}
	}
	for _, e := range plan.Documents {
		if e.State != "draft" || len(e.Unknowns) == 0 || !strings.HasPrefix(e.Owner, "UNKNOWN:") {
			t.Errorf("%s: state %s, owner %q, unknowns %v", e.Key, e.State, e.Owner, e.Unknowns)
		}
	}
	docsContains(t, all["drafts/docs/workflows.md"], "workflows draft", "UNKNOWN: no build or test command", "UNKNOWN: no committed test files")
	docsContains(t, all["drafts/docs/DESIGN.md"], "the President of the United States with a large staff of assistants", "UNKNOWN: one concrete example of rule 1", "UNKNOWN: one concrete example of rule 8")
	docsContains(t, all["drafts/AGENTS.md"], "index draft", "[Product](docs/product.md)", "[Decisions](docs/decisions/)")
	docsContains(t, all["plan.md"], "plan", rev, "## Unknowns", "mw add", "mw guidance", "Daily 10")
	var saved docsPlan
	if err = json.Unmarshal([]byte(all["plan.json"]), &saved); err != nil || saved.Revision != rev || len(saved.Documents) != 8 {
		t.Fatal("plan.json", saved.Revision, len(saved.Documents), err)
	}
}

// A migrating V2 project keeps its documents. The founder brief is the
// product input, competitor research stays background, a symlinked guide is
// never read and only missing guides are drafted.
func TestDocsPlanPartialMigration(t *testing.T) {
	secret := filepath.Join(t.TempDir(), "secret.md")
	if err := os.WriteFile(secret, []byte("TOPSECRET\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	agents := "# Working on Demo (Mainworks V2)\n\nSee docs/architecture.md.\n"
	repo, rev := docsFixture(t, map[string]string{
		"AGENTS.md":                   agents,
		"README.md":                   "# Demo Clinic\n",
		"docs/architecture.md":        "# Architecture\n\nOriginal text.\n",
		"docs/founder-trust-brief.md": "# Founder trust brief\n\nWe serve clinics.\n",
		"docs/product-spec.md":        "# Product spec\n\nThis is competitor research about rivals.\n",
		"go.mod":                      "module example.com/demo\n\ngo 1.22\n",
		"app/main_test.go":            "package app\n",
		".github/CODEOWNERS":          "* @owner\ndocs/ @docs-team\n",
	}, map[string]string{"docs/invariants.md": secret})
	// Uncommitted private notes in the checkout never reach the plan.
	if err := os.WriteFile(filepath.Join(repo, "private.md"), []byte("PRIVATE-NOTE\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	status := docsGitT(t, repo, "status", "--porcelain")
	out := filepath.Join(t.TempDir(), "plan")
	plan, _, err := planDocs(t.Context(), repo, rev, out)
	if err != nil {
		t.Fatal(err)
	}
	all := docsOutput(t, out)
	for name, text := range all {
		if strings.Contains(text, "TOPSECRET") || strings.Contains(text, secret) || strings.Contains(text, "PRIVATE-NOTE") {
			t.Errorf("%s copies private content", name)
		}
	}
	for _, name := range []string{"drafts/AGENTS.md", "drafts/docs/product.md", "drafts/docs/architecture.md", "drafts/docs/invariants.md"} {
		if _, ok := all[name]; ok {
			t.Errorf("%s was drafted over an existing or blocked guide", name)
		}
	}
	product := docsEntryOf(t, plan, "product")
	if product.State != "alternate" || len(product.Existing) != 1 || product.Existing[0] != "docs/founder-trust-brief.md" || len(product.Research) != 1 || product.Research[0] != "docs/product-spec.md" {
		t.Errorf("product %+v", product)
	}
	if e := docsEntryOf(t, plan, "architecture"); e.State != "present" {
		t.Errorf("architecture %+v", e)
	}
	if e := docsEntryOf(t, plan, "invariants"); e.State != "blocked" {
		t.Errorf("invariants %+v", e)
	}
	docsContains(t, all["drafts/docs/workflows.md"], "workflows draft", "`go test ./...` in `.`", "`app/main_test.go`", "- Owner: @docs-team", "`.github/CODEOWNERS`")
	docsContains(t, all["drafts/docs/decisions/README.md"], "decisions draft", "UNKNOWN: no decisions are recorded")
	docsContains(t, all["plan.md"], "plan",
		"Treat `docs/founder-trust-brief.md` as the authoritative product input.",
		"`docs/product-spec.md` is marked competitor research",
		"Add a link to `docs/workflows.md` in AGENTS.md.",
		"Add a link to `docs/founder-trust-brief.md` in AGENTS.md.",
		"docs/invariants.md (symlink)",
		"| Agent index | `AGENTS.md` | present | @owner |")
	if strings.Contains(all["plan.md"], "Add a link to `docs/architecture.md`") {
		t.Error("asked to link a guide AGENTS.md already links")
	}
	// The source checkout is unchanged.
	if got := docsGitT(t, repo, "status", "--porcelain"); got != status {
		t.Errorf("checkout changed: %q, was %q", got, status)
	}
	if data, err := os.ReadFile(filepath.Join(repo, "AGENTS.md")); err != nil || string(data) != agents {
		t.Errorf("AGENTS.md changed: %q %v", data, err)
	}
}

// The same revision gives the same plan, and a used directory is refused
// without touching what it holds.
func TestDocsPlanRepeatableNoOverwrite(t *testing.T) {
	repo, rev := docsFixture(t, map[string]string{"AGENTS.md": "# Demo\n", "go.mod": "module example.com/demo\n", "x_test.go": "package x\n"}, nil)
	ctx := t.Context()
	base := t.TempDir()
	first := filepath.Join(base, "first")
	if _, _, err := planDocs(ctx, repo, rev, first); err != nil {
		t.Fatal(err)
	}
	// An existing empty directory is accepted and made private.
	second := filepath.Join(base, "second")
	if err := os.Mkdir(second, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, _, err := planDocs(ctx, repo, rev, second); err != nil {
		t.Fatal(err)
	}
	runs := docsOutput(t, first)
	docsSame(t, runs, docsOutput(t, second))
	if _, _, err := planDocs(ctx, repo, rev, first); err == nil || !strings.Contains(err.Error(), "not empty") {
		t.Fatal("a used directory was accepted:", err)
	}
	docsSame(t, runs, docsOutput(t, first))
	file := filepath.Join(base, "file")
	if err := os.WriteFile(file, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := planDocs(ctx, repo, rev, file); err == nil {
		t.Fatal("a file was accepted as the output directory")
	}
	if data, _ := os.ReadFile(file); string(data) != "keep" {
		t.Fatal("the file changed")
	}
	status := docsGitT(t, repo, "status", "--porcelain")
	if _, _, err := planDocs(ctx, repo, rev, filepath.Join(repo, "plan")); err == nil || !strings.Contains(err.Error(), "inside the repository") {
		t.Fatal("a directory inside the repository was accepted:", err)
	}
	if _, err := os.Stat(filepath.Join(repo, "plan")); !os.IsNotExist(err) {
		t.Fatal("the plan reached the repository:", err)
	}
	if got := docsGitT(t, repo, "status", "--porcelain"); got != status {
		t.Fatalf("checkout changed: %q", got)
	}
}
