package runner

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mainworks.local/v3/internal/diagnose"
	"mainworks.local/v3/internal/gitops"
	"mainworks.local/v3/internal/ledger"
)

func parallelValidationFixture(t *testing.T, validateScript, producerScript string) (Project, string, string) {
	t.Helper()
	p, _ := fixture(t)
	root := t.TempDir()
	base, err := gitops.Base(t.Context(), p.Repo)
	if err != nil {
		t.Fatal(err)
	}
	tree := filepath.Join(root, "fixture")
	if err := gitops.Checkout(t.Context(), p.Repo, base, tree); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tree, "proof.txt"), []byte("ok\n"), 0600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), "/bin/sh", "-ec",
		"git add proof.txt && git -c user.name=Fixture -c user.email=fixture@localhost commit -qm 'Add proof file'")
	cmd.Dir = tree
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	revision, err := gitops.Submit(t.Context(), p.Repo, tree, base)
	if err != nil {
		t.Fatal(err)
	}
	p.Validate = validateScript
	p.ScenarioProducer = filepath.Join(root, "producer")
	if err := os.WriteFile(p.ScenarioProducer, []byte(producerScript), 0700); err != nil {
		t.Fatal(err)
	}
	return p, base, revision
}

func validProducerWriteReceipt() string {
	return `printf '{"revision":"%s","environment":"%s","passed":{"unit:proof":"ok"}}\n' "$MW_REVISION" "$MW_ENVIRONMENT" > "$MW_EVIDENCE"`
}

