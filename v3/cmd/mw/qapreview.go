package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// The shipped interactive QA preview, installed and refreshed by mw qa-setup beside the
// operator's InteractiveQA wrapper. It always serves a small committed fixture repository —
// a bare Git repository with a main branch holding AGENTS.md and representative project
// documents — so every dashboard page that reads the project repository loads, including
// /product/guide. A selected scenario fixture adds to that base; it never replaces it. An
// existing installation picks the refreshed preview up by rerunning mw qa-setup after an
// upgrade: the shipped launcher and the fixture are refreshed and an operator's preview-serve
// is not. A launcher an operator wrote themselves at start-preview before this release is
// migrated: the shipped launcher becomes the active start-preview and the operator's script
// is preserved untouched beside it as start-preview.operator, so rerunning mw qa-setup is
// the complete pickup path and nothing is silently lost.

// previewLauncher is the example preview launcher the docs describe
// (docs/qa.md, "Provide a trusted test environment"). It receives only
// PATH, a private HOME, MW_SCENARIO_TREE and MW_REVISION, plus the
// scenario selection MW_QA_SCENARIO, MW_QA_FIXTURE and MW_QA_FIXTURE_DIR
// when scenarios are in use. It prints nothing; the serve step prints the
// loopback origin as its first line.
const previewLauncher = `#!/bin/sh
# Mainworks example preview launcher, installed and refreshed by mw qa-setup.
# It always seeds the committed base fixture repository: a bare Git repository
# with a main branch holding AGENTS.md and representative project documents,
# so every dashboard page that reads the project repository loads. The
# selected scenario fixture adds to that base; it never replaces it. The serve
# step stays in preview-serve beside this script, because the sandbox, the
# disposable ledger and the accounts are site-specific. This script never runs
# anything from the candidate checkout itself.
set -eu
here=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
[ -n "${MW_SCENARIO_TREE:-}" ] || { echo 'start-preview: MW_SCENARIO_TREE is not set' >&2; exit 1; }
work="${MW_PREVIEW_HOME:-$HOME}/preview"
rm -rf "$work"
install -d -m 0700 "$work"
repo="$work/repo.git"
# Seed the base fixture repository on main. AGENTS.md and the project documents are
# committed, so /api/guide and every page that reads the repository serve real content.
seed="$work/seed"
cp -R "$here/preview-fixture" "$seed"
if [ ! -f "$seed/AGENTS.md" ]; then
  echo 'start-preview: the installed preview-fixture does not hold AGENTS.md; rerun mw qa-setup' >&2
  exit 1
fi
git init --bare -b main -q "$repo"
git -C "$seed" init -q -b main
git -C "$seed" add -A
git -C "$seed" -c user.name=Mainworks -c user.email=qa@invalid commit -q -m "Fixture repository"
# A selected scenario fixture adds to the base: its files are committed on top of it, and the
# base files go back on top of the fixture, so AGENTS.md and the project documents are never
# replaced. A launcher that cannot provide the selected fixture exits 78 without printing an
# origin, which the wrapper reports as missing setup.
if [ -n "${MW_QA_FIXTURE_DIR:-}" ]; then
  [ -f "${MW_QA_FIXTURE_DIR}/fixture.json" ] || { echo 'start-preview: the selected fixture is not installed' >&2; exit 78; }
  cp -R "${MW_QA_FIXTURE_DIR}/." "$seed/"
  # The scenario adds to the base: the base files go back on top, so a fixture carrying
  # AGENTS.md or docs/*.md never replaces the committed base content.
  cp -R "$here/preview-fixture/." "$seed/"
  git -C "$seed" add -A
  git -C "$seed" -c user.name=Mainworks -c user.email=qa@invalid commit -q -m "Scenario fixture"
fi
git -C "$seed" push -q "$repo" main
rm -rf "$seed"
# An empty-repository preview is not possible: the launcher refuses to serve unless the
# seeded repository really holds AGENTS.md and the project documents on main.
for object in AGENTS.md docs/architecture.md docs/product-guide.md; do
  git -C "$repo" cat-file -e "main:$object" 2>/dev/null || {
    echo "start-preview: the seeded repository does not hold $object" >&2
    exit 1
  }
done
export MW_PREVIEW_REPO="$repo"
export MW_PREVIEW_TREE="$work/tree"
# The serve step prints the loopback origin on stdout and serves /api/version with MW_REVISION.
exec "$here/preview-serve"
`

