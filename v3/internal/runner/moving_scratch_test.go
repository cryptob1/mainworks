package runner

import (
	"slices"
	"strings"
	"testing"

	"mainworks.local/v3/internal/ledger"
)

func TestMovingScratch(t *testing.T) {
	for _, conflict := range []bool{false, true} {
		name := "clean"
		if conflict {
			name = "conflict"
		}
		t.Run(name, func(t *testing.T) {
			p, _ := fixture(t)
			p.BuilderSnapshots = conflict
			repairMainCommit(t, p.Repo, "echo original > draft; echo old > obsolete")
			a := ledger.Assignment{Work: ledger.Work{ID: 21, Title: "Finish draft", Criteria: "Keep edits", Stage: "building"}}
			r, err := repairRun(t, p, a, "echo builder > draft; rm obsolete; echo more > added; chmod +x added; exit 75")
			if err == nil || r.Outcome != "retry" {
				t.Fatalf("interrupt: %v %v", err, r)
			}
			change := "echo current > current"
			if conflict {
				change += "; echo newer > draft"
			}
			tip := repairMainCommit(t, p.Repo, change)
			a.Epoch++
			verify := "set -e; test -f current; test ! -e obsolete; test -x added; git diff --cached --quiet; "
			if conflict {
				r, err = repairRun(t, p, a, verify+"test -s \"$MW_REPAIR_CONFLICTS\"; grep -q newer draft; grep -q builder draft; git add -A; "+repairCommitCmd+" unresolved")
				if err == nil || r.Base != tip || r.Outcome != "failed" || !strings.Contains(err.Error(), "conflict markers") {
					t.Fatalf("wanted unresolved markers on %s, got %s %s %v", tip, r.Base, r.Outcome, err)
				}
				a.Epoch++
				verify += "grep -q newer draft; grep -q builder draft; echo resolved > draft; "
			} else {
				verify += "grep -q builder draft; "
			}
			r, err = repairRun(t, p, a, verify+"git add -A; "+repairCommitCmd+" resolved")
			if err != nil || r.Base != tip {
				t.Fatalf("resume on %s: %s %v %s", tip, r.Base, err, r.Detail)
			}
			if got := repairChanged(t, p.Repo, tip, r.Head); !slices.Equal(got, []string{"added", "draft", "obsolete"}) {
				t.Fatal(got)
			}
			if got := repairParents(t, p.Repo, r.Head); !slices.Equal(got, []string{tip}) {
				t.Fatal(got)
			}
		})
	}
}

func TestMovingScratchModifyDelete(t *testing.T) {
	p, _ := fixture(t)
	original := repairMainCommit(t, p.Repo, "echo original > draft")
	a := ledger.Assignment{Work: ledger.Work{ID: 22, Title: "Remove draft", Criteria: "Keep deletion", Stage: "building"}}
	r, err := repairRun(t, p, a, "rm draft; echo saved > note; exit 75")
	if err == nil || r.Outcome != "retry" {
		t.Fatalf("interrupt: %v %v", err, r)
	}
	repairMainCommit(t, p.Repo, "echo newer > draft")
	a.Epoch++
	r, err = repairRun(t, p, a, "set -e; test ! -e draft; grep -q saved note; git add -A; "+repairCommitCmd+" keep")
	if err != nil || r.Base != original {
		t.Fatalf("lost original deletion: %s %v %s", r.Base, err, r.Detail)
	}
}
