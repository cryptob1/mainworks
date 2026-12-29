package runner

import (
	"slices"
	"strings"
	"testing"
)

// Git's commit -a and add -A collapse unmerged entries into the working
// tree, so marker-less conflicts would be committed exactly as received.
// The Coordinator refuses such a submission unless the Builder declared the
// path kept in $MW_REPAIR_KEEP. Synthetic Git fixtures only.
func TestRepairRefusesConflictsCommittedAsReceived(t *testing.T) {
	commitAll := "printf '# edge case\\n' >> test.py\ngit -c user.email=b@local -c user.name=b commit -qam repair"
	for _, tc := range []struct{ name, before, first, onMain, path string }{
		// The prior submission adds a directory where main adds a file; Git
		// leaves main's file as x~HEAD beside the prior directory.
		{name: "directory-file", first: "mkdir x\nprintf 'a\\n' > x/a\n" + repairFirstBuild,
			onMain: "printf 'x main\\n' > x", path: "x"},
		// The prior submission deleted a file main edited.
		{name: "modify-delete", before: `printf 'old\n' > obsolete`, first: "git rm -q obsolete\n" + repairFirstBuild,
			onMain: `printf 'main edited\n' > obsolete`, path: "obsolete"},
		// Both sides renamed the same file to different names.
		{name: "rename-rename", before: `printf 'shared line\n' > f`, first: "git mv f p\n" + repairFirstBuild,
			onMain: "git mv f q"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, a, _ := repairPrior(t, tc.before, tc.first)
			repairMainCommit(t, p.Repo, tc.onMain)
			r, err := repairRun(t, p, a, `test -s "$MW_REPAIR_CONFLICTS"
test -n "$(git ls-files -u)"
`+commitAll)
			if err == nil || r.Outcome != "failed" || !strings.Contains(err.Error(), "committed as received") || !strings.Contains(err.Error(), tc.path) {
				t.Fatalf("a conflict committed as received was accepted: %v %+v", err, r)
			}
		})
	}
	t.Run("kept-deliberately", func(t *testing.T) {
		p, a, _ := repairPrior(t, `printf 'old\n' > obsolete`, "git rm -q obsolete\n"+repairFirstBuild)
		base := repairMainCommit(t, p.Repo, `printf 'main edited\n' > obsolete`)
		r, err := repairRun(t, p, a, `grep -qx obsolete "$MW_REPAIR_CONFLICTS"
printf 'obsolete\n' > "$MW_REPAIR_KEEP"
`+commitAll)
		if err != nil || r.Base != base {
			t.Fatalf("a deliberately kept conflict was refused %v: %s", err, r.Detail)
		}
		if got, _ := repairShow(p.Repo, r.Head, "obsolete"); got != "main edited\n" {
			t.Errorf("kept path at the submission is %q, want main's edit", got)
		}
		if got, _ := repairShow(p.Repo, r.Head, "impl.py"); got != "def impl(): return 42\n" {
			t.Errorf("prior implementation lost: %q", got)
		}
		if !strings.Contains(r.Detail, "kept conflicted paths as received: obsolete") {
			t.Errorf("kept path not recorded for review: %s", r.Detail)
		}
		if got := repairParents(t, p.Repo, r.Head); !slices.Equal(got, []string{base}) {
			t.Errorf("submission parents %v, want only current main %s", got, base)
		}
	})
}
