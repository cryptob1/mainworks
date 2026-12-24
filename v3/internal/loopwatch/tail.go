package loopwatch

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"syscall"
)

// ProgressEnv names the private per-job file a launcher appends one JSON
// Event per line to (#6103). When it is set the runner tails it, owns the
// incident and asks the doctor, so the launcher never asks the doctor
// itself. EpochEnv carries the assignment epoch to the launcher.
const (
	ProgressEnv = "MW_LOOP_PROGRESS"
	EpochEnv    = "MW_EPOCH"

	maxPollBytes     = 1 << 20
	maxLineBytes     = 4096
	maxEvictPerEvent = 64
)

// Event is one line of the launcher's progress file. Read carries an opaque
// short hash of the path, never the path itself.
type Event struct {
	Read     string `json:"read,omitempty"`
	Evict    int    `json:"evict,omitempty"`
	Findings bool   `json:"findings,omitempty"`
	Done     bool   `json:"done,omitempty"`
}

// Apply feeds one progress event to the watch: counts only, never age.
func (w *Watch) Apply(e Event) {
	if e.Read != "" {
		w.ObserveRead(e.Read)
	}
	for i := 0; i < min(e.Evict, maxEvictPerEvent); i++ {
		w.ObserveEviction()
	}
	if e.Findings || e.Done {
		w.ClearCounts()
	}
}

// Tail follows a launcher's progress file. It reads only new complete
// lines, bounded per poll, never follows a symlink and ignores lines that
// are oversized or not one Event object.
type Tail struct {
	path     string
	offset   int64
	partial  []byte
	skipping bool
}

// NewTail follows path, which need not exist yet.
func NewTail(path string) *Tail { return &Tail{path: path} }

// Poll applies every new complete event line. A missing file is no news.
func (t *Tail) Poll(apply func(Event)) error {
	f, err := os.OpenFile(t.path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errors.New("loopwatch: the progress file is not a regular file")
	}
	if info.Size() < t.offset {
		// Truncated or replaced: start over.
		t.offset, t.partial, t.skipping = 0, nil, false
	}
	if _, err = f.Seek(t.offset, io.SeekStart); err != nil {
		return err
	}
	data, err := io.ReadAll(io.LimitReader(f, maxPollBytes))
	if err != nil {
		return err
	}
	t.offset += int64(len(data))
	data = append(t.partial, data...)
	t.partial = nil
	for {
		i := bytes.IndexByte(data, '\n')
		if i < 0 {
			break
		}
		line := data[:i]
		data = data[i+1:]
		if t.skipping {
			t.skipping = false
			continue
		}
		var e Event
		if len(line) <= maxLineBytes && json.Unmarshal(line, &e) == nil {
			apply(e)
		}
	}
	if len(data) > maxLineBytes {
		t.skipping = true
	} else {
		t.partial = append([]byte(nil), data...)
	}
	return nil
}
