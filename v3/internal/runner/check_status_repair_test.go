package runner

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// reviewedTemplate is the exact known reviewed Bash template from the
// incident (finding 137): both identical Preflight and PostMerge snapshot
// checks wrap the trusted tar / full-check / tee producer pipeline with
// || exit 1, which turned an infrastructure exit 75 into a Builder defect
// exit 1 (OpenSDR 279, event 6302). The command carries further || exit 1
// occurrences on other lines; only the trusted line may change.
const reviewedTemplate = `set -o pipefail
cd "$MW_CHECKOUT" || exit 1
tar -cf - . | "$root/full-check" "$MW_ID" "$base" "$MW_REVISION" |& tee "$log" || exit 1
verify "$MW_ID" || exit 1
`

// legacyApprovedTemplate is the same reviewed approved command; the name
// documents the legacy side of the transition.
const legacyApprovedTemplate = reviewedTemplate

func repairedLine(template string) string {
	for _, line := range strings.Split(template, "\n") {
		if trustedPipelineLine(line) {
			return strings.Replace(template, line, strings.TrimSuffix(line, "|| exit 1")+checkStatusHandler, 1)
		}
	}
	return template
}

func projectWith(check string) Project {
	return Project{Repo: "/tmp/repo.git", Seconds: 600, Builder: "exit 0", TestRunner: "exit 0", Review: "exit 0", Validate: "exit 0", Deploy: "exit 0", Live: "exit 0", Preflight: check, PostMerge: check, RepairLive: true}
}

func reviewedProject(t *testing.T) (Project, Project) {
	t.Helper()
	old := projectWith(reviewedTemplate)
	next := projectWith(repairedLine(reviewedTemplate))
	if !old.RepairsCheckStatus(next) {
		t.Fatal("the reviewed transition was refused")
	}
	return old, next
}

// TestRepairCheckStatusBashBehavior verifies the actual Bash semantics of the
// transition: a successful pipeline continues every remaining check, a
// genuine worker assertion stays exit 1, and no-admission, worker 75,
// signal, transport, pack and log faults surface as infrastructure 75 —
// never as a pass and never as a Builder defect. The old template's charge
// of exit 75 as a defect is pinned as the reason for the migration.
func TestRepairCheckStatusBashBehavior(t *testing.T) {
	_, nextP := reviewedProject(t)
	// Real environment for the exact approved template: $MW_CHECKOUT is the
	// packed checkout, $root/full-check is a real executable that honours
	// $MW_PROD_CODE (pack, worker and log stages all run as real commands),
	// and the log lives outside the packed directory so tar never reads a
	// file tee is writing.
	fix := func(code string) (dir string, env []string, root string) {
		base := t.TempDir()
		checkout := filepath.Join(base, "checkout")
		outside := filepath.Join(base, "outside")
		for _, d := range []string{checkout, outside, filepath.Join(outside, "bin")} {
			if err := os.MkdirAll(d, 0700); err != nil {
				t.Fatal(err)
			}
		}
		// Like the real full-check, the stub consumes the packed stream.
		script := "#!/bin/sh\ncat >/dev/null\nexit \"$MW_PROD_CODE\"\n"
		full := filepath.Join(outside, "bin", "full-check")
		if err := os.WriteFile(full, []byte(script), 0700); err != nil {
			t.Fatal(err)
		}
		// The trailing reviewed `verify` check is a real successful command;
		// its output is the marker that the remaining checks continued.
		verify := filepath.Join(outside, "bin", "verify")
		if err := os.WriteFile(verify, []byte("#!/bin/sh\necho continued\nexit 0\n"), 0700); err != nil {
			t.Fatal(err)
		}
		root = filepath.Join(outside, "bin")
		env = append(os.Environ(),
			"MW_PROD_CODE="+code,
			"MW_CHECKOUT="+checkout,
			"root="+root,
			"MW_ID=w1", "base=abc", "MW_REVISION=rev1",
			"log="+filepath.Join(outside, "snap.log"),
			"PATH="+root+":"+os.Getenv("PATH"))
		return checkout, env, root
	}
	run := func(command, code string) int {
		t.Helper()
		dir, env, _ := fix(code)
		cmd := exec.Command("bash", "-c", command)
		cmd.Dir = dir
		cmd.Env = env
		out, err := cmd.CombinedOutput()
		if code == "0" && !strings.Contains(string(out), "continued") {
			t.Fatalf("a successful pipeline must continue all remaining checks, output: %s", out)
		}
		if code != "0" && strings.Contains(string(out), "continued") {
			t.Fatalf("a failing pipeline must not continue, output: %s", out)
		}
		if err == nil {
			return 0
		}
		ee, ok := err.(*exec.ExitError)
		if !ok {
			t.Fatal(err)
		}
		return ee.ExitCode()
	}
	for _, tc := range []struct{ prod, oldWant, nextWant int }{
		{0, 0, 0},    // success continues all remaining checks
		{1, 1, 1},    // genuine worker assertion stays failed
		{75, 1, 75},  // the defect: capacity refusal 75 charged as defect 1
		{2, 1, 75},   // transport fault
		{13, 1, 75},  // pack fault
		{143, 1, 75}, // signal
	} {
		if got := run(reviewedTemplate, fmt.Sprint(tc.prod)); got != tc.oldWant {
			t.Fatalf("old template prod=%d: exit %d, want %d", tc.prod, got, tc.oldWant)
		}
		if got := run(nextP.Preflight, fmt.Sprint(tc.prod)); got != tc.nextWant {
			t.Fatalf("repaired template prod=%d: exit %d, want %d", tc.prod, got, tc.nextWant)
		}
	}
	// Real pack fault: tar fails on a missing path inside the checkout. Real
	// log fault: tee fails on an unwritable target. Both are infrastructure
	// in the repaired template and misclassified defects in the old template.
	packFault := strings.Replace(reviewedTemplate, "tar -cf - .", "tar -cf - ./no-such-dir", 1)
	nextPackFault := strings.Replace(nextP.Preflight, "tar -cf - .", "tar -cf - ./no-such-dir", 1)
	dir, env, _ := fix("0")
	if got := runAt(packFault, dir, env); got != 1 {
		t.Fatalf("old template pack fault: exit %d, want 1", got)
	}
	if got := runAt(nextPackFault, dir, env); got != 75 {
		t.Fatalf("repaired template pack fault: exit %d, want 75", got)
	}
	// Log fault via tee failing to write.
	badLog := strings.Replace(nextP.Preflight, `tee "$log"`, `tee "$log/x"`, 1)
	if got := runAt(badLog, dir, env); got != 75 {
		t.Fatalf("repaired template log fault: exit %d, want 75", got)
	}
}

