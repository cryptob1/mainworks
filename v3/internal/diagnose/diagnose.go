// Package diagnose explains failed checks with deterministic rules over
// existing runner output. It calls no model and no service.
//
// Summary is private. It quotes the log for the Builder returning to
// rework. Sentence is public. It returns only fixed, allowlisted wording and
// a validated count, never text taken from the log.
//
// Both keep a sandbox or host fault and blocked QA that lacked evidence apart
// from a proven product failure. Summary redacts URLs, paths, email addresses
// and credentials from the QA text it quotes. Logs are matched, never obeyed.
package diagnose

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Kind is a recognized failure class.
type Kind int

const (
	Unrecognized Kind = iota
	Compile
	Assertion
	Browser
	Timeout
	Format
	Review
	Infrastructure
	MissingEvidence
	Conflict
	SecretScan
	ScannerUnavailable
)

var kindNames = [...]string{"unrecognized", "compiler failure", "assertion mismatch", "browser expectation", "timeout", "response format", "review rejection", "infrastructure failure", "missing evidence", "merge conflict", "secret scan failure", "secret scanner unavailable"}

func (k Kind) String() string { return kindNames[k] }

// Failure holds private details extracted from one runner result.
type Failure struct {
	Kind                                          Kind
	Role, Check, Test, Location, Expected, Actual string
	// Failed counts distinct failing tests, without parents of failing subtests.
	Failed int
	// Infrastructure is a fixed description of a host or sandbox fault.
	// Missing is the redacted step that blocked QA lacked evidence for, and
	// QAReason the redacted blocked reason when no step is named.
	Infrastructure, Missing, QAReason string
	// InfraCode is a fixed short code for the host fault: namespace, disk,
	// network or host. It never carries log text.
	InfraCode string
	// Scan is "finding" when the build secret scan blocked the candidate and
	// "unavailable" when the scanner never ran. ScanFile, ScanLine and ScanRule
	// name the earliest finding's validated repository-relative location and
	// rule ID, empty or zero when not reported or unsafe. No value is kept.
	Scan, ScanFile, ScanRule string
	ScanLine                 int
}

// Roles and their stage names. Only these names appear in a public sentence.
var roles = map[string]string{
	"Builder":       "Building",
	"Test Runner":   "Testing",
	"Code Reviewer": "Code review",
	"Validator":     "Validation",
	"Merge writer":  "Merge",
	"Deployer":      "Deployment",
}

const extension = `(?:go|py|ts|tsx|js|jsx|mjs|cjs|mts|cts|rs|java|rb|sh|php|cs|kt|swift)`

var (
	header   = regexp.MustCompile(`(?m)^(Builder|Test Runner|Code Reviewer|Validator|Merge writer|Deployer) · `)
	required = regexp.MustCompile(`(?m)^Required check (\S+)`)
	deadline = regexp.MustCompile(`context deadline exceeded`)
	compile  = regexp.MustCompile(`(?m)\[build failed\]|\berror TS\d{4}\b|^\S+\.go:\d+:\d+: |\bSyntaxError\b|(?i:\bcompilation failed\b)|\berror\[E\d{4}\]|\bcannot find package\b|\bundefined: \w`)
	browser  = regexp.MustCompile(`expect\((?:locator|page)\)|\bto(?:BeVisible|BeHidden|BeEnabled|BeChecked|HaveText|ContainText|HaveURL|HaveTitle|HaveCount|HaveAttribute|HaveValue|HaveScreenshot)\b|\bwaiting for (?:locator|selector|getBy)`)
	format   = regexp.MustCompile(`(?i)json: cannot unmarshal|invalid character [^\n]{1,40} looking for|unexpected token [^\n]{1,40} in json|JSONDecodeError|unexpected end of JSON input|is not valid JSON|unexpected content[- ]type|expected JSON`)
	assert   = regexp.MustCompile(`(?im)\bAssertionError\b|\bassert(?:ion)? failed\b|^[ \t]*expected(?: \w+)?:|\bexpected\b[^\n]{0,200}\b(?:got|received|actual|but was)\b|\bgot\b[^\n]{0,200}\bwant\b`)
	timeout  = regexp.MustCompile(`(?i)\btimed out\b|\btimeout\b[^\n]{0,40}\bexceeded\b|deadline exceeded`)
	conflict = regexp.MustCompile(`(?i)\bmerge conflict\b|\bconflicts with (?:current )?main\b|\bmain conflicts with\b|\bCONFLICT \([^)]+\):`)
	location = regexp.MustCompile(`[A-Za-z0-9_./-]*[A-Za-z0-9_-]\.` + extension + `:\d+(?::\d+)?`)

	// The bounded runner repeats file outcomes in the retained tail, which
	// can survive even when the individual failure lines are clipped.
	fileOutcome = regexp.MustCompile(`(?m)^mainworks: (?:first|concurrent) failure: (.+?) (?:failed|timed out after [0-9]+ms)\.\r?$`)
	failMarks   = []*regexp.Regexp{
		fileOutcome,
		regexp.MustCompile(`(?m)^[ \t]*--- FAIL: (\S+)`),
		regexp.MustCompile(`(?m)^FAILED (\S+)`),
		regexp.MustCompile(`(?m)^[ \t]*[✘×][ \t]+\d+[ \t]+(.+?)[ \t]*(?:\(\d[\d.]*m?s\))?[ \t]*$`),
		regexp.MustCompile(`(?m)^[ \t]*\d+\)[ \t]+((?:\[[^\]]+\][ \t]+[›>][ \t]+|[A-Za-z0-9_./-]+\.` + extension + `:\d+(?::\d+)?[ \t]+[›>][ \t]+).+?)(?:[ \t]+─+)?[ \t\r]*$`),
		regexp.MustCompile(`(?m)^[ \t]*● (.+?)[ \t]*$`),
		tapMark,
		regexp.MustCompile(`(?m)^[ \t]*✖[ \t]+(.+?)[ \t]*(?:\(\d[\d.]*m?s\))?[ \t]*$`),
	}
	expectLine  = regexp.MustCompile(`(?im)^[ \t]*(?:expected|want)(?: \w+)?:[ \t]*(\S.*?)[ \t]*$`)
	actualLine  = regexp.MustCompile(`(?im)^[ \t]*(?:received|actual|got)(?: \w+)?:[ \t]*(\S.*?)[ \t]*$`)
	expectedGot = regexp.MustCompile(`(?im)\bexpected:?[ \t]+(\S.*?),?[ \t]+(?:but[ \t]+)?(?:got|received|actual|was):?[ \t]+(\S.*?)[ \t]*$`)
	gotWant     = regexp.MustCompile(`(?im)\bgot:?[ \t]+(\S.*?),?[ \t]+want(?:ed)?:?[ \t]+(\S.*?)[ \t]*$`)
	pyAssert    = regexp.MustCompile(`(?m)\bassert[ \t]+(\S.*?)[ \t]+==[ \t]+(\S.*?)[ \t]*$`)
	// node/chai style: expected 404 to equal 200 (also to be, strictly or
	// deeply equal).
	expectedToEqual = regexp.MustCompile(`(?im)\bexpected[ \t]+(\S+)[ \t]+to[ \t]+(?:strictly[ \t]+|deeply[ \t]+)?(?:equal|be)[ \t]+(\S+)`)
)

