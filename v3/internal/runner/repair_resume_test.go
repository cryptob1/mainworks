package runner

import (
	"os/exec"
	"slices"
	"strings"
	"testing"
)

// Resumed repairs save the Builder's edits against the reconciled tree it
// started from, so edits that equal base content survive and the edit
// budget never counts unchanged prior files. Synthetic Git fixtures only.

const repairResumeCommit = "test \"$MW_RESUMED\" = 1\ngit add -A\n" + repairCommitCmd + " resumed"

// A resumed repair keeps Builder edits that equal base content.
func TestRepairResumeKeepsRevertsToBase(t *testing.T) {
	mainLine := `printf 'Synthetic invoice demo\nmain line\n' > README`
	for _, tc := range []struct {
		name, before, first, main, repair, resume, file, want string
	}{
		// The Builder restores a file the prior submission changed.
		{name: "revert", before: `printf 'config = 1\n' > config.py`,
			first:  "printf 'config = 2\\n' > config.py\n" + repairFirstBuild,
			main:   mainLine,
			repair: "git checkout \"$MW_BASE\" -- config.py\nprintf '# edge case\\n' >> test.py\nexit 75",
			resume: repairResumeCommit, file: "config.py", want: "config = 1\n"},
		// The Builder restores a file the prior submission deleted.
		{name: "restored-deletion", before: `printf 'old\n' > obsolete`,
			first:  "git rm -q obsolete\n" + repairFirstBuild,
			main:   mainLine,
			repair: "git checkout \"$MW_BASE\" -- obsolete\nexit 75",
			resume: repairResumeCommit, file: "obsolete", want: "old\n"},
		// The Builder resolves a conflict by taking main's side.
		{name: "conflict-revert",
			first:  "printf 'prior\\n' > README\n" + repairFirstBuild,
			main:   `printf 'main\n' > README`,
			repair: "test -s \"$MW_REPAIR_CONFLICTS\"\ngit checkout \"$MW_BASE\" -- README\nexit 75",
			resume: "test \"$MW_RESUMED\" = 1\ngit -c user.email=b@local -c user.name=b commit -qam resumed",
			file:   "README", want: "main\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, a, _ := repairPrior(t, tc.before, tc.first)
			base := repairMainCommit(t, p.Repo, tc.main)
			r, err := repairAttempts(t, p, a, tc.repair, tc.resume)
			if err != nil || r.Base != base {
				t.Fatalf("resumed repair failed %v: %s", err, r.Detail)
			}
			if got, ok := repairShow(p.Repo, r.Head, tc.file); !ok || got != tc.want {
				t.Errorf("%s at the submission is %q, want %q: the Builder's edit was lost", tc.file, got, tc.want)
			}
			if got, _ := repairShow(p.Repo, r.Head, "impl.py"); got != "def impl(): return 42\n" {
				t.Errorf("prior implementation lost: %q", got)
			}
			if got := repairParents(t, p.Repo, r.Head); !slices.Equal(got, []string{base}) {
				t.Errorf("submission parents %v, want only current main %s", got, base)
			}
		})
	}
}