// previewServe is the operator's adaptation point: the sandboxed start of the
// candidate dashboard. mw qa-setup creates it only when absent and never
// overwrites an operator's edits, so an upgrade cannot destroy a working setup.
const previewServe = `#!/bin/sh
# Operator adaptation point, created by mw qa-setup and never overwritten by it.
# The launcher exported, before this script runs:
#   MW_SCENARIO_TREE  the private checkout of the exact candidate
#   MW_REVISION       the assigned candidate revision
#   MW_PREVIEW_REPO   the freshly seeded fixture repository (bare, main branch,
#                     AGENTS.md and project documents committed)
#   MW_PREVIEW_TREE   a private directory for the checkout the preview serves
#   MW_QA_SCENARIO, MW_QA_FIXTURE, MW_QA_FIXTURE_DIR  the selected scenario, if any
# Start the sandboxed candidate dashboard here against MW_PREVIEW_REPO and a
# disposable ledger, serve /api/version with MW_REVISION, and print the loopback
# origin, such as http://127.0.0.1:18080, as the first line on stdout. Keep the
# browser's network restricted to this preview. See docs/qa.md.
echo 'preview-serve: write your sandboxed serve step here (docs/qa.md)' >&2
exit 78
`

// previewLauncherPrev is the launcher the previous release shipped. It belongs to
// shippedLaunchers, so an installation still holding it is refreshed in place by an
// upgrade instead of being migrated as operator work.
const previewLauncherPrev = `#!/bin/sh
# Mainworks example preview launcher, installed and refreshed by mw qa-setup.
# It always seeds the committed base fixture repository on main, so every
# dashboard page that reads the project repository loads. The serve step stays
# in preview-serve beside this script.
set -eu
here=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
[ -n "${MW_SCENARIO_TREE:-}" ] || { echo 'start-preview: MW_SCENARIO_TREE is not set' >&2; exit 1; }
work="${MW_PREVIEW_HOME:-$HOME}/preview"
rm -rf "$work"
install -d -m 0700 "$work"
repo="$work/repo.git"
seed="$work/seed"
cp -R "$here/preview-fixture" "$seed"
git init --bare -b main -q "$repo"
git -C "$seed" init -q -b main
git -C "$seed" add -A
git -C "$seed" -c user.name=Mainworks -c user.email=qa@invalid commit -q -m "Fixture repository"
git -C "$seed" push -q "$repo" main
rm -rf "$seed"
export MW_PREVIEW_REPO="$repo"
export MW_PREVIEW_TREE="$work/tree"
exec "$here/preview-serve"
`

// shippedLaunchers lists every launcher constant this product has shipped, so an
// installation holding one of them is refreshed in place, never migrated as operator
// work and never a reason to touch start-preview.operator.
var shippedLaunchers = []string{previewLauncher, previewLauncherPrev}

func isShipped(body string) bool {
	for _, shipped := range shippedLaunchers {
		if body == shipped {
			return true
		}
	}
	return false
}

// previewFixture is the committed base fixture repository: AGENTS.md and
// representative project documents, committed on main by the launcher. No
// credentials, no real records and nothing private.
var previewFixture = map[string]string{
	"AGENTS.md": `# Fixture project guide

This synthetic guide is seeded by the Mainworks QA preview so that pages that
read the project repository always load. It holds no credentials and no real
records.

## Working agreements

- Every change keeps the checks green before review.
- The project guide is edited only through a work item on AGENTS.md.
`,
	"docs/product-guide.md": `# Product guide

Synthetic preview document. The dashboard lists committed project documents
beside the guide, so the preview ships representative pages like this one.

- Features live on the Product pages.
- Work journeys are visible on the Factory pages.
`,
	"docs/architecture.md": `# Architecture notes

Synthetic preview document. The coordinator reads AGENTS.md as the guide and
lists documents under docs/, so the preview commits both.
`,
}

