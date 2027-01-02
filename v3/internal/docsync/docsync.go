// Package docsync checks approved main of a bound repository for the four
// core project documents that agents read: AGENTS.md, a Product document,
// docs/DESIGN.md and docs/SECURITY.md. It reads Git objects only, so it
// never starts a provider and never spends money, and it never touches a
// working tree. The check ships inside the released engine and runs for
// every bound project of every installation.
package docsync

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"mainworks.local/v3/internal/gitops"
)

// Limits are lines, not bytes: every core document stays short enough for
// an agent to read at the start of a session.
const (
	AgentsLimit   = 80
	ClaudeLimit   = 5
	GeneralLimit  = 120
	readByteLimit = 256 << 10
)

// Document names one core document and its line limit. Product also accepts
// documented alternates and any file the project already lists in Guidance.
type Document struct {
	Key, Path, Title string
	Limit            int
	Alternates       []string
}

// Documents lists the four core documents in check order. AGENTS.md must be
// the short engineering index that tells agents to read and maintain the
// other three.
func Documents() []Document {
	return []Document{
		{Key: "agents", Path: "AGENTS.md", Title: "AGENTS.md", Limit: AgentsLimit},
		{Key: "product", Path: "docs/product.md", Title: "Product", Limit: GeneralLimit,
			Alternates: []string{"docs/PRODUCT.md", "PRODUCT.md"}},
		{Key: "design", Path: "docs/DESIGN.md", Title: "Design", Limit: GeneralLimit},
		{Key: "security", Path: "docs/SECURITY.md", Title: "Security", Limit: GeneralLimit},
	}
}

// Status is the check result for one core document. Path is the canonical
// path the criteria name; Found is the path that actually satisfied it, so
// an existing owner document is never moved, renamed or replaced.
type Status struct {
	Key, Path, Title string
	Limit            int
	Found            string `json:",omitempty"`
	Lines            int    `json:",omitempty"`
	Present          bool
	Over             bool
	PointerMissing   bool `json:",omitempty"`
	Reason           string
}

// Report is the result of one check of one revision.
type Report struct {
	Revision string
	Docs     []Status
	// Missing names the documents that need work, with the reason.
	Missing []string
	// Files lists the resolved paths of the documents that are present and
	// within their limit: the paths a Guidance proposal would share.
	Files []string
}

// guidanceProductPaths keeps only the Guidance entries that can count as
// the Product document: relative Markdown paths without dot segments or
// unsafe names. The other three core document paths are never Product
// candidates, so a Guidance list that contains them cannot make Product
// resolve to AGENTS.md, docs/DESIGN.md or docs/SECURITY.md.
func guidanceProductPaths(guidance []string) []string {
	const agents, design, security = "agents.md", "docs/design.md", "docs/security.md"
	var out []string
	for _, p := range guidance {
		if p == "" || strings.Contains(p, "\\") || strings.Contains(p, "..") {
			continue
		}
		if !strings.HasSuffix(strings.ToLower(p), ".md") {
			continue
		}
		switch strings.ToLower(p) {
		case agents, design, security:
			continue
		}
		clean := true
		for _, r := range p {
			if r < 0x20 || r == 0x7f {
				clean = false
			}
		}
		if clean {
			out = append(out, p)
		}
	}
	return out
}

// regular reports whether every listed path exists at rev as a regular file.
func regular(ctx context.Context, repo, rev string, paths []string) (map[string]bool, error) {
	out := map[string]bool{}
	if len(paths) == 0 {
		return out, nil
	}
	modes, err := gitops.TreeModes(ctx, repo, rev, paths)
	if err != nil {
		return out, err
	}
	for _, p := range paths {
		if modes[p] == "100644" || modes[p] == "100755" {
			out[p] = true
		}
	}
	return out, nil
}

