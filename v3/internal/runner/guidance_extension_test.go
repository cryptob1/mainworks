package runner

// GuidanceExtension must work on every project the running coordinator
// accepts, including an approved legacy isolated one that plain Load
// rejects by design: only LoadView can load it, and the transactional
// extend-docs accept is exactly such a read of project policy.

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// legacyIsolatedFixture writes a project that only LoadView accepts, under
// the approved policy from MW_LEGACY_ISOLATED_POLICY, and returns its path
// and approved policy key.
func legacyIsolatedFixture(t *testing.T) (string, string, string) {
	t.Helper()
	p, _ := fixture(t)
	root := t.TempDir()
	path := filepath.Join(root, "project.json")
	wrapper := filepath.Join(root, "isolated-test")
	p.Registry = filepath.Join(root, "accounts")
	p.ScenarioProducer = filepath.Join(root, "producer")
	p.BuilderAccounts, p.ReviewAccounts = []string{"b"}, []string{"r"}
	p.MigrationChecks = map[string]string{"old": `grep -qx pinned /dependencies; echo source-ran`, "unused": "exit 1"}
	deps := filepath.Join(root, "deps")
	data := []byte("pinned\n")
	p.MigrationSandbox = &MigrationSandbox{Dependencies: deps, SHA256: fmt.Sprintf("%x", sha256.Sum256(data))}
	p.TestRunner = `if [ "$PWD" = /work ]; then
  grep -qx pinned /dependencies
  echo historical-build
else
  exec ` + wrapper + ` full
fi`
	if err := os.WriteFile(deps, data, 0600); err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b, 0600); err != nil {
		t.Fatal(err)
	}
	key := p.policyKey()
	// The reviewed copy appends only the core document paths; its own
	// policy key is independently approved, like the other legacy extends.
	next := p
	next.Guidance = []string{"AGENTS.md", "docs/product.md", "docs/DESIGN.md", "docs/SECURITY.md"}
	nextKey := next.policyKey()
	t.Setenv("MW_LEGACY_ISOLATED_POLICY", key)
	t.Setenv("MW_LEGACY_ISOLATED_NEXT_POLICY", nextKey)
	// Plain Load rejects such a project by design.
	if _, _, err := Load(path); err == nil {
		t.Fatal("plain Load accepted an approved legacy isolated policy")
	}
	return path, key, nextKey
}

func TestGuidanceExtensionApprovedLegacyIsolated(t *testing.T) {
	boundPath, key, nextKey := legacyIsolatedFixture(t)
	// The reviewed copy appends only the core document paths to Guidance.
	nextPath := filepath.Join(t.TempDir(), "next.json")
	raw := map[string]any{}
	if b, err := os.ReadFile(boundPath); err != nil || json.Unmarshal(b, &raw) != nil {
		t.Fatal(err, b)
	}
	raw["Guidance"] = []string{"AGENTS.md", "docs/product.md", "docs/DESIGN.md", "docs/SECURITY.md"}
	b, err := json.Marshal(raw)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(nextPath, b, 0600); err != nil {
		t.Fatal(err)
	}
	next, bound, extended, added, err := GuidanceExtension(boundPath, nextPath)
	if err != nil {
		t.Fatalf("GuidanceExtension refused an approved legacy isolated project: %v", err)
	}
	if bound != key || extended != nextKey || next.Repo == "" {
		t.Fatalf("unexpected keys %q %q", bound, extended)
	}
	if !slices.Equal(added, []string{"AGENTS.md", "docs/product.md", "docs/DESIGN.md", "docs/SECURITY.md"}) {
		t.Fatalf("added %q", added)
	}
	// Without the approved policies the same accept is refused, like Load.
	t.Setenv("MW_LEGACY_ISOLATED_POLICY", "")
	t.Setenv("MW_LEGACY_ISOLATED_NEXT_POLICY", "")
	if _, _, _, _, err := GuidanceExtension(boundPath, nextPath); err == nil {
		t.Fatal("GuidanceExtension bypassed the approved legacy isolated policy")
	}
	// One approved policy alone is refused: the new policy needs its own
	// independent approval.
	t.Setenv("MW_LEGACY_ISOLATED_POLICY", key)
	if _, _, _, _, err := GuidanceExtension(boundPath, nextPath); err == nil {
		t.Fatal("GuidanceExtension accepted a legacy accept without the next policy approved")
	}
}

// The accept command accepts only the proposed change: it appends core
// project document paths and nothing else. An appended path that is not
// one of the core document names is refused, even when it is a guide under
// docs/.
func TestGuidanceExtensionCorePathsOnly(t *testing.T) {
	p, _ := fixture(t)
	root := t.TempDir()
	path := filepath.Join(root, "project.json")
	b, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b, 0600); err != nil {
		t.Fatal(err)
	}
	write := func(guidance []string) string {
		t.Helper()
		raw := map[string]any{}
		if b, err := os.ReadFile(path); err != nil || json.Unmarshal(b, &raw) != nil {
			t.Fatal(err, b)
		}
		raw["Guidance"] = guidance
		b, err = json.Marshal(raw)
		if err != nil {
			t.Fatal(err)
		}
		next := filepath.Join(t.TempDir(), "next.json")
		if err := os.WriteFile(next, b, 0600); err != nil {
			t.Fatal(err)
		}
		return next
	}
	// The core document paths are accepted.
	if _, _, _, added, err := GuidanceExtension(path, write([]string{"docs/product.md", "docs/DESIGN.md", "docs/SECURITY.md"})); err != nil {
		t.Fatalf("core document paths refused: %v", err)
	} else if !slices.Equal(added, []string{"docs/product.md", "docs/DESIGN.md", "docs/SECURITY.md"}) {
		t.Fatalf("added %q", added)
	}
	// Any other path under docs/ is not part of the proposal.
	for _, bad := range []string{"docs/architecture.md", "docs/NOTES.md", "README.md", "AGENTS.md.backup"} {
		if _, _, _, _, err := GuidanceExtension(path, write([]string{"docs/product.md", bad})); err == nil {
			t.Fatalf("accepted the non-core path %q", bad)
		}
	}
}
