package main

import "testing"

// The CLI passes exact operator inputs to the ledger and refuses anything
// else before opening a transaction.
func TestRetireFeedbackArgs(t *testing.T) {
	rev := "0123456789abcdef0123456789abcdef01234567"
	r, err := retireFeedbackArgs([]string{"41", "7", "headsha", "12", rev, "fixed by #12"})
	if err != nil || r.Feedback != 41 || r.Epoch != 7 || r.Head != "headsha" || r.Source != 12 || r.Revision != rev || r.Note != "fixed by #12" {
		t.Fatal(r, err)
	}
	for _, args := range [][]string{
		{"41", "7", "headsha", "12", rev},
		{"41", "7", "headsha", "12", rev, "note", "extra"},
		{"x", "7", "headsha", "12", rev, "note"},
		{"41", "seven", "headsha", "12", rev, "note"},
		{"41", "7", "headsha", "twelve", rev, "note"},
	} {
		if _, err := retireFeedbackArgs(args); err == nil {
			t.Fatal("accepted", args)
		}
	}
}

// The CLI passes exact operator inputs for a held ordinary candidate and
// refuses anything else before opening a transaction.
func TestRetireCandidateArgs(t *testing.T) {
	rev := "0123456789abcdef0123456789abcdef01234567"
	r, err := retireCandidateArgs([]string{"41", "7", "headsha", "candsha", "12,13", rev, "covered by #12 and #13"})
	if err != nil || r.Held != 41 || r.Epoch != 7 || r.Head != "headsha" || r.Candidate != "candsha" || len(r.Replacements) != 2 || r.Replacements[0] != 12 || r.Replacements[1] != 13 || r.Revision != rev || r.Note != "covered by #12 and #13" {
		t.Fatal(r, err)
	}
	for _, args := range [][]string{
		{"41", "7", "headsha", "candsha", "12", rev},
		{"41", "7", "headsha", "candsha", "12", rev, "note", "extra"},
		{"x", "7", "headsha", "candsha", "12", rev, "note"},
		{"41", "seven", "headsha", "candsha", "12", rev, "note"},
		{"41", "7", "headsha", "candsha", "12,,13", rev, "note"},
		{"41", "7", "headsha", "candsha", "12,x", rev, "note"},
		{"41", "7", "headsha", "candsha", "", rev, "note"},
	} {
		if _, err := retireCandidateArgs(args); err == nil {
			t.Fatal("accepted", args)
		}
	}
}