// Check reads approved main at rev through Git and returns which of the four
// core documents are present, within their line limits and cross-linked
// from AGENTS.md. Guidance paths count toward the Product document: any
// file the project already lists in Guidance satisfies it, because project
// policy already shares that document with agents. An existing owner
// document is never moved, renamed or replaced by any caller of this check.
func Check(ctx context.Context, repo, rev string, guidance []string) (Report, error) {
	if rev == "" {
		return Report{}, fmt.Errorf("the approved main revision of %s is unknown, so the core documents cannot be checked", repo)
	}
	guidance = guidanceProductPaths(guidance)
	report := Report{Revision: rev}
	agents := Status{Key: "agents", Path: "AGENTS.md", Title: "AGENTS.md", Limit: AgentsLimit}
	for i, d := range Documents() {
		st := Status{Key: d.Key, Path: d.Path, Title: d.Title, Limit: d.Limit}
		candidates := append([]string{d.Path}, d.Alternates...)
		present, err := regular(ctx, repo, rev, candidates)
		if err != nil {
			return report, err
		}
		for _, p := range candidates {
			if !present[p] || st.Present {
				continue
			}
			data, err := gitops.Blob(ctx, repo, rev, p, readByteLimit)
			if err != nil {
				return report, err
			}
			st.Found, st.Present = p, true
			st.Lines = countLines(data)
			if d.Key == "agents" {
				agents = st
			}
		}
		// A Product path already listed in Guidance counts only when none
		// of the canonical names exists on main. It is line-counted and
		// limit-checked like any other core document, and it is never one
		// of the other three core documents.
		if d.Key == "product" && st.Found == "" {
			guides, err := regular(ctx, repo, rev, guidance)
			if err != nil {
				return report, err
			}
			for _, p := range guidance {
				if guides[p] {
					data, err := gitops.Blob(ctx, repo, rev, p, readByteLimit)
					if err != nil {
						return report, err
					}
					st.Found, st.Present, st.Lines = p, true, countLines(data)
					break
				}
			}
		}
		switch {
		case !st.Present:
			st.Reason = "missing"
		case st.Lines > st.Limit:
			st.Over = true
			st.Reason = fmt.Sprintf("%d lines, over the %d-line limit", st.Lines, st.Limit)
		}
		if i == 0 {
			continue // AGENTS.md is checked last, against the resolved paths.
		}
		report.Docs = append(report.Docs, st)
	}
	switch {
	case !agents.Present:
		agents.Reason = "missing"
		if p := claudeProblem(ctx, repo, rev); p != "" {
			agents.Reason += "; " + p
		}
	case agents.Lines > agents.Limit:
		agents.Over = true
		agents.Reason = fmt.Sprintf("%d lines, over the %d-line limit", agents.Lines, agents.Limit)
	default:
		text := agentData(ctx, repo, rev, agents.Found)
		var problems []string
		for _, st := range report.Docs {
			if st.Present && !agentMentions(text, st.Found, st.Key) {
				agents.PointerMissing = true
				problems = append(problems, "does not tell agents to read and maintain "+st.Found)
				break
			}
		}
		if p := claudeProblem(ctx, repo, rev); p != "" {
			problems = append(problems, p)
		}
		agents.Reason = strings.Join(problems, "; ")
	}
	report.Docs = append([]Status{agents}, report.Docs...)
	for _, st := range report.Docs {
		if st.Reason != "" {
			shown := st.Path
			if st.Found != "" {
				shown = st.Found // name the document where it actually is.
			}
			report.Missing = append(report.Missing, st.Title+" ("+shown+"): "+st.Reason)
			continue
		}
		if st.Key != "product" || !slices.Contains(guidance, st.Found) {
			report.Files = append(report.Files, st.Found)
		}
	}
	return report, nil
}

// countLines counts the lines of a committed document, ignoring a single
// trailing newline.
func countLines(data []byte) int {
	return strings.Count(strings.TrimRight(string(data), "\n"), "\n") + 1
}

// claudeProblem checks the one-line CLAUDE.md that imports AGENTS.md, so
// Claude sessions receive the same engineering rules as every other agent.
func claudeProblem(ctx context.Context, repo, rev string) string {
	const missing = "CLAUDE.md is missing, the one-line file that imports AGENTS.md"
	data, err := gitops.Blob(ctx, repo, rev, "CLAUDE.md", readByteLimit)
	if err != nil {
		return missing
	}
	if !strings.Contains(strings.ToLower(string(data)), "agents.md") {
		return "CLAUDE.md does not point at AGENTS.md"
	}
	if lines := countLines(data); lines > ClaudeLimit {
		return fmt.Sprintf("CLAUDE.md is %d lines, over the %d-line limit", lines, ClaudeLimit)
	}
	return ""
}

// agentData reads the committed AGENTS.md again for the cross-link check.
func agentData(ctx context.Context, repo, rev, path string) []byte {
	data, err := gitops.Blob(ctx, repo, rev, path, readByteLimit)
	if err != nil {
		return nil
	}
	return data
}

// agentMentions reports whether AGENTS.md names the path or the document by
// its key, so agents are told to read and maintain it.
func agentMentions(agent []byte, path, key string) bool {
	if len(agent) == 0 {
		return false
	}
	text := strings.ToLower(string(agent))
	base := strings.ToLower(strings.TrimSuffix(path, ".md"))
	return strings.Contains(text, strings.ToLower(path)) ||
		(key != "agents" && strings.Contains(text, base))
}

// ProposedGuidance returns the paths a Guidance proposal would add: the
// present, within-limit core documents that the project policy does not
// already share. AGENTS.md is always shared once Guidance is configured, so
// it only appears when Guidance is not configured at all.
func (r Report) ProposedGuidance(guidance []string) []string {
	var out []string
	for _, f := range r.Files {
		if slices.Contains(guidance, f) {
			continue
		}
		// AGENTS.md is shared whenever Guidance is configured at all, so it
		// is only proposed with the first configuration.
		if f == "AGENTS.md" && len(guidance) > 0 {
			continue
		}
		if !slices.Contains(out, f) {
			out = append(out, f)
		}
	}
	return out
}

// Criteria is the standard criteria text for the one docs-only work item the
// Coordinator files. It names exactly what this repository is missing and
// carries the operator's standing rules for the documents.
func Criteria(report Report) string {
	if len(report.Missing) == 0 {
		return ""
	}
	return "Docs-only change. This repository is missing core project documents that its agents read: " +
		strings.Join(report.Missing, "; ") + ". " +
		"Write only what the repository and recorded owner decisions support and cite the paths you used. " +
		"Put unevidenced owner intent under an \"Open questions for the owner\" heading instead of stating it. " +
		"Never include secrets or private hostnames. Tighten existing text instead of appending. " +
		"Add the one-line CLAUDE.md that imports AGENTS.md and add a repository test that fails when a core document is missing or over its line limit " +
		fmt.Sprintf("(AGENTS.md %d lines, the other three %d lines each). ", AgentsLimit, GeneralLimit) +
		"Never move, rename or replace an existing owner document. Keep every document at or under its limit."
}

// Title names the work item for this repository.
func Title(report Report) string {
	if len(report.Missing) == 0 {
		return ""
	}
	return "Write the missing core project documents"
}
