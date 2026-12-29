package runner

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"mainworks.local/v3/internal/ledger"
)

// This heuristic is a rejection guard only. It never authorizes a command.
var directoryDispatch = regexp.MustCompile(`\b(if|case)\b|&&|\|\|`)

func (p Project) directoryRunner() bool {
	return p.MigrationSandbox != nil && len(p.RehearsalChecks) == 0 && strings.Contains(p.TestRunner, "/work") &&
		(strings.Contains(p.TestRunner, "PWD") || strings.Contains(p.TestRunner, "pwd")) && directoryDispatch.MatchString(p.TestRunner)
}

// OpenBound is the service and dispatch startup path. An operator can
// attest that the entire original fresh command is a trusted offline
// isolation adapter by pinning its full, already-bound project policy.
// Plain Load remains strict. Only SuiteExtension compares two separately
// approved policies, without granting either project a runtime capability.
func OpenBound(ctx context.Context, path, db string) (Project, *ledger.Store, error) {
	approved := os.Getenv("MW_LEGACY_ISOLATED_POLICY")
	progress := os.Getenv("MW_LEGACY_TEST_PROGRESS_POLICY")
	if progress != "" && progress != approved {
		return Project{}, nil, errors.New("legacy Test Runner progress requires the same approved isolated policy")
	}
	p, key, err := loadProject(path, approved)
	if err != nil {
		return Project{}, nil, err
	}
	if db == "" {
		return Project{}, nil, errors.New("set MW_DATABASE_URL")
	}
	s, err := ledger.Open(ctx, db, key)
	if err != nil {
		return Project{}, nil, err
	}
	if approved == "" {
		err = s.Bind(ctx, p.Repo)
	} else {
		err = s.BindExisting(ctx, p.Repo)
	}
	if err != nil {
		s.Close()
		return Project{}, nil, err
	}
	if approved != "" {
		p.legacyIsolatedPolicy = key
		p.legacyTestProgress = progress != ""
		fmt.Fprintln(os.Stderr, "Using approved legacy isolated full Test Runner for fresh candidates under policy", key)
	}
	return p, s, nil
}

func (p Project) checkSandboxRunner() error {
	if p.legacyIsolatedPolicy != "" {
		if !p.directoryRunner() || p.policyKey() != p.legacyIsolatedPolicy {
			return errors.New("approved legacy isolated Test Runner policy changed, reload the project")
		}
		return nil
	}
	if p.directoryRunner() {
		return errors.New("MigrationSandbox TestRunner branches on the working directory: fresh and historical checks both run at /work. Use a full sandbox gate, explicit MW_CHECK_CONTEXT dispatch or the existing-policy upgrade in docs/migration-checks.md")
	}
	return nil
}

// MigrationSandbox provides the same offline inputs to source checks and candidate Test Runners.
type MigrationSandbox struct {
	ScratchRoot  string `json:",omitempty"`
	Dependencies string
	SHA256       string
	TempMiB      int
}

func (s *MigrationSandbox) validate() error {
	if s == nil {
		return nil
	}
	if s.ScratchRoot != "" && !filepath.IsAbs(s.ScratchRoot) {
		return errors.New("MigrationSandbox.ScratchRoot must be absolute")
	}
	if s.TempMiB < 0 || s.TempMiB > 8192 {
		return errors.New("MigrationSandbox.TempMiB must be between 0 and 8192")
	}
	if s.Dependencies == "" && s.SHA256 == "" {
		return nil
	}
	hash, err := hex.DecodeString(s.SHA256)
	if !filepath.IsAbs(s.Dependencies) || err != nil || len(hash) != sha256.Size || s.SHA256 != hex.EncodeToString(hash) {
		return errors.New("MigrationSandbox requires an absolute Dependencies file and its lowercase SHA256")
	}
	return nil
}

// Snapshot once in the private job directory. Replacing the operator's file
// after verification cannot change what a later check sees.
func (s *MigrationSandbox) mount(home string) ([]string, error) {
	size := 512
	if s != nil && s.TempMiB != 0 {
		size = s.TempMiB
	}
	args := []string{"--size", fmt.Sprint(int64(size) << 20), "--tmpfs", "/tmp", "--dir", "/tmp/home"}
	// This mount list is used inside the restrictive --disable-userns job.
	// Its read-only root keeps the capability outside candidate control.
	args = append(args, "--ro-bind", "/dev/null", "/mw-chromium-outer-sandbox")
	if s == nil || s.Dependencies == "" {
		return args, nil
	}
	// Embedded PostgreSQL needs an identity. Never expose host accounts.
	passwd := filepath.Join(home, "passwd")
	entry := fmt.Sprintf("runner:x:%d:%d::/tmp/home:/bin/sh\n", os.Getuid(), os.Getgid())
	if err := os.WriteFile(passwd, []byte(entry), 0600); err != nil {
		return nil, err
	}
	args = append(args, "--ro-bind", passwd, "/etc/passwd", "--symlink", "/tmp", "/var/tmp")
	src, err := os.Open(s.Dependencies)
	if err != nil {
		return nil, err
	}
	defer src.Close()
	dst, err := os.CreateTemp(home, "deps-")
	if err != nil {
		return nil, err
	}
	hash := sha256.New()
	_, err = io.Copy(io.MultiWriter(dst, hash), src)
	closeErr := dst.Close()
	if err != nil {
		return nil, err
	}
	if closeErr != nil {
		return nil, closeErr
	}
	if hex.EncodeToString(hash.Sum(nil)) != s.SHA256 {
		return nil, errors.New("migration dependency SHA256 mismatch")
	}
	return append(args, "--ro-bind", dst.Name(), "/dependencies"), nil
}