func runAt(command string, dir string, env []string) int {
	cmd := exec.Command("bash", "-c", command)
	cmd.Dir = dir
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	if err == nil {
		return 0
	}
	if ee, ok := err.(*exec.ExitError); ok {
		return ee.ExitCode()
	}
	panic(string(out))
}

// TestRepairCheckStatusVectorBash verifies the whole three-stage PIPESTATUS
// vector under real Bash: only (pack,worker,log) = (0,1,0) is a genuine
// worker assertion (exit 1); any other nonzero outcome, including the
// simultaneous faults (1,0,0), (0,0,1), (1,75,0), (0,1,1) and (0,1,2), is
// infrastructure exit 75.
func TestRepairCheckStatusVectorBash(t *testing.T) {
	for pack := 0; pack <= 2; pack++ {
		for worker := 0; worker <= 2; worker++ {
			for log := 0; log <= 2; log++ {
				pack, worker, log := pack, worker, log
				t.Run(fmt.Sprintf("pack%dworker%dlog%d", pack, worker, log), func(t *testing.T) {
					line := `sh -c 'exit "$MW_PACK"' | sh -c 'exit "$MW_WORKER"' | sh -c 'exit "$MW_LOG"' ` + checkStatusHandler
					script := "set -o pipefail\n" + line + "\necho continued\n"
					cmd := exec.Command("bash", "-c", script)
					cmd.Env = append(os.Environ(),
						"MW_PACK="+fmt.Sprint(pack), "MW_WORKER="+fmt.Sprint(worker), "MW_LOG="+fmt.Sprint(log))
					out, err := cmd.CombinedOutput()
					want := 0
					switch {
					case pack == 0 && worker == 1 && log == 0:
						want = 1
					case pack != 0 || worker != 0 || log != 0:
						want = 75
					}
					got := 0
					if err != nil {
						ee, ok := err.(*exec.ExitError)
						if !ok {
							t.Fatal(err)
						}
						got = ee.ExitCode()
					}
					if got != want {
						t.Fatalf("vector (%d,%d,%d): exit %d, want %d (output %s)", pack, worker, log, got, want, out)
					}
					if want == 0 && !strings.Contains(string(out), "continued") {
						t.Fatalf("vector (%d,%d,%d): success must continue all remaining checks", pack, worker, log)
					}
					if want != 0 && strings.Contains(string(out), "continued") {
						t.Fatalf("vector (%d,%d,%d): failing pipeline must not continue", pack, worker, log)
					}
				})
			}
		}
	}
}

