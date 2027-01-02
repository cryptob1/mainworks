package runner

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"

	"mainworks.local/v3/internal/doctor"
	"mainworks.local/v3/internal/gitops"
	"mainworks.local/v3/internal/ledger"
)

// Candidate-only failure attribution. A repair on main cannot fix a check
// that fails only on a candidate, yet filing one occupies a Builder, holds
// the original item behind an incident until the repair lands and needs an
// operator to unwind. So before the Doctor opens a repair item, recorded
// facts decide whether the failing check also fails on the base revision:
// the recorded base and candidate results of the failed Test Runner run,
// the most recent full pass recorded on that exact main revision and the
// recorded base failures tied to the same failing check, plus the paths the
// candidate changes between the two revisions (a read-only Git diff, never
// a test run). If the check passes on the base, fails on the candidate and
// the candidate changes files the recorded failure names, the Doctor does
// not file a repair: it returns the item to its own Builder as a normal
// rework, carrying the failing check, the base-passes evidence and the
// candidate paths involved. A failure that also occurs on the base, or one
// whose base result is unknown or that cannot be attributed to the
// candidate's changed files, still opens a repair, and the repair states
// the recorded base evidence honestly.

// doctorBaseFacts is the recorded evidence about the failing checks and
// the candidate that failed them. Every failing check carries its own
// recorded base verdict: one case's evidence is never applied to another.
type doctorBaseFacts struct {
	Base      string
	Candidate string
	FailedAt  time.Time
	Checks    []doctorCheckFacts
	Paths     []string
}

// doctorCheckFacts is the recorded base evidence for one failing check.
type doctorCheckFacts struct {
	Check        string
	Detail       string
	Passed       bool
	PassedAt     time.Time
	PassedVia    string
	FailedOnBase bool
	FailedVia    string
}

// doctorFullRunMark decides from real gate output whether a passing run
// covered the complete suite. It is false when the output shows a test
// selection (` · selected=` lane) or a skipped check: a path-gated check
// whose paths the diff did not touch never runs, and the gate records
// `SKIP <check> (no matching path)` for it. A pass whose output carries
// either marker is a subset run and is never base-passes evidence for a
// check it did not execute.
func doctorFullRunMark(detail string) bool {
	if strings.Contains(detail, " · selected=") {
		return false
	}
	for _, line := range strings.Split(detail, "\n") {
		if strings.HasPrefix(line, "SKIP ") && strings.Contains(line, " (no matching path)") {
			return false
		}
	}
	return true
}

// doctorFailCheck matches the failing check markers a Test Runner output
// records, so a base failure is tied to the exact failing check and an
// unrelated failure on main never blocks attribution. Go suites print
// `--- FAIL: Name`; the Node suites print the TAP markers `not ok - <file>`,
// `not ok <n> - <name>` and the bare `not ok <file>` the bounded runner
// records, so the same attribution works for every suite the gate runs.
var doctorFailCheck = regexp.MustCompile(`(?m)^[ \t]*(?:--- FAIL: |FAIL: +)(\S+)|^[ \t]*not ok (?:[0-9]+ -|- )?(\S+)`)

// doctorBaselineLine matches the per-case base comparison the gate itself
// records beside a failed selection check: the recorded per-test base
// result the criterion asks the Doctor to use. The base revision is
// abbreviated, so it matches by prefix.
var doctorBaselineLine = regexp.MustCompile(`(?m)^BASELINE base=(\S+) check=(\S+)(?: case=(\S+))? verdict=(new|pre-existing|unknown)`)

// doctorFailingChecks lists the distinct check names a recorded Test Runner
// output names as failed.
func doctorFailingChecks(detail string) []string {
	var out []string
	for _, c := range doctorCheckSections(detail) {
		out = append(out, c.Check)
	}
	return out
}

