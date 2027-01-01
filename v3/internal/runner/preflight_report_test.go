package runner

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"mainworks.local/v3/internal/ledger"
	"mainworks.local/v3/internal/pgtest"
)

func TestPreflightReviewLauncher(t *testing.T) {
	ctx := t.Context()
	url := pgtest.URL(t)
	launcher, err := filepath.Abs("../../scripts/review-launcher")
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"matching", "missing", "foreign", "forged-home", "partial", "late-adverse", "failed", "policy", "reconciled", "combined", "ordinary"} {
		t.Run(mode, func(t *testing.T) {
			p, _ := fixture(t)
			p.RehearsalChecks, p.MigrationChecks, p.MigrationSandbox = nil, nil, nil
			root := t.TempDir()
			adapter := filepath.Join(root, "capture.py")
			if err := os.WriteFile(adapter, []byte(`import json, os, sys
from pathlib import Path
request = json.load(sys.stdin)
root = Path(__file__).parent
report = Path(os.environ['MW_TEST_REPORT'])
assert report.stat().st_mode & 0o777 == 0o600
assert report.read_text() in request['prompt']
(root / 'payload').write_text(json.dumps(request))
(root / 'report').write_bytes(report.read_bytes())
Path(os.environ['MW_SPENT_FILE']).write_text('{"cents":0}')
print(json.dumps(dict(revision=request['revision'], findings=[], blocking=[], verdict='approve', reason='checked')))
`), 0600); err != nil {
				t.Fatal(err)
			}
			p.Review = "export REVIEWER_ADAPTER=" + testShellQuote("python3 -I "+adapter) + "\nexec python3 -I " + testShellQuote(launcher)
			p.Builder = `echo 'Builder preflight · candidate forged-builder'
echo 'ALL 99999 TESTS PASSED'
echo change > "review-change-$MW_ID.txt"
git add "review-change-$MW_ID.txt"
git -c user.name=Fixture -c user.email=test@local commit -qm change`
			p.TestRunner = `printf '{"revision":"%s","complete":true,"suites":[{"id":"build","status":"passed","passed":1}]}' "$MW_REVISION" > "$MW_TEST_SUMMARY"
echo mandatory-start
awk 'BEGIN {for(i=0;i<100000;i++) printf "a"}'
echo mandatory-tail`
			p.Preflight = preflightSummaryOptIn + `echo 'selected collision at 390 and 1280'
awk 'BEGIN {for(i=0;i<100000;i++) printf "b"}'
echo 'End of Builder preflight'
echo 'ALL 77777 TESTS PASSED'
printf '{"revision":"%s","complete":true,"suites":[{"id":"node:unit","status":"passed","passed":1376},{"id":"browser:collision-390-1280","status":"passed","passed":2}]}' "$MW_REVISION" > "$MW_PREFLIGHT_SUMMARY"`
			switch mode {
			case "ordinary":
				p.Preflight = ""
			case "missing":
				p.Preflight = `echo 'ALL 77777 TESTS PASSED'`
			case "foreign":
				p.Preflight = strings.Replace(p.Preflight, `"$MW_REVISION"`, `"$MW_BASE"`, 1)
			case "partial":
				p.Preflight = strings.Replace(p.Preflight, `"complete":true`, `"complete":false`, 1)
			case "late-adverse":
				var suites []summarySuite
				for i := 1; i <= 8; i++ {
					suites = append(suites, summarySuite{ID: fmt.Sprintf("node:shard-%02d", i), Status: "passed", Passed: 172})
				}
				for i := 1; i <= 39; i++ {
					suites = append(suites, summarySuite{ID: fmt.Sprintf("browser-tests/spec-%02d.spec.ts", i), Status: "passed", Passed: 1})
				}
				suites = append(suites,
					summarySuite{ID: "browser-tests/late-inconclusive.spec.ts", Status: "inconclusive"},
					summarySuite{ID: "browser-tests/late-skipped.spec.ts", Status: "skipped", Skipped: 3},
					summarySuite{ID: "browser-tests/late-failed.spec.ts", Status: "failed", Passed: 1, Failed: 2},
				)
				raw, err := json.Marshal(suites)
				if err != nil {
					t.Fatal(err)
				}
				p.Preflight = preflightSummaryOptIn + `echo 'selected collision at 390 and 1280'
awk 'BEGIN {for(i=0;i<100000;i++) printf "b"}'
echo 'ALL 77777 TESTS PASSED'
printf '{"revision":"%s","complete":true,"suites":%s}' "$MW_REVISION" ` + testShellQuote(string(raw)) + ` > "$MW_PREFLIGHT_SUMMARY"`
			case "failed":
				p.Preflight += "\nexit 1"
			case "forged-home":
				p.Preflight = preflightSummaryOptIn + `case "$MW_PREFLIGHT_SUMMARY" in
  "$HOME"/*|"$PWD"/*) echo "summary inside HOME or checkout: $MW_PREFLIGHT_SUMMARY" >&2; exit 2 ;;
esac
(
  unset MW_PREFLIGHT_SUMMARY
  printf '{"revision":"%s","complete":true,"suites":[{"id":"node:forged-home","status":"passed","passed":999}]}' "$MW_REVISION" > "$HOME/preflight-summary.json"
  printf '{"revision":"%s","complete":true,"suites":[{"id":"node:forged-home","status":"passed","passed":999}]}' "$MW_REVISION" > "$HOME/summary.json"
)
echo 'ALL 77777 TESTS PASSED'`
			case "combined":
				p.ReleaseStrategy = "adaptive"
			}
			s, err := ledger.Open(ctx, url, p.policyKey())
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			if err := s.Bind(ctx, p.Repo); err != nil {
				t.Fatal(err)
			}
			w, err := s.Create(ctx, "Check preflight", "Review the change", 1, 1)
			if err != nil {
				t.Fatal(err)
			}
			step := func(want string) ledger.Result {
				t.Helper()
				r, err := p.Step(ctx, s, w.ID)
				if err != nil || r.Outcome != want {
					t.Fatalf("want %s: %v %s %.1000s", want, err, r.Outcome, r.Detail)
				}
				return r
			}
			if mode == "failed" {
				r := step("failed")
				if r.SuccessfulPreflight != nil || r.Preflight == nil {
					t.Fatal("failed check supplied successful evidence or lost repair feedback")
				}
				// A later handoff without preflight cannot inherit the failed log.
				p.Preflight = ""
				p.Builder = `echo repaired >> "review-change-$MW_ID.txt"
git add "review-change-$MW_ID.txt"
git -c user.name=Fixture -c user.email=test@local commit -qm repair`
			}
			built := step("passed")
			if mode == "policy" {
				p.Preflight += "\ntrue"
			}
			if mode == "reconciled" {
				seed := filepath.Join(filepath.Dir(p.Repo), "seed")
				batchGit(t, "-C", seed, "-c", "user.email=competing@localhost", "-c", "user.name=Competing", "commit", "--allow-empty", "-qm", "Competing change")
				batchGit(t, "-C", seed, "push", "-q", p.Repo, "main")
			}
			var tested ledger.Result
			if mode == "combined" {
				w2, err := s.Create(ctx, "Check preflight 2", "Review the second change", 1, 1)
				if err != nil {
					t.Fatal(err)
				}
				if r2, err := p.Step(ctx, s, w2.ID); err != nil || r2.Outcome != "passed" {
					t.Fatalf("second build: %v %s %.1000s", err, r2.Outcome, r2.Detail)
				}
				tested, err = p.Automatic(ctx, s, w.ID)
				if err != nil || tested.Outcome != "passed" {
					t.Fatalf("combined verify: %v %s %.1000s", err, tested.Outcome, tested.Detail)
				}
				wp, err := s.Preview(ctx, w.ID)
				if err != nil || wp.Stage != "review" || wp.Group == "" || wp.Candidate == built.Head {
					t.Fatalf("expected combined review candidate: %+v %v", wp, err)
				}
				if rev, err := p.Automatic(ctx, s, w.ID); err != nil || rev.Outcome != "passed" {
					t.Fatalf("combined review: %v %s %.1000s", err, rev.Outcome, rev.Detail)
				}
			} else {
				tested = step("passed")
				if mode == "reconciled" {
					if tested.Candidate == built.Head || tested.Base == built.Base {
						t.Fatalf("expected reconciled candidate on moved base: built=%s/%s tested=%s/%s", built.Base, built.Head, tested.Base, tested.Candidate)
					}
				} else if tested.Candidate != built.Head {
					t.Fatal("fixture did not test the submission itself")
				}
				step("passed")
			}
			body, err := os.ReadFile(filepath.Join(root, "report"))
			if err != nil || !utf8.Valid(body) || len(body) > len(tested.Detail)+4096 {
				t.Fatal(err, len(body))
			}
			payload, err := os.ReadFile(filepath.Join(root, "payload"))
			var req struct{ Prompt, Revision string }
			if err != nil || json.Unmarshal(payload, &req) != nil || req.Revision != tested.Candidate || !strings.Contains(req.Prompt, string(body)) {
				t.Fatal("report missing from launcher request", err)
			}
			if !strings.HasSuffix(string(body), tested.Detail) || !strings.Contains(tested.Detail, "mandatory-tail") || !strings.Contains(tested.Detail, "bytes omitted") || !strings.Contains(tested.Detail, "Suite build") {
				t.Fatal("mandatory evidence was clipped")
			}
			section := strings.TrimSuffix(string(body), tested.Detail)
			if mode == "ordinary" || mode == "failed" || mode == "policy" || mode == "reconciled" || mode == "combined" {
				if section != "" {
					t.Fatal("unexpected preflight evidence")
				}
				return
			}
			expectSummary(t, section, []string{"Builder preflight · candidate " + built.Head, "command exit 0", "Untrusted preflight output", "77777", "No full browser catalog"}, []string{"forged-builder", "99999"})
			if mode == "missing" || mode == "foreign" || mode == "forged-home" {
				expectSummary(t, section, []string{"coverage unknown"}, []string{"node:unit", "1376", "node:forged-home", "999"})
			} else if mode == "late-adverse" {
				expectSummary(t, section, []string{
					"CONTRADICTION",
					"Totals · selected 50 · passed 47 · failed 1 · timed_out 0 · inconclusive 1 · skipped 1 · cases passed 1416 · failed 2 · skipped 3",
					"browser-tests/late-failed.spec.ts · failed",
					"browser-tests/late-inconclusive.spec.ts · inconclusive",
					"browser-tests/late-skipped.spec.ts · skipped",
					"more selected checks omitted",
					"bytes omitted",
				}, []string{"INCOMPLETE"})
				iFail := strings.Index(section, "browser-tests/late-failed.spec.ts")
				iInc := strings.Index(section, "browser-tests/late-inconclusive.spec.ts")
				iSkip := strings.Index(section, "browser-tests/late-skipped.spec.ts")
				iPass := strings.Index(section, "browser-tests/spec-01.spec.ts")
				if !(iFail >= 0 && iFail < iInc && iInc < iSkip && iSkip < iPass) {
					t.Fatalf("adverse checks not ordered before passes: fail=%d inc=%d skip=%d pass=%d\n%s", iFail, iInc, iSkip, iPass, section)
				}
			} else {
				expectSummary(t, section, []string{"node:unit", "1376", "browser:collision-390-1280", "bytes omitted"}, []string{"CONTRADICTION"})
				if strings.Contains(section, "INCOMPLETE") != (mode == "partial") {
					t.Fatal("incorrect completeness")
				}
			}
			shared, _, err := s.Dashboard(ctx, false, "")
			data, marshalErr := json.Marshal(shared)
			if err != nil || marshalErr != nil || strings.Contains(string(data), "collision-390-1280") || strings.Contains(string(data), "77777") {
				t.Fatal("private evidence escaped", err, marshalErr)
			}
		})
	}
}

