package main

// TestFreshAndUpgradedInstallations runs a disposable fresh and upgraded
// installation end to end. docs/quality.md lists the reproducible command.

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"mainworks.local/v3/internal/pgtest"
)

// Guide edit fixture. The first submission of every item keeps a private
// draft note that the independent reviewer rejects. The next revision gets
// the reviewer's reason in MW_REASON and removes the note.
const instRejection = "Remove the private draft note before publishing"

// One evidence observation that every protected receipt records.
const instProof = "Guide heading observed"

// Trusted guidance shared with model-backed roles from an approved base.
// AGENTS.md of each project starts with a unique OLD marker. The Product
// guide edit replaces it with a unique NEW marker through the operator.
const instProduct = "# Product rules\n\nTrusted agent rules stay short and reviewed.\n"

// The title the operator guide service gives every guide proposal.
const instGuideTitle = "Update the project guide (AGENTS.md)"

func instAgents(name, state string) string {
	return "# Agents\n\n" + state + "-" + name + "-marker\nRead docs/product.md before every revision. Follow docs/DESIGN.md and docs/SECURITY.md and keep them current.\n"
}

// instDesign and instSecurity complete the four core project documents so
// the Coordinator startup check files no extra work item in this fixture.
const instDesign = "# Design standards\n\nKeep boundaries small and cite paths.\n"
const instSecurity = "# Security\n\nNo secrets in Git. Boundaries stay explicit.\n"

// instMark logs the AGENTS.md marker a role received in MW_GUIDANCE_DIR
// together with the approved revision it was read from.
func instMark(role string) string {
	return `m=$(grep -Eo '(OLD|NEW)-[a-z]+-marker' "$MW_GUIDANCE_DIR/AGENTS.md" | head -n 1)
test -n "$m"
printf '%s %s %s\n' ` + role + ` "$MW_GUIDANCE_REVISION" "$m" >> @LOG@/markers`
}

// A one-pixel PNG the fixture browser QA wrapper records as its screenshot.
var instPixel = func() []byte {
	data, err := base64.StdEncoding.DecodeString("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg==")
	if err != nil {
		panic(err)
	}
	return data
}()

const instPlanner = `#!/bin/sh
set -eu
if test "${MW_PLANNER_MODE-}" = feature-discovery; then
  printf '%s\n' "$MW_REVISION" >> @LOG@/discover
  cat > @LOG@/discover-request
  cat <<'OUT'
{"proposals":[{"feature":"Guide","flow":"@FLOW@","tests":["GUIDE.md"],"rationale":"GUIDE.md is the only file this journey reads, on every revision."}]}
OUT
  exit 0
fi
goal=$(cat)
echo planner >> @LOG@/roles
printf '%s' "$goal" > @LOG@/planner-goal
printf '%s' "$MW_REVISION" > @LOG@/planner-revision
test "$(head -n 1 "$MW_GUIDANCE_DIR/AGENTS.md")" = "# Agents"
grep -Fq 'Trusted agent rules' "$MW_GUIDANCE_DIR/docs/product.md"
@MARK@
printf '%s guidance\n' "$MW_GUIDANCE_REVISION" >> @LOG@/guidance
test -f GUIDE.md
python3 -c 'import json, sys; print(json.dumps([{"title": sys.argv[1], "criteria": "GUIDE.md shows the title as its only text.", "priority": 1, "feature": 0, "proofs": ["guide-read"]}]))' "$goal"
`

const instBuilder = `#!/bin/sh
set -eu
test -z "${MW_DATABASE_URL-}"
echo builder >> @LOG@/roles
printf '%s %s %s\n' "$MW_ACCOUNT" "${MW_MAX_CENTS-0}" "$MW_GUIDANCE_REVISION" >> @LOG@/accounts
test "$(head -n 1 "$MW_GUIDANCE_DIR/AGENTS.md")" = "# Agents"
grep -Fq 'Trusted agent rules' "$MW_GUIDANCE_DIR/docs/product.md"
@MARK@
if test "$MW_TITLE" = "` + instGuideTitle + `"; then
  d=$(printf '%s' "$MW_CRITERIA" | grep -Eo 'sha256 [0-9a-f]{64}' | head -n 1 | cut -d ' ' -f 2)
  b=$(printf '%s' "$MW_CRITERIA" | grep -Eo 'AGENTS\.md is blob [0-9a-f]{40}' | head -n 1 | cut -d ' ' -f 4)
  test -n "$d"
  test -n "$b"
  @MW@ guide-apply @DRAFTS@/"$d".md . "$b"
  git add AGENTS.md
  git -c user.name=Builder -c user.email=builder@localhost -c commit.gpgsign=false commit -qm "$MW_TITLE"
  exit 0
fi
previous=no
if test -d "$HOME/previous"; then previous=yes; fi
python3 -c 'import json, os, sys; print(json.dumps({"title": os.environ.get("MW_TITLE", ""), "criteria": os.environ.get("MW_CRITERIA", ""), "reason": os.environ.get("MW_REASON", ""), "previous": sys.argv[1]}))' "$previous" >> @LOG@/builder-prompts
{
  printf '# Guide\n\n%s\n' "$MW_TITLE"
  if test "$previous" = no; then printf '\n%s\n' @DRAFT@; fi
} > GUIDE.md
git add GUIDE.md
git -c user.name=Builder -c user.email=builder@localhost -c commit.gpgsign=false commit -qm "$MW_TITLE"
`

