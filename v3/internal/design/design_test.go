package design

import (
	"fmt"
	"os"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestStatementCarriesPrincipleAndRules(t *testing.T) {
	s := Statement()
	if !Carries(s) {
		t.Fatal("statement does not carry the principle")
	}
	if !strings.Contains(s, Principle) {
		t.Fatal("statement lost the principle text")
	}
	for i, rule := range Rules {
		if !strings.Contains(s, ruleNumber(i)+". "+rule) {
			t.Fatal("statement lost rule", i+1)
		}
	}
	if len(Rules) != 8 {
		t.Fatal("expected exactly eight rules")
	}
}

// One source: Mainworks's own design document quotes the principle
// verbatim. A drifted copy fails here, never silently.
func TestOwnDesignDocumentQuotesPrinciple(t *testing.T) {
	// docs/DESIGN.md lives at the repository root, three levels above this
	// package directory v3/internal/design.
	data, err := os.ReadFile("../../../docs/DESIGN.md")
	if err != nil {
		t.Fatal("Mainworks design document missing from its own tree:", err)
	}
	if !strings.Contains(string(data), Principle) {
		t.Fatal("docs/DESIGN.md does not quote the shipped principle verbatim; it drifted from internal/design")
	}
	for i, rule := range Rules {
		if !strings.Contains(string(data), rule) {
			t.Fatal("docs/DESIGN.md does not quote shipped rule", i+1, "verbatim; it drifted from internal/design")
		}
	}
}

func TestCarries(t *testing.T) {
	good := "# Design\n\n" + Principle + "\n\nRules:\n" + Statement()
	if !Carries(good) {
		t.Fatal("carrying text not recognized")
	}
	for _, bad := range []string{
		"",
		"# Design principles\n\nConcrete rules that make work here look like it belongs.\n",
		"Design every screen as if the user were an executive.",
		"Presidential UX: design every screen as if the user were the President. The user only decides.",
	} {
		if Carries(bad) {
			t.Fatal("accepted text without the principle:", bad)
		}
	}
}

func TestTouchesUI(t *testing.T) {
	for _, yes := range []string{
		"Show build progress on the dashboard",
		"Fix the layout of the login page at 390 px",
		"Rework the header navigation and add an accessible menu",
		"Visual polish for the settings form",
		"Redesign the UI of the factory screen",
		// Ordinary plurals: a UI change must be recognised even when the
		// criteria never use a singular form.
		"Rework the item pages so the decision comes first",
		"Simplify the settings screens",
		"Align the forms and dialogs",
		"Reorder the dashboard views by importance",
		"Widen the touch targets on the main buttons",
	} {
		if !TouchesUI(yes) {
			t.Fatal("missed UI change:", yes)
		}
	}
	for _, no := range []string{
		"Speed up the ledger query for claim scheduling",
		"Fix a race in the writer lock",
		"Update the migration guide",
		"Add retry backoff to the deployer",
		// Plurals of non-UI words must not become UI by the normalisation.
		"Update the operator guides",
		"Summarise the slow query logs",
		"Fix the flaky process restart tests",
	} {
		if TouchesUI(no) {
			t.Fatal("treated non-UI change as UI:", no)
		}
	}
}

// Every briefing states the scope rule and how to report observations, so
// the review judges what the change touches and files the rest.
func TestBriefingScopesJudgement(t *testing.T) {
	for _, phrase := range []string{"what this change touches", "did not touch is an observation", "never turn the verdict into fail or blocked", "audit or document", "does it cover them, are its claims true"} {
		if !strings.Contains(ScopeRule, phrase) {
			t.Fatal("scope rule lost:", phrase)
		}
	}
	for _, role := range []string{"Browser QA", "Visual QA", "Code Reviewer"} {
		b := Briefing(role)
		if !strings.Contains(b, ScopeRule) || !strings.Contains(b, ObservationsEnv) || !strings.Contains(b, "name the rule number") || !strings.Contains(b, Principle) {
			t.Fatal(role, "briefing lost the scope rule or the observation format")
		}
	}
}

func TestParseObservations(t *testing.T) {
	got := ParseObservations([]byte(`[{"rule":1,"screen":" Overview ","element":"Recent\nactivity"},{"rule":1,"screen":"overview","element":"again"},` +
		`{"rule":9,"screen":"x","element":"y"},{"rule":"2","screen":"x","element":"y"},"text",{"rule":3,"screen":"","element":"y"}]`))
	if len(got) != 1 || got[0].Screen != "Overview" || got[0].Element != "Recent activity" || got[0].Key() != "overview:rule-1" {
		t.Fatalf("%+v", got)
	}
	for _, bad := range []string{"", "null", "{}", `"text"`, "[1,"} {
		if ParseObservations([]byte(bad)) != nil {
			t.Fatal("accepted", bad)
		}
	}
	var many strings.Builder
	many.WriteString("[")
	for i := 0; i < 20; i++ {
		if i > 0 {
			many.WriteString(",")
		}
		fmt.Fprintf(&many, `{"rule":%d,"screen":"Screen %d","element":"e"}`, i%8+1, i)
	}
	many.WriteString("]")
	if n := len(ParseObservations([]byte(many.String()))); n != MaxObservations {
		t.Fatal("kept", n, "observations")
	}
	long := Observation{Rule: 2, Screen: strings.Repeat("é", 100), Element: "x"}
	if c, ok := long.Cleaned(); !ok || len(c.Screen) > screenLimit || !utf8.ValidString(c.Screen) {
		t.Fatalf("bounded text: %+v %v", c, ok)
	}
}