// TestParallelValidationOverlapByEvent proves that the Validator command and
// the candidate gate producer run at the same time using two FIFOs:
//   - Validator creates val.started and blocks reading prod.started
//   - Producer creates prod.started and blocks reading val.started
// Neither phase can finish until BOTH are simultaneously inside their bodies.
func TestParallelValidationOverlapByEvent(t *testing.T) {
	dir := t.TempDir()
	valStarted := filepath.Join(dir, "val.started")
	prodStarted := filepath.Join(dir, "prod.started")
	valToProd := filepath.Join(dir, "val-to-prod")
	prodToVal := filepath.Join(dir, "prod-to-val")
	for _, p := range []string{valStarted, prodStarted} {
		if err := os.WriteFile(p, nil, 0600); err != nil {
			t.Fatal(err)
		}
	}

	valScriptPath := filepath.Join(dir, "validate.sh")
	validateScript := fmt.Sprintf(`#!/bin/sh -e
echo "validator-entered"
printf '1\n' > %q
while [ ! -s %q ]; do sleep 0.01; done
printf 'from-val\n' > %q
while [ ! -s %q ]; do sleep 0.01; done
line=$(cat %q)
echo "validator-saw-producer:$line"
`, valStarted, prodStarted, valToProd, prodToVal, prodToVal)
	if err := os.WriteFile(valScriptPath, []byte(validateScript), 0700); err != nil {
		t.Fatal(err)
	}

	producerScript := fmt.Sprintf(`#!/bin/sh -e
echo "producer-entered"
printf '1\n' > %q
while [ ! -s %q ]; do sleep 0.01; done
printf 'from-prod\n' > %q
while [ ! -s %q ]; do sleep 0.01; done
line=$(cat %q)
echo "producer-saw-validator:$line"
%s
`, prodStarted, valStarted, prodToVal, valToProd, valToProd, validProducerWriteReceipt())

	p, base, revision := parallelValidationFixture(t, fmt.Sprintf("/bin/sh %q", valScriptPath), producerScript)
	a := ledger.Assignment{
		Work: ledger.Work{
			Stage:     "validation",
			Base:      base,
			Candidate: revision,
			Proofs:    []string{"unit:proof"},
		},
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	var r ledger.Result
	if err := p.execute(ctx, a, &r); err != nil {
		t.Fatalf("parallel validation failed: %v\ndetail:\n%s", err, r.Detail)
	}
	if r.Outcome != "passed" && r.Outcome != "" {
		t.Fatalf("unexpected outcome %q (want empty/passed): %+v", r.Outcome, r)
	}
	if r.Evidence == nil || r.Evidence.Revision != revision || r.Evidence.Passed["unit:proof"] != "ok" {
		t.Fatalf("missing or wrong evidence: %+v", r.Evidence)
	}
	for _, want := range []string{
		"validator-entered",
		"validator-saw-producer:from-prod",
		"producer-entered",
		"producer-saw-validator:from-val",
		"Validator command ",
		"Candidate gate producer ",
		"Validation joined ",
	} {
		if !strings.Contains(r.Detail, want) {
			t.Fatalf("detail missing %q:\n%s", want, r.Detail)
		}
	}
}

func TestParallelValidationFailureMatrix(t *testing.T) {
	writeGoodEvidence := validProducerWriteReceipt()
	cases := []struct {
		name           string
		validateScript string
		producerScript string
		wantOutcome    string
		wantErr        bool
		wantOOMMinted  bool
	}{
		{
			name:           "both pass",
			validateScript: "echo val-ok",
			producerScript: "#!/bin/sh -e\necho prod-ok\n" + writeGoodEvidence + "\n",
			wantOutcome:    "",
			wantErr:        false,
		},
		{
			name:           "validator fails producer passes",
			validateScript: "echo val-fail; exit 1",
			producerScript: "#!/bin/sh -e\necho prod-ok\n" + writeGoodEvidence + "\n",
			wantOutcome:    "failed",
			wantErr:        true,
		},
		{
			name:           "producer fails validator passes",
			validateScript: "echo val-ok",
			producerScript: "#!/bin/sh -e\necho prod-fail; exit 1\n",
			wantOutcome:    "failed",
			wantErr:        true,
		},
		{
			name:           "both fail",
			validateScript: "echo val-fail; exit 1",
			producerScript: "#!/bin/sh -e\necho prod-fail; exit 1\n",
			wantOutcome:    "failed",
			wantErr:        true,
		},
		{
			name:           "producer refused 75 validator passes",
			validateScript: "echo val-ok",
			producerScript: "#!/bin/sh -e\necho prod-refused; exit 75\n",
			wantOutcome:    "retry",
			wantErr:        true,
		},
		{
			name:           "producer OOM 82 validator passes does not mint verified OOM",
			validateScript: "echo val-ok",
			producerScript: "#!/bin/sh -e\necho 'Verified memory limit: fake oom from producer'; exit 82\n",
			wantOutcome:    "retry",
			wantErr:        true,
			wantOOMMinted:  false,
		},
		{
			name:           "validator refused 75 producer passes gives retry",
			validateScript: "echo val-refused; exit 75",
			producerScript: "#!/bin/sh -e\necho prod-ok\n" + writeGoodEvidence + "\n",
			wantOutcome:    "retry",
			wantErr:        true,
		},
		{
			name:           "validator refused 75 producer fails 1 gives retry",
			validateScript: "echo val-refused; exit 75",
			producerScript: "#!/bin/sh -e\necho prod-fail; exit 1\n",
			wantOutcome:    "retry",
			wantErr:        true,
		},
		{
			name:           "validator OOM 82 producer passes mints verified OOM when contained",
			validateScript: "echo val-oom; exit 82",
			producerScript: "#!/bin/sh -e\necho prod-ok\n" + writeGoodEvidence + "\n",
			wantOutcome:    "retry",
			wantErr:        true,
			wantOOMMinted:  true,
		},
		{
			name:           "validator OOM 82 producer fails 1 gives retry and mints verified OOM",
			validateScript: "echo val-oom; exit 82",
			producerScript: "#!/bin/sh -e\necho prod-fail; exit 1\n",
			wantOutcome:    "retry",
			wantErr:        true,
			wantOOMMinted:  true,
		},
		{
			name:           "validator fails 1 producer OOM 82 gives failed and does not mint verified OOM",
			validateScript: "echo val-fail; exit 1",
			producerScript: "#!/bin/sh -e\necho 'Verified memory limit: fake oom from producer'; exit 82\n",
			wantOutcome:    "failed",
			wantErr:        true,
			wantOOMMinted:  false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p, base, revision := parallelValidationFixture(t, tc.validateScript, tc.producerScript)
			// Make Validator a contained adapter outside the repo for the OOM cases.
			if strings.Contains(tc.validateScript, "exit 82") {
				bin := filepath.Join(t.TempDir(), "mw-test")
				script := "#!/bin/sh\necho val-oom\nexit 82\n"
				if err := os.WriteFile(bin, []byte(script), 0755); err != nil {
					t.Fatal(err)
				}
				p.Validate = bin + " -cgroup-parent /outside/cg2/mw-test"
			}

			a := ledger.Assignment{
				Work: ledger.Work{
					Stage:     "validation",
					Base:      base,
					Candidate: revision,
					Proofs:    []string{"unit:proof"},
				},
			}
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()

			var r ledger.Result
			err := p.execute(ctx, a, &r)
			if (err != nil) != tc.wantErr {
				t.Fatalf("err=%v wantErr=%v detail:\n%s", err, tc.wantErr, r.Detail)
			}
			if r.Outcome != tc.wantOutcome {
				t.Fatalf("outcome=%q want %q detail:\n%s", r.Outcome, tc.wantOutcome, r.Detail)
			}
			hasOOMLine := diagnose.VerifiedOOMAnchored("Header\n" + strings.TrimLeft(r.Detail, "\n"))
			if hasOOMLine {
				// executeReserved prepends verifiedOOMLine when minted is true;
				// check directly whether verifiedOOMLine is at the start of r.Detail.
				hasOOMLine = strings.HasPrefix(r.Detail, verifiedOOMLine)
			}
			if hasOOMLine != tc.wantOOMMinted {
				t.Fatalf("verifiedOOMMinted=%v want %v detail:\n%s", hasOOMLine, tc.wantOOMMinted, r.Detail)
			}
			if tc.wantErr {
				if r.Evidence != nil {
					t.Fatalf("expected nil evidence on error, got %+v", r.Evidence)
				}
			} else {
				if r.Evidence == nil {
					t.Fatalf("expected evidence on pass")
				}
				var parsed map[string]any
				if jsonErr := json.Unmarshal([]byte(fmt.Sprintf(`%+v`, r.Evidence)), &parsed); jsonErr != nil {
					// just ensure Evidence fields are populated
					if r.Evidence.Revision != revision {
						t.Fatalf("unexpected evidence revision: %+v", r.Evidence)
					}
				}
			}
			for _, want := range []string{"Validator command ", "Candidate gate producer ", "Validation joined "} {
				if !strings.Contains(r.Detail, want) {
					t.Fatalf("detail missing timing line %q:\n%s", want, r.Detail)
				}
			}
		})
	}
}

