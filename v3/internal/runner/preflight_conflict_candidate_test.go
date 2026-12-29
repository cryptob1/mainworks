package runner

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"mainworks.local/v3/internal/ledger"
)

// A rework item can still carry the Candidate of an earlier failed merge or
// release. A genuine early conflict must clear it so the ledger records the
// Builder conflict instead of refusing it as unexpected and stranding the
// assignment until lease expiry.
func TestPreflightConflictClearsPriorCandidate(t *testing.T) {
	p, _ := fixture(t)
	ctx := t.Context()
	seed := filepath.Join(filepath.Dir(p.Repo), "seed")
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", seed, "-c", "user.email=test@localhost", "-c", "user.name=Test"}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	write := func(content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(seed, "shared.txt"), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
		git("add", "shared.txt")
	}
	base := mustBase(t, p)
	git("checkout", "-q", "-b", "prior-side", base)
	write("submission\n")
	git("commit", "-qm", "submission")
	head := git("rev-parse", "HEAD")
	git("push", "-q", p.Repo, "prior-side")
	git("checkout", "-q", "main")
	write("main version\n")
	git("commit", "-qm", "main moved")
	git("push", "-q", p.Repo, "main")

	r := ledger.Result{Outcome: "passed", Head: head, Base: base, Candidate: "prior-candidate"}
	returned, err := p.preflightConflict(ctx, ledger.Assignment{}, &r)
	if !returned || err == nil || r.Outcome != "conflict" || r.Candidate != "" || r.Head != head || r.Base != base || !strings.Contains(err.Error(), "shared.txt") {
		t.Fatal("prior candidate not cleared on conflict", returned, err, r)
	}
}
