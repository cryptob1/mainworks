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

// TestProgress holds only timestamps and the final all-busy verdict.
// Never inspect test output.
type TestProgress struct {
	Waiting int64
	Attempt int64
	Busy    bool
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
		p.Waiting == 0 && p.Attempt == 0 {
		return TestProgress{}, false
	}
	return p, true
}
