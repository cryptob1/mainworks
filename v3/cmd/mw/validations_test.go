package main

import (
	"encoding/json"
	"testing"

	"mainworks.local/v3/internal/ledger"
)

func TestStateRunningValidations(t *testing.T) {
	out, err := stateWithValidations(ledger.State{}, 2)
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(out)
	if err != nil {
		t.Fatal(err)
	}
	var back struct {
		Running *int `json:"running_validations"`
	}
	if err = json.Unmarshal(data, &back); err != nil || back.Running == nil || *back.Running != 2 {
		t.Fatalf("mw state lacks running_validations: %s %v", data, err)
	}
}
