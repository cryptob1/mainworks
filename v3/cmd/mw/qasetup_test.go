package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"mainworks.local/v3/internal/gitops"
)

func TestQASetup(t *testing.T) {
	dir := t.TempDir()
	report := func(project, share string) string {
		t.Helper()
		var out bytes.Buffer
		if err := qaSetup(&out, project, share); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	has := func(out string, want ...string) {
		t.Helper()
		for _, s := range want {
			if !strings.Contains(out, s) {
				t.Fatalf("missing %q in\n%s", s, out)
			}
		}
	}
	lacks := func(out string, bad ...string) {
		t.Helper()
		for _, s := range bad {
			if strings.Contains(out, s) {
				t.Fatalf("unexpected %q in\n%s", s, out)
			}
		}
	}
	var example map[string]any
	if err := json.Unmarshal([]byte(qaExample), &example); err != nil || example["InteractiveQA"] == nil || example["InteractivePaths"] == nil || example["QAArchive"] == nil || example["InteractiveSteps"] == nil {
		t.Fatal("example is not a copyable configuration", err)
	}
	t.Setenv("MW_DATABASE_URL", "postgres://user:secret-pass@db/x")
	out := report("", "")
	has(out, "Project: not configured", "[UX]", "MW_SHARE_QA=1", `"InteractivePaths"`, "existing work finishes", "Sharing is disabled by default", "Sharing: MW_SHARE_QA is not 1 in this shell", "dashboard.env", "Driver: not configured", "Real run: not verified", "Set MW_PROJECT")
	lacks(out, "secret-pass", "Sharing: off")
	has(out, "InteractiveSteps and InteractiveMinutes limits stay out of the policy key", "Factory -> Settings shows the effective limits")

	path := filepath.Join(dir, "project.json")
	write := func(extra map[string]any) []byte {
		t.Helper()
		cfg := map[string]any{"Repo": filepath.Join(dir, "repo.git"), "Seconds": 60}
		for _, k := range []string{"Builder", "TestRunner", "Review", "Validate", "Deploy", "Live"} {
			cfg[k] = "true"
		}
		for k, v := range extra {
			cfg[k] = v
		}
		b, err := json.Marshal(cfg)
		if err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(path, b, 0600); err != nil {
			t.Fatal(err)
		}
		return b
	}
	write(map[string]any{"InteractiveQA": "relative/wrapper", "QAArchive": "/tmp/archive"})
	has(report(path, ""), "configuration rejected", "InteractiveQA must be")

	write(nil)
	has(report(path, ""), "Interactive QA: not configured", "Driver: not configured", "Add QAArchive", "add InteractiveQA")

	wrapper := filepath.Join(dir, "wrapper")
	if err := os.WriteFile(wrapper, []byte("#!/bin/sh\ntouch \"$0.ran\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	archive := filepath.Join(dir, "archive")
	saved := write(map[string]any{"InteractiveQA": wrapper, "QAArchive": archive, "InteractivePaths": []string{"web/"}})
	has(report(path, ""), "install -d -m 0700 "+archive, "Driver: not configured", "changes under web/ or a [UX] title")
	if _, err := os.Stat(archive); !os.IsNotExist(err) {
		t.Fatal("qa-setup created the archive")
	}
	if err := os.Mkdir(archive, 0700); err != nil {
		t.Fatal(err)
	}
	has(report(path, ""), "Driver: configured", "Real run: not verified. No interactive screenshots", "Verify a real run", "Limits: 8 steps and 10 minutes", "InteractiveSteps (1 to 60)")

	// Screenshots are archived for blocked and failed attempts too, so they never prove a pass.
	run := filepath.Join(archive, "work-7-abc")
	if err := os.Mkdir(run, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(run, "interactive-1.png"), []byte("png"), 0600); err != nil {
		t.Fatal(err)
	}
	out = report(path, "1")
	has(out, "Driver: configured", "Real run: not verified by this command", "outcome not checked", "Confirm a real run", "Sharing: MW_SHARE_QA=1 in this shell", "cannot read")
	lacks(out, "Real run: verified", "- None.")

	if b, err := os.ReadFile(path); err != nil || !bytes.Equal(b, saved) {
		t.Fatal("project file changed", err)
	}
	if _, err := os.Stat(wrapper + ".ran"); !os.IsNotExist(err) {
		t.Fatal("qa-setup started the wrapper")
	}
	if entries, _ := os.ReadDir(archive); len(entries) != 1 {
		t.Fatal("qa-setup wrote to the archive", entries)
	}

	// Evidence without a configured driver is never reported as a run.
	write(map[string]any{"QAArchive": archive})
	out = report(path, "")
	has(out, "Interactive QA: not configured", "Driver: not configured", "Real run: not verified. Configure the driver first")
	lacks(out, "outcome not checked", "Real run: verified")
}

// TestQASetupPreview checks the preview that mw qa-setup installs beside the configured
// wrapper: the launcher and the committed fixture repository are refreshed on every run, an
// existing operator preview-serve is never overwritten, and the launcher always seeds a bare
// fixture repository whose main branch holds AGENTS.md and project documents — with and
// without a selected scenario fixture — so pages that read the project repository always load.
func TestQASetupPreview(t *testing.T) {
	dir := t.TempDir()
	wrapper := filepath.Join(dir, "wrapper")
	if err := os.WriteFile(wrapper, []byte("#!/bin/sh\nexit 0\n"), 0700); err != nil {
		t.Fatal(err)
	}
	archive := filepath.Join(dir, "archive")
	if err := os.Mkdir(archive, 0700); err != nil {
		t.Fatal(err)
	}
	project := filepath.Join(dir, "project.json")
	cfg := map[string]any{"Repo": filepath.Join(dir, "repo.git"), "Seconds": 60,
		"Builder": "true", "TestRunner": "true", "Review": "true", "Validate": "true", "Deploy": "true", "Live": "true",
		"InteractiveQA": wrapper, "QAArchive": archive, "InteractivePaths": []string{"web/"}}
	b, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(project, b, 0600); err != nil {
		t.Fatal(err)
	}
	run := func(project string) string {
		t.Helper()
		var out bytes.Buffer
		if err := qaSetup(&out, project, ""); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	qa := filepath.Dir(wrapper)
	out := run(project)
	if !strings.Contains(out, "Preview: "+filepath.Join(qa, "start-preview")) ||
		!strings.Contains(out, "AGENTS.md, docs/architecture.md, docs/product-guide.md") ||
		!strings.Contains(out, "preview-serve template") || !strings.Contains(out, "Rerun mw qa-setup after an upgrade") {
		t.Fatalf("report\n%s", out)
	}
	for _, name := range []string{"start-preview", "preview-serve", "preview-fixture/AGENTS.md",
		"preview-fixture/docs/product-guide.md", "preview-fixture/docs/architecture.md"} {
		if info, err := os.Stat(filepath.Join(qa, filepath.FromSlash(name))); err != nil || !info.Mode().IsRegular() {
			t.Fatalf("%s: %v", name, err)
		}
	}
	// An operator's preview-serve survives the refresh; the launcher and fixture do not.
	serve := filepath.Join(qa, "preview-serve")
	if err := os.WriteFile(serve, []byte("#!/bin/sh\noperator serve step\n"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(qa, "preview-fixture", "AGENTS.md"), []byte("stale"), 0600); err != nil {
		t.Fatal(err)
	}
	out = run(project)
	if !strings.Contains(out, "existing preview-serve") {
		t.Fatalf("report\n%s", out)
	}
	if body, err := os.ReadFile(serve); err != nil || string(body) != "#!/bin/sh\noperator serve step\n" {
		t.Fatalf("preview-serve was overwritten: %q %v", body, err)
	}
	if body, err := os.ReadFile(filepath.Join(qa, "preview-fixture", "AGENTS.md")); err != nil || body[0] != '#' {
		t.Fatal("the committed fixture repository was not refreshed")
	}
	if !strings.Contains(out, "Preview: "+filepath.Join(qa, "start-preview")) {
		t.Fatal("the refreshed report lost the preview line")
	}

	// A launcher an operator wrote at start-preview before this release is migrated: the shipped
	// launcher becomes the active start-preview — so rerunning mw qa-setup is the whole pickup
	// path — and the operator's script is preserved untouched at start-preview.operator, with
	// only its serve invocation carried into preview-serve, so no hand edit is needed.
	if err := os.Remove(filepath.Join(qa, "preview-serve")); err != nil {
		t.Fatal(err)
	}
	const operatorServe = `exec sh -c 'echo "http://127.0.0.1:18080"; test -n "$1"' -- "$repo"`
	operator := filepath.Join(qa, "start-preview")
	if err := os.WriteFile(operator, []byte("#!/bin/sh\n# old operator launcher\nset -eu\nrepo=$HOME/preview/repo.git\n"+operatorServe+"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	out = run(project)
	if !strings.Contains(out, "was not the shipped launcher, so it was migrated") ||
		!strings.Contains(out, "start-preview.operator") ||
		!strings.Contains(out, "preview-serve generated from your serve step") {
		t.Fatalf("report\n%s", out)
	}
	if body, err := os.ReadFile(filepath.Join(qa, "start-preview.operator")); err != nil || !strings.Contains(string(body), operatorServe) {
		t.Fatalf("the operator launcher was not preserved: %q %v", body, err)
	}
	if shipped, err := os.ReadFile(operator); err != nil || string(shipped) != previewLauncher {
		t.Fatalf("the shipped launcher did not become active: %v", err)
	}
	// The generated preview-serve carries the operator's serve invocation, with its repository
	// reference rewritten to the seeded MW_PREVIEW_REPO, so the migrated preview still serves
	// against the seeded repository. Run it the way the shipped launcher does and require the
	// loopback origin on stdout.
	serveBody, err := os.ReadFile(filepath.Join(qa, "preview-serve"))
	carriedServe := `exec sh -c 'echo "http://127.0.0.1:18080"; test -n "$1"' -- "$MW_PREVIEW_REPO"`
	if err != nil || !strings.Contains(string(serveBody), carriedServe) || strings.Contains(string(serveBody), "repo=$HOME") || strings.Contains(string(serveBody), "rm -rf") {
		t.Fatalf("the serve invocation was not carried constrained into preview-serve: %q %v", serveBody, err)
	}
	serveCmd := exec.Command(filepath.Join(qa, "preview-serve"))
	serveCmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + filepath.Join(dir, "private"),
		"MW_PREVIEW_REPO=" + filepath.Join(dir, "private", "preview", "repo.git"),
		"MW_PREVIEW_TREE=" + filepath.Join(dir, "private", "preview", "tree")}
	if serveOut, err := serveCmd.Output(); err != nil || !strings.Contains(string(serveOut), "http://127.0.0.1:18080") {
		t.Fatalf("the generated preview-serve did not reach serve with an origin: %q %v", serveOut, err)
	}

	// An upgrade that changes the shipped launcher must never migrate or overwrite the
	// operator's preserved script: a launcher this product shipped before is classified as
	// shippable, refreshed in place, and start-preview.operator keeps the original copy.
	if err := os.WriteFile(operator, []byte(previewLauncherPrev), 0700); err != nil {
		t.Fatal(err)
	}
	out = run(project)
	if !strings.Contains(out, "installed with the committed fixture repository") ||
		strings.Contains(out, "was not the shipped launcher") {
		t.Fatalf("a previously shipped launcher was migrated as operator work:\n%s", out)
	}
	if body, err := os.ReadFile(filepath.Join(qa, "start-preview.operator")); err != nil || !strings.Contains(string(body), operatorServe) {
		t.Fatalf("the upgrade lost the originally preserved launcher: %q %v", body, err)
	}
	if shipped, err := os.ReadFile(operator); err != nil || string(shipped) != previewLauncher {
		t.Fatalf("the previously shipped launcher was not refreshed in place: %v", err)
	}

	// After a migration, an operator hand-edits the active shipped launcher and reruns
	// mw qa-setup: the edited body is not the shipped launcher, but it must never replace
	// the originally preserved script at start-preview.operator — it is preserved beside
	// it as start-preview.operator.2 and the shipped launcher becomes active again.
	handEdit := "#!/bin/sh\n# shipped launcher, hand-edited by the operator\nset -eu\n" + operatorServe + "\n"
	if err := os.WriteFile(operator, []byte(handEdit), 0700); err != nil {
		t.Fatal(err)
	}
	out = run(project)
	if !strings.Contains(out, "was not the shipped launcher, so it was migrated") ||
		!strings.Contains(out, "start-preview.operator.2") {
		t.Fatalf("the hand-edited launcher was not preserved beside the original:\n%s", out)
	}
	if body, err := os.ReadFile(filepath.Join(qa, "start-preview.operator")); err != nil || !strings.Contains(string(body), operatorServe) {
		t.Fatalf("the hand edit replaced the originally preserved launcher: %q %v", body, err)
	}
	if body, err := os.ReadFile(filepath.Join(qa, "start-preview.operator.2")); err != nil || string(body) != handEdit {
		t.Fatalf("the hand-edited launcher was not preserved: %q %v", body, err)
	}
	if shipped, err := os.ReadFile(operator); err != nil || string(shipped) != previewLauncher {
		t.Fatalf("the shipped launcher did not become active again: %v", err)
	}

	// A migration that finds an existing preview-serve carries nothing and says so: the
	// operator's serve step is never overwritten and the report does not claim it was.
	carryDir := filepath.Join(dir, "carried")
	if err := os.MkdirAll(carryDir, 0700); err != nil {
		t.Fatal(err)
	}
	carryLauncher := filepath.Join(carryDir, "start-preview")
	if err := os.WriteFile(carryLauncher, []byte("#!/bin/sh\nset -eu\nrepo=$HOME/preview/repo.git\n"+operatorServe+"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	carryServe := filepath.Join(carryDir, "preview-serve")
	if err := os.WriteFile(carryServe, []byte("#!/bin/sh\noperator serve step\n"), 0700); err != nil {
		t.Fatal(err)
	}
	carryReport, err := installPreview(carryLauncher)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(carryReport, "serving through your existing preview-serve; nothing was carried") ||
		strings.Contains(carryReport, "carried into preview-serve") {
		t.Fatalf("the report claimed a carry that did not happen: %s", carryReport)
	}
	if body, err := os.ReadFile(carryServe); err != nil || string(body) != "#!/bin/sh\noperator serve step\n" {
		t.Fatalf("the existing preview-serve was overwritten: %q %v", body, err)
	}

	// A launcher whose serve step cannot be identified aborts the migration loudly and stays
	// active: a working preview is never silently degraded to a template that serves nothing.
	const execless = "#!/bin/sh\noperator launcher without an exec line\n"
	if err := os.WriteFile(operator, []byte(execless), 0700); err != nil {
		t.Fatal(err)
	}
	out = run(project)
	if !strings.Contains(out, "cannot migrate") || !strings.Contains(out, "no exec line") {
		t.Fatalf("report\n%s", out)
	}
	if body, err := os.ReadFile(operator); err != nil || string(body) != execless {
		t.Fatalf("a failed migration changed the operator launcher: %q %v", body, err)
	}
	if body, err := os.ReadFile(filepath.Join(qa, "start-preview.operator")); err != nil || !strings.Contains(string(body), operatorServe) {
		t.Fatalf("a failed migration disturbed the preserved launcher: %q %v", body, err)
	}

	// A launcher the wrapper names with --launcher outside its own directory is refreshed too:
	// rerunning mw qa-setup updates that installation, so no empty-repository preview survives
	// there either.
	if err := os.WriteFile(operator, []byte(previewLauncher), 0700); err != nil {
		t.Fatal(err)
	}
	elsewhere := filepath.Join(dir, "elsewhere")
	if err := os.MkdirAll(elsewhere, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(wrapper, []byte("#!/bin/sh\nexec /usr/bin/node --disable-sigusr1 /opt/mainworks/qa/qa-interactive-wrapper.cjs --launcher '"+filepath.Join(elsewhere, "start-preview")+"' --model /opt/mainworks/qa/explore\n"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(elsewhere, "start-preview"), []byte("#!/bin/sh\nset -eu\nexec /opt/mainworks/qa/serve-dashboard\n"), 0700); err != nil {
		t.Fatal(err)
	}
	out = run(project)
	if !strings.Contains(out, "was not the shipped launcher, so it was migrated") ||
		strings.Count(out, "start-preview installed with the committed fixture repository")+strings.Count(out, "was not the shipped launcher") < 2 {
		t.Fatalf("the --launcher installation was not refreshed:\n%s", out)
	}
	for _, name := range []string{"start-preview", "preview-serve", "preview-fixture/AGENTS.md", "start-preview.operator"} {
		if _, err := os.Stat(filepath.Join(elsewhere, filepath.FromSlash(name))); err != nil {
			t.Fatalf("--launcher installation is missing %s: %v", name, err)
		}
	}
	if body, err := os.ReadFile(filepath.Join(elsewhere, "preview-serve")); err != nil || !strings.Contains(string(body), "exec /opt/mainworks/qa/serve-dashboard") {
		t.Fatalf("the --launcher serve step was not carried over: %q %v", body, err)
	}
	if shipped, err := os.ReadFile(filepath.Join(elsewhere, "start-preview")); err != nil || string(shipped) != previewLauncher {
		t.Fatalf("the --launcher launcher was not replaced by the shipped one: %v", err)
	}
	// Restore the plain wrapper and the shipped launcher for the launcher seeding checks below.
	if err := os.WriteFile(wrapper, []byte("#!/bin/sh\nexit 0\n"), 0700); err != nil {
		t.Fatal(err)
	}
	// Restoring the shipped launcher makes the next run refresh it again in place.
	if err := os.WriteFile(operator, []byte(previewLauncher), 0700); err != nil {
		t.Fatal(err)
	}
	if out := run(project); !strings.Contains(out, "Preview: "+filepath.Join(qa, "start-preview")) {
		t.Fatalf("report\n%s", out)
	}

	// The installed launcher always seeds the base fixture repository. Run a copy with a stub
	// serve step, the way the trusted wrapper starts it: a private HOME and the checkout only.
	copy := filepath.Join(dir, "previewtest")
	if err := os.Mkdir(copy, 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"start-preview", "preview-fixture"} {
		if err := copyPath(filepath.Join(copy, name), filepath.Join(qa, name)); err != nil {
			t.Fatal(err)
		}
	}
	mode := func(p string) {
		t.Helper()
		if info, err := os.Stat(p); err != nil || info.Mode().Perm()&0o111 == 0 {
			t.Fatalf("%s is not executable", p)
		}
	}
	mode(filepath.Join(copy, "start-preview"))
	if err := os.WriteFile(filepath.Join(copy, "preview-serve"),
		[]byte("#!/bin/sh\n[ -n \"$MW_PREVIEW_REPO\" ] || exit 1\ntouch \"$0.ran\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	launch := func(env ...string) error {
		t.Helper()
		cmd := exec.Command(filepath.Join(copy, "start-preview"))
		cmd.Env = append([]string{"PATH=" + os.Getenv("PATH"), "HOME=" + filepath.Join(dir, "private")}, env...)
		cmd.Env = append(cmd.Env, "MW_SCENARIO_TREE="+filepath.Join(dir, "tree"))
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Logf("launcher: %v: %s", err, out)
			return err
		}
		return nil
	}
	if err := launch(); err != nil {
		t.Fatalf("the launcher refused a run without a selected fixture: %v", err)
	}
	if _, err := os.Stat(filepath.Join(copy, "preview-serve.ran")); err != nil {
		t.Fatal("the serve step did not run")
	}
	ctx := t.Context()
	repo := filepath.Join(dir, "private", "preview", "repo.git")
	rev, blob, text, err := gitops.ReadGuide(ctx, repo)
	if err != nil || !strings.Contains(text, "Fixture project guide") {
		t.Fatalf("the seeded repository does not serve the guide: %q %q %v", rev, blob, err)
	}
	entries, err := gitops.GuideEntries(ctx, repo, rev, []string{"docs/product-guide.md"})
	guideMust := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	guideMust(err)
	if len(entries) != 1 || entries[0].Path != "docs/product-guide.md" || entries[0].Size == 0 {
		t.Fatalf("project documents are missing from the seeded repository: %+v", entries)
	}
	// A launcher that cannot provide the selected fixture exits 78 without serving.
	os.Remove(filepath.Join(copy, "preview-serve.ran"))
	if err := launch("MW_QA_FIXTURE_DIR=" + filepath.Join(dir, "absent-fixture")); err == nil {
		t.Fatal("the launcher served a preview without the selected fixture")
	} else if code := exitCode(err); code != 78 {
		t.Fatalf("exit %d, want 78", code)
	}
	if _, err := os.Stat(filepath.Join(copy, "preview-serve.ran")); !os.IsNotExist(err) {
		t.Fatal("the serve step ran for a missing fixture")
	}
	fixture := filepath.Join(dir, "fixture")
	if err := os.MkdirAll(filepath.Join(fixture, "synthetic"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fixture, "synthetic", "fixture.json"), []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := launch("MW_QA_FIXTURE_DIR="+filepath.Join(fixture, "synthetic"), "MW_QA_FIXTURE=synthetic", "MW_QA_SCENARIO=guide"); err != nil {
		t.Fatalf("the launcher refused an installed fixture: %v", err)
	}
	if _, err := os.Stat(filepath.Join(copy, "preview-serve.ran")); err != nil {
		t.Fatal("the serve step did not run for an installed fixture")
	}
	_, _, text2, err := gitops.ReadGuide(ctx, repo)
	guideMust(err)
	if text2 != text || blob == "" {
		t.Fatal("the seeded base repository changed between runs")
	}

	// A selected scenario fixture adds to the base: its files are committed on top of it,
	// while AGENTS.md and the project documents stay exactly as the base seeded them. The
	// fixture carries its own AGENTS.md and a guide document to prove the base wins.
	if err := os.WriteFile(filepath.Join(fixture, "synthetic", "extra.md"), []byte("# Scenario page\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fixture, "synthetic", "AGENTS.md"), []byte("# Fixture replacement\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(fixture, "synthetic", "docs"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fixture, "synthetic", "docs", "product-guide.md"), []byte("# Replacement guide\n"), 0600); err != nil {
		t.Fatal(err)
	}
	os.Remove(filepath.Join(copy, "preview-serve.ran"))
	if err := launch("MW_QA_FIXTURE_DIR="+filepath.Join(fixture, "synthetic"), "MW_QA_FIXTURE=synthetic", "MW_QA_SCENARIO=guide"); err != nil {
		t.Fatalf("the launcher refused a layered fixture: %v", err)
	}
	for _, object := range []string{"AGENTS.md", "docs/product-guide.md", "extra.md", "fixture.json"} {
		if err := exec.Command("git", "-C", repo, "cat-file", "-e", "main:"+object).Run(); err != nil {
			t.Fatalf("%s is missing from the seeded repository after layering: %v", object, err)
		}
	}
	if _, _, text3, err := gitops.ReadGuide(ctx, repo); err != nil || text3 != text {
		t.Fatalf("layering replaced the base guide: %q %v", text3, err)
	}
	// The fixture's own AGENTS.md and docs/product-guide.md never replace the base content.
	for _, object := range []string{"AGENTS.md", "docs/product-guide.md"} {
		want, err := os.ReadFile(filepath.Join(qa, "preview-fixture", filepath.FromSlash(object)))
		if err != nil {
			t.Fatal(err)
		}
		got, err := exec.Command("git", "-C", repo, "show", "main:"+object).Output()
		if err != nil || string(got) != string(want) {
			t.Fatalf("the scenario fixture replaced the base %s: %q %v", object, got, err)
		}
	}

	// An empty-repository preview is not possible: a launcher whose fixture lost the base
	// documents refuses to serve instead of starting a preview that cannot load pages.
	broken := filepath.Join(dir, "brokencopy")
	if err := os.Mkdir(broken, 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"start-preview", "preview-fixture"} {
		if err := copyPath(filepath.Join(broken, name), filepath.Join(qa, name)); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(broken, "preview-serve"),
		[]byte("#!/bin/sh\ntouch \"$0.ran\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	os.Remove(filepath.Join(broken, "preview-fixture", "AGENTS.md"))
	cmd := exec.Command(filepath.Join(broken, "start-preview"))
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + filepath.Join(dir, "private2"),
		"MW_SCENARIO_TREE=" + filepath.Join(dir, "tree")}
	if out, err := cmd.CombinedOutput(); err == nil {
		t.Fatal("the launcher served a preview without the base fixture documents")
	} else if !strings.Contains(string(out), "AGENTS.md") {
		t.Fatalf("the launcher did not name the missing base document: %s", out)
	}
	if _, err := os.Stat(filepath.Join(broken, "preview-serve.ran")); !os.IsNotExist(err) {
		t.Fatal("the serve step ran for a broken fixture repository")
	}

	// A legacy launcher body that wipes and reinitialises its repository path cannot bring
	// back the empty-repository preview through a migration: only the serve invocation is
	// carried, constrained to the seeded MW_PREVIEW_REPO, whose committed content survives
	// and which the carried serve step really uses.
	wipeDir := filepath.Join(dir, "wipe")
	if err := os.MkdirAll(wipeDir, 0700); err != nil {
		t.Fatal(err)
	}
	const wipeBody = `#!/bin/sh
set -eu
repo=$HOME/preview/repo.git
rm -rf "$repo"
git init --bare -b main -q "$repo"
exec echo "http://127.0.0.1:18082 seeded from $repo"
`
	wipeLauncher := filepath.Join(wipeDir, "start-preview")
	if err := os.WriteFile(wipeLauncher, []byte(wipeBody), 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := installPreview(wipeLauncher); err != nil {
		t.Fatal(err)
	}
	wipeServeBody, rErr := os.ReadFile(filepath.Join(wipeDir, "preview-serve"))
	if rErr != nil || strings.Contains(string(wipeServeBody), "rm -rf") || strings.Contains(string(wipeServeBody), "git init") || strings.Contains(string(wipeServeBody), "repo=$HOME") {
		t.Fatalf("repository-wiping commands were carried into preview-serve: %q %v", wipeServeBody, rErr)
	}
	// Run the carried serve step against the seeded repository: it serves using
	// MW_PREVIEW_REPO and the committed AGENTS.md and project documents survive intact.
	before, err := exec.Command("git", "-C", repo, "rev-parse", "main").Output()
	if err != nil {
		t.Fatal(err)
	}
	wipeCmd := exec.Command(filepath.Join(wipeDir, "preview-serve"))
	wipeCmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + filepath.Join(dir, "private3"),
		"MW_PREVIEW_REPO=" + repo, "MW_PREVIEW_TREE=" + filepath.Join(dir, "private3", "tree")}
	wipeOut, err := wipeCmd.CombinedOutput()
	if err != nil || !strings.Contains(string(wipeOut), "http://127.0.0.1:18082") || !strings.Contains(string(wipeOut), repo) {
		t.Fatalf("the carried serve step did not serve the seeded repository: %q %v", wipeOut, err)
	}
	after, err := exec.Command("git", "-C", repo, "rev-parse", "main").Output()
	if err != nil || string(after) != string(before) {
		t.Fatalf("the carried serve step disturbed the seeded repository: %q %q %v", before, after, err)
	}
	for _, object := range []string{"AGENTS.md", "docs/architecture.md", "docs/product-guide.md"} {
		if err := exec.Command("git", "-C", repo, "cat-file", "-e", "main:"+object).Run(); err != nil {
			t.Fatalf("%s did not survive the carried serve step: %v", object, err)
		}
	}

	// A launcher written to the docs' contract — repository setup, then exported
	// variables and disposable-ledger setup, then exec — keeps everything its serve step
	// reads: only the wiping lines are dropped, and the carried lines are run to prove the
	// environment really reaches the serve binary. Its exec line also names a full
	// repository path ending in repo.git, which must be replaced as a whole, never just
	// its suffix.
	contractDir := filepath.Join(dir, "contract")
	if err := os.MkdirAll(contractDir, 0700); err != nil {
		t.Fatal(err)
	}
	const contractBody = `#!/bin/sh
# operator launcher: sandbox setup, disposable ledger, then exec
set -eu
repo=$HOME/preview/repo.git
rm -rf "$repo"
git init --bare -b main -q "$repo"
export MW_SERVE_TOKEN=ledger-disposable
export MW_REPO="$repo"
install -d -m 0700 /nonexistent-unused-ledger-dir 2>/dev/null || true
exec sh -c 'echo "origin http://127.0.0.1:18083 $MW_SERVE_TOKEN ${MW_REPO}"; test "$MW_REPO" = "$1"' -- /srv/qa/preview/repo.git
`
	contractLauncher := filepath.Join(contractDir, "start-preview")
	if err := os.WriteFile(contractLauncher, []byte(contractBody), 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := installPreview(contractLauncher); err != nil {
		t.Fatal(err)
	}
	contractServeBody, cErr := os.ReadFile(filepath.Join(contractDir, "preview-serve"))
	if cErr != nil {
		t.Fatal(cErr)
	}
	// The wiping lines and the repo assignment never migrate; the exports and the
	// non-repository setup line do; the full repo.git path token became the seeded reference.
	for _, banned := range []string{"rm -rf", "git init", "repo=$HOME", "/srv/qa/preview"} {
		if strings.Contains(string(contractServeBody), banned) {
			t.Fatalf("preview-serve carries %q: %q", banned, contractServeBody)
		}
	}
	for _, needed := range []string{"export MW_SERVE_TOKEN=ledger-disposable", `export MW_REPO="$MW_PREVIEW_REPO"`, `-- "$MW_PREVIEW_REPO"`, "nonexistent-unused-ledger-dir"} {
		if !strings.Contains(string(contractServeBody), needed) {
			t.Fatalf("preview-serve lost %q: %q", needed, contractServeBody)
		}
	}
	// Run it: the serve step receives its environment and the seeded repository.
	contractCmd := exec.Command(filepath.Join(contractDir, "preview-serve"))
	contractCmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + filepath.Join(dir, "private4"),
		"MW_PREVIEW_REPO=" + repo, "MW_PREVIEW_TREE=" + filepath.Join(dir, "private4", "tree")}
	contractOut, err := contractCmd.CombinedOutput()
	if err != nil || !strings.Contains(string(contractOut), "ledger-disposable") || !strings.Contains(string(contractOut), repo) {
		t.Fatalf("the carried serve step lost its environment or repository: %q %v", contractOut, err)
	}
	contractAfter, err := exec.Command("git", "-C", repo, "rev-parse", "main").Output()
	if err != nil || string(contractAfter) != string(before) {
		t.Fatalf("the carried serve step disturbed the seeded repository: %q %q %v", before, contractAfter, err)
	}

	// A multi-line exec command — the docs' own wrapper example — migrates as one serve
	// step: its argument lines are joined, never carried as commands of their own that
	// would run under set -e before the exec and silently break a working installation.
	multiDir := filepath.Join(dir, "multiline")
	if err := os.MkdirAll(multiDir, 0700); err != nil {
		t.Fatal(err)
	}
	const multiBody = `#!/bin/sh
set -eu
repo=$HOME/preview/repo.git
rm -rf "$repo"
git init --bare -b main -q "$repo"
exec /opt/mainworks/qa/serve-dashboard \
  --repo "$repo" \
  --port 18084
`
	multiLauncher := filepath.Join(multiDir, "start-preview")
	if err := os.WriteFile(multiLauncher, []byte(multiBody), 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := installPreview(multiLauncher); err != nil {
		t.Fatal(err)
	}
	multiServe, mErr := os.ReadFile(filepath.Join(multiDir, "preview-serve"))
	if mErr != nil {
		t.Fatal(mErr)
	}
	wantExec := `exec /opt/mainworks/qa/serve-dashboard --repo "$MW_PREVIEW_REPO" --port 18084`
	if !strings.Contains(string(multiServe), wantExec) {
		t.Fatalf("the multi-line exec was not carried as one serve step: %q", multiServe)
	}
	for _, banned := range []string{"rm -rf", "git init", "repo=$HOME", "\n--repo", "\n  --repo", "\n  --port"} {
		if strings.Contains(string(multiServe), banned) {
			t.Fatalf("preview-serve carries %q from a broken multi-line exec: %q", banned, multiServe)
		}
	}

	// Unrelated names are not repository variables: REPORT_DIR stays, its references are
	// never rewritten, and an alarm setup line is carried even though its text contains rm.
	nameDir := filepath.Join(dir, "names")
	if err := os.MkdirAll(nameDir, 0700); err != nil {
		t.Fatal(err)
	}
	const nameBody = `#!/bin/sh
set -eu
REPORT_DIR=/var/qa/reports
REPOSITORY_TOKEN=ledger-disposable
alarm "$REPORT_DIR" set || true
exec sh -c 'echo "origin http://127.0.0.1:18085 $REPORT_DIR $REPOSITORY_TOKEN"'
`
	nameLauncher := filepath.Join(nameDir, "start-preview")
	if err := os.WriteFile(nameLauncher, []byte(nameBody), 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := installPreview(nameLauncher); err != nil {
		t.Fatal(err)
	}
	nameServe, nErr := os.ReadFile(filepath.Join(nameDir, "preview-serve"))
	if nErr != nil {
		t.Fatal(nErr)
	}
	for _, needed := range []string{"REPORT_DIR=/var/qa/reports", "REPOSITORY_TOKEN=ledger-disposable",
		`alarm "$REPORT_DIR" set`, `$REPORT_DIR $REPOSITORY_TOKEN`} {
		if !strings.Contains(string(nameServe), needed) {
			t.Fatalf("preview-serve lost unrelated setup %q: %q", needed, nameServe)
		}
	}
	if got := strings.Count(string(nameServe), "$REPORT_DIR"); got != 2 {
		t.Fatalf("unrelated names were dropped or rewritten to the seeded repository (%d refs): %q", got, nameServe)
	}

	// A launcher the wrapper names with --launcher under any file name is refreshed at
	// that very path: the migration looks at the launcher it was given, never only at
	// start-preview beside it, so an old empty-repository launcher cannot survive under
	// a name the pickup path never touched.
	customDir := filepath.Join(dir, "custom")
	if err := os.MkdirAll(customDir, 0700); err != nil {
		t.Fatal(err)
	}
	customLauncher := filepath.Join(customDir, "my-preview")
	if err := os.WriteFile(customLauncher, []byte("#!/bin/sh\nset -eu\nrepo=$HOME/preview/repo.git\n"+operatorServe+"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	customReport, err := installPreview(customLauncher)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(customReport, "was not the shipped launcher, so it was migrated") ||
		!strings.Contains(customReport, "my-preview.operator") {
		t.Fatalf("the custom-named launcher was not migrated in place: %s", customReport)
	}
	if _, err := os.Stat(filepath.Join(customDir, "start-preview")); !os.IsNotExist(err) {
		t.Fatal("the migration invented a start-preview beside the named launcher")
	}
	if shipped, err := os.ReadFile(customLauncher); err != nil || string(shipped) != previewLauncher {
		t.Fatalf("the named launcher was not replaced by the shipped one: %v", err)
	}
	if body, err := os.ReadFile(filepath.Join(customDir, "my-preview.operator")); err != nil || !strings.Contains(string(body), operatorServe) {
		t.Fatalf("the custom-named launcher was not preserved: %q %v", body, err)
	}
}

// exitCode reports the exit status of a command that ran and failed.
func exitCode(err error) int {
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return exit.ExitCode()
	}
	return -1
}

// copyPath copies one file or directory tree.
func copyPath(to, from string) error {
	return filepath.WalkDir(from, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(from, p)
		if err != nil {
			return err
		}
		target := filepath.Join(to, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o700)
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		return os.WriteFile(target, data, info.Mode().Perm())
	})
}
