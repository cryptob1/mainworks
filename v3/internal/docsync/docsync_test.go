package docsync

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// repo builds a bare Git repository with the given committed files and
// returns its path and the main revision, like a bound project repository.
// Everything runs against real Git objects, never a working tree.
func repo(t *testing.T, files map[string]string) (string, string) {
	t.Helper()
	work := t.TempDir()
	run := func(dir string, args ...string) string {
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("git %s: %v", args[0], err)
		}
		return strings.TrimSpace(string(out))
	}
	run(work, "init", "-q", "-b", "main", ".")
	for name, body := range files {
		path := filepath.Join(work, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		run(work, "add", ".")
	}
	run(work, "-c", "user.email=t@example", "-c", "user.name=t", "commit", "-qm", "test")
	bare := filepath.Join(t.TempDir(), "repo.git")
	run(t.TempDir(), "clone", "-q", "--bare", work, bare)
	return bare, run(bare, "rev-parse", "main")
}

func lines(n int) string {
	b := strings.Builder{}
	for i := 0; i < n; i++ {
		b.WriteString("line\n")
	}
	return b.String()
}

var goodAgents = "Read docs/product.md, docs/DESIGN.md and docs/SECURITY.md and keep them current.\n"

var goodClaude = "Read AGENTS.md first.\n"

func goodDocs() map[string]string {
	return map[string]string{
		"AGENTS.md":        goodAgents,
		"CLAUDE.md":        goodClaude,
		"docs/product.md":  "Product\n",
		"docs/DESIGN.md":   "Design\n",
		"docs/SECURITY.md": "Security\n",
	}
}

func TestCheckAllPresent(t *testing.T) {
	dir, rev := repo(t, goodDocs())
	r, err := Check(context.Background(), dir, rev, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Missing) != 0 {
		t.Fatalf("expected no missing documents, got %q", r.Missing)
	}
	if len(r.Files) != 4 {
		t.Fatalf("expected four shared files, got %q", r.Files)
	}
	if r.Docs[0].Lines != 1 || r.Docs[0].Limit != AgentsLimit {
		t.Fatalf("unexpected agents status %+v", r.Docs[0])
	}
}

func TestCheckNothingPresent(t *testing.T) {
	dir, rev := repo(t, map[string]string{"README.md": "hi\n"})
	r, err := Check(context.Background(), dir, rev, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Missing) != 4 {
		t.Fatalf("expected all four missing, got %q", r.Missing)
	}
	for _, m := range r.Missing {
		if !strings.Contains(m, "missing") {
			t.Fatalf("unexpected reason %q", m)
		}
	}
	if r.Files != nil {
		t.Fatalf("expected no shared files, got %q", r.Files)
	}
}

func TestCheckOneOverLimit(t *testing.T) {
	files := goodDocs()
	files["docs/SECURITY.md"] = lines(GeneralLimit + 1)
	dir, rev := repo(t, files)
	r, err := Check(context.Background(), dir, rev, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Missing) != 1 || !strings.Contains(r.Missing[0], "Security") || !strings.Contains(r.Missing[0], "121 lines") {
		t.Fatalf("expected only Security over its limit, got %q", r.Missing)
	}
	var found bool
	for _, d := range r.Docs {
		found = found || d.Key == "security" && d.Over && d.Lines == GeneralLimit+1
	}
	if !found {
		t.Fatalf("security status not recorded: %+v", r.Docs)
	}
}

func TestCheckAgentsLimitAndPointer(t *testing.T) {
	files := goodDocs()
	files["AGENTS.md"] = lines(AgentsLimit + 1)
	dir, rev := repo(t, files)
	r, err := Check(context.Background(), dir, rev, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Missing) != 1 || !strings.Contains(r.Missing[0], "AGENTS.md") {
		t.Fatalf("expected only AGENTS.md over its limit, got %q", r.Missing)
	}
	// Within the limit but without the pointers, AGENTS.md fails the check.
	files["AGENTS.md"] = "Short index without pointers.\n"
	dir, rev = repo(t, files)
	r, err = Check(context.Background(), dir, rev, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Missing) != 1 || !strings.Contains(r.Missing[0], "read and maintain") {
		t.Fatalf("expected the pointer finding, got %q", r.Missing)
	}
	if !r.Docs[0].PointerMissing {
		t.Fatalf("expected PointerMissing, got %+v", r.Docs[0])
	}
}

