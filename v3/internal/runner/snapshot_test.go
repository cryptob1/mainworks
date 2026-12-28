package runner

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mainworks.local/v3/internal/ledger"
)

func scratchSum(data []byte) string {
	s := sha256.Sum256(data)
	return hex.EncodeToString(s[:])
}

func scratchAdapter(t *testing.T) string {
	t.Helper()
	path, err := filepath.Abs("../../scripts/scratch-snapshot")
	if err != nil {
		t.Fatal(err)
	}
	return path
}

func scratchFileOf(name, data string, executable bool) scratchFile {
	return scratchFile{Name: name, Executable: executable, Data: []byte(data), SHA256: scratchSum([]byte(data))}
}

func writeScratchExport(t *testing.T, root string, s scratchExport) {
	t.Helper()
	data, err := json.Marshal(s)
	if err == nil {
		err = os.MkdirAll(scratchDir(root), 0700)
	}
	if err == nil {
		err = os.WriteFile(filepath.Join(scratchDir(root), "snapshot.json"), data, 0600)
	}
	if err != nil {
		t.Fatal(err)
	}
}

func loadCheckpoint(t *testing.T, root string) (checkpoint, string) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(root, "checkpoint.json"))
	var c checkpoint
	if err == nil {
		err = json.Unmarshal(b, &c)
	}
	if err != nil {
		t.Fatal(err)
	}
	return c, string(b)
}