// doctorCheckSections splits a recorded Test Runner output into per-check
// sections. Each failing check owns its marker line and every following
// line up to the next failing marker or BASELINE label. It also owns the
// lines the runner emitted just before its marker: the bounded Node runner
// prints each child's complete spec output — including the ✖ failure block
// that names the changed path — before `mainworks: test file ended:` and
// the generic `not ok - <file>` marker, so without this upward extension
// the failure message would belong to no check and the check would look
// unattributable. A Node section ends at its own `test file failed` line,
// the runner's trailing line for that file: in real gate output a run's
// BASELINE labels all come after the whole check, so a second failing
// file's spec block follows the first file's trailing lines. Closing the
// section there holds those later lines as pending for the next marker,
// so each file keeps its own spec block through `mainworks: test file
// ended:` and never inherits another file's failure text. Go sections,
// whose message follows the `--- FAIL:` marker, keep every following line
// up to the next failing marker or BASELINE label; pending lines reset at
// BASELINE labels, so a check named by several failing cases keeps only
// its own evidence. A nested Go subtest marker (`    --- FAIL:
// Parent/sub`) does not open a check of its own: real `go test` output
// prints the parent marker, then the indented subtest marker, then the
// indented assertion that names the changed path, so a separate parent
// section would hold no evidence and route an unattributable repair to
// main while its subtest went to rework. The subtest folds into its
// parent instead, and the parent carries the whole evidence.
func doctorCheckSections(detail string) []doctorCheckFacts {
	var out []doctorCheckFacts
	byName := map[string]int{}
	var cur *doctorCheckFacts
	var curNode bool
	var pending []string
	for _, line := range strings.Split(detail, "\n") {
		if curNode && strings.TrimSpace(line) == "test file failed" {
			cur.Detail += "\n" + line
			cur, curNode, pending = nil, false, nil
			continue
		}
		if m := doctorFailCheck.FindStringSubmatch(line); m != nil {
			name := m[1]
			if name == "" {
				name = m[2]
			}
			// An indented Go subtest marker belongs to the failing check
			// already open above it: fold it and the assertion lines that
			// follow into that parent section. Only a top-level marker (or a
			// subtest with no open parent) starts a check.
			if m[1] != "" && line != strings.TrimLeft(line, " \t") && cur != nil {
				cur.Detail += "\n" + line
				continue
			}
			head := strings.Join(pending, "\n")
			pending = nil
			curNode = strings.HasPrefix(strings.TrimSpace(line), "not ok")
			if i, ok := byName[name]; ok {
				cur = &out[i]
				if head != "" {
					cur.Detail += "\n" + head
				}
			} else {
				out = append(out, doctorCheckFacts{Check: name, Detail: line})
				byName[name] = len(out) - 1
				cur = &out[byName[name]]
				if head != "" {
					cur.Detail = head + "\n" + cur.Detail
				}
			}
			continue
		}
		if strings.HasPrefix(line, "BASELINE ") {
			cur, pending = nil, nil
			continue
		}
		if cur != nil {
			cur.Detail += "\n" + line
			continue
		}
		pending = append(pending, line)
	}
	return out
}

// doctorBaseFacts gathers the recorded facts for the acting work item. The
// second result is false when the base result is not recorded, in which
// case the previous behavior stands unchanged.
func (p Project) doctorBaseFacts(ctx context.Context, s *ledger.Store, w ledger.Work) (doctorBaseFacts, bool) {
	var f doctorBaseFacts
	detail, base, candidate, failedAt, ok, err := s.DoctorCandidateFailure(ctx, w.ID, w.Epoch)
	if err != nil || !ok || base == "" || base != w.Base || candidate == "" {
		return f, false
	}
	f.Base, f.Candidate, f.FailedAt = base, candidate, failedAt
	f.Checks = doctorCheckSections(detail)
	// The failed run's own recorded BASELINE lines decide the per-check base
	// result directly, before any indirect evidence: verdict=new is the
	// recorded base-passes evidence for that exact case, verdict=pre-existing
	// is a same-check base failure. Neither costs a second test run here,
	// and both work for the Node suites whose output carries no Go marker.
	for _, m := range doctorBaselineLine.FindAllStringSubmatch(detail, -1) {
		if !strings.HasPrefix(base, m[1]) {
			continue
		}
		name := m[3]
		if name == "" {
			name = m[2]
		}
		for i := range f.Checks {
			if f.Checks[i].Check != name {
				continue
			}
			switch m[4] {
			case "new":
				f.Checks[i].Passed = true
				f.Checks[i].PassedVia = "BASELINE verdict=new on " + m[1]
			case "pre-existing":
				f.Checks[i].FailedOnBase = true
				f.Checks[i].FailedVia = "BASELINE verdict=pre-existing on " + m[1]
			}
		}
	}
	passedAt, passed, failedDetails, err := s.DoctorBaseResult(ctx, base)
	if err != nil {
		return f, false
	}
	if passed {
		// A recorded full pass on the exact base revision — explicitly
		// recorded as a run with no test selection — is evidence for every
		// failing check of that run. A selection-scoped pass never reaches
		// here, so it cannot stand in for a check it never ran.
		for i := range f.Checks {
			f.Checks[i].Passed, f.Checks[i].PassedAt = true, passedAt
			f.Checks[i].PassedVia = fmt.Sprintf("full pass recorded on %s at %s", base, passedAt.UTC().Format(time.RFC3339))
		}
	}
	// A base failure counts against one check only when the recorded base
	// output names that same check. An unrelated failure on main neither
	// blocks attribution nor claims the same-check evidence.
	for _, d := range failedDetails {
		for _, c := range doctorFailingChecks(d) {
			for i := range f.Checks {
				if f.Checks[i].Check == c {
					f.Checks[i].FailedOnBase = true
					f.Checks[i].FailedVia = "a recorded base failure of the same check"
				}
			}
		}
	}
	var evidenced bool
	for i := range f.Checks {
		if f.Checks[i].Passed || f.Checks[i].FailedOnBase {
			evidenced = true
		}
	}
	if !evidenced {
		// The base result is not recorded for any failing check: do not
		// attribute, do not change the verdict, and never rerun the check
		// to find out.
		return f, false
	}
	// The candidate paths involved: what changed between the base and the
	// failed candidate, intersected with the paths the recorded failure
	// output names. A diff error only loses attribution, never invents it.
	if paths, err := gitops.ChangedPaths(ctx, p.Repo, base, candidate); err == nil {
		for _, path := range paths {
			if strings.Contains(detail, path) {
				f.Paths = append(f.Paths, path)
			}
		}
	}
	return f, true
}