// TestRepairsCheckStatusLegacyCommand pins that the exact approved legacy
// command — three || exit 1 occurrences, only one on the trusted tar /
// full-check / tee line — is accepted, and that its rollback (the exact
// reverse swap) is accepted too.
func TestRepairsCheckStatusLegacyCommand(t *testing.T) {
	oldP := projectWith(legacyApprovedTemplate)
	nextP := projectWith(repairedLine(legacyApprovedTemplate))
	if !oldP.RepairsCheckStatus(nextP) {
		t.Fatal("the reviewed legacy command transition was refused")
	}
	if !nextP.RepairsCheckStatus(oldP) {
		t.Fatal("the documented rollback transition was refused")
	}
	// Everything but the trusted line is byte-identical.
	if strings.Count(nextP.Preflight, "|| exit 1") != 2 {
		t.Fatal("unrelated || exit 1 lines must stay untouched")
	}
}

// TestRepairsCheckStatusRefusals pins the narrowness: any other edit, a
// rewritten handler, a changed threshold, a per-check difference or an
// unrelated policy change is refused.
func TestRepairsCheckStatusRefusals(t *testing.T) {
	oldP, nextP := reviewedProject(t)
	fixed := nextP.Preflight
	mutate := func(f func(p *Project)) Project {
		p := nextP
		f(&p)
		return p
	}
	replaceInPair := func(from, to string) func(*Project) {
		return func(p *Project) {
			p.Preflight = strings.Replace(p.Preflight, from, to, 1)
			p.PostMerge = strings.Replace(p.PostMerge, from, to, 1)
		}
	}
	for name, bad := range map[string]Project{
		"different checks": mutate(func(p *Project) { p.PostMerge = oldP.Preflight }),
		"only one check":   mutate(func(p *Project) { p.PostMerge = oldP.Preflight; p.Preflight = fixed }),
		"rewritten handler": mutate(func(p *Project) {
			p.Preflight, p.PostMerge = fixed+"  # tuned", fixed+"  # tuned"
		}),
		"weakened to exit 0": mutate(func(p *Project) {
			f := strings.Replace(fixed, "exit 75", "exit 0", 1)
			p.Preflight, p.PostMerge = f, f
		}),
		"weakened assertion gate": mutate(replaceInPair("codes[2] == 0 && ", "")),
		"threshold changed":       mutate(replaceInPair("codes[1] == 1", "codes[1] <= 1")),
		"extra command":           mutate(func(p *Project) { p.Preflight, p.PostMerge = fixed + "\nextra-check", fixed + "\nextra-check" }),
		"unrelated policy":        mutate(func(p *Project) { p.TestRunner = "exit 3" }),
		"next keeps exit 1":       mutate(func(p *Project) { p.Preflight, p.PostMerge = fixed + "\nother || exit 1", fixed + "\nother || exit 1" }),
		"missing tee": mutate(func(p *Project) {
			c := strings.Replace(oldP.Preflight, `|& tee "$log"`, "|& cat", 1)
			p.Preflight, p.PostMerge = strings.Replace(c, `"$MW_REVISION" |& cat || exit 1`, `"$MW_REVISION" |& cat `+checkStatusHandler, 1), strings.Replace(c, `"$MW_REVISION" |& cat || exit 1`, `"$MW_REVISION" |& cat `+checkStatusHandler, 1)
		}),
		"missing tar": mutate(func(p *Project) {
			c := strings.Replace(oldP.Preflight, "tar -cf - .", "cp -a .", 1)
			p.Preflight, p.PostMerge = replacePipelineSuffix(c), replacePipelineSuffix(c)
		}),
		"no pipeline": mutate(func(p *Project) {
			c := strings.Replace(oldP.Preflight, ` | "$root/full-check" "$MW_ID" "$base" "$MW_REVISION"`, "", 1)
			p.Preflight, p.PostMerge = replacePipelineSuffix(c), replacePipelineSuffix(c)
		}),
		"two trusted lines": mutate(func(p *Project) {
			line := `tar -cf - other | "$root/full-check" a b c |& tee o.log || exit 1`
			p.Preflight, p.PostMerge = fixed+"\n"+line, fixed+"\n"+line
		}),
		"no pipefail": mutate(func(p *Project) {
			f := strings.Replace(fixed, "set -o pipefail", "set -o errexit", 1)
			p.Preflight, p.PostMerge = f, f
		}),
		"wrapped handler": mutate(func(p *Project) {
			multiline := strings.Replace(fixed, checkStatusHandler,
				"|| {\n  codes=(\"${PIPESTATUS[@]}\")\n  exit 75\n}", 1)
			p.Preflight, p.PostMerge = multiline, multiline
		}),
	} {
		if oldP.RepairsCheckStatus(bad) {
			t.Fatalf("%s was accepted", name)
		}
	}
	// A proposal identical to the bound policy is not a migration.
	if oldP.RepairsCheckStatus(oldP) {
		t.Fatal("identical policy accepted")
	}
	// Both snapshot checks must be present and identical on both sides.
	single := oldP
	single.PostMerge = ""
	if single.RepairsCheckStatus(nextP) {
		t.Fatal("missing PostMerge accepted")
	}
	empty := oldP
	empty.Preflight, empty.PostMerge = "", ""
	if empty.RepairsCheckStatus(nextP) {
		t.Fatal("empty checks accepted")
	}
	// Finding 139: the suffix || exit 1 itself carries two pipe characters, so
	// a loose matcher accepted unrelated pipelines. Each of these two-stage,
	// no-worker or extra-stage lines must refuse in both directions.
	for _, line := range []string{
		"tar file | tee log",
		"tar file | false | tee log",
		"echo star item | echo tee item",
		"tar file | foo | bar | tee log",
		"tar file | \"$root/full-check\" a b | tee log", // two-stage tee after one pipe
	} {
		bad := "set -o pipefail\n" + line + " || exit 1\n"
		next := strings.Replace(bad, " || exit 1", checkStatusHandler, 1)
		if projectWith(bad).RepairsCheckStatus(projectWith(next)) {
			t.Fatalf("unrelated pipeline %q was accepted", line)
		}
		if projectWith(next).RepairsCheckStatus(projectWith(bad)) {
			t.Fatalf("unrelated pipeline %q rollback was accepted", line)
		}
	}
}

