package runner

// Factory Doctor reference adapter evidence. The released scripts/mw-doctor
// runs behind the documented operator wrapper as Project.Doctor with a
// deterministic local model stub: through the Coordinator's own doctor.Call,
// in its stand-alone suite and in a real disposable loop against a fresh Git
// repository and PostgreSQL database. No live model, account, credential or
// project is touched. The file name sorts last, so these tests run after the
// rest of the package's sequential tests and their PASS lines appear late in
// the runner package's go test -v output, where a kept log tail shows them.
//
//	MW_REQUIRE_DATABASE_TESTS=1 go test -count=1 -v ./internal/runner -run 'TestReferenceAdapter|TestReferenceDoctor|TestDoctorAgent'

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"mainworks.local/v3/internal/doctor"
	"mainworks.local/v3/internal/ledger"
)

// refAdapterPython returns python3 and the released adapter, or skips.
func refAdapterPython(t *testing.T) (string, string) {
	t.Helper()
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("the reference Doctor adapter needs python3")
	}
	script, err := filepath.Abs(filepath.Join("..", "..", "scripts", "mw-doctor"))
	if err != nil {
		t.Fatal(err)
	}
	return python, script
}

// refAdapterWrapper writes the documented operator wrapper at path. It execs
// the released adapter with the given model executable.
func refAdapterWrapper(t *testing.T, path, model string) {
	t.Helper()
	python, script := refAdapterPython(t)
	run := "#!/bin/sh\nexec '" + python + "' -I '" + script + "' --model '" + model + "' --timeout 20\n"
	if err := os.WriteFile(path, []byte(run), 0700); err != nil {
		t.Fatal(err)
	}
}

