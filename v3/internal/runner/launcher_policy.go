package runner

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
)

// LauncherExtension loads the bound project and its proposed replacement
// with Load and accepts only a change of the Builder and Review commands,
// so a project can move to the launchers the running engine releases (or
// back to the recorded previous commands) without the full Bind refusing a
// policy digest change while work is unfinished. Everything else - lanes,
// accounts, machines, proofs, limits - must stay equivalent, and unknown
// fields are preserved and compared too. Like EarlyReviewExtension it
// returns the validated bound repo and the two policy digests, so callers
// never reload the proposed file through ordinary loading.
func LauncherExtension(boundPath, nextPath string) (repo, from, to string, err error) {
	var raw [2]map[string]any
	var projects [2]Project
	var keys [2]string
	for i, path := range []string{boundPath, nextPath} {
		data, e := os.ReadFile(path)
		if e != nil {
			return "", "", "", e
		}
		projects[i], keys[i], e = decodeProject(data, "")
		if e != nil {
			return "", "", "", fmt.Errorf("%s: %w", path, e)
		}
		dec := json.NewDecoder(bytes.NewReader(data))
		dec.UseNumber()
		if e = dec.Decode(&raw[i]); e != nil {
			return "", "", "", fmt.Errorf("%s: %w", path, e)
		}
		delete(raw[i], "Builder")
		delete(raw[i], "Review")
	}
	bound, proposed := projects[0], projects[1]
	if bound.Builder == proposed.Builder && bound.Review == proposed.Review {
		return "", "", "", errors.New("set the Builder or Review command to a different value")
	}
	// Removing the command change must reproduce the bound policy key
	// exactly; anything else, including an added account or check, is
	// refused before the ledger swap is attempted.
	bound.Builder, bound.Review = proposed.Builder, proposed.Review
	if bound.policyKey() != keys[1] || !reflect.DeepEqual(raw[0], raw[1]) {
		return "", "", "", errors.New("the new project changes more than the Builder and Review commands")
	}
	return proposed.Repo, keys[0], keys[1], nil
}