// TAP numbers tests. The file runner prints "not ok - file" without a
// number, and a bounded line can end before the file's extension.
var (
	tapMark = regexp.MustCompile(`(?m)^[ \t]*not ok(?: \d+)? - (.+?)(?:[ \t]+#[ \t].*)?[ \t]*$`)
	// completeFile is a whole file label; clippedFile a path cut short.
	completeFile = regexp.MustCompile(`^[A-Za-z0-9_./-]*[A-Za-z0-9_-]\.` + extension + `$`)
	clippedFile  = regexp.MustCompile(`^(?:[A-Za-z0-9_.-]+/)+[A-Za-z0-9_.-]+$`)
)

// completePath returns the complete failing file a clipped TAP label stands
// for, or empty. A prefix alone never decides: exactly one complete failing
// name may extend the label, the runner's own file outcome must report it
// failed, and the failing evidence must locate it ("test at FILE:1:1").
func completePath(label string, names, files map[string]bool, evidence string) string {
	if completeFile.MatchString(label) || !clippedFile.MatchString(label) {
		return ""
	}
	found := ""
	for name := range names {
		if name == label || !completeFile.MatchString(name) || !strings.HasPrefix(name, label) {
			continue
		}
		if found != "" {
			return ""
		}
		found = name
	}
	if found == "" || !files[found] {
		return ""
	}
	for _, loc := range location.FindAllString(evidence, -1) {
		if strings.HasPrefix(loc, found+":") {
			return found
		}
	}
	return ""
}

// Parse extracts what the runner output shows about the latest failure.
// An empty actor reads the role from the runner's detail header.
func Parse(actor, detail string) Failure {
	f := Failure{Role: actor}
	if m := header.FindStringSubmatch(detail); m != nil && f.Role == "" {
		f.Role = m[1]
	}
	if all := required.FindAllStringSubmatch(detail, -1); len(all) > 0 {
		f.Check = clean(all[len(all)-1][1])
	}
	// Only failing check evidence decides the cause: output that passing or
	// skipped tests logged is noise, however alarming it reads.
	evidence := failingEvidence(detail)
	latest := -1
	latestFileOutcome := false
	fileTimedOut := false
	latestTAP, latestRaw := false, ""
	names := map[string]bool{}
	files := map[string]bool{}
	for _, re := range failMarks {
		for _, m := range re.FindAllStringSubmatchIndex(evidence, -1) {
			name := strings.TrimSpace(evidence[m[2]:m[3]])
			if name == "" || name == "Console" || strings.HasSuffix(name, ":") {
				continue
			}
			if len(names) < 500 {
				names[name] = true
			}
			if re == fileOutcome && len(files) < 500 {
				files[name] = true
			}
			// A later generic failure must not inherit another file's timeout.
			timedOut := re == fileOutcome && strings.HasPrefix(evidence[m[3]:], " timed out after ")
			if timedOut || (!fileTimedOut && m[2] > latest) {
				fileTimedOut = timedOut
				latest, f.Test = m[2], clean(name)
				latestFileOutcome = re == fileOutcome
				latestTAP, latestRaw = re == tapMark, name
			}
		}
	}
	// A bounded TAP line can clip the file name the same failure reported
	// in full. Keep the complete path so repeats share one identity.
	if latestTAP && !fileTimedOut {
		if full := completePath(latestRaw, names, files, evidence); full != "" {
			delete(names, latestRaw)
			f.Test = clean(full)
			latestFileOutcome = true
		}
	}
	f.Failed = leaves(names)
	tail := evidence
	if idx := strings.LastIndex(evidence, "... output omitted ..."); idx >= 0 {
		tail = evidence[idx+len("... output omitted ..."):]
	}
	region := tail
	if latest >= 0 {
		region = evidence[latest:]
	}
	// A file outcome carries no line number. Only use a location from
	// that file's own marker, never an arbitrary earlier log line.
	if latestFileOutcome {
		for _, loc := range location.FindAllString(evidence, -1) {
			if strings.HasPrefix(loc, f.Test+":") {
				f.Location = loc
				break
			}
		}
	} else {
		// A secret-scan finding names its own validated location, never here.
		if f.Location = location.FindString(scanLines.ReplaceAllString(region, "")); f.Location == "" {
			f.Location = location.FindString(scanLines.ReplaceAllString(tail, ""))
		}
	}
	f.Location = clean(f.Location)
	if f.Expected, f.Actual = expectations(region); f.Expected == "" && f.Actual == "" {
		f.Expected, f.Actual = expectations(evidence)
	}
	for _, c := range infraCauses {
		if c.re.MatchString(evidence) {
			f.Infrastructure, f.InfraCode = c.cause, c.code
			break
		}
	}
	if m := missingStep.FindStringSubmatch(detail); m != nil {
		f.Missing = safe(m[1])
	}
	// A verified OOM is infrastructure whatever the captured output shows:
	// even a proven assertion beside it cannot turn a kernel kill of the
	// contained job into a verdict. The anchor is the trusted Coordinator's
	// own typed line in the protected position, never captured text. The
	// kernel's oom_kill counter also counts host-wide kills, so the
	// classification is infrastructure either way.
	if verifiedOOMAnchored(detail) {
		f.Infrastructure = "the contained job's cgroup recorded a kernel out-of-memory kill"
		f.InfraCode = "oom"
	}
	blocked := qaBlocked.FindStringSubmatch(detail)
	if blocked != nil && f.Missing == "" {
		f.QAReason = safe(blocked[1])
	}
	// A secret-scan state comes only from failing, unattributed gate lines: a
	// passing test's logged output and a Code Reviewer quoting the gate are
	// data, never a blocked scan.
	if f.Role != "Code Reviewer" {
		scanState(&f, evidence)
	}
	f.Kind = classify(f.Role, evidence, f.Infrastructure != "", blocked != nil, f.Scan)
	if verifiedOOMAnchored(detail) {
		f.Kind = Infrastructure
	}
	return f
}