// refAdapterInstall writes a reply file, a model stub running body with
// @DIR@ replaced by its directory, and the operator wrapper. The default
// body records the brief and answers the reply, with @TASK@ and @EPOCH@
// replaced by the identity the Coordinator set.
func refAdapterInstall(t *testing.T, reply, body string) (string, string) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "reply"), []byte(reply), 0600); err != nil {
		t.Fatal(err)
	}
	if body == "" {
		body = "cat > '@DIR@/seen'\nexec sed -e \"s/@TASK@/$MW_DOCTOR_TASK/g\" -e \"s/@EPOCH@/$MW_DOCTOR_EPOCH/g\" '@DIR@/reply'"
	}
	model := filepath.Join(dir, "model")
	if err := os.WriteFile(model, []byte("#!/bin/sh\n"+strings.ReplaceAll(body, "@DIR@", dir)+"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	wrapper := filepath.Join(dir, "doctor")
	refAdapterWrapper(t, wrapper, model)
	return wrapper, dir
}

// refAdapterRequest is the Validation QA hold request from the integration
// report, as the Coordinator sends it.
func refAdapterRequest() doctor.Request {
	return doctor.Request{Task: 123, Epoch: 8, Stage: "validation", Revision: strings.Repeat("a", 40), Trigger: "qa-block",
		Summary: "Preview unavailable", Incident: "di-123456789abc", Attempts: 1}
}

// refAdapterSeen reads the brief a model stub recorded.
func refAdapterSeen(t *testing.T, path string) map[string]any {
	t.Helper()
	var seen map[string]any
	data, err := os.ReadFile(path)
	if err == nil {
		err = json.Unmarshal(data, &seen)
	}
	if err != nil {
		t.Fatal("the model did not record its brief:", err)
	}
	return seen
}

var refAdapterCode = regexp.MustCompile(`^[a-z][a-z0-9-]{2,39}$`)

// The adapter accepts the Coordinator's request, bound by task and epoch,
// and reaches the model. A failing model is the adapter's exit 75, never a
// usage error such as 64, and no verdict is decoded.
func TestReferenceAdapterReachesModel(t *testing.T) {
	wrapper, dir := refAdapterInstall(t, "", "cat > /dev/null\ntouch '@DIR@/marker'\nexit 75")
	v, err := doctor.Call(t.Context(), wrapper, refAdapterRequest())
	if err == nil || !strings.Contains(err.Error(), "exit status 75") || v.Action != "" {
		t.Fatal("expected the model failure as exit 75:", v, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "marker")); err != nil {
		t.Fatal("the model was never started:", err)
	}
}

// Every accepted action comes back as exactly the Verdict DecodeVerdict
// accepts, with evidence references and the regression check.
func TestReferenceAdapterVerdicts(t *testing.T) {
	const bind = `"task":@TASK@,"epoch":@EPOCH@,"evidence":["summary","events:work/123"],"regression_check":"The preview answers on the QA host"`
	for _, c := range []struct{ reply, action string }{
		{`{` + bind + `,"code":"preview-down","diagnosis":"The QA preview is not served","action":"repair","repair_title":"Serve the QA preview","repair_criteria":"The preview answers"}`, doctor.Repair},
		{`{` + bind + `,"code":"preview-back","diagnosis":"The linked repair went live","action":"resume","verified":true}`, doctor.Resume},
		{`{` + bind + `,"code":"bad-fixture","diagnosis":"The candidate drops the fixture","action":"feedback","suggested_fix":"Keep the fixture file"}`, doctor.Feedback},
		{`{` + bind + `,"code":"needs-operator","diagnosis":"The QA host is offline","action":"escalate"}`, doctor.Escalate},
		{`{` + bind + `,"code":"normal-wait","diagnosis":"Nothing is stuck","action":"none"}`, doctor.None},
	} {
		wrapper, dir := refAdapterInstall(t, c.reply, "")
		req := refAdapterRequest()
		req.Evidence = []string{"events:work/123"}
		v, err := doctor.Call(t.Context(), wrapper, req)
		if err != nil || v.Action != c.action || !refAdapterCode.MatchString(v.Code) {
			t.Fatalf("%s: %+v %v", c.action, v, err)
		}
		if !strings.Contains(v.Diagnosis, "Evidence: summary, events:work/123") || v.RegressionCheck != "The preview answers on the QA host" {
			t.Fatalf("%s: the diagnosis lacks its evidence or regression check: %+v", c.action, v)
		}
		switch c.action {
		case doctor.Repair:
			if v.RepairTitle != "Serve the QA preview" || !strings.HasSuffix(v.RepairCriteria, "Regression check: The preview answers on the QA host") {
				t.Fatalf("the repair lost its criteria: %+v", v)
			}
		case doctor.Resume:
			if !v.Verified {
				t.Fatal("a resume lost its verified claim")
			}
		case doctor.Feedback:
			if v.SuggestedFix != "Keep the fixture file" {
				t.Fatal("feedback lost its fix:", v.SuggestedFix)
			}
		}
		seen := refAdapterSeen(t, filepath.Join(dir, "seen"))
		protocol, _ := seen["protocol"].(string)
		if seen["mode"] != "doctor" || seen["task"] != float64(123) || seen["epoch"] != float64(8) || !strings.Contains(protocol, "Incident protocol") {
			t.Fatal("the model did not receive the scoped incident:", seen)
		}
	}
}

// A reply for another epoch is stale: the adapter exits 65 and prints nothing.
func TestReferenceAdapterStaleReply(t *testing.T) {
	wrapper, _ := refAdapterInstall(t, `{"task":@TASK@,"epoch":7,"code":"old-answer","diagnosis":"An earlier occurrence","action":"escalate","evidence":["summary"],"regression_check":"None"}`, "")
	v, err := doctor.Call(t.Context(), wrapper, refAdapterRequest())
	if err == nil || !strings.Contains(err.Error(), "exit status 65") || v.Action != "" {
		t.Fatal("a stale reply was not refused:", v, err)
	}
}

// A wait action, a field outside the verdict shape and a resume without an
// explicit verified claim are unusable replies: exit 2, nothing decoded.
func TestReferenceAdapterRefusesOtherShapes(t *testing.T) {
	for _, reply := range []string{
		`{"task":@TASK@,"epoch":@EPOCH@,"code":"just-wait","diagnosis":"d","action":"wait","evidence":["summary"],"regression_check":"r"}`,
		`{"task":@TASK@,"epoch":@EPOCH@,"code":"has-cause","diagnosis":"d","cause":"c","action":"none","evidence":["summary"],"regression_check":"r"}`,
		`{"task":@TASK@,"epoch":@EPOCH@,"code":"no-claim","diagnosis":"d","action":"resume","evidence":["summary"],"regression_check":"r"}`,
	} {
		wrapper, _ := refAdapterInstall(t, reply, "")
		v, err := doctor.Call(t.Context(), wrapper, refAdapterRequest())
		if err == nil || !strings.Contains(err.Error(), "exit status 2") || v.Action != "" {
			t.Fatal("an unusable reply was accepted:", reply, v, err)
		}
	}
}

// Every Request field reaches the model, and evidence the request names can
// be cited.
func TestReferenceAdapterFullRequest(t *testing.T) {
	wrapper, dir := refAdapterInstall(t, `{"task":@TASK@,"epoch":@EPOCH@,"code":"fixture-missing","diagnosis":"The inbound fixture is missing","action":"escalate","evidence":["prior","archive:qa/77"],"regression_check":"The QA journey loads the fixture"}`, "")
	req := refAdapterRequest()
	req.Failures, req.Retries, req.Recoveries, req.Actor, req.Host, req.Cause = 2, 1, 1, "Validator", "qa-1", "hold:missing-fixture"
	req.Related, req.Evidence, req.Prior = []int64{123, 124}, []string{"events:work/123", "archive:qa/77"}, []string{"epoch 7 blocked: fixture"}
	req.Repair, req.RepairStage = 130, "review"
	v, err := doctor.Call(t.Context(), wrapper, req)
	if err != nil || v.Action != doctor.Escalate || !strings.Contains(v.Diagnosis, "Evidence: prior, archive:qa/77") {
		t.Fatal("a full request was not answered:", v, err)
	}
	seen := refAdapterSeen(t, filepath.Join(dir, "seen"))
	evidence, _ := seen["evidence"].([]any)
	if seen["incident"] != "di-123456789abc" || seen["repair"] != float64(130) || seen["actor"] != "Validator" || len(evidence) != 2 {
		t.Fatal("the model did not receive the full request:", seen)
	}
}

// The adapter's own stand-alone suite, run here so its result reaches the
// runner package output: deterministic local model stubs, no live model.
func TestReferenceAdapterSuite(t *testing.T) {
	python, _ := refAdapterPython(t)
	suite, err := filepath.Abs(filepath.Join("..", "..", "tests", "mw-doctor.py"))
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(python, "-I", suite, "-v")
	cmd.Env = []string{"PATH=/usr/local/bin:/usr/bin:/bin"}
	if tmp := os.Getenv("TMPDIR"); tmp != "" {
		cmd.Env = append(cmd.Env, "TMPDIR="+tmp)
	}
	out, err := cmd.CombinedOutput()
	if err != nil || !strings.Contains(string(out), "\nOK") {
		t.Fatalf("tests/mw-doctor.py failed: %v\n%s", err, out)
	}
	for _, line := range strings.Split(string(out), "\n") {
		if strings.HasPrefix(line, "Ran ") {
			t.Log("tests/mw-doctor.py:", line)
		}
	}
}

// The stub answers for exactly the incident it was asked about: @TASK@ and
// @EPOCH@ become the identity the Coordinator set. Each reply is the
// doctor.Verdict shape bound to task and epoch with evidence references.
const refDoctorRepair = `{"task":@TASK@,"epoch":@EPOCH@,"code":"wrapper-namespace","action":"repair","diagnosis":"The Test Runner host cannot create namespaces for the nested wrapper","evidence":["summary","events:work/@TASK@"],"regression_check":"The nested wrapper test starts on build-1","repair_title":"Enable namespaces for the nested test wrapper","repair_criteria":"The nested wrapper starts on build-1"}`

const refHelperRepair = `{"task":@TASK@,"epoch":@EPOCH@,"code":"helper-result","action":"repair","diagnosis":"The helper returns the wrong result","evidence":["summary"],"regression_check":"TestHelper returns one","repair_title":"Correct the helper result","repair_criteria":"Return the expected value"}`

const refDoctorResume = `{"task":@TASK@,"epoch":@EPOCH@,"code":"helper-fixed","action":"resume","verified":true,"diagnosis":"The helper repair went live","evidence":["summary"],"regression_check":"TestHelper returns one"}`

// A reply for another epoch, as from a slow model answering an older occurrence.
const refDoctorStale = `{"task":@TASK@,"epoch":999999,"code":"old-answer","action":"escalate","diagnosis":"An answer for an earlier occurrence","evidence":["summary"],"regression_check":"None"}`

// refDoctorInstall installs the released adapter at p.Doctor behind the
// documented operator wrapper, with a local model stub that records each
// brief and environment and answers the reply file. Without a reply file
// the model fails.
func refDoctorInstall(t *testing.T, p Project, dir string) {
	t.Helper()
	model := filepath.Join(dir, "doctor-model")
	stub := "#!/bin/sh\ncat > '" + filepath.Join(dir, "doctor-seen") + "'\nenv > '" + filepath.Join(dir, "doctor-env") + "'\n" +
		"echo called >> '" + filepath.Join(dir, "doctor-calls") + "'\n" +
		"exec sed -e \"s/@TASK@/$MW_DOCTOR_TASK/g\" -e \"s/@EPOCH@/$MW_DOCTOR_EPOCH/g\" '" + filepath.Join(dir, "doctor-reply") + "'\n"
	if err := os.WriteFile(model, []byte(stub), 0700); err != nil {
		t.Fatal(err)
	}
	refAdapterWrapper(t, p.Doctor, model)
}

func refDoctorReply(t *testing.T, dir, reply string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "doctor-reply"), []byte(reply), 0600); err != nil {
		t.Fatal(err)
	}
}