// installPreview writes the shipped preview beside the operator's InteractiveQA
// wrapper: the launcher and the fixture repository are refreshed on every run
// (so an upgrade is picked up by rerunning mw qa-setup), while an existing
// preview-serve is left untouched. A start-preview an operator wrote themselves —
// installed before this release, per the docs of the time — is migrated: the shipped
// launcher becomes the active start-preview and the operator's script is preserved as
// start-preview.operator, with its serve step carried into preview-serve so rerunning
// mw qa-setup is the complete pickup path and no launcher or serve step is silently
// lost. If the operator script's serve step cannot be identified, setup aborts loudly
// and leaves the working launcher untouched instead of degrading it to a template that
// serves nothing. launcher is the full path of the start-preview to install, so a
// wrapper that names its launcher with --launcher outside the wrapper's own directory
// is refreshed there too. The report says exactly what happened.
func installPreview(launcher string) (string, error) {
	dir := filepath.Dir(launcher)
	if !filepath.IsAbs(launcher) {
		return "", errors.New("the preview is installed beside an absolute InteractiveQA path")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	fixture := filepath.Join(dir, "preview-fixture")
	if err := os.MkdirAll(fixture, 0o700); err != nil {
		return "", err
	}
	names := make([]string, 0, len(previewFixture))
	for name := range previewFixture {
		names = append(names, name)
	}
	// Sort for a deterministic report.
	sort.Strings(names)
	for _, name := range names {
		target := filepath.Join(fixture, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
			return "", err
		}
		if err := os.WriteFile(target, []byte(previewFixture[name]), 0o600); err != nil {
			return "", err
		}
	}
	// The launcher is installed at the path the wrapper really starts — the one this
	// function was given, whatever its file name — not beside it under a fixed name, so a
	// wrapper that names its launcher with --launcher cannot keep serving an old, empty-
	// repository launcher under a name the migration never looked at.
	launcherPath := launcher
	// Migrate an operator-written launcher: the shipped launcher becomes the active
	// start-preview — so rerunning mw qa-setup is the whole pickup path and an empty-repository
	// preview is no longer possible — and the operator's script is preserved untouched beside
	// it, with only its serve invocation carried into preview-serve, which is never overwritten
	// once it exists. A launcher this product has shipped before is not operator work: it is
	// refreshed in place below and the preserved copies are left alone, so a later upgrade can
	// never lose them. start-preview.operator, once written, is never overwritten either — a
	// later body that is not the shipped launcher (a hand-edited launcher, for example) is
	// preserved beside it as start-preview.operator.2, .3, … A script whose serve step cannot
	// be identified aborts the migration loudly and stays active, so a working preview is never
	// degraded to a template that serves nothing.
	if body, err := os.ReadFile(launcherPath); err == nil && !isShipped(string(body)) {
		serve, err := extractServe(string(body))
		if err != nil {
			return "", fmt.Errorf("cannot migrate %s: %w; write your serve step into preview-serve by hand (docs/qa.md), then rerun mw qa-setup", launcherPath, err)
		}
		op := launcherPath + ".operator"
		// Preserve the operator's script untouched: the first migration writes
		// start-preview.operator, and no migration ever overwrites it. A later non-shipped
		// body is preserved beside it under the next free numbered name.
		target := op
		if _, statErr := os.Stat(op); statErr == nil {
			for n := 2; ; n++ {
				candidate := fmt.Sprintf("%s.%d", op, n)
				if _, cErr := os.Stat(candidate); errors.Is(cErr, os.ErrNotExist) {
					target = candidate
					break
				} else if cErr != nil {
					return "", cErr
				}
			}
		} else if !errors.Is(statErr, os.ErrNotExist) {
			return "", statErr
		}
		if err := os.WriteFile(target, body, 0o700); err != nil {
			return "", err
		}
		if err := os.WriteFile(launcherPath, []byte(previewLauncher), 0o700); err != nil {
			return "", err
		}
		suffix, carried, err := writeServe(dir, serve)
		if err != nil {
			return "", err
		}
		carriedNote := "with its serve invocation carried into preview-serve"
		if !carried {
			carriedNote = "serving through your existing preview-serve; nothing was carried"
		}
		return fmt.Sprintf("%s was not the shipped launcher, so it was migrated: the shipped launcher is now active at %s with the committed fixture repository (%s)%s; your previous launcher is preserved untouched at %s, %s", launcherPath, launcherPath, strings.Join(names, ", "), suffix, target, carriedNote), nil
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	if err := os.WriteFile(launcherPath, []byte(previewLauncher), 0o700); err != nil {
		return "", err
	}
	suffix, _, err := writeServe(dir, "")
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%s installed with the committed fixture repository (%s)%s", launcherPath, strings.Join(names, ", "), suffix), nil
}

// extractServe carries the operator's serve step into the generated preview-serve: the
// lines its serve invocation needs — exported variables the serve step reads, sandbox or
// disposable-ledger setup — plus its exec line itself, in their original order. Comments,
// blank lines, the shebang and repository-variable assignments do not migrate. Repository
// seeding, wiping or reinitialising commands never migrate either, because the shipped
// launcher has already seeded the committed fixture repository and exported MW_PREVIEW_REPO
// before preview-serve runs, and a carried wipe would bring back the empty-repository
// preview. Every carried line's references to a repository variable ($repo, $REPO,
// $previewRepo, …) or a preview repository path — including a full path token ending in
// repo.git, which is replaced as a whole, never just its suffix — are rewritten to the
// seeded MW_PREVIEW_REPO, so the carried serve step always serves against the seeded
// repository. A script with no identifiable serve step — no exec line — cannot be migrated
// automatically.
func extractServe(body string) (string, error) {
	// Join backslash-continued lines first, so a multi-line exec command — the
	// docs' own wrapper example is `exec serve ... \` with arguments on the next
	// lines — migrates as one serve step. Without this, an argument line such as
	// `--repo "$repo"` would be carried as a command of its own and run under
	// set -e before the exec, silently breaking a working installation.
	var lines []string
	cont := ""
	for _, raw := range strings.Split(body, "\n") {
		line := raw
		if cont != "" {
			line = cont + " " + strings.TrimSpace(raw)
			cont = ""
		}
		trimmed := strings.TrimSpace(line)
		if strings.HasSuffix(trimmed, "\\") && !strings.HasSuffix(trimmed, "\\\\") {
			cont = strings.TrimRight(strings.TrimSuffix(strings.TrimRight(line, " \t"), "\\"), " \t")
			continue
		}
		lines = append(lines, line)
	}
	if cont != "" {
		lines = append(lines, cont)
	}
	var carried []string
	execLine := ""
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		switch {
		case trimmed == "", strings.HasPrefix(trimmed, "#"), strings.HasPrefix(trimmed, "#!"):
			continue
		case strings.HasPrefix(trimmed, "exec "):
			// exec replaces the shell, so nothing after it ever runs; take the
			// first exec line as the serve step and ignore the rest.
			if execLine == "" {
				execLine = trimmed
			}
			continue
		case execLine != "":
			continue
		case isWipeLine(trimmed):
			continue
		case isRepoAssignment(trimmed):
			continue
		}
		carried = append(carried, trimmed)
	}
	if execLine == "" {
		return "", errors.New("the script has no exec line that names its serve step")
	}
	carried = append(carried, execLine)
	for i, line := range carried {
		carried[i] = rewriteRepoRefs(line)
	}
	return strings.Join(carried, "\n"), nil
}

// isWipeLine reports whether a line removes, seeds or reinitialises a repository: a rm
// or git init command that names a repository variable or a repo.git path. Such a line
// never migrates, because the shipped launcher has already seeded the fixture repository.
func isWipeLine(line string) bool {
	return wipeCommand.MatchString(line) && mentionsRepo(line)
}

// wipeCommand matches a rm or git init at a command position: the start of the line,
// after a command separator, or inside a command substitution. A bare substring would
// also match words such as `term ` or `alarm ` in an unrelated setup line.
var wipeCommand = regexp.MustCompile(`(?:\A|[;&|]\s*|\$\()\s*rm(?:\s|\z)|\bgit\s+init\b`)

// isRepoAssignment reports whether a line assigns a repository variable, such as
// repo=$HOME/preview/repo.git. The generated preview-serve defines it itself.
func isRepoAssignment(line string) bool {
	name, value, ok := strings.Cut(line, "=")
	if !ok || strings.TrimSpace(value) == "" {
		return false
	}
	name = strings.TrimSpace(name)
	// An export of a repository variable is carried and rewritten, never dropped: only a
	// plain assignment defines the variable for later lines, while an export is setup the
	// serve step reads.
	if lead, _, is := strings.Cut(name, " "); is && lead == "export" {
		return false
	} else if strings.ContainsAny(name, " $\t") {
		return false
	}
	return isRepoName(name)
}

// isRepoName reports whether a variable name is a repository variable: one of its
// underscore or camelCase words is exactly "repo". Related names such as reports,
// REPORT_DIR or REPOSITORY_TOKEN are not repository variables and are never dropped
// or rewritten.
func isRepoName(name string) bool {
	for _, word := range splitWords(name) {
		if strings.EqualFold(word, "repo") {
			return true
		}
	}
	return false
}

// nameWord splits a variable name at underscore runs and lower→upper camelCase
// transitions, so previewRepo splits into preview and repo.
var nameWord = regexp.MustCompile(`_+|([a-z0-9])([A-Z])`)

// splitWords lists the words of a variable name.
func splitWords(name string) []string {
	return strings.Fields(nameWord.ReplaceAllString(name, "${1} ${2}"))
}

// mentionsRepo reports whether a line references a repository variable or a repo.git path.
func mentionsRepo(line string) bool {
	for _, ref := range repoRef.FindAllString(line, -1) {
		if isRepoName(strings.Trim(ref, "${}")) {
			return true
		}
	}
	return repoGitPath.MatchString(line)
}

// rewriteRepoRefs points a carried line's repository references at the seeded repository:
// a full path token ending in repo.git first — replaced as a whole, so /srv/qa/preview/
// repo.git becomes "$MW_PREVIEW_REPO", not /srv/qa/preview/"$MW_PREVIEW_REPO" — then a
// shell variable named like a repository. The seeded MW_PREVIEW_REPO itself is left alone.
func rewriteRepoRefs(line string) string {
	line = repoGitPath.ReplaceAllString(line, `"$$MW_PREVIEW_REPO"`)
	line = repoRef.ReplaceAllStringFunc(line, func(ref string) string {
		name := strings.Trim(ref, "${}")
		if name == "MW_PREVIEW_REPO" {
			return ref
		}
		if isRepoName(name) {
			return `"$MW_PREVIEW_REPO"`
		}
		return ref
	})
	// Collapse quotes doubled by the rewrite, so a quoted reference stays single-quoted.
	return strings.ReplaceAll(line, `""$MW_PREVIEW_REPO""`, `"$MW_PREVIEW_REPO"`)
}

// repoGitPath matches a path token whose last component is repo.git, so the whole path
// — not just the repo.git suffix — is replaced by the seeded repository reference.
var repoGitPath = regexp.MustCompile(`[^[:space:]"']*repo\.git`)

// repoRef matches a shell variable reference, so its name can be inspected.
var repoRef = regexp.MustCompile(`\$\{?[A-Za-z_][A-Za-z0-9_]*\}?`)

// writeServe installs preview-serve only when absent: an operator's serve step is never
// overwritten, so an upgrade cannot destroy a working setup. carry is the operator's serve
// invocation extracted from a migrated launcher body; empty installs the template. It reports
// whether anything was carried into a freshly written preview-serve, plus the report suffix.
func writeServe(dir, carry string) (string, bool, error) {
	serve := filepath.Join(dir, "preview-serve")
	if _, err := os.Stat(serve); err == nil {
		return ", serving through the existing preview-serve", false, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", false, err
	}
	body := previewServe
	if carry != "" {
		body = fmt.Sprintf(`#!/bin/sh
# Generated by mw qa-setup from your previous start-preview,
# preserved beside this script at start-preview.operator. Your serve
# invocation and the setup lines it needs are carried; repository
# seeding, wiping or reinitialising commands never migrate, because
# the shipped launcher has already seeded the committed fixture
# repository and exported MW_PREVIEW_REPO and MW_PREVIEW_TREE before
# this runs; mw qa-setup never overwrites this file.
set -eu
repo="$MW_PREVIEW_REPO"
%s
`, carry)
	}
	if err := os.WriteFile(serve, []byte(body), 0o700); err != nil {
		return "", false, err
	}
	if carry != "" {
		return " and a preview-serve generated from your serve step", true, nil
	}
	return " and a preview-serve template", false, nil
}

// launcherPaths lists the absolute preview launcher paths an operator's wrapper script names
// with --launcher, so qa-setup refreshes the shipped preview beside every launcher the wrapper
// really starts, not only the one beside the wrapper itself. Quoted paths are unwrapped;
// relative paths are skipped, because the wrapper rejects them at run time anyway.
func launcherPaths(body string) []string {
	var out []string
	seen := map[string]bool{}
	for _, line := range strings.Split(body, "\n") {
		i := strings.Index(line, "--launcher")
		if i < 0 {
			continue
		}
		fields := strings.Fields(strings.TrimSpace(line[i+len("--launcher"):]))
		if len(fields) == 0 {
			continue
		}
		target := strings.Trim(fields[0], `"'`)
		if filepath.IsAbs(target) && !seen[target] {
			seen[target] = true
			out = append(out, target)
		}
	}
	return out
}
