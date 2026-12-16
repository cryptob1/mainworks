package dashboard

import (
	"mainworks.local/v3/internal/ledger"
	"os"
	"path/filepath"
	"testing"
)

func TestPublicActivity(t *testing.T) {
	path := filepath.Join(t.TempDir(), "activity.json")
	if err := os.WriteFile(path, []byte(`{"5":{"work_id":2,"actor":"Validator","action":"failed","revision":"abc","summary":"Wrong invoice","screenshot":"/test.png"},"6":{"work_id":2,"actor":"Validator","action":"failed","revision":"abc","screenshot":"https://example.com/x?secret=1"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	notes, stamp, err := ReadActivity(path)
	if err != nil || stamp == "" {
		t.Fatal(err)
	}
	event := ledger.Event{ID: 5, WorkID: 2, Action: "failed", Actor: "Validator", Revision: "abc"}
	events := []ledger.Event{event, event, event, event}
	events[1].Revision = "other"
	events[2].WorkID = 3
	events[3].ID = 6
	notes.Attach(events)
	if events[0].Summary != "Wrong invoice" || events[0].Screenshot != "/test.png" {
		t.Fatal(events)
	}
	note := notes[5]
	for _, observed := range []string{"", "older", "abc"} {
		live := event
		live.Environment = "live"
		live.Stage = "live"
		live.Action = "passed"
		note.Action = "passed"
		notes[5] = note
		live.Observed = observed
		rows := []ledger.Event{live}
		notes.Attach(rows)
		if (rows[0].Screenshot != "") != (observed == "abc") {
			t.Fatal(observed, rows)
		}
	}
	note.Action = "failed"
	note.Screenshot = "evidence/test.png"
	notes[5] = note
	clean := []ledger.Event{event}
	notes.Attach(clean)
	if clean[0].Screenshot != "" {
		t.Fatal("page-relative screenshot")
	}
	for _, e := range events[1:] {
		if e.Screenshot != "" || e.Summary != "" {
			t.Fatal(e)
		}
	}
}