// doctorCheckPaths lists the candidate paths the recorded output of one
// failing check names. A path another check's section names is not this
// check's evidence.
func doctorCheckPaths(c doctorCheckFacts, paths []string) []string {
	var out []string
	for _, path := range paths {
		if strings.Contains(c.Detail, path) && !slices.Contains(out, path) {
			out = append(out, path)
		}
	}
	return out
}

// doctorCandidateNote is the evidence the item's own Builder reads beside
// its recorded failure: only the verified candidate-only checks, each with
// its own base-passes record and its own candidate paths.
func doctorCandidateNote(v doctor.Verdict, f doctorBaseFacts, checks []doctorCheckFacts) string {
	var names, paths []string
	for _, c := range checks {
		names = append(names, c.Check)
		for _, path := range doctorCheckPaths(c, f.Paths) {
			if !slices.Contains(paths, path) {
				paths = append(paths, path)
			}
		}
	}
	evidence := ""
	for _, c := range checks {
		if c.PassedVia != "" && !slices.Contains(strings.Split(evidence, "; "), c.PassedVia) {
			if evidence != "" {
				evidence += "; "
			}
			evidence += c.PassedVia
		}
	}
	if evidence == "" {
		evidence = "the recorded base result"
	}
	return doctor.ClampLine(fmt.Sprintf("Factory Doctor: the failing check %s is candidate-only: it failed on candidate %s but the recorded base result shows the same check passed on base %s (%s). Candidate paths involved: %s. Rework the candidate on this item; a repair on main cannot fix this failure.",
		strings.Join(names, ", "), f.Candidate, f.Base, evidence, strings.Join(paths, ", ")), 600)
}

// doctorRepairEvidence states the recorded base evidence in a repair that
// is still allowed to open against main, honestly scoped to each failing
// check that has a recorded base result. A check whose base result is
// unknown keeps the plain repair behaviour and never receives an invented
// evidence line.
func doctorRepairEvidence(v doctor.Verdict, f doctorBaseFacts, checks []doctorCheckFacts) doctor.Verdict {
	for _, c := range checks {
		var line string
		if c.FailedOnBase {
			line = fmt.Sprintf("Base evidence: the same check (%s) also failed on base %s (%s).", c.Check, f.Base, c.FailedVia)
		} else if c.Passed {
			line = fmt.Sprintf("Base evidence: the check %s passed on base %s (%s), but the failure is not attributable to the candidate's changed files.",
				c.Check, f.Base, c.PassedVia)
		} else {
			continue
		}
		v.RepairCriteria = doctor.ClampLine(strings.TrimSpace(v.RepairCriteria)+" "+line, doctor.MaxCriteria)
	}
	return v
}

// intermittentValidationFailures extracts failing tests from a validation or
// post-review check output whose failure section does not mention any path
// changed by the candidate between base and candidate.
func stripRunnerHeader(detail string) string {
	first, rest, ok := strings.Cut(detail, "\n")
	if ok && strings.Contains(first, " · base ") && strings.Contains(first, " · submission ") && strings.Contains(first, " · candidate ") {
		return rest
	}
	return detail
}

func isPathChar(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_' || b == '-' || b == '.' || b == '/'
}