const instTestRunner = `#!/bin/sh
set -eu
head -n 1 GUIDE.md | grep -qx '# Guide'
printf '%s' "$MW_REQUIRED_FLOWS" | grep -q 'guide-journey'
printf '%s' "$MW_REQUIRED_SUITES" | grep -q 'unit:guide'
echo testrunner >> @LOG@/roles
printf '{"revision":"%s","suites":[{"id":"unit:guide","status":"passed","cases":3}]}\n' "$MW_REVISION" > "$MW_SUITE_RESULTS"
`

const instReview = `#!/bin/sh
set -eu
changed=$(git diff --name-only "$MW_BASE" HEAD)
printf '%s %s\n' "$MW_BASE" "$MW_REVISION" >> @LOG@/reviewer-prompts
printf '%s %s %s\n' "$MW_ACCOUNT" "${MW_MAX_CENTS-0}" "$MW_GUIDANCE_REVISION" >> @LOG@/accounts
test "$MW_GUIDANCE_REVISION" = "$MW_BASE"
test "$(head -n 1 "$MW_GUIDANCE_DIR/AGENTS.md")" = "# Agents"
@MARK@
if test "$changed" = AGENTS.md; then
  sum=$(sha256sum AGENTS.md | cut -d ' ' -f 1)
  cmp -s AGENTS.md @DRAFTS@/"$sum".md
  echo "reviewer approved guide" >> @LOG@/roles
  exit 0
fi
test "$changed" = GUIDE.md
if grep -Fq @DRAFT@ GUIDE.md; then
  echo "reviewer rejected" >> @LOG@/roles
  echo "` + instRejection + `" >&2
  exit 1
fi
echo "reviewer approved" >> @LOG@/roles
`

// The Validator checks the candidate. The protected ScenarioProducer owns
// every proof receipt, so the Validator receives the proof names only and
// never MW_EVIDENCE or MW_ENVIRONMENT.
const instValidate = `#!/bin/sh
set -eu
test -z "${MW_DATABASE_URL-}"
head -n 1 GUIDE.md | grep -qx '# Guide'
if grep -Fq @DRAFT@ GUIDE.md; then exit 1; fi
test -z "${MW_ENVIRONMENT-}${MW_EVIDENCE-}"
echo validator >> @LOG@/roles
`

// The operator's protected ScenarioProducer writes the receipt for every
// item that owes a proof, for the candidate during validation and for the
// deployed release during the live check. Mainworks always passes it
// MW_ENVIRONMENT, MW_REVISION, MW_PROOFS and MW_EVIDENCE.
const instProducer = `#!/bin/sh
set -eu
test -z "${MW_DATABASE_URL-}"
case "$MW_PROOFS" in *guide-read*) ;; *) exit 2 ;; esac
case "$MW_ENVIRONMENT" in
candidate)
  guide="$MW_SCENARIO_TREE/GUIDE.md" ;;
live)
  guide=@RELEASES@/current/GUIDE.md
  cat @RELEASES@/current/.revision > "$MW_OBSERVED_REVISION" ;;
*)
  exit 2 ;;
esac
head -n 1 "$guide" | grep -qx '# Guide'
if grep -Fq @DRAFT@ "$guide"; then exit 1; fi
printf '%s %s %s\n' "$MW_ENVIRONMENT" "$MW_REVISION" "$MW_PROOFS" >> @LOG@/proofs
printf '{"revision":"%s","environment":"%s","passed":{"guide-read":"` + instProof + ` on %s"}}\n' "$MW_REVISION" "$MW_ENVIRONMENT" "$MW_ENVIRONMENT" > "$MW_EVIDENCE"
`

const instDeploy = `#!/bin/sh
set -eu
d=@RELEASES@
mkdir -p "$d"
if ! test -d "$d/$MW_REVISION"; then
  stage=$(mktemp -d "$d/stage.XXXXXX")
  cp GUIDE.md "$stage/GUIDE.md"
  git rev-parse HEAD > "$stage/.revision"
  mv "$stage" "$d/$MW_REVISION"
fi
ln -sfn "$MW_REVISION" "$d/current.next"
mv -Tf "$d/current.next" "$d/current"
cat "$d/current/.revision" > "$MW_OBSERVED_REVISION"
echo deployer >> @LOG@/roles
`

// The live check observes the deployed release. Its receipt comes from the
// ScenarioProducer, so it receives no MW_EVIDENCE or MW_ENVIRONMENT either.
const instLive = `#!/bin/sh
set -eu
cd @RELEASES@/current
head -n 1 GUIDE.md | grep -qx '# Guide'
if grep -Fq @DRAFT@ GUIDE.md; then exit 1; fi
test -z "${MW_ENVIRONMENT-}${MW_EVIDENCE-}"
cat .revision > "$MW_OBSERVED_REVISION"
echo live >> @LOG@/roles
`