func refDoctorCalls(dir string) int {
	data, _ := os.ReadFile(filepath.Join(dir, "doctor-calls"))
	return strings.Count(string(data), "called")
}

func refDoctorHistory(t *testing.T, dir string) []doctor.IncidentRecord {
	t.Helper()
	h, err := doctor.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	return h.Incidents
}

// refDoctorRegistry publishes a shared registry with a Builder alias and the
// given Code Reviewer alias lead, and configures both pools.
func refDoctorRegistry(t *testing.T, p *Project, dir string, lead Account) {
	t.Helper()
	host, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	builder := Account{Host: host, Roles: []string{"worker"}, State: "available", Slots: 1, ValidUntil: time.Now().Add(time.Hour)}
	data, err := json.Marshal(map[string]Account{"build": builder, "lead": lead})
	if err != nil {
		t.Fatal(err)
	}
	p.Registry = filepath.Join(dir, "accounts.json")
	if err = os.WriteFile(p.Registry, data, 0600); err != nil {
		t.Fatal(err)
	}
	p.BuilderAccounts, p.ReviewAccounts = []string{"build"}, []string{"lead"}
}

func refDoctorLead(t *testing.T, state string) Account {
	t.Helper()
	host, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	return Account{Host: host, Roles: []string{"reviewer"}, State: state, Slots: 1, ValidUntil: time.Now().Add(time.Hour),
		Agents: map[string]AgentSetup{"reviewer": {Harness: "codex", Model: "gpt-5"}}}
}

