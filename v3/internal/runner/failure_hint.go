package runner

import (
	"bytes"
	"cmp"
	"maps"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

// These are private log excerpts only. Never interpret a printed result as a
// verdict, a command, a receipt or a request to change the execution policy.
var (
	hintRun        = regexp.MustCompile(`^=== (?:RUN|CONT|NAME|PAUSE)[ \t]+(\S+)[ \t]*$`)
	hintResult     = regexp.MustCompile(`^([ \t]*)--- (FAIL|PASS|SKIP): ((?:Test|Example|Fuzz|Benchmark)\S*)(?: \([0-9.]+s\))?[ \t]*$`)
	hintPkgSummary = regexp.MustCompile(`^(?:ok[ ]*|FAIL)\t\S+(?:\t(?:\d+(?:\.\d+)?s|\(cached\)|\[[^\]]+\])(?:[ \t].*)?|[ ]+\[[^\]]+\])$`)
	hintSource     = regexp.MustCompile(`^[^\s:]+\.go:[0-9]+(?::[0-9]+)?:[ \t]+\S`)
	hintPair       = regexp.MustCompile(`(?i)\bgot\b.*\bwant(?:ed)?\b|\bwant(?:ed)?\b.*\bgot\b|\bexpected\b.*\b(?:got|received|actual|was)\b`)
)

const (
	hintLineLimit = 1024
	hintOpenLimit = 256
)

type hintSpan struct {
	start, end int64
}

type savedLine struct {
	text string
	span hintSpan
}

type savedFailure struct {
	test      string
	marker    savedLine
	assertion savedLine
}

// goFailureHint tracks one bounded Go test failure while streaming output.
// A source line may precede the result in verbose Go output or follow it in
// the compact failure report.
type goFailureHint struct {
	partial   []byte
	lineStart int64
	offset    int64
	overflow  bool
	open      map[string]savedLine
	current   string
	before    savedLine
	cur       savedFailure
	confirmed savedFailure
	after     bool
	pkgDone   bool
}

func (h *goFailureHint) write(p []byte) {
	for len(p) > 0 {
		line, rest, complete := bytes.Cut(p, []byte{'\n'})
		if len(line)+len(h.partial) > hintLineLimit {
			h.overflow = true
		} else if !h.overflow {
			h.partial = append(h.partial, line...)
		}
		h.offset += int64(len(line))
		if !complete {
			return
		}
		h.offset++
		if !h.overflow {
			h.observe(string(h.partial), h.lineStart)
		}
		h.partial, h.overflow = h.partial[:0], false
		h.lineStart = h.offset
		p = rest
	}
}

func (h *goFailureHint) hasOpen(name string) bool {
	for r := range h.open {
		if r == name || strings.HasPrefix(r, name+"/") {
			return true
		}
	}
	return false
}

func (h *goFailureHint) closeOpen(name string, withChildren bool) {
	delete(h.open, name)
	if withChildren {
		for r := range h.open {
			if strings.HasPrefix(r, name+"/") {
				delete(h.open, r)
			}
		}
	}
	if h.current == name || (withChildren && strings.HasPrefix(h.current, name+"/")) {
		h.current = ""
	}
}

func updateAssertion(dst *savedLine, raw, line string, span hintSpan) {
	if dst.text == "" || hintPair.MatchString(line) || !hintPair.MatchString(dst.text) {
		*dst = savedLine{text: raw, span: span}
	}
}

func (h *goFailureHint) observe(raw string, lineStart int64) {
	raw = strings.TrimRight(raw, "\r")
	span := hintSpan{start: lineStart, end: lineStart + int64(len(raw))}
	line := strings.TrimSpace(raw)
	if strings.HasPrefix(line, "[... ") && strings.HasSuffix(line, " bytes omitted ...]") {
		clear(h.open)
		h.current, h.before, h.after = "", savedLine{}, false
		return
	}
	// Real Go === RUN/CONT/NAME/PAUSE lines always start at column 0.
	if m := hintRun.FindStringSubmatch(raw); m != nil {
		if h.open == nil {
			h.open = map[string]savedLine{}
		}
		if _, ok := h.open[m[1]]; !ok && len(h.open) < hintOpenLimit {
			h.open[m[1]] = savedLine{}
		}
		h.current, h.before, h.after = m[1], savedLine{}, false
		return
	}
	if m := hintResult.FindStringSubmatch(raw); m != nil {
		indent, status, name := m[1], m[2], m[3]
		revertsCur := status != "FAIL" && !h.pkgDone && h.cur.test != "" && (h.cur.test == name || strings.HasPrefix(h.cur.test, name+"/"))
		if indent != "" {
			// Indented results are subtests only; ignore simulated results
			// logged by an unrelated test.
			if !strings.Contains(name, "/") {
				return
			}
			inParent := h.after && h.cur.test != "" && strings.HasPrefix(name, h.cur.test+"/")
			if !h.hasOpen(name) && !inParent && !revertsCur {
				return
			}
		} else if len(h.open) > 0 && !h.hasOpen(name) && !revertsCur {
			// A passing test can print a simulated result for another test.
			return
		}
		savedBefore := h.open[name]
		if savedBefore.text == "" {
			savedBefore = h.before
		}
		h.closeOpen(name, status != "FAIL")
		if status == "FAIL" {
			if safeHintLine(raw) {
				if h.cur.marker.text != "" && h.cur.test != name && !strings.HasPrefix(name, h.cur.test+"/") {
					h.confirmed = h.cur
				}
				assertion := savedBefore
				if assertion.text == "" && h.cur.test != "" && strings.HasPrefix(name, h.cur.test+"/") {
					assertion = h.cur.assertion
				}
				h.cur = savedFailure{test: name, marker: savedLine{text: raw, span: span}, assertion: assertion}
				h.after, h.pkgDone = true, false
			} else {
				h.after = false
			}
		} else {
			// If the same test prints PASS/SKIP before any package summary,
			// its earlier FAIL line was simulated output; restore the prior
			// confirmed failure.
			if revertsCur {
				h.cur = h.confirmed
			}
			h.after = false
		}
		h.before = savedLine{}
		return
	}
	if raw == "FAIL" || raw == "PASS" || hintPkgSummary.MatchString(raw) {
		if h.cur.marker.text != "" {
			h.confirmed = h.cur
			h.pkgDone = true
		}
		clear(h.open)
		h.current, h.before, h.after = "", savedLine{}, false
		return
	}
	if !hintSource.MatchString(line) || !safeHintLine(raw) {
		return
	}
	if h.after {
		updateAssertion(&h.cur.assertion, raw, line, span)
		return
	}
	if h.current != "" {
		if prev, ok := h.open[h.current]; ok {
			updateAssertion(&prev, raw, line, span)
			h.open[h.current] = prev
			return
		}
	}
	updateAssertion(&h.before, raw, line, span)
}

func safeHintLine(s string) bool {
	if !utf8.ValidString(s) || privateData.MatchString(s) {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 && s[i] != '\t' {
			return false
		}
	}
	return true
}

// Use a copy so inspecting the buffer never consumes a partial write or
// mutates the streaming parser's open-test map.
func (h goFailureHint) snapshot() savedFailure {
	if !h.overflow && len(h.partial) > 0 {
		h.open = maps.Clone(h.open)
		h.observe(string(h.partial), h.lineStart)
	}
	return h.cur
}

func (f savedFailure) format(withAssertion bool) string {
	if f.marker.text == "" {
		return ""
	}
	// Prepend === RUN so downstream parsers reset any test ownership left open
	// by a truncated head before the omission marker.
	var b strings.Builder
	b.WriteString("=== RUN   ")
	b.WriteString(f.test)
	b.WriteByte('\n')
	b.WriteString(f.marker.text)
	b.WriteByte('\n')
	if withAssertion && f.assertion.text != "" {
		b.WriteString(f.assertion.text)
		b.WriteByte('\n')
	}
	return b.String()
}

// A stored reason can still contain the entire suite. Scan it before either
// the checkpoint or the summary's smaller diagnostics budget cuts it down.
func feedbackExcerpt(s string, limit int) string {
	if limit <= 0 {
		return ""
	}
	if len(s) <= limit {
		return s
	}
	var h goFailureHint
	for rest := s; len(rest) > 0; {
		n := min(len(rest), 4096)
		h.write([]byte(rest[:n]))
		rest = rest[n:]
	}
	keep := limit / 4
	head := s[:runeEnd(s, keep)]
	if i := strings.LastIndexByte(head, '\n'); i >= keep/2 {
		head = head[:i+1]
	}
	return withFailure(head, s, int64(len(s)), limit, h.snapshot())
}

func spanBytes(spans []hintSpan, limit int64) int64 {
	valid := make([]hintSpan, 0, len(spans))
	for _, sp := range spans {
		if sp.start < 0 {
			sp.start = 0
		}
		if sp.end > limit {
			sp.end = limit
		}
		if sp.start < sp.end {
			valid = append(valid, sp)
		}
	}
	if len(valid) == 0 {
		return 0
	}
	slices.SortFunc(valid, func(a, b hintSpan) int {
		if a.start != b.start {
			return cmp.Compare(a.start, b.start)
		}
		return cmp.Compare(a.end, b.end)
	})
	var total int64
	cur := valid[0]
	for _, sp := range valid[1:] {
		if sp.start <= cur.end {
			if sp.end > cur.end {
				cur.end = sp.end
			}
		} else {
			total += cur.end - cur.start
			cur = sp
		}
	}
	total += cur.end - cur.start
	return total
}

func withFailure(head, tail string, total int64, limit int, f savedFailure) string {
	room := limit - len(head) - len(omission(total))
	if room <= 0 {
		return headTail(tail, limit)
	}
	start := runeStart(tail, max(0, len(tail)-room))
	hint := ""
	withAssertion := false
	if f.marker.text != "" {
		hasMarker := strings.Contains(head, f.marker.text) || strings.Contains(tail[start:], f.marker.text)
		hasAssertion := f.assertion.text == "" || strings.Contains(head, f.assertion.text) || strings.Contains(tail[start:], f.assertion.text)
		if !hasMarker || !hasAssertion {
			withAssertion = f.assertion.text != ""
			hint = f.format(withAssertion)
			if len(hint) > room/2 {
				withAssertion = false
				hint = f.format(false)
			}
			if len(hint) >= room {
				withAssertion = false
				hint = ""
			}
		}
	}
	if hint != "" {
		start = runeStart(tail, max(0, len(tail)-room+len(hint)))
	}
	spans := []hintSpan{
		{0, int64(len(head))},
		{total - int64(len(tail)) + int64(start), total},
	}
	if hint != "" {
		if !strings.Contains(head, f.marker.text) && !strings.Contains(tail[start:], f.marker.text) {
			spans = append(spans, f.marker.span)
		}
		if withAssertion && !strings.Contains(head, f.assertion.text) && !strings.Contains(tail[start:], f.assertion.text) {
			spans = append(spans, f.assertion.span)
		}
	}
	omitted := total - spanBytes(spans, total)
	return head + omission(omitted) + hint + tail[start:]
}