// The interactive browser QA wrapper runs on the isolated candidate during
// validation. It records its prompt, records one screenshot and answers with
// a structured pass for the exact revision it previewed.
const instInteractive = `#!/bin/sh
set -eu
test "$MW_ENVIRONMENT" = candidate
test -d "$MW_SCENARIO_TREE"
grep -Fq '# Guide' "$MW_SCENARIO_TREE/GUIDE.md"
test "$MW_GUIDANCE_REVISION" = "$MW_BASE"
test "$(head -n 1 "$MW_GUIDANCE_DIR/AGENTS.md")" = "# Agents"
@MARK@
printf '%s\036%s\036%s\036%s\036%s\n' "title=$MW_TITLE" "base=$MW_BASE" "revision=$MW_REVISION" "ux=$MW_UX_PATHS" "id=$MW_ID" >> @LOG@/qa-prompts
cp "$(dirname "$0")/pixel.png" "$MW_QA_DIR/1.png"
printf '%s' "$MW_REVISION" > "$MW_OBSERVED_REVISION"
printf '{"Revision":"%s","Verdict":"pass","Reason":"Guide renders on desktop and mobile."}\n' "$MW_REVISION" > "$MW_QA_RESULT"
`

type instFixture struct {
	repo, project, log, releases, registry, qaArchive, planner, draft, drafts, name string
}

