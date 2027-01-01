package runner

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
)

const EarlyReviewKey = "EarlyReview"

// EarlyReviewExtension loads the bound project and its proposed replacement
// and accepts only a change of the EarlyReview switch, so a live project can
// opt in or roll back without the full Bind refusing a policy digest change
// while work is unfinished. Everything else - lanes, accounts, commands,
// machines - must stay byte-for-byte equivalent, and unknown fields are
// preserved and compared too.
//
// A project bound under the approved legacy isolated policy needs the same
// explicit, operator-supplied approval of the proposed policy that
// extend-suites already accepts: MW_LEGACY_ISOLATED_POLICY must pin the
// exact current bound digest and MW_LEGACY_ISOLATED_NEXT_POLICY the exact
// proposed digest. Each file is decoded against its own named approval, so
// a changed Test Runner, MigrationSandbox, check, gate or account setting
// cannot slip through the swap. Without a legacy pin the ordinary strict
// loading applies and no proposal approval exists. Like SuiteExtension, it
// returns the validated bound repo and the proposed EarlyReview state, so
// callers never reload the proposed file through ordinary loading.
func EarlyReviewExtension(boundPath, nextPath string) (repo string, early bool, from, to string, err error) {
	approved := [2]string{os.Getenv("MW_LEGACY_ISOLATED_POLICY"), os.Getenv("MW_LEGACY_ISOLATED_NEXT_POLICY")}
	if (approved[0] == "") != (approved[1] == "") {
		return "", false, "", "", errors.New("legacy extend-early-review requires both MW_LEGACY_ISOLATED_POLICY and MW_LEGACY_ISOLATED_NEXT_POLICY")
	}
	if progress := os.Getenv("MW_LEGACY_TEST_PROGRESS_POLICY"); progress != "" && progress != approved[0] {
		return "", false, "", "", errors.New("legacy Test Runner progress requires the current approved isolated policy")
	}
	var projects [2]Project
	var keys [2]string
	var raw [2]map[string]any
	for i, path := range []string{boundPath, nextPath} {
		data, e := os.ReadFile(path)
		if e != nil {
			return "", false, "", "", e
		}
		projects[i], keys[i], e = decodeProject(data, approved[i])
		if e != nil {
			return "", false, "", "", fmt.Errorf("%s: %w", path, e)
		}
		dec := json.NewDecoder(bytes.NewReader(data))
		dec.UseNumber()
		if e = dec.Decode(&raw[i]); e != nil {
			return "", false, "", "", e
		}
		delete(raw[i], EarlyReviewKey)
	}
	bound, proposed := projects[0], projects[1]
	if proposed.EarlyReview == bound.EarlyReview {
		return "", false, "", "", errors.New("set EarlyReview to a different value")
	}
	if approved[0] != "" && approved[0] == approved[1] {
		return "", false, "", "", errors.New("legacy extend-early-review requires a separately approved new policy")
	}
	bound.EarlyReview = proposed.EarlyReview
	// Check the effective policy and preserve unknown fields too. The
	// switch is part of the policy key, so identical digests cannot pass.
	if bound.policyKey() != keys[1] || !reflect.DeepEqual(raw[0], raw[1]) {
		return "", false, "", "", errors.New("the new project changes more than EarlyReview")
	}
	return bound.Repo, proposed.EarlyReview, keys[0], keys[1], nil
}
