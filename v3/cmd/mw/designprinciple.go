package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"mainworks.local/v3/internal/design"
	"mainworks.local/v3/internal/ledger"
	"mainworks.local/v3/internal/runner"
)

// The Presidential UX principle is the core design philosophy of Mainworks
// and of every app a Mainworks factory builds (owner decision 2027-01-01).
// On upgrade or first start, a project whose design document does not yet
// carry the principle gets exactly one work item in its own ledger: add the
// principle to docs/DESIGN.md and audit the main screens against the eight
// rules, filing each fix as its own small item. Idempotent by ledger goal,
// with a recorded opt-out. No gate, no blocked delivery, no provider spend
// for the check itself: a failure here warns and never blocks the loop.

var designAuditCriteria = "The principle: " + design.Principle + `
The eight rules:
` + design.Statement() + `

Do both parts in this one item's own screen audit order:
1. Add the principle to ` + design.Path + ` in the owner's terms above, with one concrete example per rule taken from this project's own screens. A project design document under another recognized name may be kept and extended; the principle text itself is quoted verbatim.
2. Audit this project's main screens against the eight rules: for each screen list the decision it serves, what breaks a rule (name the rule number) and the smallest change that fixes it, ordered by how often the screen is used.
File each fix as its own separate small work item; do not rewrite the app in one change.`

var designDashboardCriteria = "Mainworks's own dashboard is built by a Mainworks factory and holds itself to the same standard (owner decision 2027-01-01). Audit the dashboard screens an owner sees first against the eight rules:\n" +
	design.Statement() + `

For each screen list the decision it serves, what breaks a rule (name the rule number) and the smallest change that fixes it, ordered by how often an owner sees it. File each fix as its own separate small work item; do not rewrite the dashboard in one change.`

// ensureDesignWork runs the idempotent check. An opted-out project gets no
// item. Every other project gets exactly one audit item for the principle in
// its own ledger unless its committed design document already carries it,
// and Mainworks itself also gets the separate dashboard audit item. The two
// decisions are independent: the dashboard audit is planned even when the
// design document carries the principle, and a project without a planner
// still gets the item in its own ledger (a manual project plans its own
// execution; the item records the required work either way).
func ensureDesignWork(ctx context.Context, p runner.Project, s *ledger.Store, out io.Writer, loop bool) error {
	if note, opted, err := s.DesignOptOut(ctx); err != nil {
		return err
	} else if opted {
		fmt.Fprintf(out, "design principle · opted out: %s\n", note)
		return nil
	}
	rev, err := p.Base(ctx)
	if err != nil {
		return err
	}
	dashboard, err := p.HasDashboard(ctx, rev)
	if err != nil {
		return err
	}
	var ids, dashIDs []int64
	carried, path, err := p.DesignCarries(ctx, rev)
	if err != nil {
		return err
	}
	if carried {
		fmt.Fprintf(out, "design principle · carried by %s\n", path)
	} else {
		ids, err = s.Plan(ctx, ledger.DesignGoal, []ledger.Brief{{
			Title:    "Adopt the Presidential UX design principle and audit the main screens",
			Criteria: designAuditCriteria,
			Priority: 0,
		}})
		if err != nil {
			return err
		}
	}
	if dashboard {
		// Criterion 6: Mainworks's own dashboard holds itself to the same
		// standard with its own audit item, decided independently of whether
		// the design document already carries the principle.
		dashIDs, err = s.Plan(ctx, ledger.DesignDashboardGoal, []ledger.Brief{{
			Title:    "Audit Mainworks's own dashboard against the Presidential UX rules",
			Criteria: designDashboardCriteria,
			Priority: 0,
		}})
		if err != nil {
			return err
		}
	}
	if loop {
		// First start and upgrade both land here; routine idempotence is
		// silent so a start never spams the log.
		return nil
	}
	for _, id := range ids {
		fmt.Fprintf(out, "design principle · work item %d in this project's ledger: add the principle to %s and audit the main screens\n", id, design.Path)
	}
	for _, id := range dashIDs {
		fmt.Fprintf(out, "design principle · work item %d: audit Mainworks's own dashboard, starting with the screens an owner sees first\n", id)
	}
	return nil
}

// designPrincipleCommand runs mw design-principle [-opt-out NOTE].
func designPrincipleCommand(ctx context.Context, s *ledger.Store, p runner.Project, args []string) error {
	flags := flag.NewFlagSet("design-principle", flag.ContinueOnError)
	optOut := flags.String("opt-out", "", "record the project's opt-out with a reason; it is kept once and never silently dropped")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("mw design-principle [-opt-out NOTE]")
	}
	if *optOut != "" {
		if err := s.RecordDesignOptOut(ctx, *optOut); err != nil {
			return err
		}
		fmt.Fprintln(os.Stdout, "design principle · opt-out recorded:", *optOut)
		return nil
	}
	return ensureDesignWork(ctx, p, s, os.Stdout, false)
}