func detailMentionsToken(body, token string) bool {
	if token == "" {
		return false
	}
	for offset := 0; offset < len(body); {
		idx := strings.Index(body[offset:], token)
		if idx < 0 {
			return false
		}
		start := offset + idx
		end := start + len(token)
		leftOK := start == 0 || !isPathChar(body[start-1])
		rightOK := end == len(body) || !isPathChar(body[end])
		if leftOK && rightOK {
			return true
		}
		offset = start + 1
	}
	return false
}

var goFailPackageRe = regexp.MustCompile(`^\s*FAIL\s+([^\s]+)`)

// detailGoPackage extracts the Go package import path from a failing test
// section, such as "FAIL\texample.com/mod/v3/internal/sub [build failed]" or
// "FAIL\texample.com/mod/v3/internal/sub 0.012s".
func detailGoPackage(body string) string {
	for _, line := range strings.Split(body, "\n") {
		if m := goFailPackageRe.FindStringSubmatch(line); m != nil {
			pkg := m[1]
			if pkg != "" && !strings.HasSuffix(pkg, ".go") {
				return pkg
			}
		}
	}
	return ""
}

func detailMentionsChangedPath(body, changedPath string) bool {
	changedPath = strings.TrimPrefix(strings.TrimSpace(changedPath), "./")
	if changedPath == "" {
		return false
	}
	if detailMentionsToken(body, changedPath) {
		return true
	}
	base := path.Base(changedPath)
	if base == "" || base == "." || base == "/" || !detailMentionsToken(body, base) {
		return false
	}
	// When go test prints a package line in the failure section, require that
	// the changed file's directory matches that package so an unrelated file
	// with the same base name in another package is not misattributed.
	if pkg := detailGoPackage(body); pkg != "" {
		dir := path.Dir(changedPath)
		if dir == "." {
			return !strings.Contains(pkg, "/")
		}
		return pkg == dir || strings.HasSuffix(pkg, "/"+dir)
	}
	return true
}

func detailMentionsPath(detail, p string) bool {
	if p == "" {
		return false
	}
	return detailMentionsToken(stripRunnerHeader(detail), p)
}

func (p Project) intermittentValidationFailures(ctx context.Context, base, candidate, detail string) []doctorCheckFacts {
	checks := doctorCheckSections(detail)
	if len(checks) == 0 || base == "" || candidate == "" || p.Repo == "" {
		return nil
	}
	paths, err := gitops.ChangedPaths(ctx, p.Repo, base, candidate)
	if err != nil {
		return nil
	}
	var untouched []doctorCheckFacts
	for _, c := range checks {
		name := strings.TrimSpace(c.Check)
		if name == "" {
			continue
		}
		body := stripRunnerHeader(c.Detail)
		touched := false
		for _, cp := range paths {
			if detailMentionsChangedPath(body, cp) {
				touched = true
				break
			}
		}
		if !touched {
			untouched = append(untouched, c)
		}
	}
	return untouched
}

// recordIntermittentValidationFailures files or updates one intermittent-test
// item per failing test that the candidate did not touch. It never reruns any
// check.
func (p Project) recordIntermittentValidationFailures(ctx context.Context, s *ledger.Store, a ledger.Assignment, r ledger.Result) {
	if s == nil || r.Outcome != "failed" {
		return
	}
	if a.Stage != "validation" && a.Stage != "merged" && a.Stage != "released" {
		return
	}
	for _, c := range p.intermittentValidationFailures(ctx, r.Base, r.Candidate, r.Detail) {
		_, _, err := s.UpsertIntermittentTest(ctx, ledger.IntermittentFailure{
			WorkID:    a.ID,
			Stage:     a.Stage,
			Base:      r.Base,
			Candidate: r.Candidate,
			Test:      c.Check,
			Output:    strings.TrimSpace(c.Detail),
		})
		if err != nil {
			fmt.Fprintf(os.Stderr, "intermittent test record for work %d (%s): %v\n", a.ID, c.Check, err)
		}
	}
}

