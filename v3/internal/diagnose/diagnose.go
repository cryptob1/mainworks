// Package diagnose explains failed checks with deterministic rules over
// existing runner output. It calls no model and no service.
//
// Summary is private. It quotes the log for the Builder returning to
// rework. Sentence is public. It returns only fixed, allowlisted wording and
// a validated count, never text taken from the log.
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
)

var kindNames = [...]string{"unrecognized", "compiler failure", "assertion mismatch", "browser expectation", "timeout", "response format", "review rejection"}

func (k Kind) String() string { return kindNames[k] }

// Failure holds private details extracted from one runner result.
type Failure struct {
	Kind                                          Kind
	Role, Check, Test, Location, Expected, Actual string
	// Failed counts distinct failing tests, without parents of failing subtests.
	Failed int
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
	location = regexp.MustCompile(`[A-Za-z0-9_./-]*[A-Za-z0-9_-]\.` + extension + `:\d+(?::\d+)?`)

	failMarks = []*regexp.Regexp{
		regexp.MustCompile(`(?m)^[ \t]*--- FAIL: (\S+)`),
		regexp.MustCompile(`(?m)^FAILED (\S+)`),
		regexp.MustCompile(`(?m)^[ \t]*[✘×][ \t]+\d+[ \t]+(.+?)[ \t]*(?:\(\d[\d.]*m?s\))?[ \t]*$`),
		regexp.MustCompile(`(?m)^[ \t]*● (.+?)[ \t]*$`),
	}
	expectLine  = regexp.MustCompile(`(?im)^[ \t]*(?:expected|want)(?: \w+)?:[ \t]*(\S.*?)[ \t]*$`)
	actualLine  = regexp.MustCompile(`(?im)^[ \t]*(?:received|actual|got)(?: \w+)?:[ \t]*(\S.*?)[ \t]*$`)
	expectedGot = regexp.MustCompile(`(?im)\bexpected:?[ \t]+(\S.*?),?[ \t]+(?:but[ \t]+)?(?:got|received|actual|was):?[ \t]+(\S.*?)[ \t]*$`)
	gotWant     = regexp.MustCompile(`(?im)\bgot:?[ \t]+(\S.*?),?[ \t]+want(?:ed)?:?[ \t]+(\S.*?)[ \t]*$`)
	pyAssert    = regexp.MustCompile(`(?m)\bassert[ \t]+(\S.*?)[ \t]+==[ \t]+(\S.*?)[ \t]*$`)
)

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
	latest := -1
	names := map[string]bool{}
	for _, re := range failMarks {
		for _, m := range re.FindAllStringSubmatchIndex(detail, -1) {
			name := strings.TrimSpace(detail[m[2]:m[3]])
			if name == "" || name == "Console" {
				continue
			}
			if len(names) < 500 {
				names[name] = true
			}
			if m[2] > latest {
				latest, f.Test = m[2], clean(name)
			}
		}
	}
	f.Failed = leaves(names)
	region := detail
	if latest >= 0 {
		region = detail[latest:]
	}
	if f.Location = location.FindString(region); f.Location == "" {
		f.Location = location.FindString(detail)
	}
	f.Location = clean(f.Location)
	if f.Expected, f.Actual = expectations(region); f.Expected == "" && f.Actual == "" {
		f.Expected, f.Actual = expectations(detail)
	}
	f.Kind = classify(f.Role, detail)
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

func expectations(text string) (expected, actual string) {
	e, a := expectLine.FindStringSubmatch(text), actualLine.FindStringSubmatch(text)
	if e != nil && a != nil {
		return clean(e[1]), clean(a[1])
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

func classify(role, detail string) Kind {
	switch {
	case deadline.MatchString(detail):
		return Timeout
	case role == "Code Reviewer":
		return Review
	case compile.MatchString(detail):
		return Compile
	case browser.MatchString(detail):
		return Browser
	case format.MatchString(detail):
		return Format
	case assert.MatchString(detail):
		return Assertion
	case timeout.MatchString(detail):
		return Timeout
	}
	return Unrecognized
}

// Sentence returns one safe sentence for a failed or interrupted attempt and
// nothing for other actions. Every word comes from this file. The only value
// taken from the log is a failing test count, published between 2 and 999.
func Sentence(actor, action, stage, detail string) string {
	if action != "failed" && action != "retry" {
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
	}
	if action == "retry" {
		return fmt.Sprintf("%s stopped before reaching a verdict, and the details are in the private log; %s.", label, next)
	}
	return fmt.Sprintf("%s failed for a reason Mainworks does not recognize, and the details are in the private log; %s.", label, next)
}

// Summary returns at most limit bytes of private structured detail about the
// latest failure in reason, for a Builder returning to rework.
func Summary(reason string, limit int) string {
	f := Parse("", reason)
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
	line("Failing test", f.Test)
	if f.Failed > 1 {
		fmt.Fprintf(&b, "Failing tests: %d\n", f.Failed)
	}
	line("Location", f.Location)
	line("Expected", f.Expected)
	line("Actual", f.Actual)
	diagnosis := f.Kind.String()
	if f.Kind == Unrecognized {
		diagnosis = "not recognized, read the diagnostics below"
	}
	line("Diagnosis", diagnosis)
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
