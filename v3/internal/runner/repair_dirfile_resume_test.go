package runner

import (
	"slices"
	"testing"
)

// A directory/file conflict that the Builder resolves by keeping the file
// side, then is interrupted, resumes: saved deletions clear the reconciled
// directory before the kept file is written. Both directions, synthetic Git
// fixtures only.
func TestRepairResumeKeepsFileSideOfDirectoryConflict(t *testing.T) {
	for _, tc := range []struct{ name, first, onMain, want string }{
		// The prior submission adds a directory where main adds a file, so
		// main's file is checked out as x~HEAD.
		{name: "main-file", first: "mkdir x\nprintf 'a\\n' > x/a\n" + repairFirstBuild,
			onMain: "printf 'x main\\n' > x", want: "x main\n"},
		// Main adds a directory where the prior submission adds a file, so
		// the prior file is checked out as x~<prior submission>.
		{name: "prior-file", first: "printf 'x prior\\n' > x\n" + repairFirstBuild,
			onMain: "mkdir x\nprintf 'a\\n' > x/a", want: "x prior\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, a, _ := repairPrior(t, "", tc.first)
			base := repairMainCommit(t, p.Repo, tc.onMain)
			r, err := repairAttempts(t, p, a, `test -s "$MW_REPAIR_CONFLICTS"
test -d x
rm -rf x
mv x~* x
printf '# edge case\n' >> test.py
exit 75`, `test "$MW_RESUMED" = 1
test -f x
test ! -e x/a
git add -A
`+repairCommitCmd+` resumed`)
			if err != nil || r.Base != base {
				t.Fatalf("resumed directory/file resolution failed %v: %s", err, r.Detail)
			}
			if got, ok := repairShow(p.Repo, r.Head, "x"); !ok || got != tc.want {
				t.Errorf("x at the submission is %q, want the kept file %q", got, tc.want)
			}
			if _, ok := repairShow(p.Repo, r.Head, "x/a"); ok {
				t.Error("the discarded directory side returned")
			}
			if got, _ := repairShow(p.Repo, r.Head, "impl.py"); got != "def impl(): return 42\n" {
				t.Errorf("prior implementation lost: %q", got)
			}
			if got, _ := repairShow(p.Repo, r.Head, "test.py"); got != "def test(): pass\n# edge case\n" {
				t.Errorf("repair edit lost: %q", got)
			}
			if got := repairParents(t, p.Repo, r.Head); !slices.Equal(got, []string{base}) {
				t.Errorf("submission parents %v, want only current main %s", got, base)
			}
		})
	}
}