// doctorAttributeCandidate applies the recorded base facts to a repair
// verdict before it can open a repair item, per failing check. A check
// with a recorded base pass, no recorded base failure and a changed path
// its own output names is candidate-only: it is returned to the item's own
// Builder with the rework note and never listed in any repair. The other
// checks keep the repair and carry their own recorded evidence. The last
// result lists the candidate-only checks; it is empty when nothing is
// returned. onlyAll reports whether every failing check is candidate-only,
// so the caller knows the repair has nothing left to open for.
func (p Project) doctorAttributeCandidate(ctx context.Context, s *ledger.Store, w ledger.Work, v doctor.Verdict) (doctor.Verdict, string, []doctorCheckFacts, bool) {
	if v.Action != doctor.Repair {
		return v, "", nil, false
	}
	f, ok := p.doctorBaseFacts(ctx, s, w)
	if !ok {
		return v, "", nil, false
	}
	var rework, repair []doctorCheckFacts
	for _, c := range f.Checks {
		if c.Passed && !c.FailedOnBase && len(doctorCheckPaths(c, f.Paths)) > 0 {
			rework = append(rework, c)
		} else {
			repair = append(repair, c)
		}
	}
	var note string
	if len(rework) > 0 {
		note = doctorCandidateNote(v, f, rework)
	}
	v = doctorRepairEvidence(v, f, repair)
	return v, note, rework, len(rework) > 0 && len(rework) == len(f.Checks)
}

// doctorReworkReturn returns candidate-only checks to the item's own
// Builder as a normal rework. The note lands beside the recorded failure
// through the authorized ledger path; the item keeps its stage, its epoch
// and every gate, so the ordinary rework path hands it back to its own
// Builder. No repair item opens against main and no hold is taken. A held
// or otherwise unreturnable item escalates instead: a repair on main
// cannot fix a candidate-only failure, and the doctor never releases a
// hold or resumes work on its own word. A parked item takes the note and
// then escalates too: its failure counters keep it out of automatic
// dispatch, so recording the note alone would leave it parked forever —
// the authorized Lead decision path hands it back for one more attempt or
// tells the operator. When other failing checks keep
// their repair and the rework was recorded, the last result is false and
// the caller opens that repair; otherwise the first four results stand.
// When the item is held or otherwise unreturnable and other failing checks
// keep their repair, the candidate-only failure escalates to the operator
// and the caller still opens that repair, as the operations guide says.
func (p Project) doctorReworkReturn(ctx context.Context, s *ledger.Store, st ledger.State, w ledger.Work, inc doctor.Incident, code string, v doctor.Verdict, note string, onlyAll bool) (string, string, int64, error, bool) {
	if w.Stage != "rework" || w.Held() {
		err := p.doctorEscalate(ctx, s, st, inc, code, time.Now())
		if err == nil && onlyAll {
			return doctor.Escalate, doctor.OutcomeEscalated, 0, nil, true
		}
		if err != nil && onlyAll {
			if errors.Is(err, ledger.ErrBusy) {
				return v.Action, doctor.OutcomeInvestigating, 0, err, true
			}
			return v.Action, doctor.OutcomeRefused, 0, err, true
		}
		// A mixed run escalates the unreturnable candidate-only failure;
		// the remaining failing checks keep their repair on main, so the
		// caller still opens it.
		return "", "", 0, nil, false
	}
	if err := s.DoctorRework(ctx, ledger.Work{ID: w.ID, Epoch: w.Epoch}, note); err != nil {
		if errors.Is(err, ledger.ErrStale) {
			return v.Action, doctor.OutcomeObserved, 0, err, true
		}
		return v.Action, doctor.OutcomeRefused, 0, err, true
	}
	// A parked item keeps its failure counters even with the note recorded,
	// so the automatic dispatch filter would never run it again and the
	// return would buy nothing. Only the authorized Lead decision path can
	// resume it: one authorized escalation there asks for the one extra
	// attempt or the operator's review, and the Lead decision records itself
	// on the item. The recorded note travels with the
	// item either way, so whoever resumes it reads the base-passes evidence.
	if w.Parked() {
		err := p.doctorEscalate(ctx, s, st, inc, code, time.Now())
		if err != nil && !errors.Is(err, ledger.ErrStale) {
			if errors.Is(err, ledger.ErrBusy) {
				return v.Action, doctor.OutcomeInvestigating, 0, err, true
			}
			return v.Action, doctor.OutcomeRefused, 0, err, true
		}
		if onlyAll {
			return doctor.Escalate, doctor.OutcomeEscalated, 0, nil, true
		}
		// A mixed run escalates the parked candidate-only failure; the
		// remaining failing checks keep their repair on main.
		return "", "", 0, nil, false
	}
	// The recorded rework note is the return ticket: the candidate-only
	// checks are back with their own Builder as a normal rework. The
	// observed outcome keeps the incident on its usual backoff; a repeat
	// finds the note already recorded at this epoch and buys nothing new.
	if onlyAll {
		return doctor.None, doctor.OutcomeObserved, 0, nil, true
	}
	// The remaining failing checks keep their repair on main.
	return "", "", 0, nil, false
}