func leaves(names map[string]bool) int {
	n := 0
	for name := range names {
		leaf := true
		for other := range names {
			if strings.HasPrefix(other, name+"/") {
				leaf = false
				break
			}
		}
		if leaf {
			n++
		}
	}
	return n
}

// Test runner lines that tell which test printed the output around them:
// Go's "=== RUN" and "--- PASS/SKIP/FAIL" markers and package result lines,
// and node TAP's "# Subtest:" and "ok"/"not ok" result lines.
var (
	goRun     = regexp.MustCompile(`^[ \t]*=== (?:RUN|CONT|NAME|PAUSE)[ \t]+(\S+)`)
	goResult  = regexp.MustCompile(`^([ \t]*)--- (PASS|SKIP|FAIL): (\S+)`)
	goPackage = regexp.MustCompile(`^(?:ok|FAIL|PASS|\?)(?:[ \t]|$)`)
	tapStart  = regexp.MustCompile(`^([ \t]*)# Subtest: `)
	tapResult = regexp.MustCompile(`^([ \t]*)(not ok|ok)(?: \d+|(?: \d+)? - (.*?))[ \t]*$`)
	tapNoise  = regexp.MustCompile(`(?i)[ \t]#[ \t]*(?:SKIP|TODO)\b`)
)

// FailureEvidence filters passing and skipped test blocks for private parsers.
// Its result still contains untrusted private data.
func FailureEvidence(detail string) string { return failingEvidence(detail) }

// failingEvidence drops the output of passing and skipped tests, so only
// failing check evidence decides a cause:
//   - a Go test's output between its "=== RUN" and its "--- PASS" or
//     "--- SKIP" line, attributed by the running test's own name, so a
//     passing subtest's output never stays with its parent, and the log
//     indented below that result line;
//   - a node TAP subtest from "# Subtest:" to its "ok" line, and only the
//     YAML block ("---" to "...") directly after that line, so a following
//     failing subtest at the same indent keeps all of its own evidence.
//
// Output that names no test is kept.
func failingEvidence(detail string) string {
	lines := strings.Split(detail, "\n")
	drop := make([]bool, len(lines))
	owned := map[string][]int{}
	type subtest struct{ indent, start int }
	var open []subtest
	current, dropped := "", false
	// goTail is the indent of a passing Go result whose deeper log follows;
	// yamlAfter the indent of a passing TAP result whose YAML may follow,
	// and yaml the indent of the YAML block being dropped.
	goTail, yamlAfter, yaml := -1, -1, -1
	for i, raw := range lines {
		line := strings.TrimRight(raw, "\r")
		trimmed, indent := strings.TrimSpace(line), indentOf(line)
		if yaml >= 0 {
			if trimmed == "" || indent >= yaml {
				drop[i] = true
				if trimmed == "..." && indent == yaml {
					yaml = -1
				}
				continue
			}
			yaml = -1
		}
		if after := yamlAfter; after >= 0 {
			yamlAfter = -1
			if trimmed == "---" && indent > after {
				drop[i], yaml = true, indent
				continue
			}
		}
		result := goResult.FindStringSubmatch(line)
		run := goRun.FindStringSubmatch(line)
		start := tapStart.FindStringSubmatch(line)
		tap := tapResult.FindStringSubmatch(line)
		if goTail >= 0 {
			if result == nil && run == nil && start == nil && tap == nil && trimmed != "" && indent > goTail {
				drop[i] = true
				continue
			}
			goTail = -1
		}
		switch {
		case run != nil:
			current = run[1]
			owned[current] = append(owned[current], i)
			continue
		case result != nil:
			name := result[3]
			if result[2] != "FAIL" {
				drop[i], dropped, goTail = true, true, len(result[1])
				for owner, at := range owned {
					if owner == name || strings.HasPrefix(owner, name+"/") {
						for _, j := range at {
							drop[j] = true
						}
						delete(owned, owner)
					}
				}
			}
			if current == name || strings.HasPrefix(current, name+"/") {
				current = ""
			}
			continue
		case start != nil:
			open = append(open, subtest{len(start[1]), i})
		case tap != nil:
			// The result closes its own subtest and every deeper subtest
			// still open inside it; a passing result drops from the
			// earliest of their starts, so a passing parent never leaves
			// its own start line or an open child's lines behind.
			at := len(tap[1])
			first := i
			for len(open) > 0 && open[len(open)-1].indent >= at {
				top := open[len(open)-1]
				open = open[:len(open)-1]
				first = min(first, top.start)
				if top.indent == at {
					break
				}
			}
			if tap[2] == "ok" || tapNoise.MatchString(tap[3]) {
				for j := first; j <= i; j++ {
					drop[j] = true
				}
				dropped, yamlAfter = true, at
				continue
			}
		case goPackage.MatchString(line):
			current = ""
		}
		if current != "" {
			owned[current] = append(owned[current], i)
		}
	}
	if !dropped {
		return detail
	}
	kept := make([]string, 0, len(lines))
	for i, line := range lines {
		if !drop[i] {
			kept = append(kept, line)
		}
	}
	return strings.Join(kept, "\n")
}