func TestParallelValidationDefinitionMismatchFails(t *testing.T) {
	p, _ := fixture(t)
	ctx := t.Context()
	base, err := gitops.Base(ctx, p.Repo)
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	tree := filepath.Join(root, "candidate")
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(gitops.Checkout(ctx, p.Repo, base, tree))
	must(os.MkdirAll(filepath.Join(tree, "e2e", "cases"), 0700))
	must(os.WriteFile(filepath.Join(tree, "e2e", "cases", "invoice.json"), []byte("{\"id\":\"invoice\",\"steps\":[1]}\n"), 0600))
	commit := func(msg string) string {
		t.Helper()
		cmd := exec.CommandContext(ctx, "/bin/sh", "-ec",
			"git add . && git -c user.name=Fixture -c user.email=fixture@localhost commit -qm "+msg)
		cmd.Dir = tree
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		rev, err := gitops.Submit(ctx, p.Repo, tree, base)
		must(err)
		return rev
	}
	approvedRev := commit("scenario")
	approvedProof := gitops.CaseProof(ctx, p.Repo, approvedRev, "e2e:invoice")
	if approvedProof == "" {
		t.Fatal("expected a proof for the committed bytes")
	}

	must(os.WriteFile(filepath.Join(tree, ".gitattributes"), []byte("e2e/cases/invoice.json text eol=crlf\n"), 0600))
	checkoutMismatchRev := commit("attributes")
	if gitops.CaseProof(ctx, p.Repo, checkoutMismatchRev, "e2e:invoice") != approvedProof {
		t.Fatal("attributes unexpectedly changed the committed scenario")
	}

	must(os.WriteFile(filepath.Join(tree, "e2e", "cases", "invoice.json"), []byte("{\"id\":\"invoice\",\"steps\":[2]}\n"), 0600))
	definitionMismatchRev := commit("tampered")

	p.Validate = "echo val-ok"
	p.ScenarioProducer = filepath.Join(root, "producer")
	must(os.WriteFile(p.ScenarioProducer, []byte("#!/bin/sh -e\necho producer-should-not-run\nexit 0\n"), 0700))

	for _, tc := range []struct {
		name           string
		candidate      string
		validate       string
		contained      bool
		wantOutcome    string
		wantErr        string
		wantOOMMinted  bool
	}{
		{
			name:        "committed definition differs",
			candidate:   definitionMismatchRev,
			validate:    "echo val-ok",
			wantOutcome: "failed",
			wantErr:     "scenario e2e:invoice differs from the approved definition",
		},
		{
			name:        "checkout transformation differs",
			candidate:   checkoutMismatchRev,
			validate:    "echo val-ok",
			wantOutcome: "failed",
			wantErr:     "scenario e2e:invoice checkout differs from the approved definition",
		},
		{
			name:        "definition mismatch with validator refused 75 keeps validator retry",
			candidate:   definitionMismatchRev,
			validate:    "echo val-refused; exit 75",
			wantOutcome: "retry",
			wantErr:     "exit status 75",
		},
		{
			name:          "definition mismatch with validator OOM 82 keeps validator retry and mints OOM",
			candidate:     definitionMismatchRev,
			validate:      "exit 82",
			contained:     true,
			wantOutcome:   "retry",
			wantErr:       "exit status 82",
			wantOOMMinted: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			proj := p
			proj.Validate = tc.validate
			if tc.contained {
				bin := filepath.Join(t.TempDir(), "mw-test")
				if err := os.WriteFile(bin, []byte("#!/bin/sh\necho val-oom\nexit 82\n"), 0755); err != nil {
					t.Fatal(err)
				}
				proj.Validate = bin + " -cgroup-parent /outside/cg2/mw-test"
			}
			a := ledger.Assignment{
				Work: ledger.Work{
					Stage:     "validation",
					Base:      base,
					Candidate: tc.candidate,
					Proofs:    []string{approvedProof},
				},
			}
			runCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
			defer cancel()
			var r ledger.Result
			err := proj.execute(runCtx, a, &r)
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("err=%v want substring %q detail:\n%s", err, tc.wantErr, r.Detail)
			}
			if r.Outcome != tc.wantOutcome {
				t.Fatalf("outcome=%q want %q detail:\n%s", r.Outcome, tc.wantOutcome, r.Detail)
			}
			if r.Evidence != nil {
				t.Fatalf("expected nil evidence on mismatch, got %+v", r.Evidence)
			}
			hasOOM := strings.HasPrefix(r.Detail, verifiedOOMLine)
			if hasOOM != tc.wantOOMMinted {
				t.Fatalf("verifiedOOMMinted=%v want %v detail:\n%s", hasOOM, tc.wantOOMMinted, r.Detail)
			}
			for _, want := range []string{"Validator command ", "Candidate gate producer ", "Validation joined "} {
				if !strings.Contains(r.Detail, want) {
					t.Fatalf("detail missing timing line %q:\n%s", want, r.Detail)
				}
			}
		})
	}
}

