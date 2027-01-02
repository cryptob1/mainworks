// Package design holds the Presidential UX principle, the owner decision of
// 2027-01-01, in exactly one place. Mainworks's own product and design
// documents quote it verbatim and the engine ships the same text as the
// standard design principle, so every briefing draws from this one source
// instead of drifting copies. See docs/DESIGN.md and docs/operations.md.
package design

import (
	"encoding/json"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Path is the design document every project keeps.
const Path = "docs/DESIGN.md"

// Alternates are existing design documents recognized in place of Path.
var Alternates = []string{"DESIGN.md", "docs/design-principles.md", "docs/ux.md"}

// Principle is the owner decision of 2027-01-01, in the owner's terms. This
// constant is the single source: Mainworks's own docs quote it verbatim and
// a shipped test fails when the copy drifts.
const Principle = "Presidential UX: design every screen as if the user were the President of the United States with a large staff of assistants. The product is the staff: it gathers the data, does the analysis and prepares the decision. The user only decides. The goal is the least possible cognitive load and the easiest possible decision."

// Rules are the eight rules of Presidential UX, in the owner's words.
var Rules = []string{
	"Lead with the decision. The first thing on a screen is what needs deciding and the recommended answer; evidence sits one level down, one click away.",
	"One screen, one decision, most important first. No hunting, no dashboards that make the user work out what matters.",
	`Bring the data to the user. Pre-fill, summarise and state the "so what". Never ask for something the system can find out itself.`,
	"Few choices. A recommended default plus at most two or three alternatives, each with its consequence in one line.",
	"Plain language. No jargon, internal identifiers or raw logs; numbers come with their context (against what, since when, good or bad).",
	"Exceptions only. Routine success is not reported; interrupt the user only for a decision or a real risk.",
	"Every screen answers three questions at a glance: what needs my decision, what do you recommend, what happens if I say yes.",
	"No dead ends. State is always known, the next step is always offered, and a decision can be undone where that is possible.",
}

// Statement returns the principle followed by the eight numbered rules.
func Statement() string {
	var b strings.Builder
	b.WriteString(Principle)
	b.WriteString("\n")
	for i, rule := range Rules {
		b.WriteString("\n")
		b.WriteString(ruleNumber(i))
		b.WriteString(". ")
		b.WriteString(rule)
	}
	return b.String()
}

func ruleNumber(i int) string { return string(rune('0' + i + 1)) }

// Briefing carries the principle into a model-backed briefing for a change
// that touches a user interface. A project's own docs/DESIGN.md may add to
// it and make it concrete; it never silently replaces it. Reviewers and
// visual QA name the rule a finding breaks. This is review guidance inside
// the existing review, not a new gate: it adds no required check and no
// provider spend beyond the briefing itself.
func Briefing(role string) string {
	return role + " brief, standard design principle (Presidential UX, owner decision 2027-01-01). It applies to every screen this change touches, whether or not the project has its own docs/DESIGN.md; a project's own design document may add to it and make it concrete and is not silently dropped:\n" +
		Statement() + "\n" +
		"Judge the interface against these eight rules. When a finding breaks a rule, name the rule number in the finding. This adds no required check: report a rule only when the change makes it worse.\n" +
		ScopeRule + "\n" + ObservationFormat
}

// Carries reports whether committed design text already states the
// principle. The check is on the owner's own wording, so a project cannot
// pass by paraphrase and a copy that drifted fails here.
func Carries(text string) bool {
	return strings.Contains(text, "the President of the United States with a large staff of assistants") &&
		strings.Contains(text, "gathers the data, does the analysis and prepares the decision") &&
		strings.Contains(text, "least possible cognitive load")
}

// ScopeRule limits a Presidential UX review to what the change touches
// (owner decision, follow-up to work 6396). Every briefing carries it, so
// browser QA, visual QA and the Code Reviewer state the same rule. It adds
// no stage and no gate: a violation on an untouched screen is filed as its
// own work item and never decides the verdict.
const ScopeRule = "Scope: judge only what this change touches, meaning the screens, elements and text the diff changes or the criteria ask for. A rule violation on a screen or element this change did not touch is an observation, not a defect: report it separately with the rule number, the screen and the quoted element, and never turn the verdict into fail or blocked because of it. When the deliverable is an audit or document about the interface, check the document against the screens (does it cover them, are its claims true) and never fail the item for the state of the screens."

// ObservationsEnv names the private file a Code Reviewer writes its
// observations to. Browser and visual QA return them beside the verdict.
const ObservationsEnv = "MW_DESIGN_OBSERVATIONS"

// ObservationFormat tells a role how to report observations.
const ObservationFormat = `Report each observation as {"rule":<1-8>,"screen":"<screen>","element":"<quoted element or text>"} in a JSON array: the "observations" field of a JSON verdict, or the file named by MW_DESIGN_OBSERVATIONS when it is set. The Coordinator files each one once as its own small work item; an observation never changes a verdict.`

// MaxObservations bounds the observations one verdict can report.
const MaxObservations = 8

const (
	screenLimit  = 80
	elementLimit = 240
)

// Observation is one rule violation on a screen or element the reviewed
// change did not touch. It is untrusted model output: cleaned, bounded and
// filed as work, never a verdict.
type Observation struct {
	Rule    int    `json:"rule"`
	Screen  string `json:"screen"`
	Element string `json:"element"`
}

// Cleaned returns the observation with bounded single-line text and
// reports whether it names a known rule, a screen and an element.
func (o Observation) Cleaned() (Observation, bool) {
	o.Screen, o.Element = cleanText(o.Screen, screenLimit), cleanText(o.Element, elementLimit)
	return o, o.Rule >= 1 && o.Rule <= len(Rules) && o.Screen != "" && o.Element != ""
}

// Key identifies an observation by screen and rule, case-insensitively, so
// the same violation is filed once however the element is quoted.
func (o Observation) Key() string {
	return strings.ToLower(cleanText(o.Screen, screenLimit)) + ":rule-" + strconv.Itoa(o.Rule)
}

// ParseObservations reads a JSON array of observations. Malformed entries,
// unknown rules and repeats of a screen and rule are dropped, at most
// MaxObservations are kept, and unreadable input yields none: a bad
// observation never blocks or fails a verdict.
func ParseObservations(data []byte) []Observation {
	var entries []json.RawMessage
	if len(data) == 0 || json.Unmarshal(data, &entries) != nil {
		return nil
	}
	var out []Observation
	seen := map[string]bool{}
	for _, entry := range entries {
		var o Observation
		if json.Unmarshal(entry, &o) != nil {
			continue
		}
		o, ok := o.Cleaned()
		if !ok || seen[o.Key()] {
			continue
		}
		seen[o.Key()] = true
		out = append(out, o)
		if len(out) == MaxObservations {
			break
		}
	}
	return out
}

// cleanText keeps one line of valid UTF-8 without control characters,
// cut to limit bytes on a rune boundary.
func cleanText(s string, limit int) string {
	s = strings.Join(strings.FieldsFunc(strings.ToValidUTF8(s, ""), func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r)
	}), " ")
	for len(s) > limit {
		_, size := utf8.DecodeLastRuneInString(s)
		s = s[:len(s)-size]
	}
	return strings.TrimSpace(s)
}