// indentOf counts the leading spaces and tabs of a line.
func indentOf(s string) int { return len(s) - len(strings.TrimLeft(s, " \t")) }

func expectations(text string) (expected, actual string) {
	e, a := expectLine.FindStringSubmatch(text), actualLine.FindStringSubmatch(text)
	if e != nil && a != nil {
		return clean(e[1]), clean(a[1])
	}
	if m := expectedToEqual.FindStringSubmatch(text); m != nil {
		return clean(m[1]), clean(m[2])
	}
	if m := expectedGot.FindStringSubmatch(text); m != nil {
		return clean(m[1]), clean(m[2])
	}
	if m := gotWant.FindStringSubmatch(text); m != nil {
		return clean(m[2]), clean(m[1])
	}
	if m := pyAssert.FindStringSubmatch(text); m != nil {
		return clean(m[2]), clean(m[1])
	}
	return "", ""
}

// provenFailure reports output that proves a product defect: a compiler,
// browser or format failure, or a real expected and actual mismatch such as
// `got 200, want 404`, Playwright's `Expected: 404` / `Received: 200`, or a
// node assertion like `expected 404 to equal 200`. An AssertionError whose
// text is itself a timeout proves nothing: it often means the check never
// finished on its workers.
func provenFailure(detail string) bool {
	if compile.MatchString(detail) || browser.MatchString(detail) || format.MatchString(detail) {
		return true
	}
	e, a := expectations(detail)
	return e != "" || a != ""
}

// classify picks the primary cause. A host or sandbox fault explains the
// attempt unless the output also proves a product failure, and blocked QA is
// missing evidence rather than a defect: blocked QA wins over a host fault
// alone, and a proven defect beside either stays a product failure. A code
// review that quotes a fault verbatim stays a rejection: the quoted text is
// data, not the host failing. The order matters: a proven defect is decided
// first, so a later deadline or fault line never buries it. A host fault
// comes before a blocked secret scan, and a scanner that never ran before a
// finding, so neither reads as the other.
func classify(role, detail string, infra, blocked bool, scan string) Kind {
	proven := provenFailure(detail)
	switch {
	case role == "Code Reviewer":
		return Review
	case proven && compile.MatchString(detail):
		return Compile
	case proven && browser.MatchString(detail):
		return Browser
	case proven && format.MatchString(detail):
		return Format
	case proven:
		// A real expected and actual mismatch that no other case names.
		return Assertion
	case blocked:
		return MissingEvidence
	case infra:
		return Infrastructure
	case scan == "unavailable":
		return ScannerUnavailable
	case scan != "":
		return SecretScan
	case deadline.MatchString(detail):
		return Timeout
	case assert.MatchString(detail):
		return Assertion
	case timeout.MatchString(detail):
		return Timeout
	case conflict.MatchString(detail):
		return Conflict
	}
	return Unrecognized
}

// Sentence returns one safe sentence for a failed or interrupted attempt and
// nothing for other actions. Every word comes from this file. The only value
// taken from the log is a failing test count, published between 2 and 999.
func Sentence(actor, action, stage, detail string) string {
	if action != "failed" && action != "retry" && action != "conflict" {
		return ""
	}
	label, ok := roles[actor]
	if !ok {
		label = "A check"
	}
	if actor == "Validator" && stage == "released" {
		label = "The live check"
	}
	next := "an operator should decide the next step with mw state"
	switch {
	case action == "retry":
		next = "Mainworks will run it again"
	case stage == "rework":
		next = "a Builder will rework the change"
	case stage == "queued":
		next = "the change is queued for an individual run"
	}
	if action == "conflict" {
		return fmt.Sprintf("%s failed because the change conflicted with main; %s.", label, next)
	}
	f := Parse(actor, detail)
	count := f.Failed
	if count < 2 || count > 999 {
		count = 0
	}
	switch f.Kind {
	case Compile:
		return fmt.Sprintf("%s failed because the change did not compile; %s.", label, next)
	case Assertion:
		if count > 0 {
			return fmt.Sprintf("%s failed because %d tests did not match their expected values; %s.", label, count, next)
		}
		return fmt.Sprintf("%s failed because a test result did not match the expected value; %s.", label, next)
	case Browser:
		if count > 0 {
			return fmt.Sprintf("%s failed because %d browser checks did not find the expected page state; %s.", label, count, next)
		}
		return fmt.Sprintf("%s failed because a browser check did not find the expected page state; %s.", label, next)
	case Timeout:
		return fmt.Sprintf("%s stopped because a check ran past its time limit; %s.", label, next)
	case Format:
		return fmt.Sprintf("%s failed because a response was not in the expected format; %s.", label, next)
	case Review:
		if action == "failed" {
			return fmt.Sprintf("Code review returned the change with findings; %s.", next)
		}
	case Infrastructure:
		return fmt.Sprintf("%s stopped because the check environment failed on its host; %s.", label, next)
	case MissingEvidence:
		return fmt.Sprintf("%s stopped because interactive QA lacked the evidence for a verdict; %s.", label, next)
	case Conflict:
		return fmt.Sprintf("%s failed because the change conflicted with main; %s.", label, next)
	case SecretScan:
		return fmt.Sprintf("%s failed because the secret scan reported a finding in the build, so dependent scenarios did not run; %s.", label, next)
	case ScannerUnavailable:
		return fmt.Sprintf("%s stopped because the secret scanner was unavailable, so dependent scenarios did not run; %s.", label, next)
	}
	if action == "retry" {
		return fmt.Sprintf("%s stopped before reaching a verdict, and the details are in the private log; %s.", label, next)
	}
	return fmt.Sprintf("%s failed for a reason Mainworks does not recognize, and the details are in the private log; %s.", label, next)
}

