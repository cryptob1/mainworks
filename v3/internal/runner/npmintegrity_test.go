package runner

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"mainworks.local/v3/internal/ledger"
	"mainworks.local/v3/internal/pgtest"
)

type npmTestPackage struct {
	Version   string `json:"version,omitempty"`
	Resolved  string `json:"resolved,omitempty"`
	Integrity string `json:"integrity,omitempty"`
}

type npmTestLock struct {
	LockfileVersion int                       `json:"lockfileVersion"`
	Packages        map[string]npmTestPackage `json:"packages"`
}

// The approved base data in the Mainworks #5989 shape.
func npmFixtureLock() npmTestLock {
	return npmTestLock{LockfileVersion: 3, Packages: map[string]npmTestPackage{
		"":                         {Version: "1.0.0"},
		"node_modules/zod":         {Version: "4.4.3", Resolved: "https://registry.example/zod/-/zod-4.4.3.tgz", Integrity: "sha512-zod"},
		"node_modules/left-pad":    {Version: "1.3.0", Resolved: "https://registry.example/left-pad/-/left-pad-1.3.0.tgz", Integrity: "sha512-leftpad"},
		"node_modules/@types/node": {Version: "22.0.0", Resolved: "https://registry.example/@types/node/-/node-22.0.0.tgz", Integrity: "sha512-typesnode"},
	}}
}

func npmWithoutIntegrity(l npmTestLock, name string) npmTestLock {
	p := l.Packages[name]
	p.Integrity = ""
	l.Packages[name] = p
	return l
}