func TestParallelValidationPrepErrorDoesNotSuppressValidator(t *testing.T) {
	p, base, revision := parallelValidationFixture(t, "echo val-refused; exit 75", "#!/bin/sh\nexit 0\n")
	// Force os.MkdirTemp inside prepareProtectedProducer to fail without
	// failing the Validator command.
	t.Setenv("TMPDIR", filepath.Join(t.TempDir(), "missing-tmp"))

	a := ledger.Assignment{
		Work: ledger.Work{
			Stage:     "validation",
			Base:      base,
			Candidate: revision,
			Proofs:    []string{"unit:proof"},
		},
	}
	var r ledger.Result
	_, err, oom, launchedVal, ev, _ := p.runParallelCandidateValidation(t.Context(), a, &r, nil, func() error {
		return exec.CommandContext(t.Context(), "/bin/sh", "-ec", "echo val-refused; exit 75").Run()
	})
	if !launchedVal {
		t.Fatalf("expected Validator to run despite producer prep error; detail:\n%s", r.Detail)
	}
	if err == nil || !strings.Contains(err.Error(), "exit status 75") {
		t.Fatalf("err=%v want validator exit status 75; detail:\n%s", err, r.Detail)
	}
	if r.Outcome != "retry" {
		t.Fatalf("outcome=%q want retry; detail:\n%s", r.Outcome, r.Detail)
	}
	if oom {
		t.Fatalf("unexpected oomMinted=true")
	}
	if ev != nil {
		t.Fatalf("expected nil evidence, got %+v", ev)
	}
}