// Summary returns at most limit bytes of private structured detail about the
// latest failure in reason, for a Builder returning to rework and the Lead
// investigating a hold. The diagnosis and its category come first, so a
// tight limit keeps the cause. Quoted QA text is redacted.
func Summary(reason string, limit int) string {
	return SummaryFor("", reason, limit)
}

// SummaryFor uses the recorded actor when available so a quoted role
// header cannot change the check or the classification of a verdict.
func SummaryFor(actor, reason string, limit int) string {
	f := Parse(actor, reason)
	var b strings.Builder
	b.WriteString("Failure summary\n")
	check := "not reported"
	if stage, ok := roles[f.Role]; ok {
		check = f.Role + " (" + stage + ")"
	}
	b.WriteString("Check: " + check + "\n")
	line := func(name, value string) {
		if value != "" {
			b.WriteString(name + ": " + value + "\n")
		}
	}
	line("Required check", f.Check)
	diagnosis := f.Kind.String()
	if f.Kind == Unrecognized {
		diagnosis = "not recognized, read the diagnostics below"
	}
	line("Diagnosis", diagnosis)
	line("Category", category(f.Kind))
	if f.Scan != "" {
		line("Blocked at", "build secret-scan, the earliest failing prerequisite")
		line("Secret scan", scanStatus(f))
		line("Finding", scanFinding(f))
		line("Dependent scenarios", "did not run because the build stopped first, so they are not failures")
	}
	line("Infrastructure", f.Infrastructure)
	line("Missing step", f.Missing)
	line("QA reason", f.QAReason)
	if f.Kind != Timeout && timeout.MatchString(failingEvidence(reason)) {
		line("Also seen", "a check ran past its time limit")
	}
	line("Failing test", f.Test)
	if f.Failed > 1 {
		fmt.Fprintf(&b, "Failing tests: %d\n", f.Failed)
	}
	line("Location", f.Location)
	line("Expected", f.Expected)
	line("Actual", f.Actual)
	return head(b.String(), max(limit, 0))
}

// head keeps at most n bytes from the start without splitting a character.
func head(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// VerifiedOOMLine is the fixed typed detail line the trusted Coordinator
// prepends for a verified OOM: the contained job's own memory.events
// counter recorded a kernel out-of-memory kill. It is anchored to the one
// protected position — the second line, right after the identity header
// the runner composes after every run — where captured candidate text can
// never appear, because the runner quotes every captured claim that starts
// the sentence before the detail is recorded. The identical sentence
// anywhere else in captured output classifies nothing.
const VerifiedOOMLine = "Verified memory limit: the job cgroup's memory.events counter recorded a kernel out-of-memory kill. No verdict; the work recovers through the bounded infrastructure retry."

// VerifiedOOMAnchored reports whether the typed line sits in its protected
// position: the second line of the detail, right under the identity header
// the trusted runner composes. Only the Coordinator can put it there.
func VerifiedOOMAnchored(detail string) bool { return verifiedOOMAnchored(detail) }

// verifiedOOMAnchored reports the typed line in its protected position.
func verifiedOOMAnchored(detail string) bool {
	lines := strings.SplitN(detail, "\n", 3)
	if len(lines) < 2 {
		return false
	}
	return strings.TrimSuffix(lines[1], "\r") == VerifiedOOMLine
}

// clean makes one bounded line of private text for the Builder summary.
func clean(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, strings.ToValidUTF8(s, "\uFFFD"))
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > 200 {
		s = head(s, 200) + "…"
	}
	return s
}

// category separates causes that do not prove a product failure.
func category(k Kind) string {
	switch k {
	case Infrastructure, ScannerUnavailable:
		return "infrastructure"
	case MissingEvidence:
		return "missing evidence"
	case Compile, Assertion, Browser, Format, Review, SecretScan:
		return "product failure"
	case Conflict:
		return "merge conflict"
	case Timeout:
		return "inconclusive, the check did not finish"
	}
	return "inconclusive"
}

// infraCauses name host and sandbox faults in fixed private wording. Log
// text is only matched, never quoted. The most specific cause comes first.
var infraCauses = []struct {
	re          *regexp.Regexp
	code, cause string
}{
	{regexp.MustCompile(`(?i)\bbwrap: [^\n]*namespace|max_user_namespaces|\bunshare\b[^\n]{0,80}\b(?:Operation not permitted|No space left)`),
		"namespace", "the sandbox could not create a user namespace on its host, because namespaces were nested too deeply or the host limit was reached"},
	{regexp.MustCompile(`(?i)\bNo space left on device\b`), "disk", "the host ran out of disk space"},
	{regexp.MustCompile(`\bbwrap: `), "host", "the sandbox could not start on its host"},
	// A name lookup the check needed failed on the host's network.
	{regexp.MustCompile(`(?i)\bgetaddrinfo\b[^\n]{0,40}\b(?:EAI_AGAIN|ENOTFOUND|EAI_NONAME)\b|\bTemporary failure in name resolution\b|\bCould not resolve host\b`),
		"network", "the host could not resolve or reach a network service the check needed"},
}

