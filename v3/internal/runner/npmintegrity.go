package runner

import (
	"archive/tar"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path"
	"regexp"
	"slices"
	"strings"
)

// Exit codes of mw npm-integrity-check. A Test Runner exit 1 is a test
// failure that normal batch isolation attributes to one item. Exit 75 is
// infrastructure: the job retries without blame until the operator repairs it.
const (
	NpmIntegrityClean  = 0
	NpmIntegrityDefect = 1
	NpmIntegrityInfra  = 75
)

const (
	npmFileLimit    = 256 << 20
	npmFindingLimit = 40
	npmRepair       = "repair: rebuild deps.tgz from the approved package-lock.json on main as described in v3/docs/migration-checks.md, then update the bundle and its SHA256 in the project policy together. Never build a bundle from candidate input."
)

type npmLockEntry struct {
	Version   string `json:"version"`
	Resolved  string `json:"resolved"`
	Integrity string `json:"integrity"`
}

type npmLock struct {
	Packages map[string]npmLockEntry `json:"packages"`
}

// Output reaches the ledger and the Builder reason. Resolved URLs are never
// printed, and any URL-like value that does appear is masked.
var npmURLText = regexp.MustCompile(`(?i)[a-z][a-z0-9+.-]*://\S+|[\w.-]+@[\w.-]+:\S+`)

func npmRedact(s string) string { return npmURLText.ReplaceAllString(s, "[url]") }

// NpmIntegrityCheck compares a candidate package-lock.json with the approved
// lockfile inside a pinned dependency bundle. Both are read as data; nothing
// from the candidate or the bundle is executed or extracted. It writes the
// findings to out and returns the exit code: NpmIntegrityDefect when the
// candidate removed or changed the integrity checksum of a package path whose
// version and resolved artifact match the approved lockfile, NpmIntegrityInfra
// when the bundle is missing, corrupt, stale or does not match bundleSHA, or
// the candidate changes dependencies the bundle does not cover.
func NpmIntegrityCheck(out io.Writer, bundleSHA, candidateLock, bundle string) int {
	line := func(format string, args ...any) {
		fmt.Fprintln(out, npmRedact(fmt.Sprintf(format, args...)))
	}
	list := func(findings []string) {
		for i, f := range findings {
			if i == npmFindingLimit {
				line("  ... and %d more", len(findings)-i)
				break
			}
			line("  %s", f)
		}
	}
	base, err := readNpmBundle(bundleSHA, bundle)
	if err != nil {
		line("npm-integrity-check: infrastructure: dependency bundle unusable: %v", err)
		line("  %s", npmRepair)
		return NpmIntegrityInfra
	}
	cand, err := readNpmLock(candidateLock)
	if err != nil {
		line("npm-integrity-check: test failure: candidate %s is unusable: %v", candidateLock, err)
		line("  fix: keep package-lock.json as a regular lockfile v2 or v3 file with every integrity checksum of the approved lockfile")
		return NpmIntegrityDefect
	}
	var lost, stale []string
	verified := 0
	for _, name := range slices.Sorted(maps.Keys(base.Packages)) {
		if name == "" {
			// The workspace manifest itself. Release commits bump its version.
			continue
		}
		verified++
		b := base.Packages[name]
		c, ok := cand.Packages[name]
		switch {
		case !ok:
			stale = append(stale, fmt.Sprintf("%s %s: removed by the candidate", name, npmOrNone(b.Version)))
		case b.Version != c.Version || b.Resolved != c.Resolved:
			stale = append(stale, fmt.Sprintf("%s: the candidate has version %s, the approved bundle has %s or another resolved artifact", name, npmOrNone(c.Version), npmOrNone(b.Version)))
		case b.Integrity == "" || b.Integrity == c.Integrity:
		case c.Integrity == "":
			lost = append(lost, fmt.Sprintf("%s %s: integrity %s from the approved lockfile was removed", name, npmOrNone(c.Version), b.Integrity))
		default:
			lost = append(lost, fmt.Sprintf("%s %s: integrity changed from %s to %s for the same resolved artifact", name, npmOrNone(c.Version), b.Integrity, c.Integrity))
		}
	}
	for _, name := range slices.Sorted(maps.Keys(cand.Packages)) {
		if _, ok := base.Packages[name]; !ok && name != "" {
			stale = append(stale, fmt.Sprintf("%s %s: added by the candidate", name, npmOrNone(cand.Packages[name].Version)))
		}
	}
	if len(lost) > 0 {
		line("npm-integrity-check: test failure: package-lock.json lost or changed %d verified integrity checksum(s)", len(lost))
		list(lost)
		line("  fix: restore each listed integrity field exactly as in the approved lockfile. Do not remove or edit checksums of packages whose version and resolved artifact are unchanged.")
		return NpmIntegrityDefect
	}
	if len(stale) > 0 {
		line("npm-integrity-check: infrastructure: the dependency bundle is stale for this change, %d package path(s) differ from the approved lockfile", len(stale))
		list(stale)
		line("  %s", npmRepair)
		return NpmIntegrityInfra
	}
	line("npm-integrity-check: clean: %d package paths keep their verified version, resolved artifact and integrity checksum", verified)
	return NpmIntegrityClean
}

