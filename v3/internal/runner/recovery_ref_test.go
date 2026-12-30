package runner

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"mainworks.local/v3/internal/gitops"
	"mainworks.local/v3/internal/ledger"
	"mainworks.local/v3/internal/pgtest"
)

// Build the synthetic apiKey assignment at runtime so the committed test
// source stays clean while still exercising privateData.
func syntheticMailboxAPIKeyLine() (string, string) {
	val := strings.Repeat("mailbox", 2) + "99"
	line := "  " + strings.Join([]string{"apiKey", `"` + val + `"`}, ": ") + ",\n"
	return line, val
}

func commitFilesOnMain(t *testing.T, repo string, files map[string]string, remove ...string) string {
	t.Helper()
	ctx := t.Context()
	base, err := gitops.Base(ctx, repo)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "work")
	if err := gitops.Checkout(ctx, repo, base, dir); err != nil {
		t.Fatal(err)
	}
	for _, name := range remove {
		if err := os.Remove(filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	for name, content := range files {
		full := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(full), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	runGit := func(args ...string) {
		t.Helper()
		cmd := exec.CommandContext(ctx, "git", args...)
		cmd.Dir = dir
		cmd.Env = []string{
			"PATH=" + os.Getenv("PATH"),
			"LC_ALL=C",
			"GIT_CONFIG_NOSYSTEM=1",
			"GIT_CONFIG_GLOBAL=/dev/null",
		}
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	runGit("add", "-A")
	runGit("-c", "user.email=test@local", "-c", "user.name=test", "commit", "-qm", "fixture update")
	runGit("push", repo, "HEAD:refs/heads/main")
	next, err := gitops.Base(ctx, repo)
	if err != nil {
		t.Fatal(err)
	}
	return next
}

func TestBaseRefFixturePrivacy(t *testing.T) {
	source, err := os.ReadFile("recovery_ref_test.go")
	if err != nil {
		t.Fatal(err)
	}
	if privateData.Match(source) {
		t.Fatal("recovery_ref_test.go contains a possible credential")
	}
	if line, _ := syntheticMailboxAPIKeyLine(); !privateData.MatchString(line) {
		t.Fatal("runtime fixture no longer exercises privateData")
	}
}

func TestPreflightFailedResumeKeepsSafeFixtureEdit(t *testing.T) {
	ctx := t.Context()
	p, key := fixture(t)
	apiLine, secretVal := syntheticMailboxAPIKeyLine()
	origFixture := "export const mailbox = {\n" + apiLine + "  sender: \"alice@example.test\",\n};\n"
	wantFixture := "export const mailbox = {\n" + apiLine + "  sender: \"bob@example.test\",\n};\n"
	commitFilesOnMain(t, p.Repo, map[string]string{
		"mailbox.fixture.ts": origFixture,
	})

	s, err := ledger.Open(ctx, pgtest.URL(t), key)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	w, err := s.Create(ctx, "Switch sender", "Update mailbox sender selection", 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	step := func(outcome, stage string) ledger.Work {
		t.Helper()
		r, err := p.Step(ctx, s, w.ID)
		if err != nil || r.Outcome != outcome {
			t.Fatalf("want %s, got %s: %v %s", outcome, r.Outcome, err, r.Detail)
		}
		got, err := s.Preview(ctx, w.ID)
		if err != nil || got.Stage != stage || got.Owner != "" {
			t.Fatalf("want unowned %s, got %+v: %v", stage, got, err)
		}
		return got
	}
	const commit = `
git add -A
git -c user.email=test@local -c user.name=test commit -qm attempt`
	p.BuilderAccounts = []string{"builder"}
	p.ReviewAccounts = []string{"builder", "independent"}
	p.Preflight = `if test ! -f preflight.ok; then
  echo 'companion.ts:1: error TS2304: missing preflight.ok' >&2
  exit 1
fi`
	p.Builder = `set -eu
printf '%s' ` + testShellQuote(wantFixture) + ` > mailbox.fixture.ts
echo 'export const selected = "bob";' > companion.ts` + commit

	// Attempt 1 fails preflight; edits must be captured without persisting matched bytes.
	step("failed", "rework")
	rawCheckpoint, err := os.ReadFile(filepath.Join(p.recovery(w.ID), "checkpoint.json"))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(rawCheckpoint, []byte(secretVal)) || privateData.Match(rawCheckpoint) {
		t.Fatalf("persisted checkpoint leaked matched bytes: %s", rawCheckpoint)
	}
	var c checkpoint
	if err := json.Unmarshal(rawCheckpoint, &c); err != nil || c.Active {
		t.Fatalf("unexpected checkpoint: %v %s", err, rawCheckpoint)
	}
	var sawFixture, sawCompanion bool
	for _, e := range c.Edits {
		switch e.Name {
		case "mailbox.fixture.ts":
			sawFixture = true
			if e.Ref == nil || len(e.Data) != 0 {
				t.Fatalf("expected ref edit for mailbox.fixture.ts, got %+v", e)
			}
		case "companion.ts":
			sawCompanion = true
			if e.Ref != nil || string(e.Data) != "export const selected = \"bob\";\n" {
				t.Fatalf("unexpected companion edit: %+v", e)
			}
		}
	}
	if !sawFixture || !sawCompanion {
		t.Fatalf("missing expected edits in checkpoint: %+v", c.Edits)
	}

	// Attempt 2 resumes with both edits and the unchanged apiKey line intact.
	p.Builder = `set -eu
test "$MW_RESUMED" = 1
case "$MW_REASON" in *"missing preflight.ok"*) ;; *) exit 1 ;; esac
test "$(cat mailbox.fixture.ts)" = ` + testShellQuote(strings.TrimSuffix(wantFixture, "\n")) + `
test "$(cat companion.ts)" = 'export const selected = "bob";'
echo ok > preflight.ok` + commit
	p.TestRunner = `set -eu
test "$(cat mailbox.fixture.ts)" = ` + testShellQuote(strings.TrimSuffix(wantFixture, "\n")) + `
test "$(cat companion.ts)" = 'export const selected = "bob";'`
	p.Review = `set -eu
test "$MW_ACCOUNT" = independent || exit 75
test "$(cat mailbox.fixture.ts)" = ` + testShellQuote(strings.TrimSuffix(wantFixture, "\n")) + `
test "$(cat companion.ts)" = 'export const selected = "bob";'`

	submitted := step("passed", "queued")
	if submitted.Head == "" {
		t.Fatal("expected submitted head")
	}
	step("passed", "review")
	step("passed", "validation")
}

func TestBaseRefRejectsNewEditedCopiedMovedAndCrossLinePrivateData(t *testing.T) {
	ctx := t.Context()
	p, _ := fixture(t)
	apiLine, secretVal := syntheticMailboxAPIKeyLine()
	otherVal := strings.Repeat("otherval", 2) + "77"
	otherAPILine := "  " + strings.Join([]string{"apiKey", `"` + otherVal + `"`}, ": ") + ",\n"
	baseFixture := "export const mailbox = {\n" +
		"  a: 1,\n" +
		"  b: 2,\n" +
		"  c: 3,\n" +
		"  d: 4,\n" +
		apiLine +
		"  sender: \"alice@example.test\",\n" +
		"};\n"
	crossBase := "export const split = {\n  " + "apiKey" + ":\n  ok,\n};\n"
	commitFilesOnMain(t, p.Repo, map[string]string{
		"mailbox.fixture.ts": baseFixture,
		"cross.fixture.ts":   crossBase,
		"secret_fixture.ts":  baseFixture,
	})

	cases := []struct {
		name     string
		file     string
		modified string
	}{
		{
			name:     "new_private_line",
			file:     "mailbox.fixture.ts",
			modified: baseFixture + otherAPILine,
		},
		{
			name:     "edited_private_line",
			file:     "mailbox.fixture.ts",
			modified: strings.Replace(baseFixture, apiLine, otherAPILine, 1),
		},
		{
			name:     "copied_private_line",
			file:     "mailbox.fixture.ts",
			modified: strings.Replace(baseFixture, "  sender: \"alice@example.test\",\n", apiLine+"  sender: \"bob@example.test\",\n", 1),
		},
		{
			name: "moved_private_line",
			file: "mailbox.fixture.ts",
			modified: "export const mailbox = {\n" +
				apiLine +
				"  a: 1,\n" +
				"  b: 2,\n" +
				"  c: 3,\n" +
				"  d: 4,\n" +
				"  sender: \"alice@example.test\",\n" +
				"};\n",
		},
		{
			name:     "cross_line_smuggle",
			file:     "cross.fixture.ts",
			modified: "export const split = {\n  " + "apiKey" + ":\n  " + otherVal + ",\n};\n",
		},
		{
			name:     "untracked_private_file",
			file:     "new.fixture.ts",
			modified: "export const added = {\n" + apiLine + "};\n",
		},
		{
			name:     "private_filename_tracked",
			file:     "secret_fixture.ts",
			modified: strings.Replace(baseFixture, "alice@example.test", "bob@example.test", 1),
		},
	}

	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a := ledger.Assignment{Work: ledger.Work{ID: int64(100 + i), Title: tc.name, Criteria: "omit", Stage: "building", Epoch: 1}}
			c, _, err := p.prepare(ctx, a)
			if err != nil {
				t.Fatal(err)
			}
			root := p.recovery(a.ID)
			if err := os.WriteFile(filepath.Join(root, "tree", tc.file), []byte(tc.modified), 0600); err != nil {
				t.Fatal(err)
			}
			if err := c.capture(ctx, p.Repo, root); err != nil {
				t.Fatal(err)
			}
			raw, err := os.ReadFile(filepath.Join(root, "checkpoint.json"))
			if err != nil {
				t.Fatal(err)
			}
			if bytes.Contains(raw, []byte(secretVal)) || bytes.Contains(raw, []byte(otherVal)) || privateData.Match(raw) {
				t.Fatalf("checkpoint leaked private bytes: %s", raw)
			}
			var saved checkpoint
			if err := json.Unmarshal(raw, &saved); err != nil {
				t.Fatal(err)
			}
			if len(saved.Edits) != 0 {
				t.Fatalf("expected file %s to be omitted, got %+v", tc.file, saved.Edits)
			}
		})
	}
}

func TestBaseRefFailsClosedOnVerificationErrors(t *testing.T) {
	ctx := t.Context()
	p, _ := fixture(t)
	apiLine, _ := syntheticMailboxAPIKeyLine()
	origFixture := "export const mailbox = {\n" + apiLine + "  sender: \"alice@example.test\",\n};\n"
	editedFixture := "export const mailbox = {\n" + apiLine + "  sender: \"bob@example.test\",\n};\n"
	commitFilesOnMain(t, p.Repo, map[string]string{"mailbox.fixture.ts": origFixture})

	a := ledger.Assignment{Work: ledger.Work{ID: 201, Title: "Verify", Criteria: "Fail closed", Stage: "building", Epoch: 2}}
	c, _, err := p.prepare(ctx, a)
	if err != nil {
		t.Fatal(err)
	}
	root := p.recovery(a.ID)
	if err := os.WriteFile(filepath.Join(root, "tree", "mailbox.fixture.ts"), []byte(editedFixture), 0600); err != nil {
		t.Fatal(err)
	}
	if err := c.capture(ctx, p.Repo, root); err != nil {
		t.Fatal(err)
	}
	validBytes, err := os.ReadFile(filepath.Join(root, "checkpoint.json"))
	if err != nil {
		t.Fatal(err)
	}

	cloneCheckpoint := func(t *testing.T) checkpoint {
		t.Helper()
		var cp checkpoint
		if err := json.Unmarshal(validBytes, &cp); err != nil || len(cp.Edits) != 1 || cp.Edits[0].Ref == nil {
			t.Fatalf("invalid baseline checkpoint: %v %+v", err, cp)
		}
		return cp
	}

	missingOID := strings.Repeat("a", 40)
	badCases := []struct {
		name   string
		mutate func(*checkpoint)
	}{
		{"missing_base", func(cp *checkpoint) {
			cp.Base = missingOID
			cp.Edits[0].Ref.Base = missingOID
			cp.Edits[0].Ref.Tree = missingOID
		}},
		{"wrong_brief", func(cp *checkpoint) { cp.Edits[0].Ref.Brief = "other" }},
		{"wrong_epoch", func(cp *checkpoint) { cp.Edits[0].Ref.Epoch = cp.Epoch + 1 }},
		{"wrong_binding", func(cp *checkpoint) {
			cp.Binding = &scratchBinding{Brief: cp.Brief, Base: cp.Base, Epoch: cp.Epoch + 9}
		}},
		{"tampered_blob_digest", func(cp *checkpoint) { cp.Edits[0].Ref.BlobSHA256 = strings.Repeat("0", 64) }},
		{"tampered_line_digest", func(cp *checkpoint) { cp.Edits[0].Ref.Ops[0].Digest = strings.Repeat("0", 64) }},
		{"out_of_order_keep", func(cp *checkpoint) {
			ops := cp.Edits[0].Ref.Ops
			cp.Edits[0].Ref.Ops = append(ops, ops[0])
		}},
		{"private_filename", func(cp *checkpoint) { cp.Edits[0].Name = ".env.local" }},
		{"tampered_insert_private", func(cp *checkpoint) {
			cp.Edits[0].Ref.Ops[1].Lines = []string{apiLine}
		}},
	}

	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			cp := cloneCheckpoint(t)
			tc.mutate(&cp)
			dst := filepath.Join(t.TempDir(), "tree")
			if err := os.MkdirAll(dst, 0700); err != nil {
				t.Fatal(err)
			}
			if err := cp.restore(ctx, p.Repo, root, dst); err == nil {
				t.Fatalf("expected restore to fail closed for %s", tc.name)
			}
			if _, err := os.Stat(filepath.Join(dst, cp.Edits[0].Name)); !os.IsNotExist(err) {
				t.Fatalf("failed restore wrote target file: %v", err)
			}
		})
	}
}