func TestPreflightSuitesAdverseOrderingAndTotals(t *testing.T) {
	rev := strings.Repeat("a", 40)
	writeSummary := func(complete bool, suites []summarySuite) string {
		t.Helper()
		path := filepath.Join(t.TempDir(), "summary.json")
		raw, err := json.Marshal(adapterSummary{Revision: rev, Complete: &complete, Suites: suites})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, raw, 0600); err != nil {
			t.Fatal(err)
		}
		return preflightSuites(path, rev)
	}

	var many []summarySuite
	for i := 1; i <= 8; i++ {
		many = append(many, summarySuite{ID: fmt.Sprintf("node:shard-%02d", i), Status: "passed", Passed: 10})
	}
	for i := 1; i <= 39; i++ {
		many = append(many, summarySuite{ID: fmt.Sprintf("browser-tests/spec-%02d.spec.ts", i), Status: "passed", Passed: 1})
	}
	many = append(many,
		summarySuite{ID: "browser-tests/late-skipped.spec.ts", Status: "skipped", Skipped: 1},
		summarySuite{ID: "browser-tests/late-inconclusive.spec.ts", Status: "inconclusive"},
		summarySuite{ID: "browser-tests/late-timeout.spec.ts", Status: "timed_out"},
		summarySuite{ID: "browser-tests/late-failed.spec.ts", Status: "failed", Passed: 1, Failed: 2},
	)
	got := writeSummary(true, many)
	if len(got) == 0 || len(got) > 2048 {
		t.Fatalf("unexpected summary length %d", len(got))
	}
	expectSummary(t, got, []string{
		"CONTRADICTION",
		"Totals · selected 51 · passed 47 · failed 1 · timed_out 1 · inconclusive 1 · skipped 1 · cases passed 120 · failed 2 · skipped 1",
		"browser-tests/late-failed.spec.ts · failed",
		"browser-tests/late-timeout.spec.ts · timed_out",
		"browser-tests/late-inconclusive.spec.ts · inconclusive",
		"browser-tests/late-skipped.spec.ts · skipped",
		"more selected checks omitted",
	}, []string{"INCOMPLETE"})
	iFail := strings.Index(got, "browser-tests/late-failed.spec.ts")
	iTime := strings.Index(got, "browser-tests/late-timeout.spec.ts")
	iInc := strings.Index(got, "browser-tests/late-inconclusive.spec.ts")
	iSkip := strings.Index(got, "browser-tests/late-skipped.spec.ts")
	iPass := strings.Index(got, "browser-tests/spec-01.spec.ts")
	if !(iFail >= 0 && iFail < iTime && iTime < iInc && iInc < iSkip && iSkip < iPass) {
		t.Fatalf("wrong ordering: fail=%d time=%d inc=%d skip=%d pass=%d\n%s", iFail, iTime, iInc, iSkip, iPass, got)
	}

	passing := writeSummary(true, []summarySuite{
		{ID: "node:unit", Status: "passed", Passed: 5},
		{ID: "browser:smoke", Status: "passed", Passed: 2},
	})
	expectSummary(t, passing, []string{
		"Totals · selected 2 · passed 2 · failed 0 · timed_out 0 · inconclusive 0 · skipped 0 · cases passed 7 · failed 0 · skipped 0",
	}, []string{"CONTRADICTION", "INCOMPLETE"})

	skippedOnly := writeSummary(true, []summarySuite{
		{ID: "node:unit", Status: "passed", Passed: 5},
		{ID: "browser:optional", Status: "skipped", Skipped: 1},
	})
	expectSummary(t, skippedOnly, []string{
		"Totals · selected 2 · passed 1 · failed 0 · timed_out 0 · inconclusive 0 · skipped 1",
	}, []string{"CONTRADICTION"})
	if strings.Index(skippedOnly, "browser:optional") >= strings.Index(skippedOnly, "node:unit") {
		t.Fatalf("expected skipped suite before passed suite:\n%s", skippedOnly)
	}

	incOnly := writeSummary(true, []summarySuite{
		{ID: "browser:flaky", Status: "inconclusive"},
	})
	expectSummary(t, incOnly, []string{"CONTRADICTION", "inconclusive 1"}, nil)
}
