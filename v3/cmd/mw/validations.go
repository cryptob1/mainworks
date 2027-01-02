package main

import (
	"encoding/json"
	"strconv"

	"mainworks.local/v3/internal/ledger"
)

// stateWithValidations adds running_validations, the number of candidate
// validations running now, to the mw state JSON. Every ledger field stays.
func stateWithValidations(st ledger.State, running int) (map[string]json.RawMessage, error) {
	data, err := json.Marshal(st)
	if err != nil {
		return nil, err
	}
	out := map[string]json.RawMessage{}
	if err = json.Unmarshal(data, &out); err != nil {
		return nil, err
	}
	out["running_validations"] = json.RawMessage(strconv.Itoa(running))
	return out, nil
}
