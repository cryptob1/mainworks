package launcher

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// releasedFixture writes a private "engine" directory with released launcher
// copies, and a fork directory whose same-named copies differ.
func releasedFixture(t *testing.T) (dir, fork string) {
	t.Helper()
	dir = t.TempDir()
	fork = t.TempDir()
	for _, name := range []string{BuilderName, ReviewName} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("released "+name+"\n"+t.Name()), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(fork, name), []byte("forked "+name+"\n"+t.Name()), 0700); err != nil {
			t.Fatal(err)
		}
	}
	return dir, fork
}

func TestFindingsReportsForkedCommands(t *testing.T) {
	dir, fork := releasedFixture(t)
	builder := `python3 -IB ` + filepath.Join(fork, BuilderName) + ` && echo built > "$MW_CRITERIA"`
	review := `REVIEWER_ADAPTER="python3 -IB /opt/adapters/model" python3 -IB ` + filepath.Join(fork, ReviewName)
	got := Findings(builder, review, dir)
	if len(got) != 2 {
		t.Fatalf("want two findings, got %+v", got)
	}
	if got[0].Role != "Builder" || got[0].Kind != "fork" || got[0].Path != filepath.Join(fork, BuilderName) {
		t.Fatalf("builder finding: %+v", got[0])
	}
	if got[0].Digest == "" || got[0].Digest == Digest(filepath.Join(dir, BuilderName)) {
		t.Fatalf("a forked copy must not digest like the released launcher: %+v", got[0])
	}
	if got[1].Role != "Code Reviewer" || got[1].Released != filepath.Join(dir, ReviewName) {
		t.Fatalf("review finding: %+v", got[1])
	}
	for _, f := range got {
		s := f.Summary()
		for _, want := range []string{f.Role, "mw release-launchers", "misses every launcher improvement"} {
			if !strings.Contains(s, want) {
				t.Fatalf("summary lacks %q: %s", want, s)
			}
		}
	}
}

func TestFindingsSilentOnReleasedAndWithoutEngineCopies(t *testing.T) {
	dir, _ := releasedFixture(t)
	released := func(name, from string) string {
		return `python3 -IB ` + filepath.Join(from, name)
	}
	if got := Findings(released(BuilderName, dir), released(ReviewName, dir), dir); len(got) != 0 {
		t.Fatalf("an installation on the released launchers reports nothing: %+v", got)
	}
	// Without readable released copies beside the engine there is nothing
	// to compare against, so the doctor reports nothing either.
	empty := t.TempDir()
	if got := Findings(released(BuilderName, dir), released(ReviewName, dir), empty); len(got) != 0 {
		t.Fatalf("findings without released copies: %+v", got)
	}
	if got := Findings(released(BuilderName, dir), released(ReviewName, dir), filepath.Join(dir, "missing")); len(got) != 0 {
		t.Fatalf("findings for a missing engine directory: %+v", got)
	}
}

func TestFindingsReportsCustomWrapper(t *testing.T) {
	dir, fork := releasedFixture(t)
	got := Findings("python3 -IB /opt/private/own-wrapper", "", dir)
	if len(got) != 1 || got[0].Kind != "custom" || got[0].Role != "Builder" {
		t.Fatalf("custom finding: %+v", got)
	}
	if !strings.Contains(got[0].Summary(), ExtraFileName) {
		t.Fatalf("a custom wrapper is pointed at the extra-instructions file: %s", got[0].Summary())
	}
	// A custom command is told which launcher its role is meant to run:
	// mw-launcher-context for the Builder, review-launcher for the
	// Code Reviewer.
	got2 := Findings("", "python3 -IB /opt/private/own-reviewer", dir)
	if len(got2) != 1 || got2[0].Role != "Code Reviewer" || got2[0].Released != filepath.Join(dir, ReviewName) {
		t.Fatalf("custom Code Reviewer finding: %+v", got2)
	}
	if !strings.Contains(got2[0].Summary(), ReviewName) || strings.Contains(got2[0].Summary(), BuilderName+"\"") {
		t.Fatalf("the custom Code Reviewer statement names the wrong launcher: %s", got2[0].Summary())
	}
	// A command that uses one released launcher and one fork reports the fork.
	mixed := Findings("python3 -IB "+filepath.Join(dir, BuilderName), "python3 -IB "+filepath.Join(fork, ReviewName), dir)
	if len(mixed) != 1 || mixed[0].Role != "Code Reviewer" || mixed[0].Kind != "fork" {
		t.Fatalf("mixed finding: %+v", mixed)
	}
	// Empty commands are never reported.
	if got := Findings("", "", dir); len(got) != 0 {
		t.Fatalf("empty commands reported: %+v", got)
	}
}

func TestRetargetRewritesOnlyLauncherTokens(t *testing.T) {
	dir, fork := releasedFixture(t)
	review := `REVIEWER_ADAPTER="python3  -IB /opt/adapters/model" python3 -IB ` + filepath.Join(fork, ReviewName) + `  && echo done`
	next, changed, err := Retarget(review, dir)
	if err != nil || !changed {
		t.Fatalf("retarget: changed=%v err=%v", changed, err)
	}
	if !strings.Contains(next, filepath.Join(dir, ReviewName)) || strings.Contains(next, fork) {
		t.Fatalf("rewritten command: %s", next)
	}
	// Everything outside the retargeted token is preserved byte for byte,
	// including the double spaces before && and the internal double space
	// inside the quoted adapter prefix.
	want := `REVIEWER_ADAPTER="python3  -IB /opt/adapters/model" python3 -IB ` + filepath.Join(dir, ReviewName) + `  && echo done`
	if next != want {
		t.Fatalf("the rewritten command must differ only in the launcher token:\n got %q\nwant %q", next, want)
	}
	// A command already on the released launcher reports no change.
	same, changed, err := Retarget(`python3 -IB `+filepath.Join(dir, BuilderName), dir)
	if err != nil || changed || strings.Count(same, " ") != 2 {
		t.Fatalf("released command retargeted: changed=%v err=%v out=%s", changed, err, same)
	}
	// A custom wrapper has no token to retarget.
	if _, _, err := Retarget("python3 -IB /opt/own-wrapper", dir); err == nil {
		t.Fatal("a custom wrapper must not be retargeted silently")
	}
	// Without released copies nothing is rewritten.
	if _, _, err := Retarget(review, filepath.Join(dir, "missing")); err == nil {
		t.Fatal("retarget without released copies must fail")
	}
}

func TestSplitQuotedReproducesTheCommandByteForByte(t *testing.T) {
	for _, command := range []string{
		`python3 -IB /opt/x`,
		`  leading and trailing   `,
		`a\tb\tc  &&\n echo "x  y"  'z z' tail`,
		`REVIEWER_ADAPTER="a  b" python3 -IB review-launcher`,
		"tabs\tand\nnewlines   inside",
	} {
		var joined strings.Builder
		for _, piece := range splitQuoted(command) {
			joined.WriteString(piece)
		}
		if joined.String() != command {
			t.Fatalf("splitQuoted did not preserve the command byte for byte:\n got %q\nwant %q", joined.String(), command)
		}
	}
}