// The one-line CLAUDE.md that imports AGENTS.md is part of the AGENTS.md
// requirement: missing, pointing elsewhere or over its limit fails the
// check, and the criteria name it.
func TestCheckClaudeImport(t *testing.T) {
	files := goodDocs()
	delete(files, "CLAUDE.md")
	dir, rev := repo(t, files)
	r, err := Check(context.Background(), dir, rev, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Missing) != 1 || !strings.Contains(r.Missing[0], "CLAUDE.md is missing") {
		t.Fatalf("expected the missing CLAUDE.md finding, got %q", r.Missing)
	}
	files["CLAUDE.md"] = "Read docs/vision.md instead.\n"
	dir, rev = repo(t, files)
	if r, err = Check(context.Background(), dir, rev, nil); err != nil {
		t.Fatal(err)
	}
	if len(r.Missing) != 1 || !strings.Contains(r.Missing[0], "does not point at AGENTS.md") {
		t.Fatalf("expected the CLAUDE.md pointer finding, got %q", r.Missing)
	}
	files["CLAUDE.md"] = "Read AGENTS.md first.\n" + strings.Repeat("more\n", ClaudeLimit)
	dir, rev = repo(t, files)
	if r, err = Check(context.Background(), dir, rev, nil); err != nil {
		t.Fatal(err)
	}
	if len(r.Missing) != 1 || !strings.Contains(r.Missing[0], "over the") {
		t.Fatalf("expected the CLAUDE.md limit finding, got %q", r.Missing)
	}
	files["CLAUDE.md"] = goodClaude
	dir, rev = repo(t, files)
	if r, err = Check(context.Background(), dir, rev, nil); err != nil {
		t.Fatal(err)
	}
	if len(r.Missing) != 0 {
		t.Fatalf("expected the one-line import to pass, got %q", r.Missing)
	}
	if c := Criteria(r); strings.Contains(c, "CLAUDE.md is missing") {
		t.Fatalf("complete report still asks for CLAUDE.md: %s", c)
	}
}

func TestCheckRootProductAndAlternates(t *testing.T) {
	for _, path := range []string{"PRODUCT.md", "docs/PRODUCT.md"} {
		files := goodDocs()
		delete(files, "docs/product.md")
		files[path] = "Product\n"
		// AGENTS.md names the document where it really is, not the
		// canonical path.
		files["AGENTS.md"] = strings.ReplaceAll(goodAgents, "docs/product.md", path)
		dir, rev := repo(t, files)
		r, err := Check(context.Background(), dir, rev, nil)
		if err != nil {
			t.Fatal(err)
		}
		if len(r.Missing) != 0 {
			t.Fatalf("%s: expected no missing documents, got %q", path, r.Missing)
		}
		var product Status
		for _, d := range r.Docs {
			if d.Key == "product" {
				product = d
			}
		}
		if product.Found != path {
			t.Fatalf("expected %s, got %+v", path, product)
		}
	}
	// An AGENTS.md that names no product document is reported against the
	// found path, not the canonical docs/product.md.
	files := goodDocs()
	delete(files, "docs/product.md")
	files["PRODUCT.md"] = "Product\n"
	files["AGENTS.md"] = "Read docs/DESIGN.md and docs/SECURITY.md.\n"
	dir, rev := repo(t, files)
	r, err := Check(context.Background(), dir, rev, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Missing) != 1 || !strings.Contains(r.Missing[0], "PRODUCT.md") || strings.Contains(r.Missing[0], "docs/product.md") {
		t.Fatalf("expected the pointer finding to name PRODUCT.md, got %q", r.Missing)
	}
}