// uiWords are the criteria words that mark a change as touching a user
// interface. Matching is on whole words, case-insensitive, with simple
// plural and inflected forms normalised before the comparison, so a brief
// written in ordinary plurals ("pages", "screens", "forms", "dialogs")
// is recognised as UI work just like its singular form.
var uiWords = []string{
	"ui", "ux", "dashboard", "screen", "page", "layout", "css", "html", "browser",
	"button", "menu", "form", "visual", "theme", "interface", "navigation", "panel",
	"widget", "view", "style", "frontend", "front-end", "responsive", "accessibility",
	"header", "footer", "dialog", "modal", "chart", "viewport", "screenshot", "render",
}

// TouchesUI reports whether a change brief describes work on a user
// interface. It decides whether a Builder, Code Reviewer or QA briefing
// carries the design principle; when in doubt the change is not treated as
// UI, so a non-UI change never carries the extra text.
func TouchesUI(criteria string) bool {
	words := strings.FieldsFunc(strings.ToLower(criteria), func(r rune) bool {
		return !(r >= 'a' && r <= 'z') && r != '-'
	})
	for _, word := range words {
		if isUIWord(word) {
			return true
		}
	}
	return false
}

// isUIWord matches one lower-case word against the UI list. Simple plural
// and inflected forms are normalised by stripping a trailing "s" or "es"
// before the comparison, so "pages" matches "page", "screens" matches
// "screen" and "forms" matches "form". Only the exact word and these two
// endings are accepted; nothing else is treated as a UI word.
func isUIWord(word string) bool {
	for _, ui := range uiWords {
		if word == ui {
			return true
		}
		if strings.HasSuffix(word, "es") && word[:len(word)-2] == ui {
			return true
		}
		if strings.HasSuffix(word, "s") && word[:len(word)-1] == ui {
			return true
		}
	}
	return false
}