// newInstFixture creates a disposable project: a bare Git main with guidance
// files, the six role adapters, a protected ScenarioProducer, an interactive QA
// wrapper, a Lead planner, an account registry with distinct Builder and Code
// Reviewer pools and an operator-owned project file in the standard format.
func newInstFixture(t *testing.T, root, name, bin string) instFixture {
	t.Helper()
	f := instFixture{repo: filepath.Join(root, "repo.git"), project: filepath.Join(root, "project.json"),
		log: filepath.Join(root, "log"), releases: filepath.Join(root, "releases"),
		registry: filepath.Join(root, "registry", "registry.json"), qaArchive: filepath.Join(root, "qa-archive"),
		draft: "draft-note-" + name + "-7qz", drafts: filepath.Join(root, "drafts"), name: name}
	adapters, seed := filepath.Join(root, "adapters"), filepath.Join(root, "seed")
	for _, d := range []string{f.log, adapters, seed, filepath.Dir(f.registry), f.qaArchive, f.drafts} {
		if err := os.MkdirAll(d, 0700); err != nil {
			t.Fatal(err)
		}
	}
	lmGit(t, seed, "init", "-q", "-b", "main")
	lmWrite(t, filepath.Join(seed, "GUIDE.md"), "# Guide\n\nNothing published yet\n", 0600)
	lmWrite(t, filepath.Join(seed, "AGENTS.md"), instAgents(name, "OLD"), 0600)
	lmWrite(t, filepath.Join(seed, "CLAUDE.md"), "Read AGENTS.md first.\n", 0600)
	lmWrite(t, filepath.Join(seed, "docs", "product.md"), instProduct, 0600)
	lmWrite(t, filepath.Join(seed, "docs", "DESIGN.md"), instDesign, 0600)
	lmWrite(t, filepath.Join(seed, "docs", "SECURITY.md"), instSecurity, 0600)
	lmGit(t, seed, "add", ".")
	lmGit(t, seed, "-c", "user.name=Seed", "-c", "user.email=seed@localhost", "-c", "commit.gpgsign=false", "commit", "-qm", "Seed guide")
	lmGit(t, root, "clone", "-q", "--bare", seed, f.repo)
	expand := strings.NewReplacer("@LOG@", lmQuote(f.log), "@RELEASES@", lmQuote(f.releases), "@DRAFT@", lmQuote(f.draft), "@DRAFTS@", lmQuote(f.drafts), "@MW@", lmQuote(bin))
	f.planner = filepath.Join(adapters, "planner")
	flow := "Read the " + name + " guide"
	mark := func(body, role string) string { return strings.ReplaceAll(body, "@MARK@", instMark(role)) }
	scripts := map[string]string{"planner": mark(strings.ReplaceAll(instPlanner, "@FLOW@", flow), "planner"), "builder": mark(instBuilder, "builder"), "test-runner": instTestRunner,
		"review": mark(instReview, "reviewer"), "validate": instValidate, "producer": instProducer, "deploy": instDeploy, "live": instLive, "interactive": mark(instInteractive, "interactive")}
	for file, body := range scripts {
		lmWrite(t, filepath.Join(adapters, file), expand.Replace(body), 0700)
	}
	lmWrite(t, filepath.Join(adapters, "pixel.png"), string(instPixel), 0600)
	// One operator registry per installation. Distinct pools keep the Builder
	// and the independent Code Reviewer on separate accounts, and every launch
	// carries a per-launch spending ceiling.
	host, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	valid := time.Now().Add(time.Hour).Format(time.RFC3339)
	accounts := map[string]any{}
	for _, a := range []struct{ name, role string }{
		{"build-" + name, "worker"}, {"review-" + name, "reviewer"},
	} {
		accounts[a.name] = map[string]any{"daily_cents": 100000, "max_cents": 400, "remaining_credits": 999999,
			"host": host, "roles": []string{a.role}, "state": "available", "slots": 2, "valid_until": valid}
	}
	data, err := json.MarshalIndent(accounts, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	lmWrite(t, f.registry, string(data), 0600)
	// The protected ScenarioProducer owns every proof receipt. The project names
	// no RequiredProofs, so only items whose plan names a proof owe one.
	config := map[string]any{"Repo": f.repo, "Seconds": 60, "Planner": f.planner,
		"Guidance":  []string{"docs/product.md"},
		"TestFlows": map[string]any{"guide-journey": map[string]any{"Suites": []string{"unit:guide"}, "Paths": []string{"GUIDE.md", "AGENTS.md"}}},
		"QAArchive": f.qaArchive, "InteractiveQA": filepath.Join(adapters, "interactive"),
		"InteractivePaths": []string{"GUIDE.md"}, "Registry": f.registry,
		"ScenarioProducer": filepath.Join(adapters, "producer"),
		"BuilderAccounts":  []string{"build-" + name}, "ReviewAccounts": []string{"review-" + name}}
	for key, file := range map[string]string{"Builder": "builder", "TestRunner": "test-runner", "Review": "review", "Validate": "validate", "Deploy": "deploy", "Live": "live"} {
		config[key] = lmQuote(filepath.Join(adapters, file))
	}
	data, err = json.MarshalIndent(config, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	lmWrite(t, f.project, string(data), 0600)
	return f
}

func (f instFixture) head(t *testing.T) string {
	t.Helper()
	return lmGit(t, f.repo, "rev-parse", "refs/heads/main")
}

// instDocsCheck asserts the shared serve listener did not run the core
// documents check at its start: only the Coordinator (`mw loop`) files
// ledger work from it, so no private state is written at serve start.
func instDocsCheck(t *testing.T, project string) {
	t.Helper()
	if _, err := os.Stat(project + ".doctor/docsync.json"); err == nil {
		t.Fatal("the serve listener ran the core documents check at start")
	}
}

// instDeliver plans a goal through the configured Lead and delivers it.
func instDeliver(t *testing.T, cli leadCLI, f instFixture, goal string) int64 {
	t.Helper()
	before := len(lmLines(t, filepath.Join(f.log, "roles")))
	id := lmIDs(t, cli.must(t, f.project, f.planner, "goal", goal))[0]
	if roles := lmLines(t, filepath.Join(f.log, "roles"))[before:]; !slices.Equal(roles, []string{"planner"}) {
		t.Fatalf("Lead roles %v", roles)
	}
	if got := lmRead(t, filepath.Join(f.log, "planner-goal")); got != goal {
		t.Fatalf("Lead prompt %q", got)
	}
	if got := lmRead(t, filepath.Join(f.log, "planner-revision")); got != f.head(t) {
		t.Fatalf("Lead read revision %q, want %s", got, f.head(t))
	}
	if guide := lmLines(t, filepath.Join(f.log, "guidance")); len(guide) == 0 || !strings.HasSuffix(guide[len(guide)-1], " guidance") {
		t.Fatalf("Lead read no guidance manifest %v", guide)
	}
	instFinish(t, cli, f, id, goal)
	return id
}

// instFinish takes a planned item through rejection, rework and every gate,
// including the interactive browser QA wrapper, to live. It verifies the role
// prompts, the account and spending records and the protected proof receipts.
func instFinish(t *testing.T, cli leadCLI, f instFixture, id int64, goal string) {
	t.Helper()
	base := f.head(t)
	counts := map[string]int{}
	for _, name := range []string{"roles", "accounts", "qa-prompts", "proofs"} {
		counts[name] = len(lmLines(t, filepath.Join(f.log, name)))
	}
	prompts := len(lmLines(t, filepath.Join(f.log, "builder-prompts")))
	sid := strconv.FormatInt(id, 10)
	if out, errOut, err := cli.run(t, f.project, "", "run", sid); err == nil || !strings.Contains(errOut, "stopped at failed") {
		t.Fatalf("draft was not rejected: %v\n%s\n%s", err, out, errOut)
	}
	if _, w := cli.work(t, f.project, id); w.Stage != "rework" || !strings.Contains(w.Reason, instRejection) {
		t.Fatalf("rejected work %+v", w)
	}
	if f.head(t) != base {
		t.Fatal("a rejected edit moved main")
	}
	cli.must(t, f.project, "", "run", sid)
	_, w := cli.work(t, f.project, id)
	head := f.head(t)
	live := strings.TrimSpace(lmRead(t, filepath.Join(f.releases, "current", ".revision")))
	if w.Stage != "live" || head == base || w.Candidate != head || live != head || lmGit(t, f.repo, "rev-parse", head+"^") != base {
		t.Fatalf("live %s main %s base %s work %+v", live, head, base, w)
	}
	if guide := lmGit(t, f.repo, "show", head+":GUIDE.md"); guide != "# Guide\n\n"+goal {
		t.Fatalf("published guide %q", guide)
	}
	// The release check and the post-acceptance served confirmation each
	// run the declared Live adapter once, so a delivered release logs two
	// live role records.
	want := []string{"builder", "testrunner", "reviewer rejected", "builder", "testrunner", "reviewer approved", "validator", "deployer", "live", "live"}
	if got := lmLines(t, filepath.Join(f.log, "roles"))[counts["roles"]:]; !slices.Equal(got, want) {
		t.Fatalf("roles %v, want %v", got, want)
	}
	type prompt struct{ Title, Criteria, Reason, Previous string }
	lines := lmLines(t, filepath.Join(f.log, "builder-prompts"))[prompts:]
	var first, next prompt
	if len(lines) != 2 || json.Unmarshal([]byte(lines[0]), &first) != nil || json.Unmarshal([]byte(lines[1]), &next) != nil {
		t.Fatalf("Builder prompts %v", lines)
	}
	for _, p := range []prompt{first, next} {
		if p.Title != goal || !strings.HasPrefix(p.Criteria, "Goal: "+goal+"\n") {
			t.Fatalf("Builder prompt %+v", p)
		}
	}
	if first.Previous != "no" || first.Reason != "" || next.Previous != "yes" || !strings.Contains(next.Reason, instRejection) {
		t.Fatalf("next revision prompt %+v after %+v", next, first)
	}
	reviews := lmLines(t, filepath.Join(f.log, "reviewer-prompts"))
	if len(reviews) < 2 {
		t.Fatalf("reviewer prompts %v", reviews)
	}
	for _, line := range reviews[len(reviews)-2:] {
		if fields := strings.Fields(line); len(fields) != 2 || fields[0] != base || fields[1] == base {
			t.Fatalf("reviewer saw %q, base %s", line, base)
		}
	}
	// Accounts and spending. The Builder and the independent Code Reviewer
	// run on their own pool aliases, each launch capped at MW_MAX_CENTS and
	// debited against the daily budget of the operator registry.
	used := lmLines(t, filepath.Join(f.log, "accounts"))[counts["accounts"]:]
	var builds, reviewUses int
	for _, line := range used {
		fields := strings.Fields(line)
		if len(fields) != 3 || fields[1] != "400" || fields[2] != base {
			t.Fatalf("account record %q, base %s", line, base)
		}
		switch fields[0] {
		case "build-" + f.name:
			builds++
		case "review-" + f.name:
			reviewUses++
		default:
			t.Fatalf("unknown account alias %q", line)
		}
	}
	if builds != 2 || reviewUses != 2 {
		t.Fatalf("account usage builds %d reviews %d: %v", builds, reviewUses, used)
	}
	if first := used[0]; !strings.HasPrefix(first, "build-") {
		t.Fatalf("the first launch was not a Builder: %q", first)
	}
	spent, err := filepath.Glob(filepath.Join(filepath.Dir(f.registry), "spent-*-*.json"))
	if err != nil || len(spent) < 2 {
		t.Fatalf("registry spent records %v %v", spent, err)
	}
	for _, path := range spent {
		var cents int64
		data, err := os.ReadFile(path)
		if err != nil || json.Unmarshal(data, &cents) != nil || cents <= 0 {
			t.Fatalf("spend record %s: %q %v", path, data, err)
		}
	}
	// Interactive browser QA. The wrapper saw the title, the base, the exact
	// candidate, the changed path that triggered it and the approved guidance.
	qa := lmLines(t, filepath.Join(f.log, "qa-prompts"))[counts["qa-prompts"]:]
	if len(qa) != 1 {
		t.Fatalf("interactive QA prompts %v", qa)
	}
	fields := strings.Split(qa[0], "\x1e")
	if len(fields) != 5 || fields[0] != "title="+goal || fields[1] != "base="+base || fields[2] != "revision="+head ||
		fields[3] != "ux=GUIDE.md" || fields[4] != "id="+sid {
		t.Fatalf("interactive QA prompt %q", qa[0])
	}
	entries, err := os.ReadDir(f.qaArchive)
	if err != nil || len(entries) == 0 {
		t.Fatalf("QA archive %v %v", entries, err)
	}
	// Proof receipts. The protected ScenarioProducer, never the Validator or
	// the live check, recorded the required proof for the exact candidate and
	// for the deployed release, and the interactive verdict is a pass.
	var evidence, interactive bool
	for _, e := range cli.state(t, f.project).Events {
		if e.WorkID != id {
			continue
		}
		if e.Interactive != nil && e.Interactive.Verdict == "pass" {
			interactive = true
		}
		// The CLI audit trail keeps the observation; mw state withholds the
		// value and only names the required proofs it recorded.
		if e.Actor == "Validator" && e.Evidence != nil {
			if _, recorded := e.Evidence.Passed["guide-read"]; recorded && strings.Contains(e.Detail, "guide-read · "+instProof) {
				evidence = true
			}
		}
	}
	if !interactive || !evidence {
		t.Fatalf("interactive %v evidence %v in %+v", interactive, evidence, cli.state(t, f.project).Events)
	}
	wantProofs := []string{"candidate " + head + ` ["guide-read"]`, "live " + head + ` ["guide-read"]`}
	if proofs := lmLines(t, filepath.Join(f.log, "proofs"))[counts["proofs"]:]; !slices.Equal(proofs, wantProofs) {
		t.Fatalf("proof requests %v, want %v", proofs, wantProofs)
	}
}

// TestFreshAndUpgradedInstallations runs a fresh installation without imported
// history and an upgraded one with delivered and imported history. Both use the
// real mw binary, one disposable PostgreSQL database, the standard project file
// format and fixture adapters for the Lead, all six roles, the protected
// ScenarioProducer and interactive browser QA.
func TestFreshAndUpgradedInstallations(t *testing.T) {
	db := pgtest.URL(t)
	dir := t.TempDir()
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	goTool, err := exec.LookPath("go")
	if err != nil {
		goTool = filepath.Join(runtime.GOROOT(), "bin", "go")
	}
	bin := filepath.Join(dir, "mw")
	if out, err := exec.Command(goTool, "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build mw: %v\n%s", err, out)
	}
	home := filepath.Join(dir, "home")
	if err = os.Mkdir(home, 0700); err != nil {
		t.Fatal(err)
	}
	cli := leadCLI{bin: bin, db: db, home: home}
	up := newInstFixture(t, filepath.Join(dir, "upgraded"), "upgraded", bin)
	fresh := newInstFixture(t, filepath.Join(dir, "fresh"), "fresh", bin)
	const upFirst, upNext, freshGoal = "Publish the upgraded guide", "Refresh the upgraded guide", "Publish the fresh guide"
	const upFollow, freshFollow = "Follow the upgraded guide", "Follow the fresh guide"

	// Before the upgrade: delivered history and one planned item.
	u1 := instDeliver(t, cli, up, upFirst)
	u2 := lmIDs(t, cli.must(t, up.project, up.planner, "goal", upNext))[0]
	preMap := instMap(t, dir, "org/upgraded", instFeature("Guide", "Read the upgraded guide", "guide-read", u1))
	url, stop := instServe(t, cli, up.project, "MW_FEATURE_MAP="+preMap)
	// The serve listener never runs the core documents check; only the
	// Coordinator does. It files nothing here.
	instDocsCheck(t, up.project)
	if status := cli.must(t, up.project, "", "docs"); !strings.Contains(status, "AGENTS.md") ||
		!strings.Contains(status, "docs/DESIGN.md") || !strings.Contains(status, "docs/SECURITY.md") ||
		!strings.Contains(status, "present,") {
		t.Fatalf("mw docs does not show the four core documents: %s", status)
	}
	if st, work := instServed(t, url); st.Paused || len(work) != 2 || work[u1] != upFirst+" · live" || work[u2] != upNext+" · ready" {
		t.Fatalf("before the upgrade %v", work)
	}

	// Pause and drain. Nothing is assigned, run or spent while paused.
	cli.must(t, up.project, "", "pause")
	roles := lmLines(t, filepath.Join(up.log, "roles"))
	accounts := len(lmLines(t, filepath.Join(up.log, "accounts")))
	cli.must(t, up.project, "", "drain")
	if after := lmLines(t, filepath.Join(up.log, "roles")); !slices.Equal(after, roles) {
		t.Fatalf("paused drain ran %v", after)
	}
	if after := len(lmLines(t, filepath.Join(up.log, "accounts"))); after != accounts {
		t.Fatalf("paused drain spent: %d account records", after-accounts)
	}
	if _, w := cli.work(t, up.project, u2); w.Stage != "ready" {
		t.Fatalf("paused work moved %+v", w)
	}
	stop()

	// The upgraded dashboard restarts with an imported V2 snapshot.
	bound, err := filepath.EvalSymlinks(up.repo)
	if err != nil {
		t.Fatal(err)
	}
	archive := filepath.Join(dir, "cases.json")
	lmWrite(t, archive, fmt.Sprintf(`{"projectRepo":%q,"repository":"org/upgraded","takenAt":"2026-12-13T22:19:36Z","work":[{"key":"GY-8","title":"Upgraded history","goal":"Imported goal","stage":"done","note":"secret-draft-upgraded"}],"cases":[{"id":"checkout","title":"Upgraded checkout case","category":"ui","target":"uat","result":"pass","runs":2,"command":"secret-draft-command","steps":[{"input":"secret-evidence-upgraded"}]}]}`, bound), 0600)
	guide := instFeature("Guide", "Read the upgraded guide", "guide-read", u1, u2)
	guide["archiveKeys"] = []string{"GY-8"}
	upMap := instMap(t, dir, "org/upgraded", guide, instFeature("Checkout", "Pay at checkout", "checkout"))
	upURL, _ := instServe(t, cli, up.project, "MW_FEATURE_MAP="+upMap, "MW_CASE_ARCHIVE="+archive)
	if st, work := instServed(t, upURL); !st.Paused || work[u1] != upFirst+" · live" || work[u2] != upNext+" · ready" {
		t.Fatalf("the upgrade lost state %v", work)
	}
	cli.must(t, up.project, "", "resume")
	instFinish(t, cli, up, u2, upNext)

	// The fresh project shares the database and has no imported history.
	f1 := instDeliver(t, cli, fresh, freshGoal)

	// Feature discovery on the fresh installation: the Lead proposes a link,
	// the operator accepts it and only MW_FEATURE_MAP changes.
	freshMap := instMap(t, dir, "org/fresh", instFeature("Guide", "Read the fresh guide", "guide-read", f1))
	instDiscovery(t, cli, fresh, freshMap, "Read the fresh guide")

	// Packaged readiness and guidance reports accept both configurations.
	freshBound, err := filepath.EvalSymlinks(fresh.repo)
	if err != nil {
		t.Fatal(err)
	}
	instSetupReports(t, cli, up, up.head(t))
	instSetupReports(t, cli, fresh, fresh.head(t))
	instAgentPool(t, cli, up, "build-upgraded", "review-upgraded")
	instAgentPool(t, cli, fresh, "build-fresh", "review-fresh")

	// The fresh installation is served without MW_CASE_ARCHIVE: no imported
	// cases or work, and Quality groups its current flows without history.
	plainURL, _ := instServe(t, cli, fresh.project, "MW_FEATURE_MAP="+freshMap)
	// The fresh installation's serve start likewise ran no core documents
	// check; the served fixture stays complete.
	instDocsCheck(t, fresh.project)
	for path, absent := range map[string]string{"/api/case-archive": `"ID"`, "/api/work-archive": "GY-8"} {
		if code, body := instGet(plainURL + path); code != 200 || strings.Contains(body, absent) || strings.Contains(body, "checkout case") {
			t.Fatalf("fresh %s without history: %d %s", path, code, body)
		}
	}

	// A separate dashboard of the fresh project then imports its own snapshot,
	// solely to demonstrate colliding IDs. Both installations serve a case with
	// the ID "checkout" and the work key "GY-8"; each serves only its own record.
	freshArchive := filepath.Join(dir, "fresh-cases.json")
	lmWrite(t, freshArchive, fmt.Sprintf(`{"projectRepo":%q,"repository":"org/fresh","takenAt":"2026-12-14T06:40:00Z","work":[{"key":"GY-8","title":"Fresh history","goal":"Imported fresh goal","stage":"done","note":"secret-draft-fresh-archive"}],"cases":[{"id":"checkout","title":"Fresh checkout case","category":"ui","target":"uat","result":"pass","runs":1,"command":"secret-draft-fresh-command","steps":[{"input":"secret-evidence-fresh"}]}]}`, freshBound), 0600)
	freshURL, _ := instServe(t, cli, fresh.project, "MW_FEATURE_MAP="+freshMap, "MW_CASE_ARCHIVE="+freshArchive)

	// Product guide edit on both installations: browser preview, private draft,
	// independent review and normal delivery, then the next revision's role
	// prompts read the merged guide.
	ug, upGuided := instGuideEdit(t, cli, up, root, upURL, "MW_FEATURE_MAP="+upMap, "MW_CASE_ARCHIVE="+archive)
	u3 := instNextRevision(t, cli, up, upFollow, upGuided)
	fg, freshGuided := instGuideEdit(t, cli, fresh, root, plainURL, "MW_FEATURE_MAP="+freshMap)
	f2 := instNextRevision(t, cli, fresh, freshFollow, freshGuided)

	// Each ledger and dashboard holds only its own project's work.
	freshWork := map[int64]string{f1: freshGoal + " · live", fg: instGuideTitle + " · live", f2: freshFollow + " · live"}
	for _, c := range []struct {
		url, project string
		want         map[int64]string
	}{
		{upURL, up.project, map[int64]string{u1: upFirst + " · live", u2: upNext + " · live", ug: instGuideTitle + " · live", u3: upFollow + " · live"}},
		{plainURL, fresh.project, freshWork},
		{freshURL, fresh.project, freshWork},
	} {
		if st, work := instServed(t, c.url); st.Paused || !maps.Equal(work, c.want) {
			t.Fatalf("served work %v, want %v", work, c.want)
		}
		st := cli.state(t, c.project)
		for _, w := range st.Work {
			if _, ok := c.want[w.ID]; !ok || len(st.Work) != len(c.want) {
				t.Fatalf("ledger of %s holds %+v", c.project, st.Work)
			}
		}
	}

	// Drafts, guide markers, imported inputs, repository names and paths are never served.
	common := []string{up.draft, fresh.draft, "secret-", "org/upgraded", "org/fresh", "OLD-upgraded-marker", "NEW-upgraded-marker", "OLD-fresh-marker", "NEW-fresh-marker"}
	upgradedOnly := []string{upFirst, upNext, upFollow, "Read the upgraded guide", "Pay at checkout", "Upgraded checkout case", "Upgraded history"}
	for _, c := range []struct {
		url    string
		hidden []string
	}{
		{upURL, []string{freshGoal, freshFollow, "Read the fresh guide", "Fresh checkout case", "Fresh history"}},
		{plainURL, slices.Concat(upgradedOnly, []string{"Fresh checkout case", "Fresh history"})},
		{freshURL, upgradedOnly},
	} {
		for _, path := range []string{"/product", "/product/quality", "/api/state", "/api/case-archive", "/api/work-archive", "/api/guide", "/help", "/map", "/architecture"} {
			code, body := instGet(c.url + path)
			if code != 200 {
				t.Fatalf("%s%s: %d", c.url, path, code)
			}
			for _, text := range slices.Concat(c.hidden, common) {
				if strings.Contains(body, text) || path != "/api/state" && strings.Contains(body, bound) || path != "/api/state" && strings.Contains(body, freshBound) {
					t.Fatalf("%s%s shows %q", c.url, path, text)
				}
			}
		}
	}
	for _, c := range []struct{ url, title string }{
		{upURL, "Upgraded checkout case"},
		{freshURL, "Fresh checkout case"},
	} {
		_, cases := instGet(c.url + "/api/case-archive")
		if !strings.Contains(cases, `"ID":"checkout"`) || !strings.Contains(cases, c.title) || strings.Count(cases, `"ID"`) != 1 {
			t.Fatalf("wanted only %q: %s", c.title, cases)
		}
		_, work := instGet(c.url + "/api/work-archive")
		if !strings.Contains(work, "GY-8") || strings.Count(work, "GY-8") != 1 {
			t.Fatal("colliding work key served more than one record:", work)
		}
	}
	if _, body := instGet(upURL + "/api/case-archive"); strings.Contains(body, "Fresh checkout case") {
		t.Fatal("upgraded project shows the fresh project's case")
	}

	// A dashboard pointed at the other project's snapshot withholds it.
	for _, crossed := range []struct{ project, archive string }{
		{fresh.project, archive},
		{up.project, freshArchive},
	} {
		crossedURL, stopCrossed := instServe(t, cli, crossed.project, "MW_FEATURE_MAP="+freshMap, "MW_CASE_ARCHIVE="+crossed.archive)
		for path, want := range map[string]int{"/api/case-archive": 503, "/api/work-archive": 503, "/product/quality": 200} {
			if code, body := instGet(crossedURL + path); code != want || strings.Contains(body, "checkout case") || strings.Contains(body, "GY-8") {
				t.Fatalf("crossed %s: %d %s", path, code, body)
			}
		}
		stopCrossed()
	}

	// Each running dashboard serves the guide with the roles that act on a revision.
	for path, texts := range map[string][]string{
		"/help":         {"The Lead turns those goals into work items", "Code Reviewer", "QA agent", "interactive browser QA"},
		"/architecture": {"Builder", "Code Reviewer", "Merge writer", "interactive browser QA"},
		"/map":          {`id="f1"`, `id="f20"`},
	} {
		for _, url := range []string{upURL, plainURL, freshURL} {
			_, body := instGet(url + path)
			for _, text := range texts {
				if !strings.Contains(body, text) {
					t.Fatalf("%s%s misses %q", url, path, text)
				}
			}
		}
	}

	linked := func(ids ...int64) string {
		parts := make([]string, len(ids))
		for i, id := range ids {
			parts[i] = strconv.FormatInt(id, 10)
		}
		return "[^·]+ · #(?:" + strings.Join(parts, "|") + ")( |$)"
	}
	freshSite := func(name, url string, cases []string, hidden ...string) instSite {
		return instSite{Name: name, URL: url, Work: f1, Title: freshGoal, Flows: []instFlow{{"Guide", "Read the fresh guide", linked(f1)}},
			Counts:  []string{"Candidate · Passed 1 / 1", "Live · Passed 1 / 1"},
			Foreign: []string{"Read the upgraded guide", "Pay at checkout"},
			Hidden:  slices.Concat(common, []string{upFirst, upNext, upFollow, "Upgraded checkout case", "Upgraded history"}, hidden),
			Cases:   cases}
	}
	instBrowser(t, root, []instSite{
		// Without imported history Quality reads "No imported cases." and still
		// groups the current flows by feature with their passing receipts.
		freshSite("fresh without history", plainURL, nil, "Fresh checkout case", "Fresh history"),
		freshSite("fresh with its own snapshot", freshURL, []string{"Fresh checkout case"}),
		{Name: "upgraded", URL: upURL, Work: u2, Title: upNext, Flows: []instFlow{{"Guide", "Read the upgraded guide", linked(u1, u2)}, {"Checkout", "Pay at checkout", "No work linked$"}},
			Counts:  []string{"Candidate · Passed 1 / 2 · No work linked 1", "Live · Passed 1 / 2 · No work linked 1"},
			Foreign: []string{"Read the fresh guide"}, Hidden: slices.Concat(common, []string{freshGoal, freshFollow, "Fresh checkout case", "Fresh history"}),
			Cases: []string{"Upgraded checkout case"}, Imported: true},
	})

	// Upgrade rollback of the packaged engine keeps its own disposable check.
	check := exec.CommandContext(t.Context(), "python3", "tests/mw-upgrade.py")
	check.Dir = root
	if out, err := check.CombinedOutput(); err != nil || !strings.Contains(string(out), "mw-upgrade checks passed") {
		t.Fatalf("mw-upgrade rollback check: %v\n%s", err, out)
	}
}