// Blocked interactive QA and the evidence it names, plus what safe removes
// from quoted text. urlText also matches a bare host/path URL without a
// scheme; secretText also matches bare hex tokens and JWTs; pathText also
// matches Windows drive paths and paths not preceded by whitespace.
var (
	qaBlocked   = regexp.MustCompile(`(?m)^Interactive QA · blocked · ([^\n]*)$`)
	missingStep = regexp.MustCompile(`(?im)\bMissing evidence:[ \t]*(\S[^\n]*?)[ \t]*$`)
	urlText     = regexp.MustCompile(`(?i)\b[a-z][a-z0-9+.-]*://[^\s,;]+|\b(?:[a-z0-9](?:[a-z0-9-]*[a-z0-9])?\.)+[a-z]{2,}/[^\s,;]+`)
	emailText   = regexp.MustCompile(`[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}`)
	secretText  = regexp.MustCompile(`(?i)\b(?:authorization[ \t]*[:=][ \t]*(?:bearer|basic)|bearer|token|password|passwd|secret|api[_-]?key|authorization)\b[ \t]*[:=]?[ \t]*\S+|\b(?:sk|ghp|gho|ghs|glpat|xox[abps])[-_][A-Za-z0-9_-]{8,}|\beyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}|\b[0-9a-f]{32,}\b`)
	pathText    = regexp.MustCompile(`(?i)(^|[^\w.~/\\-])(?:~|\.{1,2})?/[^\s"'),]+|\b[A-Za-z]:\\[^\s"'),]+`)
)

// safe makes one bounded line of quoted private text with URLs, email
// addresses, credentials and paths replaced by placeholders.
func safe(s string) string {
	s = head(s, 4096)
	s = urlText.ReplaceAllString(s, "[url]")
	s = emailText.ReplaceAllString(s, "[email]")
	s = pathText.ReplaceAllString(s, "${1}[path]")
	s = secretText.ReplaceAllString(s, "[redacted]")
	return clean(s)
}

var (
	reviewFindingMark = regexp.MustCompile(`(?i)^(?:findings?|blocking(?: issues?)?|issues?|problems?|changes requested|must fix|rejection(?: reason)?|defects?|bugs?|reason)\s*:(.*)$`)
	reviewBoilerplate = regexp.MustCompile(`(?i)^(?:verdict|status|decision|result)\s*:\s*(?:rework|reject(?:ed)?|fail(?:ed)?)\b|^exit status \d+$`)
	passLine          = regexp.MustCompile(`^[ \t]*(?:✔|✓|PASSED\b|SKIPPED\b|(?:ℹ|#)[ \t]+(?:pass|skipped|cancelled|todo)\b|TAP version\b)`)
	goPassPkg         = regexp.MustCompile(`^(?:PASS|ok[ \t]|\?[ \t])`)
	failSignal        = regexp.MustCompile(`(?i)\b(?:panic:|fatal error:|traceback\b|exception:|error:|err_assertion)\b`)
	listPrefix        = regexp.MustCompile(`^(?:[-*•]|\d+[.)])\s+`)
)

// ReviewFinding returns the first redacted concrete finding from a Code
// Reviewer rejection, or empty when none is present.
func ReviewFinding(detail string) string {
	lines := strings.Split(detail, "\n")
	for i, raw := range lines {
		line := strings.TrimSpace(strings.TrimRight(raw, "\r"))
		if line == "" || header.MatchString(line) || required.MatchString(line) {
			continue
		}
		if m := reviewFindingMark.FindStringSubmatch(line); m != nil {
			rest := strings.TrimSpace(m[1])
			if rest != "" {
				return safe(listPrefix.ReplaceAllString(rest, ""))
			}
			for j := i + 1; j < len(lines); j++ {
				next := strings.TrimSpace(strings.TrimRight(lines[j], "\r"))
				if next == "" || header.MatchString(next) || reviewBoilerplate.MatchString(next) {
					continue
				}
				return safe(listPrefix.ReplaceAllString(next, ""))
			}
			return ""
		}
	}
	for _, raw := range lines {
		line := strings.TrimSpace(strings.TrimRight(raw, "\r"))
		if line == "" || header.MatchString(line) || required.MatchString(line) ||
			reviewBoilerplate.MatchString(line) || passLine.MatchString(line) || goPassPkg.MatchString(line) {
			continue
		}
		return safe(listPrefix.ReplaceAllString(line, ""))
	}
	return ""
}

// ExcerptFor returns at most limit bytes of minimal, redacted failure
// details for ordinary test and review failures: the first actual failing
// test and assertion or concrete reviewer finding, stripped of passing
// output, URLs, emails, paths and credentials. Infrastructure and blocked
// QA failures return empty because Summary and hold details already describe
// them in fixed or redacted form.
func ExcerptFor(actor, detail string, limit int) string {
	if limit <= 0 || strings.TrimSpace(detail) == "" {
		return ""
	}
	f := Parse(actor, detail)
	if f.Kind == Infrastructure || f.Kind == MissingEvidence {
		return ""
	}
	if f.Kind == Review {
		return reviewExcerpt(detail, limit)
	}
	return testExcerpt(detail, limit)
}

func reviewExcerpt(detail string, limit int) string {
	lines := strings.Split(detail, "\n")
	start := -1
	for i, raw := range lines {
		line := strings.TrimSpace(strings.TrimRight(raw, "\r"))
		if line == "" || header.MatchString(line) || required.MatchString(line) {
			continue
		}
		if reviewFindingMark.MatchString(line) {
			start = i
			break
		}
	}
	if start < 0 {
		start = 0
	}
	var out []string
	for i := start; i < len(lines) && len(out) < 8; i++ {
		line := strings.TrimSpace(strings.TrimRight(lines[i], "\r"))
		if line == "" || required.MatchString(line) || reviewBoilerplate.MatchString(line) {
			continue
		}
		if header.MatchString(line) {
			if len(out) > 0 {
				break
			}
			continue
		}
		if cleaned := safe(line); cleaned != "" {
			out = append(out, cleaned)
		}
	}
	return joinBounded(out, limit)
}