// An untouched marker-less modify/delete conflict stays unmerged across
// resume instead of being silently resolved, while a deliberate resolution
// made before interruption is staged on resume.
func TestRepairResumeKeepsUnresolvedModifyDelete(t *testing.T) {
	t.Run("untouched", func(t *testing.T) {
		p, a, _ := repairPrior(t, `printf 'old\n' > obsolete`, "git rm -q obsolete\n"+repairFirstBuild)
		base := repairMainCommit(t, p.Repo, `printf 'main edited\n' > obsolete`)
		untouched := `test -s "$MW_REPAIR_CONFLICTS"
grep -qx obsolete "$MW_REPAIR_CONFLICTS"
git status --porcelain | grep -qx 'UD obsolete'
` + repairCommitCmd + ` untouched`
		r, err := repairRun(t, p, a, untouched)
		if err == nil || r.Head != "" || (r.Outcome != "failed" && r.Outcome != "retry") {
			t.Fatalf("first attempt with untouched modify/delete must not submit, got %v %+v", err, r)
		}
		a.Epoch++
		r, err = repairRun(t, p, a, "test \"$MW_RESUMED\" = 1\n"+untouched)
		if err == nil || r.Head != "" || (r.Outcome != "failed" && r.Outcome != "retry") {
			t.Fatalf("resumed attempt silently resolved modify/delete conflict: %v %+v", err, r)
		}
		a.Epoch++
		r, err = repairRun(t, p, a, `test "$MW_RESUMED" = 1
git status --porcelain | grep -qx 'UD obsolete'
git rm -qf obsolete
printf '# edge case\n' >> test.py
git add -A
`+repairCommitCmd+` resolved`)
		if err != nil || r.Base != base {
			t.Fatalf("resolved modify/delete failed %v: %s", err, r.Detail)
		}
		if _, ok := repairShow(p.Repo, r.Head, "obsolete"); ok {
			t.Error("intentional deletion was lost after resolving modify/delete conflict")
		}
		if got, _ := repairShow(p.Repo, r.Head, "impl.py"); got != "def impl(): return 42\n" {
			t.Errorf("prior implementation lost: %q", got)
		}
		if got := repairParents(t, p.Repo, r.Head); !slices.Equal(got, []string{base}) {
			t.Errorf("submission parents %v, want only current main %s", got, base)
		}
	})
	t.Run("resolved-before-interrupt", func(t *testing.T) {
		p, a, _ := repairPrior(t, `printf 'old\n' > obsolete`, "git rm -q obsolete\n"+repairFirstBuild)
		base := repairMainCommit(t, p.Repo, `printf 'main edited\n' > obsolete`)
		r, err := repairAttempts(t, p, a, `test -s "$MW_REPAIR_CONFLICTS"
rm obsolete
exit 75`, `test "$MW_RESUMED" = 1
test ! -e obsolete
! git status --porcelain | grep -q '^U'
git -c user.email=b@local -c user.name=b commit -qam resumed`)
		if err != nil || r.Base != base {
			t.Fatalf("resumed resolved modify/delete failed %v: %s", err, r.Detail)
		}
		if _, ok := repairShow(p.Repo, r.Head, "obsolete"); ok {
			t.Error("resolved deletion was lost across resume")
		}
		if got, _ := repairShow(p.Repo, r.Head, "impl.py"); got != "def impl(): return 42\n" {
			t.Errorf("prior implementation lost: %q", got)
		}
		if got := repairParents(t, p.Repo, r.Head); !slices.Equal(got, []string{base}) {
			t.Errorf("submission parents %v, want only current main %s", got, base)
		}
	})
}

// The edit budget counts the Builder's own changes, never unchanged prior
// files, across repeated interruptions of a repair.
func TestRepairResumeLargePriorFile(t *testing.T) {
	p, a, _ := repairPrior(t, "", "head -c 34000000 /dev/zero > big.bin\n"+repairFirstBuild)
	base := repairMainCommit(t, p.Repo, `printf 'Synthetic invoice demo\nmain line\n' > README`)
	for i, script := range []string{
		"printf '# edge case\\n' >> test.py\nexit 75",
		"test \"$MW_RESUMED\" = 1\nprintf '# second\\n' >> test.py\nexit 75",
	} {
		r, err := repairRun(t, p, a, script)
		if err == nil || r.Outcome != "retry" || strings.Contains(err.Error(), "32 MiB") {
			t.Fatalf("attempt %d: %v %s", i+1, err, r.Detail)
		}
		a.Epoch++
	}
	r, err := repairRun(t, p, a, repairResumeCommit)
	if err != nil || r.Base != base {
		t.Fatalf("third attempt failed %v: %s", err, r.Detail)
	}
	size, err := exec.Command("git", "--git-dir="+p.Repo, "cat-file", "-s", r.Head+":big.bin").Output()
	if err != nil || strings.TrimSpace(string(size)) != "34000000" {
		t.Errorf("large prior file lost: %q %v", size, err)
	}
	if got, _ := repairShow(p.Repo, r.Head, "test.py"); got != "def test(): pass\n# edge case\n# second\n" {
		t.Errorf("repair edits lost: %q", got)
	}
}

// Scratch snapshots describe edits relative to the original base. During repair
// a deliberate change back to base must survive even though it is absent from
// that export. The earlier implementation must still be included.
func TestRepairNativeScratchAfterInterrupt(t *testing.T) {
	p, a, _ := repairPrior(t, "echo base > config.py", "echo prior > config.py\n"+repairFirstBuild)
	p.BuilderSnapshots = true
	repairMainCommit(t, p.Repo, "echo advanced > README")
	repair := `scratch="$HOME/scratch"
cp -a . "$scratch"
cd "$scratch"
test "$(cat config.py)" = prior
echo base > config.py
echo '# edge case' >> test.py
python3 -I ` + testShellQuote(scratchAdapter(t)) + ` --once "$scratch"
kill -KILL $$`
	r, err := repairAttempts(t, p, a, repair, repairResumeCommit)
	if err != nil {
		t.Fatalf("repair: %v %s", err, r.Detail)
	}
	for name, want := range map[string]string{"config.py": "base\n", "impl.py": "def impl(): return 42\n", "test.py": "def test(): pass\n# edge case\n", "README": "advanced\n"} {
		if got, ok := repairShow(p.Repo, r.Head, name); !ok || got != want {
			t.Errorf("%s after restart: %q, want %q", name, got, want)
		}
	}
}