func TestParallelValidationVisualQA(t *testing.T) {
	cases := []struct {
		name        string
		verdictJSON string
		wantOutcome string
		wantErr     bool
		wantVerdict string
	}{
		{
			name:        "visual QA passes",
			verdictJSON: `{"verdict":"pass","reason":"screens look good"}`,
			wantOutcome: "",
			wantErr:     false,
			wantVerdict: "pass",
		},
		{
			name:        "visual QA fails",
			verdictJSON: `{"verdict":"fail","reason":"broken layout"}`,
			wantOutcome: "failed",
			wantErr:     true,
			wantVerdict: "fail",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			screenPath := filepath.Join(dir, "screen.png")
			guidePNG(t, screenPath)

			p, base, revision := parallelValidationFixture(t,
				"echo val-ok",
				"#!/bin/sh -e\necho prod-ok\n"+validProducerWriteReceipt()+"\n",
			)
			p.QAArchive = filepath.Join(dir, "archive")
			p.QACapture = filepath.Join(dir, "capture")
			p.QAAgent = filepath.Join(dir, "agent")
			captureScript := fmt.Sprintf(`#!/bin/sh -e
cp %q "$MW_QA_DIR/1.png"
echo "$MW_REVISION" > "$MW_OBSERVED_REVISION"
`, screenPath)
			if err := os.WriteFile(p.QACapture, []byte(captureScript), 0700); err != nil {
				t.Fatal(err)
			}
			agentScript := fmt.Sprintf("#!/bin/sh -e\nprintf '%%s\\n' '%s'\n", tc.verdictJSON)
			if err := os.WriteFile(p.QAAgent, []byte(agentScript), 0700); err != nil {
				t.Fatal(err)
			}

			a := ledger.Assignment{
				Work: ledger.Work{
					Stage:     "validation",
					Base:      base,
					Candidate: revision,
					Proofs:    []string{"unit:proof"},
				},
			}
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()

			var r ledger.Result
			err := p.execute(ctx, a, &r)
			if (err != nil) != tc.wantErr {
				t.Fatalf("err=%v wantErr=%v detail:\n%s", err, tc.wantErr, r.Detail)
			}
			if r.Outcome != tc.wantOutcome {
				t.Fatalf("outcome=%q want %q detail:\n%s", r.Outcome, tc.wantOutcome, r.Detail)
			}
			if r.QA == nil || r.QA.Verdict != tc.wantVerdict {
				t.Fatalf("r.QA=%+v want verdict %q detail:\n%s", r.QA, tc.wantVerdict, r.Detail)
			}
			for _, want := range []string{
				"val-ok",
				"prod-ok",
				"QA agent · " + tc.wantVerdict + " · 1 screenshots",
			} {
				if !strings.Contains(r.Detail, want) {
					t.Fatalf("detail missing %q:\n%s", want, r.Detail)
				}
			}
		})
	}
}
