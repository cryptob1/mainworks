package runner

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"mainworks.local/v3/internal/gitops"
	"mainworks.local/v3/internal/ledger"
)

func fixture(t *testing.T) (Project, string) {
	t.Helper()
	root := filepath.Join(t.TempDir(), "pilot")
	if out, err := exec.Command("python3", "../../demo/setup.py", root).CombinedOutput(); err != nil {
		t.Fatalf("%s: %v", out, err)
	}
	p, key, err := Load(filepath.Join(root, "project.json"))
	if err != nil {
		t.Fatal(err)
	}
	return p, key
}

func TestRecovery(t *testing.T) {
	for _, tc := range []struct{ name, stop string }{
		{"credits", "exit 75"},
		{"crash", "kill -KILL $$"},
		{"timeout", "sleep 30"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, _ := fixture(t)
			a := ledger.Assignment{Work: ledger.Work{ID: 7, Title: "Download", Criteria: "Deny Bob", Stage: "building", Reason: "Repair negative test"}}
			p.Builder = `rm README
mkdir src
echo first > src/one
git add -A
git -c user.email=test@local -c user.name=test commit -qm first
echo second > src/two
chmod +x src/two
echo ignored > .gitignore
echo private > ignored
echo private > .env.local
echo private > src/foo.key
echo 'token=not-a-real-token' > notes
echo private > .git/hooks/custom
git config builder.private yes
echo private > "$HOME/account"
ln -s .env.local alias
` + tc.stop
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			r := ledger.Result{Outcome: "retry"}
			if err := p.execute(ctx, a, &r); err == nil || r.Outcome != "retry" {
				t.Fatalf("expected retry, got %v %+v", err, r)
			}
			root := p.recovery(a.ID)
			if _, err := os.Stat(filepath.Join(root, "tree")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("retained workspace: %v", err)
			}
			b, err := os.ReadFile(filepath.Join(root, "checkpoint.json"))
			if err != nil {
				t.Fatal(err)
			}
			var c checkpoint
			if err = json.Unmarshal(b, &c); err != nil || c.Active || len(c.Edits) != 4 {
				t.Fatalf("unexpected checkpoint: %s, %v", b, err)
			}
			a.Reason = "Retry after interruption"
			a.Epoch++
			p.Builder = `test "$MW_RESUMED" = 1
test "$MW_TITLE" = Download && test "$MW_CRITERIA" = "Deny Bob"
test "$MW_REASON" = "Repair negative test"
test "$(cat src/one)" = first
test "$(cat src/two)" = second
test -x src/two
for f in README .env.local ignored src/foo.key notes .git/hooks/custom "$HOME/account" alias; do test ! -e "$f" && test ! -L "$f" || exit 1; done
test -z "$(git config --get builder.private)"
git add -A
git -c user.email=test@local -c user.name=test commit -qm resumed`
			if err = p.execute(t.Context(), a, &r); err != nil {
				t.Fatalf("resume failed %v: %s", err, r.Detail)
			}
			if got, err := gitops.Base(t.Context(), p.Repo); err != nil || got != r.Base || r.Head == r.Base {
				t.Fatalf("main changed or submission missing: %v", err)
			}
		})
	}
}

func TestLostCoordinator(t *testing.T) {
	p, _ := fixture(t)
	ctx := t.Context()
	a := ledger.Assignment{Work: ledger.Work{ID: 17, Title: "Download", Stage: "building"}}
	a.RehearsalBase = "stale"
	if _, _, err := p.prepare(ctx, a); err == nil {
		t.Fatal("accepted stale rehearsal")
	}
	a.RehearsalBase = ""
	c, _, err := p.prepare(ctx, a)
	if err != nil {
		t.Fatal(err)
	}
	root := p.recovery(a.ID)
	file := filepath.Join(root, "tree", "README")
	if err = os.WriteFile(file, []byte("partial edit"), 0600); err != nil {
		t.Fatal(err)
	}
	// Simulate a new assignment after the active process vanished without cleanup.
	a.Epoch++
	got, resumed, err := p.prepare(ctx, a)
	if err != nil || !resumed || c.Base != got.Base {
		t.Fatalf("%v %v %+v", err, resumed, got)
	}
	if data, err := os.ReadFile(file); err != nil || string(data) != "partial edit" {
		t.Fatalf("edit lost %s %v", data, err)
	}
}

func TestAccountPolicy(t *testing.T) {
	p, key := fixture(t)
	path := filepath.Join(t.TempDir(), "pool.json")
	for _, aliases := range [][]string{{"primary", "spare"}, {"primary", "primary"}, {"bad alias"}} {
		p.BuilderAccounts = aliases
		b, err := json.Marshal(p)
		if err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(path, b, 0600); err != nil {
			t.Fatal(err)
		}
		_, next, err := Load(path)
		if aliases[len(aliases)-1] == "spare" {
			if err != nil || next == key {
				t.Fatal("account choices missing from policy", err)
			}
		} else if err == nil {
			t.Fatal("invalid pool accepted")
		}
	}
}

func TestAcceptedHandoff(t *testing.T) {
	url := os.Getenv("MW_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("set MW_TEST_DATABASE_URL to a disposable database")
	}
	p, key := fixture(t)
	ctx := t.Context()
	s, err := ledger.Open(ctx, url, key)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	w, err := s.Create(ctx, "Retry", "Resume before submitting", 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	p.BuilderAccounts = []string{"first", "second"}
	p.Builder = `set -eu
if test -z "${MW_RESUMED:-}"; then echo "$MW_ACCOUNT" > work; exit 75; fi
test -n "$MW_ACCOUNT"
test "$(cat work)" != "$MW_ACCOUNT"
test -s work
git add work
git -c user.email=test@local -c user.name=test commit -qm resumed`
	for _, outcome := range []string{"retry", "passed"} {
		r, err := p.Step(ctx, s, w.ID)
		if err != nil || r.Outcome != outcome {
			t.Fatalf("%v: %+v", err, r)
		}
	}
	if _, err = os.Stat(p.recovery(w.ID)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("checkpoint left behind: %v", err)
	}
	state, err := s.State(ctx)
	if err != nil || state.Work[0].Stage != "queued" || state.Work[0].Head == "" {
		t.Fatalf("%v %+v", err, state.Work)
	}
}