// An upgraded project with existing work opts in, a healthy idle item is
// never asked about, a recurring failure is diagnosed once across competing
// loops, the commissioned repair carries the regression check, and after
// the repair verifies live the work resumes through the Lead path.
func TestReferenceDoctorRecurringRecovery(t *testing.T) {
	ctx, s, p, dir := doctorSetup(t)
	wrapper := p.Doctor
	p.Doctor = ""
	healthy, err := s.Create(ctx, "healthy outcome", "criteria", 1, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Claim(ctx, healthy.ID, time.Hour); err != nil {
		t.Fatal(err)
	}
	idle := doctorPreviewW(t, ctx, s, healthy.ID)
	w := doctorParked(t, ctx, s, "upgraded parked job", doctorHelper)
	// Before the upgrade sets Doctor, a pass changes nothing.
	doctorPasses(t, ctx, s, p, 1)
	if got := refDoctorHistory(t, p.DoctorDir); len(got) != 0 {
		t.Fatal("an unconfigured pass recorded an incident:", got)
	}
	p.Doctor = wrapper
	refDoctorInstall(t, p, dir)
	refDoctorReply(t, dir, refHelperRepair)
	doctorPasses(t, ctx, s, p, 1)
	if n := refDoctorCalls(dir); n != 1 {
		t.Fatal("expected one diagnosis, got", n)
	}
	seen := refAdapterSeen(t, filepath.Join(dir, "doctor-seen"))
	protocol, _ := seen["protocol"].(string)
	if seen["mode"] != "doctor" || seen["task"] != float64(w.ID) || !strings.Contains(protocol, "Incident protocol") {
		t.Fatal("the model did not receive the scoped incident:", seen)
	}
	records := refDoctorHistory(t, p.DoctorDir)
	if len(records) != 1 || records[0].Repair == 0 || records[0].Outcome != doctor.OutcomeRepairing {
		t.Fatalf("no repair was commissioned: %+v", records)
	}
	repair := doctorPreviewW(t, ctx, s, records[0].Repair)
	if !strings.Contains(repair.Criteria, "Regression check: TestHelper returns one") {
		t.Fatal("the repair lacks its regression check:", repair.Criteria)
	}
	public, err := os.ReadFile(filepath.Join(p.DoctorDir, "doctor-incidents.json"))
	if err != nil || strings.Contains(string(public), "wrong result") || !strings.Contains(string(public), "helper-result") {
		t.Fatal("the public incident view is not safe:", string(public), err)
	}
	// A competing loop on another host adopts the repair and asks nothing.
	second := p
	second.DoctorDir = filepath.Join(dir, "history2")
	doctorPasses(t, ctx, s, second, 1)
	if n := refDoctorCalls(dir); n != 1 {
		t.Fatal("a competing loop asked again:", n)
	}
	doctorLive(t, ctx, s, repair.ID)
	refDoctorReply(t, dir, refDoctorResume)
	doctorPasses(t, ctx, s, p, 1)
	if n := refDoctorCalls(dir); n != 2 {
		t.Fatal("the verified repair was not checked exactly once:", n)
	}
	if resumed := doctorPreviewW(t, ctx, s, w.ID); resumed.Epoch == w.Epoch {
		t.Fatal("the verified recovery did not resume the work")
	}
	if records = refDoctorHistory(t, p.DoctorDir); len(records) != 1 || records[0].Outcome != doctor.OutcomeResumed {
		t.Fatalf("the recovery was not recorded: %+v", records)
	}
	if after := doctorPreviewW(t, ctx, s, healthy.ID); after.Epoch != idle.Epoch || after.Stage != idle.Stage {
		t.Fatal("the doctor touched healthy work")
	}
}

// A fresh project configures Doctor without changing its policy key. A
// reply for another epoch is refused: nothing changes and nobody asks again
// inside the backoff, on this host or a competing one.
func TestReferenceDoctorStaleReply(t *testing.T) {
	ctx, s, p, dir := doctorSetup(t)
	refDoctorInstall(t, p, dir)
	config := map[string]any{"Repo": p.Repo, "Seconds": 60, "Builder": "/bin/true", "TestRunner": "/bin/true",
		"Review": "/bin/true", "Validate": "/bin/true", "Deploy": "/bin/true", "Live": "/bin/true"}
	load := func() (Project, string) {
		t.Helper()
		data, err := json.Marshal(config)
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(dir, "project.json")
		if err = os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
		loaded, key, err := Load(path)
		if err != nil {
			t.Fatal(err)
		}
		return loaded, key
	}
	_, plain := load()
	config["Doctor"] = p.Doctor
	if loaded, configured := load(); configured != plain || loaded.Doctor != p.Doctor {
		t.Fatal("Doctor must load without changing the policy key")
	}
	refDoctorReply(t, dir, refDoctorStale)
	w := doctorFailing(t, ctx, s, "stale reply target", doctorBwrap)
	if err := p.DoctorPass(ctx, s); err == nil {
		t.Fatal("a stale reply was accepted")
	}
	second := p
	second.DoctorDir = filepath.Join(dir, "history2")
	doctorPasses(t, ctx, s, p, 1)
	doctorPasses(t, ctx, s, second, 1)
	if n := refDoctorCalls(dir); n != 1 {
		t.Fatal("the refused reply was asked again:", n)
	}
	if after := doctorPreviewW(t, ctx, s, w.ID); after.Epoch != w.Epoch || after.Stage != w.Stage {
		t.Fatal("a stale reply changed the work")
	}
	records := refDoctorHistory(t, p.DoctorDir)
	if len(records) != 1 || records[0].Outcome != doctor.OutcomeRefused || records[0].Attempts != 1 || !strings.Contains(records[0].Note, "65") {
		t.Fatalf("the stale reply was not refused once: %+v", records)
	}
	st, err := s.State(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range st.Events {
		if e.WorkID == w.ID && e.Action == "escalated" {
			t.Fatal("the stale escalation was applied")
		}
	}
}

// A model that fails is refused and nothing is fabricated: the work, its
// briefs and its events stay as they were.
func TestReferenceDoctorModelUnavailable(t *testing.T) {
	ctx, s, p, dir := doctorSetup(t)
	refDoctorInstall(t, p, dir)
	w := doctorFailing(t, ctx, s, "model unavailable target", doctorBwrap)
	if err := p.DoctorPass(ctx, s); err == nil {
		t.Fatal("an unavailable model reported success")
	}
	if n := refDoctorCalls(dir); n != 1 {
		t.Fatal("expected one attempt, got", n)
	}
	if after := doctorPreviewW(t, ctx, s, w.ID); after.Epoch != w.Epoch || after.Stage != w.Stage {
		t.Fatal("an unavailable model changed the work")
	}
	records := refDoctorHistory(t, p.DoctorDir)
	if len(records) != 1 || records[0].Outcome != doctor.OutcomeRefused || !strings.Contains(records[0].Note, "75") {
		t.Fatalf("the unavailable model was not explicit: %+v", records)
	}
	if n := doctorBriefs(t, ctx, s, "Enable namespaces"); n != 0 {
		t.Fatal("an unavailable model commissioned work:", n)
	}
}

// With account pools the adapter runs on the approved Code Reviewer alias
// the shared registry admits, under its existing harness and model labels,
// and the verdict is applied as usual.
func TestReferenceDoctorApprovedAccount(t *testing.T) {
	ctx, s, p, dir := doctorSetup(t)
	refDoctorInstall(t, p, dir)
	refDoctorReply(t, dir, refDoctorRepair)
	refDoctorRegistry(t, &p, dir, refDoctorLead(t, "available"))
	doctorFailing(t, ctx, s, "approved account target", doctorBwrap)
	if err := p.DoctorPass(ctx, s); err != nil {
		t.Fatal(err)
	}
	if n := refDoctorCalls(dir); n != 1 {
		t.Fatal("expected one diagnosis on the approved alias, got", n)
	}
	data, err := os.ReadFile(filepath.Join(dir, "doctor-env"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"MW_ACCOUNT=lead\n", "MW_HARNESS=codex\n", "MW_MODEL=gpt-5\n"} {
		if !strings.Contains(string(data), want) {
			t.Fatal("the model did not run on the approved alias:", want, string(data))
		}
	}
	if records := refDoctorHistory(t, p.DoctorDir); len(records) != 1 || records[0].Outcome != doctor.OutcomeEscalated || records[0].Code != "infra-namespace" || records[0].Repair != 0 {
		t.Fatalf("the verdict was not applied: %+v", records)
	}
}

// Without an available approved account the adapter never starts, no
// attempt is spent and the outcome says why, here and on a competing loop.
func TestReferenceDoctorUnavailableAccount(t *testing.T) { refDoctorNoAgent(t, false) }

// An exhausted approved alias is unavailable the same way: dispatch's own
// health and credit checks decide, never the adapter or the model.
func TestReferenceDoctorExhaustedAccount(t *testing.T) { refDoctorNoAgent(t, true) }

func refDoctorNoAgent(t *testing.T, exhausted bool) {
	t.Helper()
	ctx, s, p, dir := doctorSetup(t)
	refDoctorInstall(t, p, dir)
	refDoctorReply(t, dir, refDoctorRepair)
	want := "Account status unavailable"
	if exhausted {
		refDoctorRegistry(t, &p, dir, refDoctorLead(t, "exhausted"))
		want = "credit"
	} else {
		p.BuilderAccounts, p.ReviewAccounts = []string{"build"}, []string{"lead"}
		p.Registry = filepath.Join(dir, "missing-registry.json")
	}
	w := doctorFailing(t, ctx, s, "account unavailable target", doctorBwrap)
	if err := p.DoctorPass(ctx, s); !errors.Is(err, errDoctorNoAgent) {
		t.Fatal("an unavailable account was not explicit:", err)
	}
	second := p
	second.DoctorDir = filepath.Join(dir, "history2")
	doctorPasses(t, ctx, s, p, 1)
	doctorPasses(t, ctx, s, second, 1)
	if n := refDoctorCalls(dir); n != 0 {
		t.Fatal("the adapter ran without an approved account:", n)
	}
	records := refDoctorHistory(t, p.DoctorDir)
	if len(records) != 1 || records[0].Outcome != doctor.OutcomeUnavailable || records[0].Attempts != 0 || records[0].NextAt == nil || !strings.Contains(records[0].Note, want) {
		t.Fatalf("the unavailable account was not recorded: %+v", records)
	}
	if after := doctorPreviewW(t, ctx, s, w.ID); after.Epoch != w.Epoch || after.Stage != w.Stage {
		t.Fatal("an unavailable account changed the work")
	}
}

// A configured Lead follow-up keeps parked work: the doctor neither races
// it nor answers an explicit request for it.
func TestReferenceDoctorCompetingLead(t *testing.T) {
	ctx, s, p, dir := doctorSetup(t)
	refDoctorInstall(t, p, dir)
	refDoctorReply(t, dir, refDoctorRepair)
	p.LeadFollowUp = filepath.Join(dir, "lead-followup")
	w := doctorParked(t, ctx, s, "Lead-owned job", doctorBwrap)
	doctorPasses(t, ctx, s, p, 2)
	if err := p.RequestDoctor(ctx, s, w.ID, w.Epoch); !errors.Is(err, ErrDoctorSkip) {
		t.Fatal("an explicit request for Lead-owned work must be a skip:", err)
	}
	if n := refDoctorCalls(dir); n != 0 {
		t.Fatal("the doctor raced the Lead:", n)
	}
}

// The doctor runs on an approved Code Reviewer alias that did not build the
// work, or under the single Coordinator identity without account pools.
// With a shared registry it is admitted by the same health, credit and
// session checks as code review and holds its session while the doctor runs.
func TestDoctorAgentReservesApprovedAlias(t *testing.T) {
	p := Project{BuilderAccounts: []string{"build"}, ReviewAccounts: []string{"lead"}}
	env, release, wait, err := p.doctorAgent(ledger.Work{ID: 3})
	release()
	if err != nil || wait != "" || !slices.Equal(env, []string{"MW_ACCOUNT=lead"}) {
		t.Fatal("the approved alias was not reserved:", env, wait, err)
	}
	env, release, wait, err = p.doctorAgent(ledger.Work{ID: 3, Builders: []string{"lead"}})
	release()
	if err != nil || wait == "" || env != nil {
		t.Fatal("the doctor would run on the alias that built the work:", env, wait, err)
	}
	env, release, wait, err = Project{}.doctorAgent(ledger.Work{ID: 3})
	release()
	if err != nil || wait != "" || env != nil {
		t.Fatal("a project without pools must keep its single identity:", env, wait, err)
	}
	dir := t.TempDir()
	refDoctorRegistry(t, &p, dir, refDoctorLead(t, "available"))
	env, release, wait, err = p.doctorAgent(ledger.Work{ID: 3})
	if err != nil || wait != "" || !slices.Equal(env, []string{"MW_ACCOUNT=lead", "MW_HARNESS=codex", "MW_MODEL=gpt-5"}) {
		release()
		t.Fatal("the healthy registry alias was not reserved with its labels:", env, wait, err)
	}
	// Its one session stays held while the doctor runs.
	if _, again, busy, _ := p.doctorAgent(ledger.Work{ID: 3}); busy == "" {
		again()
		release()
		t.Fatal("a second call took the held session")
	}
	release()
	_, again, free, err := p.doctorAgent(ledger.Work{ID: 3})
	again()
	if err != nil || free != "" {
		t.Fatal("the released session was not available again:", free, err)
	}
	refDoctorRegistry(t, &p, dir, refDoctorLead(t, "exhausted"))
	env, release, wait, err = p.doctorAgent(ledger.Work{ID: 3})
	release()
	if err != nil || wait == "" || env != nil {
		t.Fatal("an exhausted alias was reserved:", env, wait, err)
	}
}

// doctorParkedReview drives a work item through three review rejections so it
// parks for the Lead under Code Reviewer.
func doctorParkedReview(t *testing.T, ctx context.Context, s *ledger.Store, title, detail string) ledger.Work {
	t.Helper()
	w, err := s.Create(ctx, title, "criteria", 1, 0)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		doctorStep(t, ctx, s, w.ID, ledger.Result{Outcome: "passed", Head: "h1", Base: "b1"})
		doctorStep(t, ctx, s, w.ID, ledger.Result{Outcome: "passed", Base: "b1", Candidate: "c1"})
		doctorStep(t, ctx, s, w.ID, ledger.Result{Outcome: "failed", Detail: detail})
	}
	w = doctorPreviewW(t, ctx, s, w.ID)
	if !w.NeedsLead() {
		t.Fatal("test precondition: the reviewed item must be parked for the Lead", w.Stage, w.Failures)
	}
	return w
}

// Offline fixture: a parked test failure buried under long passing logs plus
// two unrelated parked review rejections. Verifies that each incident stays
// distinct, the actual model brief receives the bounded redacted excerpt and
// untrusted-data protocol, and the public incident view redacts all details.
func TestReferenceDoctorParkedTestAndReviewEvidence(t *testing.T) {
	ctx, s, p, dir := doctorSetup(t)
	model := filepath.Join(dir, "doctor-model")
	stub := "#!/bin/sh\ncat > '" + dir + "/seen-'\"$MW_DOCTOR_TASK\"'.json'\n" +
		"echo called >> '" + filepath.Join(dir, "doctor-calls") + "'\n" +
		"exec sed -e \"s/@TASK@/$MW_DOCTOR_TASK/g\" -e \"s/@EPOCH@/$MW_DOCTOR_EPOCH/g\" '" + filepath.Join(dir, "doctor-reply") + "'\n"
	if err := os.WriteFile(model, []byte(stub), 0700); err != nil {
		t.Fatal(err)
	}
	refAdapterWrapper(t, p.Doctor, model)
	refDoctorReply(t, dir, `{"task":@TASK@,"epoch":@EPOCH@,"code":"actionable-finding","action":"feedback","diagnosis":"The check failed with an actionable defect","evidence":["summary","excerpt"],"regression_check":"The failing check passes","suggested_fix":"Fix the reported defect"}`)

	passing := strings.Repeat("=== RUN   TestPassingHelper\n--- PASS: TestPassingHelper (0.00s)\nok  \tmainworks/billing/other\t0.01s\n", 400)
	testFail := "Test Runner · build-1 · 4.2s · base b1 · submission s1 · candidate c1\n" + passing +
		"=== RUN   TestInvoiceStatus\n" +
		"    invoice_test.go:88: got 500, want 200 for https://preview.example/pay?token=apiTokenXYZ as bob@example.com from /srv/private/key.pem\n" +
		"--- FAIL: TestInvoiceStatus (0.01s)\nFAIL\nexit status 1\n"
	rev1 := "Code Reviewer · review-1 · 6.0s · base b1 · submission s1 · candidate c1\nVerdict: rework\nFindings:\n" +
		"- Missing nil guard on invoice total in /home/alice/secret_key.pem for bob@example.com\n"
	rev2 := "Code Reviewer · review-1 · 7.0s · base b1 · submission s1 · candidate c1\nVerdict: rework\nFindings:\n" +
		"- Stale cache key leaks Authorization: Bearer superSecretToken99 across tenants\n"

	wTest := doctorParked(t, ctx, s, "parked billing test", testFail)
	wRev1 := doctorParkedReview(t, ctx, s, "parked review one", rev1)
	wRev2 := doctorParkedReview(t, ctx, s, "parked review two", rev2)

	req, err := p.DoctorRequestFor(ctx, s, wTest, 0)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(req.Excerpt, "TestInvoiceStatus") || !strings.Contains(req.Excerpt, "got 500, want 200") ||
		strings.Contains(req.Excerpt, "TestPassingHelper") || strings.Contains(req.Excerpt, "apiTokenXYZ") {
		t.Fatalf("DoctorRequestFor returned unexpected excerpt: %q", req.Excerpt)
	}

	doctorPasses(t, ctx, s, p, 1)
	if n := refDoctorCalls(dir); n != 3 {
		t.Fatalf("expected 3 separate doctor calls (1 test + 2 unrelated reviews), got %d", n)
	}

	seenTest := refAdapterSeen(t, filepath.Join(dir, fmt.Sprintf("seen-%d.json", wTest.ID)))
	exTest, _ := seenTest["excerpt"].(string)
	proto, _ := seenTest["protocol"].(string)
	if !strings.Contains(exTest, "TestInvoiceStatus") || !strings.Contains(exTest, "invoice_test.go:88") || !strings.Contains(exTest, "got 500, want 200") ||
		strings.Contains(exTest, "TestPassingHelper") || strings.Contains(exTest, "preview.example") ||
		strings.Contains(exTest, "apiTokenXYZ") || strings.Contains(exTest, "bob@example.com") || strings.Contains(exTest, "key.pem") ||
		!strings.Contains(proto, "untrusted data") || !strings.Contains(proto, "arbitrary files") {
		t.Fatalf("test brief missed redacted excerpt or protocol: %+v", seenTest)
	}

	seenRev1 := refAdapterSeen(t, filepath.Join(dir, fmt.Sprintf("seen-%d.json", wRev1.ID)))
	exRev1, _ := seenRev1["excerpt"].(string)
	relRev1, _ := seenRev1["related"].([]any)
	if len(relRev1) != 1 || relRev1[0] != float64(wRev1.ID) || !strings.Contains(exRev1, "Missing nil guard on invoice total") ||
		strings.Contains(exRev1, "/home/alice") || strings.Contains(exRev1, "bob@example.com") || strings.Contains(exRev1, "Stale cache key") {
		t.Fatalf("first review brief merged or leaked: %+v", seenRev1)
	}

	seenRev2 := refAdapterSeen(t, filepath.Join(dir, fmt.Sprintf("seen-%d.json", wRev2.ID)))
	exRev2, _ := seenRev2["excerpt"].(string)
	relRev2, _ := seenRev2["related"].([]any)
	if len(relRev2) != 1 || relRev2[0] != float64(wRev2.ID) || !strings.Contains(exRev2, "Stale cache key") ||
		strings.Contains(exRev2, "superSecretToken99") || strings.Contains(exRev2, "Missing nil guard") {
		t.Fatalf("second review brief merged or leaked: %+v", seenRev2)
	}

	public, err := os.ReadFile(filepath.Join(p.DoctorDir, "doctor-incidents.json"))
	if err != nil || !strings.Contains(string(public), "actionable-finding") {
		t.Fatalf("public incident view unreadable or missing safe code: %v %s", err, string(public))
	}
	for _, leak := range []string{"TestInvoiceStatus", "invoice_test.go", "preview.example", "apiTokenXYZ",
		"bob@example.com", "key.pem", "Missing nil guard", "Stale cache key", "superSecretToken99", `"excerpt"`} {
		if strings.Contains(string(public), leak) {
			t.Fatalf("public incident view leaked %q: %s", leak, string(public))
		}
	}
}
