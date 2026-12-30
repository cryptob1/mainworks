package main

import "testing"

// The CLI passes exact operator inputs, including the typed scope
// confirmation, to the ledger and refuses anything else before a transaction.
func TestRetireCoveredArgs(t *testing.T) {
	rev := "0123456789abcdef0123456789abcdef01234567"
	scope := "retire work 41 epoch 7 as covered by work 12"
	r, err := retireCoveredArgs([]string{"41", "7", "12", rev, scope, "covered by #12"})
	if err != nil || r.Work != 41 || r.Epoch != 7 || r.Replacement != 12 || r.Revision != rev || r.Scope != scope || r.Note != "covered by #12" {
		t.Fatal(r, err)
	}
	for _, args := range [][]string{
		{"41", "7", "12", rev, scope},
		{"41", "7", "12", rev, scope, "note", "extra"},
		{"x", "7", "12", rev, scope, "note"},
		{"41", "seven", "12", rev, scope, "note"},
		{"41", "7", "twelve", rev, scope, "note"},
	} {
		if _, err := retireCoveredArgs(args); err == nil {
			t.Fatal("accepted", args)
		}
	}
}
