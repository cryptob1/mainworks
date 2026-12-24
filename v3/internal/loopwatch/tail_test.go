package loopwatch

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func appendText(t *testing.T, path, text string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(text); err != nil {
		t.Fatal(err)
	}
}

func TestTailReadsCompleteBoundedLines(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "progress.jsonl")
	tail := NewTail(path)
	var events []Event
	collect := func(e Event) { events = append(events, e) }
	if err := tail.Poll(collect); err != nil || len(events) != 0 {
		t.Fatalf("a missing file is no news: %v", err)
	}
	appendText(t, path, `{"read":"a"}`+"\n"+`{"evi`)
	if err := tail.Poll(collect); err != nil || len(events) != 1 {
		t.Fatalf("only complete lines apply: %+v %v", events, err)
	}
	appendText(t, path, `ct":2}`+"\n"+"not json\n"+strings.Repeat("x", 5000)+"\n"+`{"done":true}`+"\n")
	if err := tail.Poll(collect); err != nil {
		t.Fatal(err)
	}
	if len(events) != 3 || events[1].Evict != 2 || !events[2].Done {
		t.Fatalf("garbage and oversized lines are ignored: %+v", events)
	}
	link := filepath.Join(dir, "link.jsonl")
	if err := os.Symlink(path, link); err != nil {
		t.Fatal(err)
	}
	if err := NewTail(link).Poll(collect); err == nil {
		t.Fatal("a symlinked progress file is refused")
	}
	if err := os.WriteFile(path, []byte(`{"findings":true}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := tail.Poll(collect); err != nil || len(events) != 4 || !events[3].Findings {
		t.Fatalf("a truncated file is read again from the start: %+v %v", events, err)
	}
}

func TestApplyRecordedLoopAndHealthyExploration(t *testing.T) {
	loop := NewWatch("task-apply", int64(3))
	for i := 0; i < 280; i++ {
		loop.Apply(Event{Read: "5f1d"})
	}
	if loop.Incident() == nil || loop.Incident() != nil {
		t.Fatal("the recorded loop surfaces exactly one incident")
	}
	healthy := NewWatch("task-healthy", int64(1))
	for i := 0; i < 300; i++ {
		healthy.Apply(Event{Read: fmt.Sprintf("h%d", i), Evict: 3})
		if i%7 == 0 {
			healthy.Apply(Event{Read: fmt.Sprintf("h%d", i-1)})
		}
		if i%20 == 0 {
			healthy.Apply(Event{Findings: true})
		}
		if healthy.Incident() != nil {
			t.Fatal("a healthy large exploration never surfaces an incident")
		}
	}
}

func TestNormalLongTestNeverFires(t *testing.T) {
	// A long test reports nothing for many polls, then a few rereads well
	// below the bound: no incident, whatever the duration.
	path := filepath.Join(t.TempDir(), "progress.jsonl")
	tail := NewTail(path)
	w := NewWatch("task-long", int64(1))
	for i := 0; i < 1000; i++ {
		if err := tail.Poll(w.Apply); err != nil {
			t.Fatal(err)
		}
	}
	appendText(t, path, strings.Repeat(`{"read":"a"}`+"\n", 10))
	if err := tail.Poll(w.Apply); err != nil {
		t.Fatal(err)
	}
	if w.Sustained() || w.Incident() != nil {
		t.Fatal("a normal long test never fires")
	}
}
