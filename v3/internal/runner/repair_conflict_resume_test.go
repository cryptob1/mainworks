package runner

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// Untouched conflicts of a repair reconciliation are never saved as Builder
// edits, so a resume neither stages them silently nor charges them against
// the edit budget. Synthetic Git fixtures only.
func TestRepairResumeKeepsUntouchedConflicts(t *testing.T) {
	mainLine := `printf 'Synthetic invoice demo\nmain line\n' > README`
	for _, tc := range []struct{ name, first, onMain string }{
		// The prior submission adds a directory where main adds a file.
		{"directory-file", "mkdir x\nprintf 'a\\n' > x/a\n" + repairFirstBuild, "printf 'x main\\n' > x\n" + mainLine},
		// Both sides change the same line.
		{"content", "printf 'prior\\n' > README\n" + repairFirstBuild, `printf 'main\n' > README`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, a, prior := repairPrior(t, "", tc.first)
			base := repairMainCommit(t, p.Repo, tc.onMain)
			saved := func() []string {
				t.Helper()
				var c checkpoint
				b, err := os.ReadFile(filepath.Join(p.recovery(a.ID), "checkpoint.json"))
				if err == nil {
					err = json.Unmarshal(b, &c)
				}
				if err != nil || c.Active || c.Prior != prior || c.Base != base || c.Snapshot == "" || len(c.Conflicts) == 0 {
					t.Fatalf("checkpoint lost the repair state: %s %v", b, err)
				}
				var names []string
				for _, e := range c.Edits {
					names = append(names, e.Name)
				}
				return names
			}
			r, err := repairRun(t, p, a, `test -s "$MW_REPAIR_CONFLICTS"
test -n "$(git ls-files -u)"
echo 'conflicts unmerged before interruption'
printf '# edge case\n' >> test.py
exit 75`)
			if err == nil || r.Outcome != "retry" || !strings.Contains(r.Detail, "conflicts unmerged before interruption") {
				t.Fatalf("expected an interruption with unmerged conflicts, got %v %+v", err, r)
			}
			if got := saved(); !slices.Equal(got, []string{"test.py"}) {
				t.Fatalf("saved edits %v, want only the Builder's test.py edit", got)
			}
			a.Epoch++
			r, err = repairRun(t, p, a, `test "$MW_RESUMED" = 1
test -s "$MW_REPAIR_CONFLICTS"
grep -qx '# edge case' test.py
test -n "$(git ls-files -u)"
echo 'conflicts still unmerged after resume'
git add test.py
`+repairCommitCmd+` resumed`)
			if err == nil || r.Head != "" || !strings.Contains(r.Detail, "conflicts still unmerged after resume") {
				t.Fatalf("an untouched conflict was resolved silently on resume: %v %+v", err, r)
			}
			if got := saved(); !slices.Equal(got, []string{"test.py"}) {
				t.Fatalf("saved edits %v after resume, want only test.py", got)
			}
		})
	}
}