func TestCheckGuidanceCountsAsProduct(t *testing.T) {
	files := goodDocs()
	delete(files, "docs/product.md")
	files["docs/founder-trust-brief.md"] = "Product intent\n"
	// AGENTS.md names the product document where it really is.
	files["AGENTS.md"] = "Read docs/founder-trust-brief.md, docs/DESIGN.md and docs/SECURITY.md and keep them current.\n"
	dir, rev := repo(t, files)
	guidance := []string{"docs/founder-trust-brief.md"}
	r, err := Check(context.Background(), dir, rev, guidance)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Missing) != 0 {
		t.Fatalf("expected the Guidance document to count, got %q", r.Missing)
	}
	// The already-shared product document is not proposed again; the other
	// core documents still are. AGENTS.md is shared whenever Guidance is
	// configured, so it is not proposed here.
	if p := r.ProposedGuidance(guidance); len(p) != 2 ||
		!slices.Contains(p, "docs/DESIGN.md") || !slices.Contains(p, "docs/SECURITY.md") ||
		slices.Contains(p, "docs/founder-trust-brief.md") || slices.Contains(p, "AGENTS.md") {
		t.Fatalf("expected only the unshared core documents, got %q", p)
	}
	// The proposal reflects the configured Guidance: AGENTS.md with the
	// first configuration, plus the two unshared standards.
	if p := r.ProposedGuidance(nil); len(p) != 3 || p[0] != "AGENTS.md" ||
		!slices.Contains(p, "docs/DESIGN.md") || !slices.Contains(p, "docs/SECURITY.md") {
		t.Fatalf("expected the first Guidance configuration proposal, got %q", p)
	}
	// A Product document found through Guidance is line-counted and limit
	// checked like any other core document.
	files["docs/founder-trust-brief.md"] = lines(GeneralLimit + 1)
	dir, rev = repo(t, files)
	r, err = Check(context.Background(), dir, rev, guidance)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Missing) != 1 || !strings.Contains(r.Missing[0], "121 lines") || !strings.Contains(r.Missing[0], "docs/founder-trust-brief.md") {
		t.Fatalf("expected the Guidance product over its limit, got %q", r.Missing)
	}
	var product Status
	for _, d := range r.Docs {
		if d.Key == "product" {
			product = d
		}
	}
	if product.Lines != GeneralLimit+1 || product.Found != "docs/founder-trust-brief.md" || !product.Over {
		t.Fatalf("expected the counted, over-limit Guidance product, got %+v", product)
	}
}

func TestCheckNoMain(t *testing.T) {
	bare := filepath.Join(t.TempDir(), "repo.git")
	run := func(args ...string) {
		cmd := exec.Command("git", append([]string{"-C", t.TempDir()}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %s: %v: %s", args[0], err, out)
		}
	}
	run("init", "-q", "--bare", bare)
	if _, err := Check(context.Background(), bare, "", nil); err == nil {
		t.Fatal("expected an error for a repository with no main revision")
	}
}

// A Guidance list that already contains several core documents must not
// make Product resolve to one of them: AGENTS.md, docs/DESIGN.md and
// docs/SECURITY.md in Guidance are never Product candidates, and the real
// product document stays the one the canonical paths resolve to.
func TestCheckGuidanceWithCoreDocuments(t *testing.T) {
	dir, rev := repo(t, goodDocs())
	guidance := []string{"AGENTS.md", "docs/product.md", "docs/DESIGN.md", "docs/SECURITY.md"}
	r, err := Check(context.Background(), dir, rev, guidance)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Missing) != 0 {
		t.Fatalf("expected all four present, got %q", r.Missing)
	}
	var product Status
	for _, d := range r.Docs {
		if d.Key == "product" {
			product = d
		}
	}
	if product.Found != "docs/product.md" {
		t.Fatalf("Product resolved to %q, not docs/product.md", product.Found)
	}
	if product.Lines != 1 || product.Over {
		t.Fatalf("unexpected product status %+v", product)
	}
	// With the canonical product document missing, a Guidance list of only
	// the other core documents does not satisfy Product.
	files := goodDocs()
	delete(files, "docs/product.md")
	dir, rev = repo(t, files)
	if r, err = Check(context.Background(), dir, rev, guidance); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, m := range r.Missing {
		found = found || strings.Contains(m, "Product")
	}
	if !found {
		t.Fatalf("expected Product missing with only core documents in Guidance, got %q", r.Missing)
	}
}

func TestCriteriaNamesMissing(t *testing.T) {
	dir, rev := repo(t, map[string]string{"README.md": "hi\n"})
	r, err := Check(context.Background(), dir, rev, nil)
	if err != nil {
		t.Fatal(err)
	}
	c := Criteria(r)
	for _, want := range []string{"AGENTS.md", "CLAUDE.md", "docs/DESIGN.md", "docs/SECURITY.md", "Open questions for the owner", "80 lines", "120 lines", "one-line CLAUDE.md"} {
		if !strings.Contains(c, want) {
			t.Fatalf("criteria %q does not mention %q", c, want)
		}
	}
	if Criteria(Report{}) != "" || Title(Report{}) != "" {
		t.Fatal("a complete report proposes no work item")
	}
}
