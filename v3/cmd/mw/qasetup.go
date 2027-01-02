package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"mainworks.local/v3/internal/runner"
)

// qaExample is a safe starting point. It holds no credentials.
const qaExample = `{
  "QAArchive": "/var/lib/mainworks/qa-archive",
  "InteractiveQA": "/opt/mainworks/qa/interactive",
  "InteractivePaths": ["web/", "src/components/", "styles/app.css"],
  "InteractiveSteps": 20,
  "InteractiveMinutes": 10
}`

// qaSetup prints a browser QA readiness report for the project file. It reuses
// runner.Load validation, opens no database, runs no wrapper or model and prints no
// credentials. It changes no approval, sharing setting or policy. It installs the shipped
// preview launcher, its committed fixture repository and a preview-serve template beside the
// configured InteractiveQA wrapper, refreshing them on every run, so an existing installation
// picks an upgraded preview up by rerunning this command.
// share is MW_SHARE_QA in this shell, which can differ from the mw serve process.
func qaSetup(w io.Writer, project, share string) error {
	line := func(label, value string) { fmt.Fprintf(w, "%s: %s\n", label, value) }
	fmt.Fprintln(w, "Mainworks browser QA readiness (read-only, nothing is changed)")
	var todo []string
	var p runner.Project
	loaded := false
	if project == "" {
		line("Project", "not configured. MW_PROJECT is unset.")
		todo = append(todo, "Set MW_PROJECT to the project JSON file and rerun mw qa-setup.")
	} else if q, _, err := runner.Load(project); err != nil {
		line("Project", "configuration rejected: "+err.Error())
		todo = append(todo, "Fix the project file until it passes validation, then rerun mw qa-setup.")
	} else {
		p, loaded = q, true
		line("Project", project)
	}
	archiveOK, driverOK := false, false
	if loaded {
		switch info, err := os.Lstat(p.QAArchive); {
		case p.QAArchive == "":
			line("QA archive", "not configured")
			todo = append(todo, "Add QAArchive, an absolute private directory outside the repository, to the project file.")
		case err != nil:
			line("QA archive", p.QAArchive+" does not exist")
			todo = append(todo, "Create the archive as the runner user: install -d -m 0700 "+p.QAArchive)
		case !info.IsDir():
			line("QA archive", p.QAArchive+" is not a directory")
			todo = append(todo, "Point QAArchive at a private directory.")
		case info.Mode().Perm()&0o077 != 0:
			line("QA archive", p.QAArchive+" is accessible to other users")
			todo = append(todo, "Restrict the archive: chmod 0700 "+p.QAArchive)
		default:
			archiveOK = true
			line("QA archive", p.QAArchive+" (private directory)")
		}
		if p.InteractiveQA == "" {
			line("Interactive QA", "not configured. Validation runs as before.")
			todo = append(todo, "Install a trusted wrapper outside the repository (docs/qa.md, Wrapper contract) and add InteractiveQA and InteractivePaths. Afterwards rerun mw qa-setup to install the shipped preview launcher and fixture repository beside it.")
		} else if info, err := os.Stat(p.InteractiveQA); err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 {
			line("Interactive QA", p.InteractiveQA+" is not an executable file")
			todo = append(todo, "Install the operator wrapper at "+p.InteractiveQA+" with mode 0700.")
		} else {
			driverOK = true
			line("Interactive QA", p.InteractiveQA)
			// The shipped preview always serves the committed fixture repository, so every
			// dashboard page that reads the project repository loads. Installed beside the
			// wrapper — and beside every launcher the wrapper names with --launcher — and
			// refreshed on every run; preview-serve is never overwritten.
			previews := []string{filepath.Join(filepath.Dir(p.InteractiveQA), "start-preview")}
			if body, err := os.ReadFile(p.InteractiveQA); err == nil {
				for _, target := range launcherPaths(string(body)) {
					previews = append(previews, target)
				}
			}
			installed := make([]string, 0, len(previews))
			for _, target := range previews {
				report, err := installPreview(target)
				if err != nil {
					line("Preview", "could not be installed at "+target+": "+err.Error())
					todo = append(todo, "Install the shipped preview launcher and fixture repository beside "+target+" so the preview can serve the project guide, then rerun mw qa-setup.")
					continue
				}
				installed = append(installed, report)
			}
			if len(installed) == len(previews) {
				line("Preview", strings.Join(installed, "; ")+
					". The shipped launcher always seeds AGENTS.md and project documents on main, so pages that read the project repository load; a scenario fixture adds to that base; an empty-repository preview is refused. Rerun mw qa-setup after an upgrade to refresh it: that is the whole pickup path, and a launcher you wrote yourself at start-preview is migrated to start-preview.operator with only its serve invocation carried into a fresh preview-serve — repository seeding or wiping commands never migrate — while the shipped launcher becomes active; a later hand-edited launcher is preserved beside the first as start-preview.operator.2, a launcher the product shipped before is refreshed in place instead, and an existing preview-serve is never overwritten or claimed as carried.")
			}
		}
		if p.InteractiveQA != "" {
			if len(p.InteractivePaths) == 0 {
				line("Triggers", "only work titles containing [UX]")
			} else {
				line("Triggers", "changes under "+strings.Join(p.InteractivePaths, ", ")+" or a [UX] title")
			}
			steps, run := p.InteractiveLimits()
			line("Limits", fmt.Sprintf("%d steps and %d minutes per browser QA run. Set InteractiveSteps (1 to %d) and InteractiveMinutes (1 to %d) in the project file to change them. Factory -> Settings shows them.", steps, int(run.Minutes()), runner.MaxInteractiveSteps, runner.MaxInteractiveMinutes))
		}
		if p.QAAgent != "" {
			line("Visual QA", "configured")
		} else {
			line("Visual QA", "not configured (optional)")
		}
	}
	if share == "1" {
		line("Sharing", "MW_SHARE_QA=1 in this shell. This command cannot read the environment of the running mw serve process, so check MW_SHARE_QA in its environment file, for example dashboard.env.")
	} else {
		line("Sharing", "MW_SHARE_QA is not 1 in this shell. This command cannot read the environment of the running mw serve process, so check MW_SHARE_QA in its environment file, for example dashboard.env. Leave it unset unless every viewer may see QA evidence.")
	}
	configured := driverOK && archiveOK
	if configured {
		line("Driver", "configured. Wrapper and archive are in place.")
	} else {
		line("Driver", "not configured")
	}
	switch {
	case !configured:
		line("Real run", "not verified. Configure the driver first.")
	case interactiveEvidence(p.QAArchive):
		line("Real run", "not verified by this command. Interactive screenshots found in the archive (outcome not checked). Blocked and failed attempts keep screenshots too.")
		todo = append(todo, "Confirm a real run: open the item's evidence in Factory -> Work or read mw state, and check that its interactive QA verdict is pass with the current wrapper.")
	default:
		line("Real run", "not verified. No interactive screenshots in the archive. Configuration alone does not prove the wrapper, preview and model work.")
		todo = append(todo, "Verify a real run: add a small item whose title contains [UX], let it reach validation and confirm a pass verdict in Factory -> Work.")
	}
	fmt.Fprint(w, `
How it works
- Preview: the shipped start-preview launcher, installed beside the wrapper by this command (and beside every launcher the wrapper names with --launcher), always seeds a small committed fixture repository on main (AGENTS.md and project documents), so every dashboard page that reads the project repository, including /product/guide, loads. A selected scenario fixture adds to that base; it never replaces it, and an empty-repository preview is refused. An existing installation picks an upgraded preview up by rerunning mw qa-setup: the shipped launcher and fixture are refreshed, your preview-serve is never overwritten, and a launcher you wrote yourself is migrated: the shipped launcher becomes active at start-preview, your previous script is preserved as start-preview.operator and its serve step is carried into preview-serve; if the serve step cannot be identified, setup aborts loudly and leaves your launcher untouched. When the preview cannot load the page under test, the run stops as an environment fault and is retried without charging the item — at most twice, then the item holds for a person — never as a QA block from the first fault.
- Triggers: pre-merge validation runs InteractiveQA when the diff touches an InteractivePaths prefix (added, changed, moved or deleted) or the work title contains [UX].
- Limits: each browser QA run stops after InteractiveSteps screenshots (1 to 60, default 8) or InteractiveMinutes (1 to 30, default 10). Each step sends one screenshot to the model, so these bound spend. Keep Seconds above the run limit. A run that reaches a limit is blocked: raise InteractiveSteps in the project file and run mw qa-retry; the limits never change a check, so this works while work is unfinished. Factory -> Settings shows the effective limits.
- Archive: every attempt, including blocked and failed ones, keeps its screenshots and optional run.webm in QAArchive as interactive-* files. Back it up with the database.
- Sharing is disabled by default. Set MW_SHARE_QA=1 on the mw serve process, for example in dashboard.env, only if every viewer may see QA verdicts, screenshots and video. This command never sets it.
- Policy: InteractiveQA, InteractivePaths and QAArchive are project policy. Change them only after existing work finishes: run mw pause and wait until mw state shows nothing assigned. The Coordinator rejects policy changes while work is unfinished. The InteractiveSteps and InteractiveMinutes limits stay out of the policy key, so a held run can be retried under a raised limit.

Example project settings (copy and adapt the paths):
`)
	fmt.Fprintln(w, qaExample)
	fmt.Fprintln(w, "\nNext steps")
	for _, t := range todo {
		fmt.Fprintln(w, "- "+t)
	}
	fmt.Fprintln(w, "See docs/qa.md for the wrapper contract and recovery.")
	return nil
}

// interactiveEvidence reports whether any interactive attempt archived a screenshot.
// It does not read verdicts: blocked and failed attempts keep screenshots too.
// It only lists directories and never follows symbolic links.
func interactiveEvidence(archive string) bool {
	dirs, err := os.ReadDir(archive)
	if err != nil {
		return false
	}
	for _, d := range dirs {
		if !d.IsDir() || !strings.HasPrefix(d.Name(), "work-") {
			continue
		}
		files, err := os.ReadDir(filepath.Join(archive, d.Name()))
		if err != nil {
			continue
		}
		for _, f := range files {
			if f.Type().IsRegular() && strings.HasPrefix(f.Name(), "interactive-") && strings.HasSuffix(f.Name(), ".png") {
				return true
			}
		}
	}
	return false
}