func TestBaseRefMovingMainConflict(t *testing.T) {
	ctx := t.Context()
	p, _ := fixture(t)
	apiLine, _ := syntheticMailboxAPIKeyLine()
	baseFixture := "export const mailbox = {\n" + apiLine + "  sender: \"alice@example.test\",\n};\n"
	bobFixture := "export const mailbox = {\n" + apiLine + "  sender: \"bob@example.test\",\n};\n"
	charlieFixture := "export const mailbox = {\n" + apiLine + "  sender: \"charlie@example.test\",\n};\n"
	base1 := commitFilesOnMain(t, p.Repo, map[string]string{"mailbox.fixture.ts": baseFixture})

	a := ledger.Assignment{Work: ledger.Work{ID: 301, Title: "Conflict", Criteria: "Handle moving main", Stage: "building", Epoch: 1}}
	c, _, err := p.prepare(ctx, a)
	if err != nil {
		t.Fatal(err)
	}
	root := p.recovery(a.ID)
	if err := os.WriteFile(filepath.Join(root, "tree", "mailbox.fixture.ts"), []byte(bobFixture), 0600); err != nil {
		t.Fatal(err)
	}
	if err := c.capture(ctx, p.Repo, root); err != nil {
		t.Fatal(err)
	}

	// Advance main with a conflicting edit on the sender line.
	base2 := commitFilesOnMain(t, p.Repo, map[string]string{"mailbox.fixture.ts": charlieFixture})
	a.Epoch++
	resumed, ok, err := p.prepare(ctx, a)
	if err != nil || !ok {
		t.Fatalf("resume on moving main failed: %v %v", err, ok)
	}
	if resumed.Base != base2 || resumed.ScratchConflict == "" || !slices.Contains(resumed.Conflicts, "mailbox.fixture.ts") {
		t.Fatalf("expected conflict on moving main, got %+v (base1=%s base2=%s)", resumed, base1, base2)
	}
	got, err := os.ReadFile(filepath.Join(root, "tree", "mailbox.fixture.ts"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(got)
	if !strings.Contains(text, apiLine) || !strings.Contains(text, "bob@example.test") || !strings.Contains(text, "charlie@example.test") || !strings.Contains(text, "<<<<<<<") {
		t.Fatalf("unexpected conflicted fixture contents:\n%s", text)
	}
}

func TestBaseRefNativeScratchStaysRestrictive(t *testing.T) {
	root := t.TempDir()
	apiLine, _ := syntheticMailboxAPIKeyLine()
	data := []byte("export const mailbox = {\n" + apiLine + "  sender: \"bob@example.test\",\n};\n")
	sum := sha256.Sum256(data)
	b := scratchBinding{Project: "/repo", Work: 1, Brief: "b", Base: strings.Repeat("1", 40), Epoch: 1}
	if err := writeScratchBinding(root, b); err != nil {
		t.Fatal(err)
	}
	export := scratchExport{
		Version:  1,
		Binding:  b,
		Complete: true,
		Files:    []scratchFile{{Name: "mailbox.fixture.ts", Data: data, SHA256: hex.EncodeToString(sum[:])}},
	}
	raw, err := json.Marshal(export)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(scratchDir(root), "snapshot.json"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	edits, _ := readScratchExport(root, b, scratchLimit)
	if len(edits) != 0 {
		t.Fatalf("native scratch must still omit privateData-matching files, got %+v", edits)
	}
}