func npmOrNone(s string) string {
	if s == "" {
		return "(no version)"
	}
	return s
}

// readNpmBundle hashes every byte of the bundle while reading it once, and
// trusts nothing it parsed until that digest matches the pinned SHA256. The
// bundled lock.sha256 must then match the complete package-lock.json bytes.
func readNpmBundle(want, bundle string) (npmLock, error) {
	var lock npmLock
	if _, err := hex.DecodeString(want); err != nil || len(want) != 2*sha256.Size || want != strings.ToLower(want) {
		return lock, errors.New("the pinned bundle SHA256 must be 64 lowercase hex digits")
	}
	f, err := os.Open(bundle)
	if err != nil {
		return lock, err
	}
	defer f.Close()
	digest := sha256.New()
	src := io.TeeReader(f, digest)
	data, sum, scanErr := scanNpmBundle(src)
	if _, err = io.Copy(io.Discard, src); err != nil {
		return lock, err
	}
	if got := hex.EncodeToString(digest.Sum(nil)); got != want {
		return lock, fmt.Errorf("SHA256 mismatch: the policy pins %s but the bundle has %s", want, got)
	}
	if scanErr != nil {
		return lock, scanErr
	}
	fields := strings.Fields(string(sum))
	if len(fields) != 2 || strings.TrimPrefix(fields[1], "*") != "package-lock.json" {
		return lock, errors.New("lock.sha256 must hold one sha256sum line for package-lock.json")
	}
	if got := fmt.Sprintf("%x", sha256.Sum256(data)); fields[0] != got {
		return lock, errors.New("the bundled lock.sha256 does not match the bundled package-lock.json, so the bundle is stale or was assembled from different files")
	}
	if err = json.Unmarshal(data, &lock); err != nil {
		return lock, fmt.Errorf("the bundled package-lock.json is not valid JSON: %w", err)
	}
	if len(lock.Packages) == 0 {
		return lock, errors.New("the bundled package-lock.json has no packages map; lockfile v2 or v3 is required")
	}
	return lock, nil
}

// scanNpmBundle reads package-lock.json and lock.sha256 from the archive in
// memory. Each must be a single regular file.
func scanNpmBundle(r io.Reader) (lock, sum []byte, err error) {
	gz, err := gzip.NewReader(r)
	if err != nil {
		return nil, nil, fmt.Errorf("not a gzip archive: %w", err)
	}
	tr := tar.NewReader(gz)
	found := map[string][]byte{}
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, nil, fmt.Errorf("corrupt archive: %w", err)
		}
		name := path.Clean(h.Name)
		if name != "package-lock.json" && name != "lock.sha256" {
			continue
		}
		if _, dup := found[name]; dup {
			return nil, nil, fmt.Errorf("the archive contains %s more than once", name)
		}
		if h.Typeflag != tar.TypeReg {
			return nil, nil, fmt.Errorf("%s in the archive is not a regular file", name)
		}
		data, err := io.ReadAll(io.LimitReader(tr, npmFileLimit+1))
		if err != nil {
			return nil, nil, fmt.Errorf("corrupt archive: %w", err)
		}
		if len(data) > npmFileLimit {
			return nil, nil, fmt.Errorf("%s in the archive exceeds %d bytes", name, npmFileLimit)
		}
		found[name] = data
	}
	lock, ok := found["package-lock.json"]
	if !ok {
		return nil, nil, errors.New("no package-lock.json: build deps.tgz from node_modules, package-lock.json and lock.sha256")
	}
	sum, ok = found["lock.sha256"]
	if !ok {
		return nil, nil, errors.New("no lock.sha256: build deps.tgz from node_modules, package-lock.json and lock.sha256")
	}
	return lock, sum, nil
}

func readNpmLock(file string) (npmLock, error) {
	var lock npmLock
	info, err := os.Lstat(file)
	if err != nil {
		return lock, err
	}
	if !info.Mode().IsRegular() {
		return lock, errors.New("not a regular file")
	}
	if info.Size() > npmFileLimit {
		return lock, fmt.Errorf("larger than %d bytes", npmFileLimit)
	}
	data, err := os.ReadFile(file)
	if err != nil {
		return lock, err
	}
	if err = json.Unmarshal(data, &lock); err != nil {
		return lock, fmt.Errorf("not valid JSON: %w", err)
	}
	if len(lock.Packages) == 0 {
		return lock, errors.New("no packages map; lockfile v2 or v3 is required")
	}
	return lock, nil
}