func testExcerpt(detail string, limit int) string {
	evidence := failingEvidence(detail)
	rawLines := strings.Split(evidence, "\n")
	var lines []string
	for _, raw := range rawLines {
		line := strings.TrimRight(raw, "\r")
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || header.MatchString(line) || required.MatchString(line) ||
			goPassPkg.MatchString(trimmed) || passLine.MatchString(line) {
			continue
		}
		lines = append(lines, line)
	}
	if len(lines) == 0 {
		return ""
	}
	isFailMark := func(s string) bool {
		for _, re := range failMarks {
			if m := re.FindStringSubmatch(s); m != nil {
				name := strings.TrimSpace(m[1])
				if name != "" && name != "Console" && !strings.HasSuffix(name, ":") {
					return true
				}
			}
		}
		return false
	}
	isSignal := func(s string) bool {
		if compile.MatchString(s) || browser.MatchString(s) || format.MatchString(s) ||
			assert.MatchString(s) || timeout.MatchString(s) || conflict.MatchString(s) ||
			failSignal.MatchString(s) {
			return true
		}
		e, a := expectations(s)
		return e != "" || a != ""
	}
	anchor := -1
	for i, line := range lines {
		if isFailMark(line) {
			anchor = i
			break
		}
	}
	var selected []string
	if anchor >= 0 {
		start := anchor
		if goResult.MatchString(lines[anchor]) {
			for j := anchor - 1; j >= 0 && anchor-j <= 6; j-- {
				if goRun.MatchString(lines[j]) {
					start = j
					break
				}
				if indentOf(lines[j]) > 0 || isSignal(lines[j]) || location.MatchString(lines[j]) {
					start = j
					continue
				}
				break
			}
		} else if tapResult.MatchString(lines[anchor]) && anchor > 0 && tapStart.MatchString(lines[anchor-1]) {
			start = anchor - 1
		}
		end := min(len(lines), anchor+10)
		for i := start; i < end; i++ {
			if i > anchor && len(selected) >= 2 {
				if goRun.MatchString(lines[i]) && indentOf(lines[i]) == 0 {
					break
				}
				if tapStart.MatchString(lines[i]) && indentOf(lines[i]) <= indentOf(lines[anchor]) {
					break
				}
			}
			selected = append(selected, lines[i])
			if i > anchor && strings.TrimSpace(lines[i]) == "..." {
				break
			}
		}
	} else {
		for i, line := range lines {
			if isSignal(line) {
				anchor = i
				break
			}
		}
		if anchor >= 0 {
			start := anchor
			if anchor > 0 && (goRun.MatchString(lines[anchor-1]) || tapStart.MatchString(lines[anchor-1]) || location.MatchString(lines[anchor-1])) {
				start = anchor - 1
			}
			selected = lines[start:min(len(lines), anchor+8)]
		} else {
			selected = lines[max(0, len(lines)-8):]
		}
	}
	var out []string
	for _, line := range selected {
		cleaned := safe(line)
		if cleaned == "" || (len(out) > 0 && out[len(out)-1] == cleaned) {
			continue
		}
		out = append(out, cleaned)
	}
	return joinBounded(out, limit)
}

func joinBounded(lines []string, limit int) string {
	if len(lines) == 0 || limit <= 0 {
		return ""
	}
	var b strings.Builder
	for i, line := range lines {
		sep := 0
		if i > 0 {
			sep = 1
		}
		if b.Len()+sep+len(line) > limit {
			if i == 0 {
				return head(line, limit)
			}
			rem := limit - b.Len() - sep
			if rem >= 16 {
				b.WriteByte('\n')
				b.WriteString(head(line, rem))
			}
			break
		}
		if i > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(line)
	}
	return b.String()
}

// Node test runner summary lines. node --test prints "# tests 12" in TAP and
// "ℹ tests 12" with the spec reporter. A sharded full suite announces each
// shard with a line such as "Full suite shard 3/8 (exit 0)" before its summary.
var (
	nodeTotal = regexp.MustCompile(`^(?:# |ℹ )(tests|pass|fail) (\d{1,6})$`)
	shardMark = regexp.MustCompile(`Full suite shard (\d{1,3})/(\d{1,3}) \(exit (-?\d{1,3})\)`)
)

// PassedTests returns the passing test count only when it is unambiguous:
// exactly one Node summary without failures, or one consistent summary after
// each shard of a complete numbered set that all exited 0. Summaries before
// the first shard are ignored. A summary printed between a shard marker and
// the shard's own summary, or a second summary that disagrees with the
// shard's first one, is a focused rerun and makes the total ambiguous, so it
// returns 0 rather than double count. No log text is returned.
func PassedTests(output string) int {
	type shard struct {
		index, of, exit int
		totals          map[string]int
		rerun           bool
	}
	var shards []*shard
	loose, seen := map[string]int{}, map[string]int{}
	for _, line := range strings.Split(output, "\n") {
		line = strings.TrimRight(line, "\r")
		if m := shardMark.FindStringSubmatch(line); m != nil {
			s := &shard{totals: map[string]int{}}
			s.index, _ = strconv.Atoi(m[1])
			s.of, _ = strconv.Atoi(m[2])
			s.exit, _ = strconv.Atoi(m[3])
			shards = append(shards, s)
			continue
		}
		m := nodeTotal.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		n, _ := strconv.Atoi(m[2])
		if len(shards) == 0 {
			seen[m[1]]++
			loose[m[1]] = n
			continue
		}
		// The first summary after a shard marker belongs to that shard. Any
		// later summary in the same block is a focused rerun: it may only
		// repeat the same values, never replace or add to them.
		s := shards[len(shards)-1]
		if first, ok := s.totals[m[1]]; ok {
			if first != n {
				s.rerun = true
			}
			continue
		}
		if s.rerun {
			// Any summary line after a rerun keeps the block ambiguous.
			continue
		}
		s.totals[m[1]] = n
	}
	if len(shards) == 0 {
		if seen["tests"] != 1 || seen["pass"] != 1 || seen["fail"] != 1 || !passing(loose) || loose["pass"] < 1 {
			return 0
		}
		return loose["pass"]
	}
	of, total, used := shards[0].of, 0, map[int]bool{}
	if len(shards) != of {
		return 0
	}
	for _, s := range shards {
		if s.of != of || s.index < 1 || s.index > of || used[s.index] || s.exit != 0 || s.rerun || !passing(s.totals) {
			return 0
		}
		used[s.index] = true
		total += s.totals["pass"]
	}
	if total < 1 || total > 999999 {
		return 0
	}
	return total
}

