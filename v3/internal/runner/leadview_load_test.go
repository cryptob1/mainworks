package runner

// The Lead view commands load a project with LoadView so the read-only view
// works on every V3 project the coordinator itself accepts, including
// upgraded legacy isolated ones that plain Load rejects by design (see
// TestLegacyIsolatedUpgrade). LoadView must never loosen plain validation:
// without the approved policy it behaves exactly like Load.

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestLoadViewApprovedLegacyIsolated(t *testing.T) {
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
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.WriteFile(deps, data, 0600))
	b, err := json.Marshal(p)
	must(err)
	must(os.WriteFile(path, b, 0600))
	key := p.policyKey()
	t.Setenv("MW_LEGACY_ISOLATED_POLICY", key)
	// Plain Load stays strict on such projects.
	if _, _, err := Load(path); err == nil {
		t.Fatal("plain Load accepted an approved legacy isolated policy")
	}
	// The read-only view load matches what the running coordinator uses.
	vp, vkey, err := LoadView(path)
	must(err)
	if vkey != key || vp.Repo != p.Repo {
		t.Fatalf("LoadView mismatched the approved policy: %q %q", vkey, vp.Repo)
	}
	// Without the approved policy LoadView is exactly as strict as Load.
	t.Setenv("MW_LEGACY_ISOLATED_POLICY", "")
	if _, _, err := LoadView(path); err == nil {
		t.Fatal("LoadView bypassed validation without the approved policy")
	}
	// A different project under the same approved policy is refused, the
	// same rule the coordinator startup path enforces.
	changed := p
	changed.TestRunner += "\ntrue"
	cb, err := json.Marshal(changed)
	must(err)
	must(os.WriteFile(path, cb, 0600))
	t.Setenv("MW_LEGACY_ISOLATED_POLICY", key)
	if _, _, err := LoadView(path); err == nil {
		t.Fatal("LoadView accepted a project under a different approved policy")
	}
}