// A native Builder edits only a disposable scratch copy, exports it with
// the reference adapter and is killed. The checkout stays clean, yet a
// different, plain Builder resumes the exact edits once and submits them.
func TestScratchSnapshotSigkill(t *testing.T) {
	p, _ := fixture(t)
	p.BuilderSnapshots = true
	a := ledger.Assignment{Work: ledger.Work{ID: 31, Title: "Native", Criteria: "Scratch copy", Stage: "building", Epoch: 1}}
	native := []byte("native edit\n")
	p.Builder = `test -f "$MW_SNAPSHOT_BINDING"
test "$MW_SNAPSHOT_BINDING" = "$MW_SNAPSHOT_DIR/binding.json"
scratch="$HOME/scratch"
cp -a . "$scratch"
cd "$scratch"
rm README
mkdir -p src
printf 'native edit\n' > src/new
printf '#!/bin/sh\n' > src/run
chmod +x src/run
echo private > .env.local
echo 'token=not-a-real-token' > notes
python3 -I ` + testShellQuote(scratchAdapter(t)) + ` --once "$scratch"
kill -KILL $$`
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	r := ledger.Result{Outcome: "retry"}
	if err := p.execute(ctx, a, &r); err == nil || r.Outcome != "retry" {
		t.Fatalf("expected retry, got %v %+v", err, r)
	}
	root := p.recovery(a.ID)
	for _, gone := range []string{"tree", "export"} {
		if _, err := os.Stat(filepath.Join(root, gone)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s left behind: %v", gone, err)
		}
	}
	c, raw := loadCheckpoint(t, root)
	if c.Active || c.Binding == nil || c.Binding.Epoch != 1 || c.Note != "Restored 3 scratch snapshot files, 2 omitted for privacy or limits" {
		t.Fatalf("unexpected checkpoint %s", raw)
	}
	edits := map[string]edit{}
	for _, e := range c.Edits {
		edits[e.Name] = e
	}
	deleted, ok := edits["README"]
	if len(edits) != 3 || !ok || deleted.Mode != 0 || edits["src/run"].Mode&0100 == 0 || scratchSum(edits["src/new"].Data) != scratchSum(native) {
		t.Fatalf("unexpected edits %s", raw)
	}
	a.Epoch++
	p.Builder = `test "$MW_RESUMED" = 1
test ! -e README
test "$(sha256sum src/new | cut -c1-64)" = ` + scratchSum(native) + `
test -x src/run
for f in .env.local notes; do test ! -e "$f" || exit 1; done
git add -A
git -c user.email=test@local -c user.name=test commit -qm resumed`
	r = ledger.Result{Outcome: "retry"}
	if err := p.execute(t.Context(), a, &r); err != nil {
		t.Fatalf("resume failed %v: %s", err, r.Detail)
	}
	if !strings.Contains(r.Detail, "Restored 3 scratch snapshot files") {
		t.Fatalf("restore not reported: %s", r.Detail)
	}
	out, err := exec.Command("git", "--git-dir="+p.Repo, "show", r.Head+":src/new").Output()
	if err != nil || scratchSum(out) != scratchSum(native) {
		t.Fatalf("submission lost the edit: %v", err)
	}
	if _, err := os.Stat(filepath.Join(scratchDir(root), "snapshot.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("snapshot restored more than once: %v", err)
	}
}

// The Coordinator dies while a native Builder edits scratch. The next claim
// restores the latest snapshot into a fresh checkout and rebinds the export,
// so a writer still holding the old assignment cannot add edits.
func TestScratchSnapshotCoordinatorRestart(t *testing.T) {
	p, _ := fixture(t)
	p.BuilderSnapshots = true
	ctx := t.Context()
	a := ledger.Assignment{Work: ledger.Work{ID: 32, Title: "Native", Criteria: "Restart", Stage: "building", Epoch: 4}}
	c, resumed, err := p.prepare(ctx, a)
	if err != nil || resumed || c.Binding == nil || c.Binding.Epoch != 4 || c.Binding.Work != 32 || c.Binding.Base != c.Base {
		t.Fatalf("%v %v %+v", err, resumed, c.Binding)
	}
	root := p.recovery(a.ID)
	tree := filepath.Join(root, "tree")
	original, err := os.ReadFile(filepath.Join(tree, "README"))
	if err != nil {
		t.Fatal(err)
	}
	scratch := filepath.Join(t.TempDir(), "scratch")
	if out, err := exec.Command("cp", "-a", tree, scratch).CombinedOutput(); err != nil {
		t.Fatalf("%s: %v", out, err)
	}
	edited, added := []byte("restart edit\n"), []byte("added\n")
	if err = os.WriteFile(filepath.Join(scratch, "README"), edited, 0644); err == nil {
		err = os.WriteFile(filepath.Join(scratch, "added.txt"), added, 0644)
	}
	if err != nil {
		t.Fatal(err)
	}
	export := scratchDir(root)
	run := exec.Command("python3", "-I", scratchAdapter(t), "--once", scratch)
	run.Env = []string{"PATH=/usr/local/bin:/usr/bin:/bin", "MW_SNAPSHOT_DIR=" + export, "MW_SNAPSHOT_BINDING=" + filepath.Join(export, "binding.json")}
	if out, err := run.CombinedOutput(); err != nil {
		t.Fatalf("%s: %v", out, err)
	}
	if data, err := os.ReadFile(filepath.Join(tree, "README")); err != nil || string(data) != string(original) {
		t.Fatalf("outer checkout changed: %v", err)
	}
	old := *c.Binding
	a.Epoch++
	got, resumed, err := p.prepare(ctx, a)
	if err != nil || !resumed {
		t.Fatalf("%v %v", err, resumed)
	}
	for name, want := range map[string][]byte{"README": edited, "added.txt": added} {
		data, err := os.ReadFile(filepath.Join(tree, name))
		if err != nil || scratchSum(data) != scratchSum(want) {
			t.Fatalf("%s not restored: %v", name, err)
		}
	}
	if got.Binding == nil || got.Binding.Epoch != 5 || got.Note != "Restored 2 scratch snapshot files, 0 omitted for privacy or limits" {
		t.Fatalf("%+v %q", got.Binding, got.Note)
	}
	if _, err := os.Stat(filepath.Join(export, "snapshot.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("snapshot kept after restore: %v", err)
	}
	var bound scratchBinding
	data, err := os.ReadFile(filepath.Join(export, "binding.json"))
	if err == nil {
		err = json.Unmarshal(data, &bound)
	}
	if err != nil || bound != *got.Binding {
		t.Fatalf("binding not renewed: %v %+v", err, bound)
	}
	writeScratchExport(t, root, scratchExport{Version: 1, Binding: old, Complete: true, Files: []scratchFile{scratchFileOf("README", "stale\n", false)}})
	if edits, note := readScratchExport(root, *got.Binding, scratchLimit); edits != nil || note != scratchStale {
		t.Fatalf("stale write accepted: %v %q", edits, note)
	}
}

// Partial, stale, corrupt, oversized and unsafe snapshots never restore.
func TestScratchSnapshotRejects(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(scratchDir(root), "snapshot.json")
	b := scratchBinding{Project: "/srv/repo.git", Work: 9, Brief: "brief", Base: "base", Previous: "previous", Epoch: 4}
	valid := scratchExport{Version: 1, Binding: b, Complete: true, Omitted: 2, Files: []scratchFile{scratchFileOf("src/a", "alpha\n", true), {Name: "gone", Deleted: true}}}
	if edits, note := readScratchExport(root, b, scratchLimit); edits != nil || note != "" {
		t.Fatalf("missing snapshot: %v %q", edits, note)
	}
	writeScratchExport(t, root, valid)
	// A write interrupted before its rename leaves only a temporary file.
	if err := os.WriteFile(filepath.Join(scratchDir(root), ".snapshot-1.tmp"), []byte(`{"version":1,"bin`), 0600); err != nil {
		t.Fatal(err)
	}
	edits, note := readScratchExport(root, b, scratchLimit)
	if len(edits) != 2 || edits[0].Name != "src/a" || edits[0].Mode != 0700 || string(edits[0].Data) != "alpha\n" || edits[1].Name != "gone" || edits[1].Mode != 0 || note != "Restored 2 scratch snapshot files, 2 omitted for privacy or limits" {
		t.Fatalf("valid snapshot: %+v %q", edits, note)
	}
	for i, change := range []func(*scratchBinding){
		func(x *scratchBinding) { x.Project = "/srv/other.git" },
		func(x *scratchBinding) { x.Work++ },
		func(x *scratchBinding) { x.Brief = "other" },
		func(x *scratchBinding) { x.Base = "other" },
		func(x *scratchBinding) { x.Previous = "" },
		func(x *scratchBinding) { x.Epoch++ },
	} {
		want := b
		change(&want)
		if edits, note := readScratchExport(root, want, scratchLimit); edits != nil || note != scratchStale {
			t.Fatalf("binding change %d accepted: %v %q", i, edits, note)
		}
	}
	if edits, note := readScratchExport(root, b, 4); edits != nil || note != scratchOversized {
		t.Fatalf("oversized snapshot accepted: %v %q", edits, note)
	}
	reject := func(label, want string, s scratchExport) {
		t.Helper()
		writeScratchExport(t, root, s)
		if edits, note := readScratchExport(root, b, scratchLimit); edits != nil || note != want {
			t.Fatalf("%s accepted: %v %q", label, edits, note)
		}
	}
	partial := valid
	partial.Complete = false
	reject("incomplete", scratchUnreadable, partial)
	corrupt := valid
	corrupt.Files = []scratchFile{{Name: "src/a", Data: []byte("alpha\n"), SHA256: scratchSum([]byte("other"))}}
	reject("hash mismatch", scratchCorrupt, corrupt)
	data, err := json.Marshal(valid)
	if err == nil {
		err = os.WriteFile(path, data[:len(data)/2], 0600)
	}
	if err != nil {
		t.Fatal(err)
	}
	if edits, note := readScratchExport(root, b, scratchLimit); edits != nil || note != scratchUnreadable {
		t.Fatalf("truncated snapshot accepted: %v %q", edits, note)
	}
	target := filepath.Join(root, "elsewhere.json")
	if err = os.WriteFile(target, data, 0600); err == nil {
		if err = os.Remove(path); err == nil {
			err = os.Symlink(target, path)
		}
	}
	if err != nil {
		t.Fatal(err)
	}
	if edits, note := readScratchExport(root, b, scratchLimit); edits != nil || note != scratchUnreadable {
		t.Fatalf("symlinked snapshot accepted: %v %q", edits, note)
	}
	if err = os.Remove(path); err != nil {
		t.Fatal(err)
	}
	risky := valid
	risky.Omitted = 0
	risky.Files = []scratchFile{
		scratchFileOf("ok", "fine\n", false),
		scratchFileOf("ok", "again\n", false),
		{Name: "../escape", Deleted: true},
		{Name: "/abs", Deleted: true},
		{Name: "a/../b", Deleted: true},
		{Name: ".git/hooks/x", Deleted: true},
		{Name: ".env.local", Deleted: true},
		{Name: "src/token.txt", Deleted: true},
		scratchFileOf("notes", "secret=supersecretvalue\n", false),
	}
	writeScratchExport(t, root, risky)
	edits, note = readScratchExport(root, b, scratchLimit)
	if len(edits) != 1 || edits[0].Name != "ok" || string(edits[0].Data) != "fine\n" || note != "Restored 1 scratch snapshot files, 8 omitted for privacy or limits" {
		t.Fatalf("unsafe entries restored: %+v %q", edits, note)
	}
}

// Without BuilderSnapshots nothing changes: no variables, no export
// directory, the same policy key and the original checkpoint shape.
func TestScratchSnapshotLegacy(t *testing.T) {
	p, key := fixture(t)
	opted := p
	opted.BuilderSnapshots = true
	if p.policyKey() != key || opted.policyKey() != key {
		t.Fatal("BuilderSnapshots changed the policy key")
	}
	a := ledger.Assignment{Work: ledger.Work{ID: 33, Title: "Legacy", Stage: "building"}}
	p.Builder = `test -z "${MW_SNAPSHOT_DIR:-}" && test -z "${MW_SNAPSHOT_BINDING:-}" || exit 1
echo legacy > README
exit 75`
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	r := ledger.Result{Outcome: "retry"}
	if err := p.execute(ctx, a, &r); err == nil || r.Outcome != "retry" {
		t.Fatalf("expected retry, got %v %+v", err, r)
	}
	root := p.recovery(a.ID)
	if _, err := os.Stat(scratchDir(root)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("legacy project created an export: %v", err)
	}
	c, raw := loadCheckpoint(t, root)
	if c.Binding != nil || c.Note != "" || strings.Contains(raw, "Binding") || strings.Contains(raw, "Note") || len(c.Edits) != 1 || c.Edits[0].Name != "README" {
		t.Fatalf("legacy checkpoint changed: %s", raw)
	}
}

func TestScratchSnapshotRepeatedInterrupt(t *testing.T) {
	p, _ := fixture(t)
	p.BuilderSnapshots = true
	a := ledger.Assignment{Work: ledger.Work{ID: 43, Title: "Native", Criteria: "Restart", Stage: "building", Epoch: 1}}
	c, _, err := p.prepare(t.Context(), a)
	if err != nil {
		t.Fatal(err)
	}
	root := p.recovery(a.ID)
	for _, text := range []string{"first", "second"} {
		writeScratchExport(t, root, scratchExport{Version: 1, Binding: *c.Binding, Complete: true, Files: []scratchFile{scratchFileOf("README", text, false)}})
		a.Epoch++
		c, _, err = p.prepare(t.Context(), a)
		if err != nil {
			t.Fatal(err)
		}
		got, err := os.ReadFile(filepath.Join(root, "tree", "README"))
		if err != nil || string(got) != text {
			t.Fatalf("replacement lost %s: %q %v", text, got, err)
		}
	}
	a.Epoch++
	if _, _, err = p.prepare(t.Context(), a); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(root, "tree", "README"))
	if err != nil || string(got) != "second" {
		t.Fatalf("missing export lost edits %q %v", got, err)
	}
}
