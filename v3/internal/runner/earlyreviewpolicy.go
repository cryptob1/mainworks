package runner

import (
	"encoding/json"
	"errors"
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
func EarlyReviewExtension(boundPath, nextPath string) (string, string, error) {
	bound, key, err := Load(boundPath)
	if err != nil {
		return "", "", errors.New("bound project: " + err.Error())
	}
	next, nextKey, err := Load(nextPath)
	if err != nil {
		return "", "", errors.New("new project: " + err.Error())
	}
	if next.EarlyReview == bound.EarlyReview {
		return "", "", errors.New("set EarlyReview to a different value")
	}
	bound.EarlyReview = next.EarlyReview
	// Check the effective policy and preserve unknown fields too.
	var raw [2]map[string]any
	for i, path := range []string{boundPath, nextPath} {
		b, err := os.ReadFile(path)
		if err != nil {
			return "", "", err
		}
		if err = json.Unmarshal(b, &raw[i]); err != nil {
			return "", "", err
		}
		delete(raw[i], EarlyReviewKey)
	}
	if bound.policyKey() != nextKey || !reflect.DeepEqual(raw[0], raw[1]) {
		return "", "", errors.New("the new project changes more than EarlyReview")
	}
	return key, nextKey, nil
}
