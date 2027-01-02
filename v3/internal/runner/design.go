package runner

import (
	"context"
	"errors"
	"strings"

	"mainworks.local/v3/internal/design"
	"mainworks.local/v3/internal/gitops"
	"mainworks.local/v3/internal/ledger"
)

// designLimit bounds one design document read from a committed revision.
const designLimit = 64 << 10

// DesignPaths lists the design document paths in check order: the canonical
// path first, then recognized existing names. A project that already keeps
// its design under another name keeps that name.
func DesignPaths() []string {
	return append([]string{design.Path}, design.Alternates...)
}

// DesignCarries reports whether the committed design document at rev states
// the Presidential UX principle. A missing design document does not carry
// it, so the briefing still carries the principle and the project gets its
// own work item on upgrade or first start.
func (p Project) DesignCarries(ctx context.Context, rev string) (bool, string, error) {
	paths := DesignPaths()
	modes, err := gitops.TreeModes(ctx, p.Repo, rev, paths)
	if err != nil {
		return false, "", err
	}
	for _, path := range paths {
		if modes[path] != "100644" && modes[path] != "100755" {
			continue
		}
		data, err := gitops.Blob(ctx, p.Repo, rev, path, designLimit)
		if errors.Is(err, gitops.ErrTooLarge) {
			// An oversized document is read in the work item, not here.
			continue
		}
		if err != nil {
			return false, "", err
		}
		if design.Carries(string(data)) {
			return true, path, nil
		}
		return false, path, nil
	}
	return false, "", nil
}

// HasDashboard reports whether the committed tree is Mainworks itself, whose
// dashboard gets its own Presidential UX audit item.
func (p Project) HasDashboard(ctx context.Context, rev string) (bool, error) {
	modes, err := gitops.TreeModes(ctx, p.Repo, rev, []string{"v3/internal/dashboard"})
	if err != nil {
		return false, err
	}
	mode := modes["v3/internal/dashboard"]
	return mode != "", nil
}

// uiBriefing returns the principle briefing for a model-backed role when the
// change touches a user interface. Non-UI changes carry nothing extra.
func uiBriefing(role, criteria string) string {
	if !design.TouchesUI(criteria) {
		return ""
	}
	return design.Briefing(role)
}

// designInstruction is the complete docs instruction for one role: the
// project's own docs guidance, then the standard design principle when the
// change touches a user interface.
func designInstruction(base, role, criteria string) string {
	if brief := uiBriefing(role, criteria); brief != "" {
		return strings.TrimSpace(base + " " + brief)
	}
	return base
}

// scopedInstruction is designInstruction with the stronger scope signal:
// when the runner already knows the change touches the interface (the [UX]
// title mark, or for the review stage a changed path under InteractivePaths
// through uiScopeHit), the principle rides the briefing even when the
// criteria carry no listed keyword. designInstruction stays as the fallback
// for cases the stronger signal cannot classify.
func scopedInstruction(base, role, criteria string, inScope bool) string {
	if brief := scopedBriefing(role, criteria, inScope); brief != "" {
		return strings.TrimSpace(base + " " + brief)
	}
	return base
}

// scopedBriefing returns the principle briefing for a model-backed role
// when the change touches a user interface, by criteria words or by a
// stronger signal the runner already holds: browser QA runs only after
// interactiveScope required it through the [UX] title mark or a changed
// path under InteractivePaths, and visual QA checks the same signal. A
// change whose criteria lack a listed keyword still carries the principle
// when that scope signal says the change touches the interface; words in
// the criteria decide only when no stronger signal exists.
func scopedBriefing(role, criteria string, inScope bool) string {
	if brief := uiBriefing(role, criteria); brief != "" {
		return brief
	}
	if inScope {
		return design.Briefing(role)
	}
	return ""
}

// uiScopeHit reports the stronger UI signal: the [UX] title mark or a
// changed path under the project's interactive prefixes. An unreadable
// diff falls back to the criteria words alone.
func (p Project) uiScopeHit(ctx context.Context, a ledger.Assignment) bool {
	if strings.Contains(a.Title, "[UX]") {
		return true
	}
	if len(p.InteractivePaths) == 0 {
		return false
	}
	changed, err := gitops.ChangedPaths(ctx, p.Repo, a.Base, a.Candidate)
	return err == nil && len(uxPaths(changed, p.InteractivePaths)) > 0
}

// designPrincipleEnv carries the standard design principle into a browser
// (interactive) QA run when the change touches a user interface, by
// criteria words or because the QA run itself is running in scope. The
// wrapper forwards it to the driver. A non-UI change carries nothing
// extra, so no provider spend goes to the check.
func designPrincipleEnv(criteria string, inScope bool) []string {
	if brief := scopedBriefing("Browser QA", criteria, inScope); brief != "" {
		return []string{"MW_DESIGN_PRINCIPLE=" + brief}
	}
	return nil
}