// replacePipelineSuffix swaps the suffix of the trusted pipeline line, for
// building proposals whose trusted line is broken in another way.
func replacePipelineSuffix(c string) string {
	for _, line := range strings.Split(c, "\n") {
		if trustedPipelineLine(line) {
			return strings.Replace(c, line, strings.TrimSuffix(line, "|| exit 1")+checkStatusHandler, 1)
		}
	}
	return c
}

// wrappedOpenSDRTemplate is the real installed approved command shape per
// finding 142: the first physical line is the exact wrapper
// `exec /bin/bash -ec 'set -euo pipefail` (no trailing quote), the trusted
// pipeline sits on a later line, and ANOTHER bare `set -euo pipefail`
// appears AFTER the pipeline (line 23 in the real command). The trailing
// directive must never satisfy the policy; only pipefail active at the
// trusted pipeline counts.
const wrappedOpenSDRTemplate = `exec /bin/bash -ec 'set -euo pipefail
cd "$MW_CHECKOUT" || exit 1
tar -cf - . | "$root/full-check" "$MW_ID" "$base" "$MW_REVISION" |& tee "$log" || exit 1
verify "$MW_ID" || exit 1
set -euo pipefail
`
// TestRepairCheckStatusAcceptsWrappedOpenSDRTemplate pins the exact wrapped
// form of the installed command (finding 142): accepted in both directions,
// with the trailing directive after the pipeline ignored. Negatives: the
// sole directive only after the pipeline, a disabled policy via
// `set +o pipefail` before the pipeline (the sticky-flag regression), a
// commented directive, a different wrapper shell and an altered command all
// stay refused.
func TestRepairCheckStatusAcceptsWrappedOpenSDRTemplate(t *testing.T) {
	old := projectWith(wrappedOpenSDRTemplate)
	next := projectWith(repairedLine(wrappedOpenSDRTemplate))
	if next.Preflight == wrappedOpenSDRTemplate {
		t.Fatal("fixture did not change the trusted line")
	}
	if !old.RepairsCheckStatus(next) {
		t.Fatal("the exact wrapped installed command was refused")
	}
	if !next.RepairsCheckStatus(old) {
		t.Fatal("the wrapped rollback transition was refused")
	}
	// The wrapper line and the trailing directive stay byte-identical; only
	// the trusted line changed.
	if !strings.HasPrefix(next.Preflight, "exec /bin/bash -ec 'set -euo pipefail\ncd ") ||
		strings.Count(next.Preflight, "set -euo pipefail") != 2 {
		t.Fatalf("unexpected repaired wrapped template:\n%s", next.Preflight)
	}
	refuse := func(name, template string) {
		t.Helper()
		next := projectWith(repairedLine(template))
		if next.Preflight == template {
			t.Fatalf("%s: fixture did not change the trusted line", name)
		}
		if projectWith(template).RepairsCheckStatus(next) {
			t.Fatalf("%s was accepted", name)
		}
	}
	// The sole effective directive sits only after the pipeline.
	refuse("directive only after the pipeline", strings.Replace(wrappedOpenSDRTemplate,
		"exec /bin/bash -ec 'set -euo pipefail\n", "", 1))
	// Sticky-flag regression: pipefail was enabled and then explicitly
	// disabled before the trusted pipeline, so PIPESTATUS is not protected.
	refuse("set +o pipefail before the pipeline", strings.Replace(wrappedOpenSDRTemplate,
		"cd \"$MW_CHECKOUT\" || exit 1", "set +o pipefail\ncd \"$MW_CHECKOUT\" || exit 1", 1))
	// The disabled form must also refuse its own rollback direction.
	disabled := strings.Replace(wrappedOpenSDRTemplate,
		"cd \"$MW_CHECKOUT\" || exit 1", "set +o pipefail\ncd \"$MW_CHECKOUT\" || exit 1", 1)
	if projectWith(repairedLine(disabled)).RepairsCheckStatus(projectWith(disabled)) {
		t.Fatal("disabled pipefail rollback was accepted")
	}
	refuse("commented directive", strings.Replace(wrappedOpenSDRTemplate,
		"exec /bin/bash -ec 'set -euo pipefail", "# exec /bin/bash -ec 'set -euo pipefail", 1))
	// Only the exact known wrapper line is accepted: a different shell, a
	// different flag order or a plain bare directive on the first line of
	// this wrapped shape (where it would be an sh command, not the bash -c
	// script) is refused.
	refuse("different wrapper shell", strings.Replace(wrappedOpenSDRTemplate,
		"exec /bin/bash -ec", "exec bash -ec", 1))
	refuse("wrapper flags reordered", strings.Replace(wrappedOpenSDRTemplate,
		"exec /bin/bash -ec 'set -euo pipefail", "exec /bin/bash -e -c 'set -euo pipefail", 1))
	// An altered command in the proposal differs from the bound policy
	// beyond the one trusted line and stays refused in both directions.
	alteredNext := strings.Replace(repairedLine(wrappedOpenSDRTemplate),
		"verify \"$MW_ID\" || exit 1", "verify \"$MW_ID\" || exit 3", 1)
	if projectWith(wrappedOpenSDRTemplate).RepairsCheckStatus(projectWith(alteredNext)) {
		t.Fatal("altered command was accepted")
	}
	if projectWith(alteredNext).RepairsCheckStatus(projectWith(repairedLine(wrappedOpenSDRTemplate))) {
		t.Fatal("altered bound command rollback was accepted")
	}
	// Real Bash behavior of the exact wrapped form after migration: success
	// continues the remaining checks, a genuine worker assertion stays a
	// failed check, and a capacity refusal 75 is infrastructure. The wrapped
	// form is executed exactly as installed: the outer shell runs the whole
	// command with the wrapper quote closed at the very end, so the first
	// line execs bash -ec with the remaining lines as its quoted script. The
	// closing quote sits on its own final physical line and never touches
	// the pinned policy matching, which is line based.
	closed := func(c string) string { return c + "'\n" }
	if !projectWith(closed(wrappedOpenSDRTemplate)).RepairsCheckStatus(projectWith(closed(repairedLine(wrappedOpenSDRTemplate)))) {
		t.Fatal("the closed wrapped installed command was refused")
	}
	repaired := closed(repairedLine(wrappedOpenSDRTemplate))
	_, env, dir := wrappedEnv(t, "0")
	if got := runWrapped(t, repaired, dir, env); got != 0 {
		t.Fatalf("wrapped repaired success: exit %d, want 0", got)
	}
	_, env, dir = wrappedEnv(t, "1")
	if got := runWrapped(t, repaired, dir, env); got != 1 {
		t.Fatalf("wrapped repaired worker assertion: exit %d, want 1", got)
	}
	_, env, dir = wrappedEnv(t, "75")
	if got := runWrapped(t, repaired, dir, env); got != 75 {
		t.Fatalf("wrapped repaired capacity refusal: exit %d, want 75", got)
	}
	// The disabled-pipefail variant is refused by the policy, and its real
	// Bash behavior shows why: with pipefail off the pipeline status is
	// tee's, so a worker 75 with a healthy tee wrongly falls through as
	// success. This pins the never-pass reason for the refusal above.
	_, env, dir = wrappedEnv(t, "75")
	if got := runWrapped(t, closed(repairedLine(disabled)), dir, env); got != 0 {
		t.Fatalf("disabled pipefail must not be accepted; it exits %d (want the buggy 0)", got)
	}
}
// wrappedEnv builds the real environment for the wrapped template; the log
// lives outside the packed checkout so tar never races tee's file.
func wrappedEnv(t *testing.T, prod string) (checkout string, env []string, dir string) {
	t.Helper()
	base := t.TempDir()
	checkout = filepath.Join(base, "checkout")
	outside := filepath.Join(base, "outside")
	for _, d := range []string{checkout, outside, filepath.Join(outside, "bin")} {
		if err := os.MkdirAll(d, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(outside, "bin", "full-check"),
		[]byte("#!/bin/sh\ncat >/dev/null\nexit \"$MW_PROD_CODE\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outside, "bin", "verify"),
		[]byte("#!/bin/sh\necho continued\nexit 0\n"), 0700); err != nil {
		t.Fatal(err)
	}
	env = append(os.Environ(),
		"MW_PROD_CODE="+prod,
		"MW_CHECKOUT="+checkout,
		"root="+filepath.Join(outside, "bin"),
		"MW_ID=w1", "base=abc", "MW_REVISION=rev1",
		"log="+filepath.Join(outside, "snap.log"),
		"PATH="+filepath.Join(outside, "bin")+":"+os.Getenv("PATH"))
	return checkout, env, checkout
}
// runWrapped runs the command exactly as the installed wrapper does: /bin/sh
// -ec with the command as the script, so the first line execs bash -ec with
// the remaining lines as its quoted script.
func runWrapped(t *testing.T, command, dir string, env []string) int {
	t.Helper()
	cmd := exec.Command("/bin/sh", "-ec", command)
	cmd.Dir = dir
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	if err == nil {
		return 0
	}
	if ee, ok := err.(*exec.ExitError); ok {
		return ee.ExitCode()
	}
	panic(string(out))
}
// openSDRTemplate is the real installed approved command (finding 141, SHA
// 4a5b3e1a...): identical Preflight and PostMerge using the standalone
// directive `set -euo pipefail`, which contains neither `set -o pipefail`
// as a substring nor any commented mention. Only the trusted line may
// change; the directive and every other byte stay identical.
const openSDRTemplate = `set -euo pipefail
cd "$MW_CHECKOUT" || exit 1
tar -cf - . | "$root/full-check" "$MW_ID" "$base" "$MW_REVISION" |& tee "$log" || exit 1
verify "$MW_ID" || exit 1
`

// TestRepairCheckStatusAcceptsOpenSDRTemplate pins that the actual installed
// OpenSDR template — `set -euo pipefail` — is accepted in both directions
// and that pipefail mentions in comments, only after the pipeline, or
// nowhere stay refused. Regression: the earlier loose
// strings.Contains(..., "set -o pipefail") check refused this real form.
func TestRepairCheckStatusAcceptsOpenSDRTemplate(t *testing.T) {
	old := projectWith(openSDRTemplate)
	next := projectWith(repairedLine(openSDRTemplate))
	if next.Preflight == openSDRTemplate {
		t.Fatal("fixture did not change the trusted line")
	}
	if !old.RepairsCheckStatus(next) {
		t.Fatal("the installed OpenSDR set -euo pipefail template was refused")
	}
	if !next.RepairsCheckStatus(old) {
		t.Fatal("the OpenSDR rollback transition was refused")
	}
	// The directive itself stays byte-identical; nothing else changes.
	if !strings.HasPrefix(next.Preflight, "set -euo pipefail\ncd ") ||
		strings.Count(next.Preflight, "|| exit 1") != 2 {
		t.Fatalf("unexpected repaired template:\n%s", next.Preflight)
	}
	// Refusals: the exact transition with a broken pipefail policy.
	refuse := func(name, template string) {
		t.Helper()
		next := projectWith(repairedLine(template))
		if next.Preflight == template {
			t.Fatalf("%s: fixture did not change the trusted line", name)
		}
		if projectWith(template).RepairsCheckStatus(next) {
			t.Fatalf("%s was accepted", name)
		}
	}
	refuse("commented pipefail", strings.Replace(openSDRTemplate,
		"set -euo pipefail", "# set -euo pipefail (comment only)", 1))
	refuse("pipefail only after the pipeline", strings.Replace(openSDRTemplate,
		"set -euo pipefail\n", "", 1)+"\nset -euo pipefail")
	refuse("no pipefail at all", strings.Replace(openSDRTemplate,
		"set -euo pipefail", "set -eu", 1))
	refuse("pipefail embedded in a larger line",
		strings.Replace(openSDRTemplate, "set -euo pipefail",
			"echo set -euo pipefail", 1))
	// The legacy form keeps working beside the OpenSDR form.
	if !projectWith(reviewedTemplate).RepairsCheckStatus(projectWith(repairedLine(reviewedTemplate))) {
		t.Fatal("the legacy set -o pipefail form was refused")
	}

	// Real Bash behavior of the installed form after migration: success
	// continues the remaining checks, a genuine worker assertion stays a
	// failed check (exit 1), and a capacity refusal 75 is infrastructure.
	repaired := repairedLine(openSDRTemplate)
	_, env, dir := openSDREnv(t, "0")
	if got := runAt(repaired, dir, env); got != 0 {
		t.Fatalf("OpenSDR repaired success: exit %d, want 0", got)
	}
	_, env, dir = openSDREnv(t, "1")
	if got := runAt(repaired, dir, env); got != 1 {
		t.Fatalf("OpenSDR repaired worker assertion: exit %d, want 1", got)
	}
	_, env, dir = openSDREnv(t, "75")
	if got := runAt(repaired, dir, env); got != 75 {
		t.Fatalf("OpenSDR repaired capacity refusal: exit %d, want 75", got)
	}
}

// openSDREnv builds the real environment for the exact installed template:
// the stub full-check consumes the packed stream and honours $MW_PROD_CODE,
// the log lives outside the packed checkout so tar never races tee's file
// (finding 140), and the worker drains stdin through cat before exiting.
func openSDREnv(t *testing.T, prod string) (checkout string, env []string, dir string) {
	t.Helper()
	base := t.TempDir()
	checkout = filepath.Join(base, "checkout")
	outside := filepath.Join(base, "outside")
	for _, d := range []string{checkout, outside, filepath.Join(outside, "bin")} {
		if err := os.MkdirAll(d, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(outside, "bin", "full-check"),
		[]byte("#!/bin/sh\ncat >/dev/null\nexit \"$MW_PROD_CODE\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outside, "bin", "verify"),
		[]byte("#!/bin/sh\necho continued\nexit 0\n"), 0700); err != nil {
		t.Fatal(err)
	}
	env = append(os.Environ(),
		"MW_PROD_CODE="+prod,
		"MW_CHECKOUT="+checkout,
		"root="+filepath.Join(outside, "bin"),
		"MW_ID=w1", "base=abc", "MW_REVISION=rev1",
		"log="+filepath.Join(outside, "snap.log"),
		"PATH="+filepath.Join(outside, "bin")+":"+os.Getenv("PATH"))
	return checkout, env, checkout
}
