package design

import (
	"os"
	"strings"
	"testing"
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
