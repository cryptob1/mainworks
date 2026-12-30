package job

import (
	"encoding/json"
	"os"
)

// TestProgressEnv names a private file outside the checkout and container
// where a trusted mw-test reports slot-wait timestamps.
const TestProgressEnv = "MW_TEST_PROGRESS"

// TestDeadlineEnv carries the assignment deadline in Unix milliseconds.
const TestDeadlineEnv = "MW_TEST_DEADLINE_MS"

// TestTimeoutExit requires a matching private terminal receipt.
const TestTimeoutExit = 78

// CgroupOOMExit is reserved for a measured increase in memory.events.
const CgroupOOMExit = 82

const (
	ExecutionTimeout = "execution-timeout"
	MemoryShortage   = "memory-shortage"
	OutOfMemory      = "oom"
)

// Attempt precedes admission and stays a timing value: a placement can be
// refused arbitrarily slowly. Only Started attests admission, and it is
// written from the trusted host supervisor's verified container start —
// never derived from candidate output or elapsed time.
type TestProgress struct {
	Waiting  int64
	Attempt  int64
	Busy     bool
	Revision string `json:",omitempty"`
	Cause    string `json:",omitempty"`
	Deadline int64  `json:",omitempty"`
	Started  bool
}

// Write replaces the report atomically. An empty path disables reporting.
func (p TestProgress) Write(path string) {
	if path == "" {
		return
	}
	data, err := json.Marshal(p)
	if err != nil {
		return
	}
	tmp := path + ".new"
	if os.WriteFile(tmp, data, 0600) == nil {
		_ = os.Rename(tmp, path)
	}
}

// ReadTestProgress accepts only a bounded, internally consistent report
// whose timestamps fall between start and now.
func ReadTestProgress(path string, start, now int64) (TestProgress, bool) {
	var p TestProgress
	data, err := ReadRegular(path, 256)
	if err != nil || json.Unmarshal(data, &p) != nil {
		return TestProgress{}, false
	}
	valid := func(v int64) bool { return v == 0 || v >= start && v <= now }
	if !valid(p.Waiting) || !valid(p.Attempt) ||
		p.Attempt != 0 && p.Attempt < p.Waiting ||
		p.Busy && (p.Waiting == 0 || p.Attempt != 0) ||
		// A start attestation without a live placement, or beside a capacity
		// wait, is an inconsistent record and releases nothing.
		p.Started && (p.Attempt == 0 || p.Busy) ||
		p.Waiting == 0 && p.Attempt == 0 && p.Cause != MemoryShortage {
		return TestProgress{}, false
	}
	switch p.Cause {
	case "":
		return p, p.Revision == "" && p.Deadline == 0
	case ExecutionTimeout:
		return p, !p.Busy && p.Revision != "" && p.Attempt != 0 && p.Deadline > p.Attempt && p.Deadline <= now
	case MemoryShortage:
		return p, !p.Busy && p.Revision != "" && p.Attempt == 0 && p.Deadline == 0
	case OutOfMemory:
		return p, !p.Busy && p.Revision != "" && p.Attempt != 0 && p.Deadline == 0
	default:
		return TestProgress{}, false
	}
}
