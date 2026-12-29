package runner

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"strings"
)

// SuiteExtension accepts only a first declaration of required suites. Compare
// the same bytes we validated, including settings outside the policy key and
// fields this version of the Coordinator does not yet understand.
func SuiteExtension(boundPath, nextPath string) (repo, old, next string, err error) {
	var projects [2]Project
	var keys [2]string
	var raw [2]map[string]any
	// A legacy adapter needs independent approval of both complete policies.
	// Neither decoding nor extending the binding grants execution privileges.
	approved := [2]string{os.Getenv("MW_LEGACY_ISOLATED_POLICY"), os.Getenv("MW_LEGACY_ISOLATED_NEXT_POLICY")}
	if (approved[0] == "") != (approved[1] == "") {
		return "", "", "", errors.New("legacy extend-suites requires both MW_LEGACY_ISOLATED_POLICY and MW_LEGACY_ISOLATED_NEXT_POLICY")
	}
	if progress := os.Getenv("MW_LEGACY_TEST_PROGRESS_POLICY"); progress != "" && progress != approved[0] {
		return "", "", "", errors.New("legacy Test Runner progress requires the current approved isolated policy")
	}
	for i, path := range []string{boundPath, nextPath} {
		data, e := os.ReadFile(path)
		if e != nil {
			return "", "", "", e
		}
		projects[i], keys[i], e = decodeProject(data, approved[i])
		if e != nil {
			return "", "", "", fmt.Errorf("%s: %w", path, e)
		}
		if i == 1 && approved[0] != "" && approved[0] == approved[1] {
			return "", "", "", errors.New("legacy suite extension requires a separately approved new policy")
		}
		dec := json.NewDecoder(bytes.NewReader(data))
		dec.UseNumber()
		if e = dec.Decode(&raw[i]); e != nil {
			return "", "", "", e
		}
		delete(raw[i], "TestFlows")
		delete(raw[i], "ReuseSuites")
	}
	bound, proposed := projects[0], projects[1]
	if len(bound.TestFlows) != 0 || len(bound.ReuseSuites) != 0 || len(proposed.TestFlows) == 0 {
		return "", "", "", errors.New("extend-suites requires a first TestFlows declaration on a project without TestFlows or ReuseSuites")
	}
	// Discovery already owns these per-file IDs. They cannot become new
	// deterministic suites through a journey declaration.
	for _, flow := range proposed.TestFlows {
		for _, id := range flow.Suites {
			for _, framework := range bound.TestDiscovery {
				if strings.HasPrefix(id, framework.Suite+":") {
					return "", "", "", fmt.Errorf("suite %q belongs to existing TestDiscovery", id)
				}
			}
		}
	}
	// decodeProject has checked every flow and the distinct reuse subset.
	// Comparing the complete structs also catches case-insensitive aliases
	// and legacy command spellings that affect the effective configuration.
	bound.TestFlows = proposed.TestFlows
	bound.ReuseSuites = proposed.ReuseSuites
	if !reflect.DeepEqual(bound, proposed) || !reflect.DeepEqual(raw[0], raw[1]) ||
		bound.policyKey() != keys[1] || keys[0] == keys[1] {
		return "", "", "", errors.New("the new project changes more than TestFlows and ReuseSuites")
	}
	return bound.Repo, keys[0], keys[1], nil
}