func npmLockBytes(t *testing.T, l npmTestLock) []byte {
	t.Helper()
	data, err := json.Marshal(l)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

type npmTarEntry struct {
	name string
	body []byte
	typ  byte
}

// npmTarGz writes a gzip tar archive and returns the SHA256 a policy pins.
func npmTarGz(t *testing.T, file string, entries ...npmTarEntry) string {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, e := range entries {
		h := &tar.Header{Name: e.name, Mode: 0644, Typeflag: tar.TypeReg, Size: int64(len(e.body))}
		if e.typ != 0 {
			h.Typeflag, h.Size, h.Linkname = e.typ, 0, "elsewhere"
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(e.body[:h.Size]); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, buf.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf("%x", sha256.Sum256(buf.Bytes()))
}

func npmSumLine(lock []byte) []byte {
	return []byte(fmt.Sprintf("%x  package-lock.json\n", sha256.Sum256(lock)))
}

// npmApprovedBundle follows the documented recipe: node_modules,
// package-lock.json and lock.sha256 built from the approved lockfile.
func npmApprovedBundle(t *testing.T, lock []byte) (string, string) {
	t.Helper()
	file := filepath.Join(t.TempDir(), "deps.tgz")
	return file, npmTarGz(t, file,
		npmTarEntry{name: "node_modules/zod/package.json", body: []byte(`{"name":"zod","version":"4.4.3"}`)},
		npmTarEntry{name: "package-lock.json", body: lock},
		npmTarEntry{name: "lock.sha256", body: npmSumLine(lock)})
}

func npmCandidate(t *testing.T, data []byte) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "package-lock.json")
	if err := os.WriteFile(file, data, 0600); err != nil {
		t.Fatal(err)
	}
	return file
}

func npmCheck(t *testing.T, sum, candidate, bundle string) (int, string) {
	t.Helper()
	var out bytes.Buffer
	code := NpmIntegrityCheck(&out, sum, candidate, bundle)
	if strings.Contains(out.String(), "registry.example") {
		t.Fatalf("resolved URL in findings: %s", out.String())
	}
	return code, out.String()
}

func TestNpmIntegrityClean(t *testing.T) {
	lock := npmLockBytes(t, npmFixtureLock())
	bundle, sum := npmApprovedBundle(t, lock)
	// A release bumps only the workspace version, which is not a dependency.
	release := npmFixtureLock()
	release.Packages[""] = npmTestPackage{Version: "1.1.0"}
	for _, data := range [][]byte{lock, npmLockBytes(t, release)} {
		if code, out := npmCheck(t, sum, npmCandidate(t, data), bundle); code != 0 || !strings.Contains(out, "clean: 3 package paths") {
			t.Fatalf("clean candidate: %d %s", code, out)
		}
	}
}

// Mainworks #5989: the integrity field of the unchanged node_modules/zod
// 4.4.3 disappeared. That is a test failure the Builder can act on.
func TestNpmIntegrityRemovedChecksumIsTestFailure(t *testing.T) {
	bundle, sum := npmApprovedBundle(t, npmLockBytes(t, npmFixtureLock()))
	removed := npmLockBytes(t, npmWithoutIntegrity(npmFixtureLock(), "node_modules/zod"))
	code, out := npmCheck(t, sum, npmCandidate(t, removed), bundle)
	if code != 1 {
		t.Fatalf("removed checksum must be a test failure: %d %s", code, out)
	}
	for _, want := range []string{"test failure", "node_modules/zod 4.4.3", "sha512-zod", "restore"} {
		if !strings.Contains(out, want) {
			t.Fatalf("feedback lacks %q: %s", want, out)
		}
	}
	if strings.Contains(out, "left-pad") || strings.Contains(out, "@types/node") {
		t.Fatalf("unchanged packages named: %s", out)
	}
	// The removal is reported even when the candidate also updates a dependency.
	mixed := npmWithoutIntegrity(npmFixtureLock(), "node_modules/zod")
	mixed.Packages["node_modules/left-pad"] = npmTestPackage{Version: "1.4.0", Resolved: "https://registry.example/left-pad/-/left-pad-1.4.0.tgz", Integrity: "sha512-new"}
	if code, out := npmCheck(t, sum, npmCandidate(t, npmLockBytes(t, mixed)), bundle); code != 1 || !strings.Contains(out, "node_modules/zod 4.4.3") {
		t.Fatalf("removal with an update: %d %s", code, out)
	}
	changed := npmFixtureLock()
	changed.Packages["node_modules/zod"] = npmTestPackage{Version: "4.4.3", Resolved: "https://registry.example/zod/-/zod-4.4.3.tgz", Integrity: "sha512-forged"}
	if code, out := npmCheck(t, sum, npmCandidate(t, npmLockBytes(t, changed)), bundle); code != 1 || !strings.Contains(out, "sha512-forged") {
		t.Fatalf("changed checksum: %d %s", code, out)
	}
}

func TestNpmIntegrityDependencyUpdateIsInfrastructure(t *testing.T) {
	bundle, sum := npmApprovedBundle(t, npmLockBytes(t, npmFixtureLock()))
	updated := npmFixtureLock()
	updated.Packages["node_modules/zod"] = npmTestPackage{Version: "4.5.0", Resolved: "https://registry.example/zod/-/zod-4.5.0.tgz", Integrity: "sha512-zod45"}
	added := npmFixtureLock()
	added.Packages["node_modules/new-dep"] = npmTestPackage{Version: "2.0.0", Resolved: "https://registry.example/new-dep/-/new-dep-2.0.0.tgz", Integrity: "sha512-new"}
	removed := npmFixtureLock()
	delete(removed.Packages, "node_modules/left-pad")
	for _, l := range []npmTestLock{updated, added, removed} {
		code, out := npmCheck(t, sum, npmCandidate(t, npmLockBytes(t, l)), bundle)
		if code != 75 || !strings.Contains(out, "stale") || !strings.Contains(out, "repair: rebuild deps.tgz") {
			t.Fatalf("dependency update must be infrastructure with repair guidance: %d %s", code, out)
		}
	}
}

func TestNpmIntegrityInvalidBundleIsInfrastructure(t *testing.T) {
	lock := npmLockBytes(t, npmFixtureLock())
	other := npmLockBytes(t, npmWithoutIntegrity(npmFixtureLock(), "node_modules/zod"))
	candidate := npmCandidate(t, lock)
	approved, approvedSum := npmApprovedBundle(t, lock)
	dir := t.TempDir()
	plain := filepath.Join(dir, "plain.tgz")
	if err := os.WriteFile(plain, []byte("not an archive"), 0600); err != nil {
		t.Fatal(err)
	}
	type bundleCase struct{ file, sum, want string }
	cases := map[string]bundleCase{
		"missing":                {filepath.Join(dir, "absent.tgz"), approvedSum, "no such file"},
		"replaced after pinning": {approved, fmt.Sprintf("%x", sha256.Sum256([]byte("older bundle"))), "SHA256 mismatch"},
		"malformed pin":          {approved, "ABC", "64 lowercase hex"},
		"not gzip":               {plain, fmt.Sprintf("%x", sha256.Sum256([]byte("not an archive"))), "gzip"},
	}
	add := func(name, want string, entries ...npmTarEntry) {
		file := filepath.Join(t.TempDir(), "deps.tgz")
		cases[name] = bundleCase{file, npmTarGz(t, file, entries...), want}
	}
	add("no lock.sha256", "no lock.sha256", npmTarEntry{name: "package-lock.json", body: lock})
	add("no package-lock.json", "no package-lock.json", npmTarEntry{name: "lock.sha256", body: npmSumLine(lock)})
	add("stale lock.sha256", "does not match", npmTarEntry{name: "package-lock.json", body: lock}, npmTarEntry{name: "lock.sha256", body: npmSumLine(other)})
	add("duplicate lockfile", "more than once", npmTarEntry{name: "package-lock.json", body: lock}, npmTarEntry{name: "./package-lock.json", body: other}, npmTarEntry{name: "lock.sha256", body: npmSumLine(lock)})
	add("symlinked lockfile", "not a regular file", npmTarEntry{name: "package-lock.json", typ: tar.TypeSymlink}, npmTarEntry{name: "lock.sha256", body: npmSumLine(lock)})
	// The bundled lockfile is hashed to its last byte, trailing bytes included.
	add("trailing bytes", "does not match", npmTarEntry{name: "package-lock.json", body: append(append([]byte{}, lock...), "\n\n "...)}, npmTarEntry{name: "lock.sha256", body: npmSumLine(lock)})
	for name, c := range cases {
		code, out := npmCheck(t, c.sum, candidate, c.file)
		if code != 75 || !strings.Contains(out, c.want) || !strings.Contains(out, "repair:") {
			t.Errorf("%s: %d %s", name, code, out)
		}
	}
}

// The whole bundled lockfile is hashed and compared, however large.
func TestNpmIntegrityLargeLockfile(t *testing.T) {
	big := npmFixtureLock()
	for i := range 4000 {
		name := fmt.Sprintf("node_modules/pkg-%d", i)
		big.Packages[name] = npmTestPackage{Version: "1.0.0", Resolved: "https://registry.example/" + name + ".tgz", Integrity: fmt.Sprintf("sha512-%d", i)}
	}
	lock := append(npmLockBytes(t, big), "\n   \n"...)
	bundle, sum := npmApprovedBundle(t, lock)
	if code, out := npmCheck(t, sum, npmCandidate(t, lock), bundle); code != 0 || !strings.Contains(out, "clean: 4003 package paths") {
		t.Fatalf("large clean lockfile: %d %s", code, out)
	}
	removed := npmLockBytes(t, npmWithoutIntegrity(big, "node_modules/pkg-3999"))
	if code, out := npmCheck(t, sum, npmCandidate(t, removed), bundle); code != 1 || !strings.Contains(out, "node_modules/pkg-3999 1.0.0") {
		t.Fatalf("large lockfile removal: %d %s", code, out)
	}
}

func TestNpmIntegrityUnusableCandidateIsTestFailure(t *testing.T) {
	bundle, sum := npmApprovedBundle(t, npmLockBytes(t, npmFixtureLock()))
	dir := t.TempDir()
	invalid := filepath.Join(dir, "invalid.json")
	if err := os.WriteFile(invalid, []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link.json")
	if err := os.Symlink(bundle, link); err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{filepath.Join(dir, "absent.json"), invalid, link} {
		if code, out := npmCheck(t, sum, file, bundle); code != 1 || !strings.Contains(out, "fix:") {
			t.Fatalf("%s: %d %s", file, code, out)
		}
	}
}

func TestNpmIntegrityRedactsURLs(t *testing.T) {
	base := npmFixtureLock()
	base.Packages["node_modules/private"] = npmTestPackage{Version: "https://user:token@git.example/private.tgz", Resolved: "git+ssh://git@git.example:org/private.git", Integrity: "sha512-private"}
	bundle, sum := npmApprovedBundle(t, npmLockBytes(t, base))
	removed := npmLockBytes(t, npmWithoutIntegrity(base, "node_modules/private"))
	code, out := npmCheck(t, sum, npmCandidate(t, removed), bundle)
	if code != 1 || strings.Contains(out, "token") || !strings.Contains(out, "node_modules/private [url]") {
		t.Fatalf("unredacted findings: %d %s", code, out)
	}
}

var (
	npmCheckerOnce sync.Once
	npmCheckerPath string
	npmCheckerErr  error
)

// npmChecker builds the real mw command once, as the operator installs it.
func npmChecker(t *testing.T) string {
	t.Helper()
	npmCheckerOnce.Do(func() {
		dir, err := os.MkdirTemp("", "mw-npm-check-")
		if err != nil {
			npmCheckerErr = err
			return
		}
		npmCheckerPath = filepath.Join(dir, "mw")
		if out, err := exec.Command("go", "build", "-o", npmCheckerPath, "../../cmd/mw").CombinedOutput(); err != nil {
			npmCheckerErr = fmt.Errorf("go build: %v %s", err, out)
		}
	})
	if npmCheckerErr != nil {
		t.Fatal(npmCheckerErr)
	}
	return npmCheckerPath
}

// npmCommitLock commits a lockfile in the fixture's seed checkout.
func npmCommitLock(t *testing.T, seed string, data []byte, message string) string {
	t.Helper()
	if err := os.WriteFile(filepath.Join(seed, "package-lock.json"), data, 0644); err != nil {
		t.Fatal(err)
	}
	batchGit(t, "-C", seed, "add", "package-lock.json")
	batchGit(t, "-C", seed, "-c", "user.email=test@localhost", "-c", "user.name=Test", "commit", "--allow-empty", "-qm", message)
	return batchGit(t, "-C", seed, "rev-parse", "HEAD")
}

// npmApprove publishes the approved lockfile on trusted main.
func npmApprove(t *testing.T, p Project, data []byte) string {
	t.Helper()
	seed := filepath.Join(filepath.Dir(p.Repo), "seed")
	npmCommitLock(t, seed, data, "Approved lockfile")
	batchGit(t, "-C", seed, "push", "-q", p.Repo, "HEAD:refs/heads/main")
	return seed
}

// The check runs as the first command of the native Test Runner, the step
// adaptive batching shares, on a real candidate checkout with the built mw.
func TestNpmIntegrityNativeTestRunner(t *testing.T) {
	checker := npmChecker(t)
	approved := npmLockBytes(t, npmFixtureLock())
	updated := npmFixtureLock()
	updated.Packages["node_modules/zod"] = npmTestPackage{Version: "4.5.0", Resolved: "https://registry.example/zod/-/zod-4.5.0.tgz", Integrity: "sha512-zod45"}
	for _, c := range []struct {
		name, bundle, outcome string
		candidate             []byte
		ran                   bool
		want                  []string
	}{
		{"clean", "", "passed", approved, true, []string{"clean: 3 package paths"}},
		{"removed checksum", "", "failed", npmLockBytes(t, npmWithoutIntegrity(npmFixtureLock(), "node_modules/zod")), false, []string{"node_modules/zod 4.4.3", "restore"}},
		{"dependency update", "", "retry", npmLockBytes(t, updated), false, []string{"stale", "repair: rebuild deps.tgz"}},
		{"missing bundle", "missing", "retry", approved, false, []string{"no such file", "repair:"}},
		{"replaced bundle", "replaced", "retry", approved, false, []string{"SHA256 mismatch", "repair:"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			p, _ := fixture(t)
			seed := npmApprove(t, p, approved)
			head := npmCommitLock(t, seed, c.candidate, "Candidate lockfile")
			batchGit(t, "-C", seed, "push", "-q", p.Repo, "HEAD:refs/heads/npm-candidate")
			bundle, sum := npmApprovedBundle(t, approved)
			switch c.bundle {
			case "missing":
				if err := os.Remove(bundle); err != nil {
					t.Fatal(err)
				}
			case "replaced":
				if err := os.WriteFile(bundle, []byte("replaced"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			p.TestRunner = checker + " npm-integrity-check " + sum + " package-lock.json '" + bundle + "'\necho npm-tests-ran"
			r := ledger.Result{Outcome: "retry"}
			err := p.execute(t.Context(), ledger.Assignment{Work: ledger.Work{ID: 7, Stage: "verifying", Head: head}}, &r)
			outcome := r.Outcome
			if err == nil {
				outcome = "passed"
			}
			if outcome != c.outcome || strings.Contains(r.Detail, "npm-tests-ran") != c.ran || strings.Contains(r.Detail, "registry.example") {
				t.Fatalf("%v outcome %s: %s", err, outcome, r.Detail)
			}
			for _, want := range c.want {
				if !strings.Contains(r.Detail, want) {
					t.Fatalf("detail lacks %q: %s", want, r.Detail)
				}
			}
		})
	}
}

// A mixed batch in which one member drops the zod checksum. The shared Test
// Runner fails, normal isolation reruns each member alone, and only the
// offending item returns to its Builder with the finding.
func TestNpmIntegrityMixedBatchIsolatesItem(t *testing.T) {
	url := pgtest.URL(t)
	checker := npmChecker(t)
	p, key := fixture(t)
	s, err := ledger.Open(t.Context(), url, key)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	s.RequiredProofs = []string{"own-file"}
	approved := npmLockBytes(t, npmFixtureLock())
	npmApprove(t, p, approved)
	bundle, sum := npmApprovedBundle(t, approved)
	dir := t.TempDir()
	evidence := `printf '{"revision":"%s","environment":"%s","passed":{"own-file":"present"}}' "$MW_REVISION" "$MW_ENVIRONMENT" > "$MW_EVIDENCE"`
	p.ReleaseStrategy = "adaptive"
	p.Builder = `printf '%s' "$MW_TITLE" > "item-$MW_ID"
if [ -n "${MW_PRIOR_SUBMISSION:-}" ]; then printf '\nrepair %s\n' "$MW_PRIOR_SUBMISSION" >> "item-$MW_ID"; fi
case "$MW_TITLE" in *checksum*) sed -i 's/,"integrity":"sha512-zod"//' package-lock.json ;; esac
git add -A
git -c user.email=builder@localhost -c user.name=Builder commit -qm "$MW_TITLE"`
	p.TestRunner = `echo "$MW_REVISION" >> '` + filepath.Join(dir, "tests") + `'
` + checker + ` npm-integrity-check ` + sum + ` package-lock.json '` + bundle + `'`
	p.Review = `test -n "$MW_SUBMISSION"`
	p.Validate = `test -f "item-$MW_ID"` + "\n" + evidence
	p.Deploy = `echo "$MW_REVISION" > "$MW_OBSERVED_REVISION"`
	p.Live = `test -f "item-$MW_ID"
echo "$MW_REVISION" > "$MW_OBSERVED_REVISION"` + "\n" + evidence
	var ids []int64
	for _, title := range []string{"first change", "drops the zod checksum", "third change", "fourth change"} {
		w, err := s.Create(t.Context(), title, "Adds its own file", 1, 1)
		if err != nil {
			t.Fatal(err)
		}
		if r, err := p.Step(t.Context(), s, w.ID); err != nil || r.Outcome != "passed" {
			t.Fatalf("%v %+v", err, r)
		}
		ids = append(ids, w.ID)
	}
	batchDrain(t, p, s)
	for i, id := range ids {
		w, err := s.Preview(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}
		if i == 1 {
			if w.Stage == "live" || w.Failures == 0 || !strings.Contains(w.Reason, "node_modules/zod 4.4.3") || strings.Contains(w.Reason, "registry.example") {
				t.Fatalf("offending item was not identified: %+v", w)
			}
		} else if w.Stage != "live" || w.Failures != 0 {
			t.Fatalf("unrelated item was blamed: %+v", w)
		}
	}
	if tests := batchLines(dir, "tests"); len(tests) < 3 {
		t.Fatalf("expected a shared run followed by individual runs: %v", tests)
	}
	if main := batchGit(t, "--git-dir="+p.Repo, "show", "refs/heads/main:package-lock.json"); !strings.Contains(main, `"integrity":"sha512-zod"`) {
		t.Fatal("the lost checksum reached main")
	}
	if exec.Command("git", "--git-dir="+p.Repo, "cat-file", "-e", fmt.Sprintf("refs/heads/main:item-%d", ids[1])).Run() == nil {
		t.Fatal("the offending change reached main")
	}
	state, err := s.State(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	isolated := map[int64]bool{}
	for _, e := range state.Events {
		isolated[e.WorkID] = isolated[e.WorkID] || e.Action == "isolate"
	}
	if !isolated[ids[0]] || !isolated[ids[1]] {
		t.Fatal("missing isolation history")
	}
}