// passing reports a complete summary with no failures and consistent totals.
func passing(t map[string]int) bool {
	_, tests := t["tests"]
	_, pass := t["pass"]
	_, fail := t["fail"]
	return tests && pass && fail && t["fail"] == 0 && t["pass"] <= t["tests"]
}

// The build secret scan as the candidate gate reports it on stderr. The
// gate names the earliest failing prerequisite, then the earliest finding
// as FILE:LINE:RULE only, already validated by the trusted trial. An older
// gate names only "build secret-scan" among its failed names. A scanner
// that never ran stops the gate without a verdict. Only a revalidated rule
// ID, repository-relative path and line are taken from these lines.
var (
	scanStep    = regexp.MustCompile(`(?m)^(?:Candidate gate failed build secret-scan\b|[ \t]*build: failed at secret-scan\b)`)
	scanAt      = regexp.MustCompile(`(?m)^[ \t]*build: secret-scan finding (\S{1,400}):(\d{1,7}):([a-z0-9][a-z0-9-]{0,63})[ \t]*$`)
	scanRule    = regexp.MustCompile(`(?m)^[ \t]*build: secret-scan rule ([a-z0-9][a-z0-9-]{0,63})[ \t]*$`)
	scanLines   = regexp.MustCompile(`(?m)^[ \t]*build: secret-scan (?:finding|rule) [^\n]*$`)
	scanMissing = regexp.MustCompile(`(?m)^Candidate gate stopped: build: secret-scan scanner unavailable\b`)
	leaksFound  = regexp.MustCompile(`(?i)\bleaks found:`)
	scanReport  = regexp.MustCompile(`"RuleID"[ \t]*:`)
	repoPath    = regexp.MustCompile(`^[A-Za-z0-9_.@+-][A-Za-z0-9_.@+/-]{0,159}$`)
	longHex     = regexp.MustCompile(`[0-9A-Fa-f]{32,}`)
)

// scanState records what the gate's lines show about a blocked secret scan.
func scanState(f *Failure, detail string) {
	if scanMissing.MatchString(detail) {
		f.Scan = "unavailable"
		return
	}
	if !scanStep.MatchString(detail) {
		return
	}
	f.Scan = "finding"
	if m := scanAt.FindStringSubmatch(detail); m != nil {
		if n, err := strconv.Atoi(m[2]); err == nil && n > 0 && repoRelative(m[1]) {
			f.ScanFile, f.ScanLine = m[1], n
		}
		f.ScanRule = m[3]
	} else if m := scanRule.FindStringSubmatch(detail); m != nil {
		f.ScanRule = m[1]
	}
}

// repoRelative accepts a bounded repository-relative path of safe characters.
func repoRelative(p string) bool {
	if !repoPath.MatchString(p) || longHex.MatchString(p) {
		return false
	}
	for _, part := range strings.Split(p, "/") {
		if part == "" || part == "." || part == ".." {
			return false
		}
	}
	return true
}

// scanStatus is fixed wording for the state of a blocked secret scan.
func scanStatus(f Failure) string {
	if f.Scan == "unavailable" {
		return "the scanner did not run, so the change was not scanned and no finding was judged"
	}
	return "a finding; remove the flagged value or generate it at run time, and add no scanner exemption"
}

// scanFinding names the earliest finding by validated location and rule only.
func scanFinding(f Failure) string {
	switch {
	case f.Scan != "finding":
		return ""
	case f.ScanFile != "":
		return fmt.Sprintf("%s:%d:%s", f.ScanFile, f.ScanLine, f.ScanRule)
	case f.ScanRule != "":
		return "location not reported, rule " + f.ScanRule
	}
	return "location not reported"
}

// Scanner fields Scrub withholds. A text field's continuation lines are
// withheld until a blank line or the next field, and a Line field unless it
// is a line number. JSON values are withheld by name.
var (
	scanField  = regexp.MustCompile(`(?i)^([ \t]*(?:Finding|Secret|Match|Fingerprint|Commit|Author|Email|Message|Date|Description|Tags)[ \t]*:)`)
	scanNumber = regexp.MustCompile(`(?i)^([ \t]*(?:Start|End)?Line[ \t]*:)[ \t]*(.*)$`)
	logField   = regexp.MustCompile(`^[ \t]*[A-Z][A-Za-z]*[ \t]*:`)
	lineNumber = regexp.MustCompile(`^\d{1,7}[ \t]*$`)
	scanJSON   = regexp.MustCompile(`(?i)"(Secret|Match|Line|Fingerprint|Commit|Author|Email|Message|Description)"[ \t]*:[ \t]*"(?:[^"\\\n]|\\.)*"`)
	scanTags   = regexp.MustCompile(`(?i)"Tags"[ \t]*:[ \t]*\[[^\]\n]*\]`)
)

// Scrub withholds scanner values from a log that shows a secret scan, so
// excerpts handed to agents never quote matched values, finding text,
// fingerprints or report fields, without relying on a later credential
// check. Other logs are returned unchanged.
func Scrub(text string) string {
	if !scanStep.MatchString(text) && !leaksFound.MatchString(text) && !scanReport.MatchString(text) {
		return text
	}
	lines := strings.Split(text, "\n")
	withheld := false
	for i, l := range lines {
		if m := scanField.FindStringSubmatch(l); m != nil {
			lines[i], withheld = m[1]+" [value withheld]", true
			continue
		}
		if m := scanNumber.FindStringSubmatch(l); m != nil {
			withheld = !lineNumber.MatchString(m[2])
			if withheld {
				lines[i] = m[1] + " [value withheld]"
			}
			continue
		}
		if withheld && strings.TrimSpace(l) != "" && !logField.MatchString(l) {
			lines[i] = "[value withheld]"
			continue
		}
		withheld = false
	}
	text = scanJSON.ReplaceAllString(strings.Join(lines, "\n"), `"${1}": "[value withheld]"`)
	return scanTags.ReplaceAllString(text, `"Tags": ["[value withheld]"]`)
}
