// Package loopwatch is the shared V3 supervision for sustained reread
// loops (#6012): one installation logged 280+ consecutive read responses
// that reread the same sources and evicted context again and again while
// the assignment's lease stayed valid. Launchers and runners attach a Watch
// to their read accounting; when rereads and evictions pile up without any
// progress signal, exactly one private incident per (task, epoch) is
// surfaced and the optional Factory Doctor (#6082) is notified.
//
// All detection signals are counts measured since the last progress signal
// (a newly distinct read, an answer carrying findings, or completion).
// Age and elapsed time are never used, so a slow but healthy session is
// never flagged. Detection never interrupts live work, never requeues or
// duplicates the assignment, never imposes a turn cap and never bypasses
// launch gates: it only records one incident, asks the model cooperatively
// through the launcher's notice channel and advises the doctor.
package loopwatch

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// Detection bounds. They are counts of read responses and evictions since
// the last progress signal - never a cap on turns or model calls. Both sit
// far below the recorded 280+ rereads of #6012.
const (
	DefaultRereadLimit   = 20
	DefaultEvictionLimit = 12
	// DoctorEnv names the absolute executable path of the Factory Doctor
	// probe. When it is unset the incident stays recorded privately and the
	// session continues; the doctor is always advisory.
	DoctorEnv = "MW_DOCTOR"
	// DoctorTimeout bounds one doctor probe; a slow doctor never blocks a
	// launcher for long.
	DoctorTimeout = 10 * time.Second
	// CooperativeNotice is the fixed cooperative request a launcher adds to
	// the next model payload when an incident surfaces: it asks the model to
	// summarize its findings or narrow its reads. It never interrupts live
	// work and never carries private paths.
	CooperativeNotice = "[launcher notice] This session has reread the same sources and" +
		" evicted context repeatedly without new findings. In your next answer," +
		" either summarize the findings you have so far, or narrow your reads to" +
		" fewer, smaller files."
)

// DoctorRequest is the one bounded private object the #6082 protocol pipes
// to the doctor on stdin. It carries identifiers, stage and counts; it never
// quotes content and never names private paths.
type DoctorRequest struct {
	Task       string         `json:"task"`
	Stage      string         `json:"stage"`
	Epoch      any            `json:"epoch"`
	Revision   string         `json:"revision"`
	Attempts   int            `json:"attempts"`
	Failures   int            `json:"failures"`
	Retries    int            `json:"retries"`
	Recoveries int            `json:"recoveries"`
	Trigger    string         `json:"trigger"`
	Incident   string         `json:"incident"`
	Actor      string         `json:"actor"`
	Cause      string         `json:"cause"`
	Related    []string       `json:"related"`
	Summary    string         `json:"summary"`
	Evidence   map[string]any `json:"evidence"`
	Prior      any            `json:"prior"`
}

// DoctorResponse is the one JSON object the doctor writes on stdout. Code is
// lowercase-hyphenated; action is one of the five advisory actions. There is
// no implicit verified flag and, for an active assignment, advice never
// cancels work or supersedes the lease.
type DoctorResponse struct {
	Code            string `json:"code"`
	Diagnosis       string `json:"diagnosis"`
	SuggestedFix    string `json:"suggested_fix"`
	RegressionCheck string `json:"regression_check"`
	Action          string `json:"action"`
}

var doctorActions = map[string]bool{
	"none": true, "feedback": true, "resume": true, "repair": true, "escalate": true,
}

var doctorCode = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

// Validate checks the parsed doctor response against the #6082 protocol
// keys and value shapes: code, diagnosis, suggested_fix, regression_check
// and action are all required, matching the shared protocol exactly.
func (r *DoctorResponse) Validate() error {
	if r.Code == "" || !doctorCode.MatchString(r.Code) {
		return fmt.Errorf("the doctor response code must be lowercase-hyphenated")
	}
	if strings.TrimSpace(r.Diagnosis) == "" {
		return fmt.Errorf("the doctor response is missing diagnosis")
	}
	if strings.TrimSpace(r.SuggestedFix) == "" {
		return fmt.Errorf("the doctor response is missing suggested_fix")
	}
	if strings.TrimSpace(r.RegressionCheck) == "" {
		return fmt.Errorf("the doctor response is missing regression_check")
	}
	if !doctorActions[r.Action] {
		return fmt.Errorf("the doctor response action must be one of none, feedback, resume, repair, escalate")
	}
	return nil
}

// HasFindings reports whether an answer carries new findings content (never
// a bare verdict or blank text). Progress clears the sustained counts.
func HasFindings(answer map[string]any) bool {
	for _, key := range []string{"findings", "summary"} {
		switch value := answer[key].(type) {
		case string:
			if strings.TrimSpace(value) != "" {
				return true
			}
		case []any:
			if len(value) > 0 {
				return true
			}
		}
	}
	return false
}

// Watch detects sustained rereading and evicting without new findings for
// one task and epoch. It is safe for use from a single launcher goroutine.
type Watch struct {
	Task          string
	Epoch         any
	Stage         string
	Revision      string
	RereadLimit   int
	EvictionLimit int

	notified   map[string]bool
	paths      map[string]bool
	rereads    int
	evictions  int
	noticeSeen bool
}

// NewWatch returns a watch with the default detection bounds.
func NewWatch(task string, epoch any) *Watch {
	return NewWatchLimits(task, epoch, DefaultRereadLimit, DefaultEvictionLimit)
}

// NewWatchLimits returns a watch with explicit detection bounds; both bounds
// are counts, never a turn cap, and must be at least 1.
func NewWatchLimits(task string, epoch any, rereadLimit, evictionLimit int) *Watch {
	if rereadLimit < 1 || evictionLimit < 1 {
		panic("loopwatch: the reread and eviction bounds must be at least 1")
	}
	return &Watch{
		Task:          task,
		Epoch:         epoch,
		RereadLimit:   rereadLimit,
		EvictionLimit: evictionLimit,
		notified:      map[string]bool{},
		paths:         map[string]bool{},
	}
}

// ObserveRead records one read response. A newly distinct path is progress
// and clears the sustained counts.
func (w *Watch) ObserveRead(path string) {
	if w.paths[path] {
		w.rereads++
		return
	}
	w.paths[path] = true
	w.ClearCounts()
}

// ObserveEviction records one eviction forced by the context bound.
func (w *Watch) ObserveEviction() { w.evictions++ }

// ObserveAnswer records one model answer. Findings are progress; completion
// clears for good.
func (w *Watch) ObserveAnswer(answer map[string]any) {
	if done, _ := answer["done"].(bool); done {
		w.ClearCounts()
		return
	}
	if HasFindings(answer) {
		w.ClearCounts()
	}
}

// ClearCounts drops the sustained counts on progress or completion. The
// dedup record survives.
func (w *Watch) ClearCounts() { w.rereads, w.evictions = 0, 0 }

// epochNumber reports the epoch as a comparable number when it is one of
// the numeric shapes the watch carries (a launcher's int, JSON decoding's
// float64 or an explicit int64). The second result is false for anything
// else, including strings and nil.
func epochNumber(epoch any) (float64, bool) {
	switch value := epoch.(type) {
	case int:
		return float64(value), true
	case int64:
		return float64(value), true
	case float64:
		return value, true
	default:
		return 0, false
	}
}

// SetEpoch moves the watch to a newer epoch: the detection state clears and
// the dedup record stays. A stale (older numeric) epoch is refused - across
// every numeric shape, so a watch recovered from a snapshot at epoch 7
// (decoded as float64) refuses an int64 6 just as an int64 watch would.
// The item moved forward, so an older epoch can only be a replay and must
// not reset supervision.
func (w *Watch) SetEpoch(epoch any) error {
	if current, ok := epochNumber(w.Epoch); ok {
		if next, ok := epochNumber(epoch); ok && next < current {
			return fmt.Errorf("loopwatch: stale epoch %v: the watch is already at %v; epochs only move forward", normalizeEpoch(epoch), normalizeEpoch(w.Epoch))
		}
	}
	if fmt.Sprint(normalizeEpoch(epoch)) != fmt.Sprint(normalizeEpoch(w.Epoch)) {
		w.noticeSeen = false // A newer epoch may ask cooperatively once more.
	}
	w.Epoch = epoch
	w.paths = map[string]bool{}
	w.ClearCounts()
	return nil
}

// normalizeEpoch renders a numeric epoch as an integer-looking value for
// diagnostics, whatever shape carries it.
func normalizeEpoch(epoch any) any {
	if number, ok := epochNumber(epoch); ok && number == math.Trunc(number) {
		return int64(number)
	}
	return epoch
}

// Sustained reports whether detection fired: rereads past their bound, or
// evictions past their bound accompanied by at least one reread. Evictions
// alone - one large fresh read forcing many trims - are never a loop.
func (w *Watch) Sustained() bool {
	return w.rereads >= w.RereadLimit ||
		(w.evictions >= w.EvictionLimit && w.rereads > 0)
}

// Incident returns the private #6082 Doctor request for this task and epoch,
// or nil. Exactly one incident per (task, epoch) is surfaced, even while the
// assignment still holds its lease, even after repeated threshold crossings
// and across restarts.
func (w *Watch) Incident() *DoctorRequest {
	if !w.Sustained() {
		return nil
	}
	key := w.key()
	if w.notified[key] {
		return nil
	}
	w.notified[key] = true
	return &DoctorRequest{
		Task:     w.Task,
		Stage:    w.Stage,
		Epoch:    normalizeEpoch(w.Epoch),
		Revision: w.Revision,
		Trigger:  "reread-loop",
		Incident: "reread-loop",
		Actor:    "launcher",
		Cause: fmt.Sprintf("%d repeated reads and %d evictions since the last progress signal",
			w.rereads, w.evictions),
		Related: []string{},
		Summary: "sustained rereading without new findings during an active assignment",
		Evidence: map[string]any{
			"rereads":        w.rereads,
			"evictions":      w.evictions,
			"reread_limit":   w.RereadLimit,
			"eviction_limit": w.EvictionLimit,
		},
	}
}

// NoticeSeen reports whether the cooperative notice was already added, so a
// launcher never duplicates it within an epoch.
func (w *Watch) NoticeSeen() bool { return w.noticeSeen }

// MarkNotice records that the cooperative notice was added for this epoch.
func (w *Watch) MarkNotice() { w.noticeSeen = true }

// ServeNotice is the launcher's cooperative notice channel: when an incident
// has surfaced and the fixed CooperativeNotice has not been added yet for
// this epoch, ServeNotice reports true and records the notice as served, so
// the launcher appends CooperativeNotice to the next payload exactly once.
// It never interrupts live work - the notice only rides on the next payload.
func (w *Watch) ServeNotice() bool {
	if !w.Sustained() || w.noticeSeen {
		return false
	}
	w.noticeSeen = true
	return true
}

func (w *Watch) key() string { return fmt.Sprintf("%v\x00%v", w.Task, w.Epoch) }

// Snapshot is the durable detection state for restart and recovery: a
// recovered launcher must not re-notify for the same task and epoch.
func (w *Watch) Snapshot() []byte {
	paths := make([]string, 0, len(w.paths))
	for path := range w.paths {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	state := map[string]any{
		"task": w.Task, "epoch": normalizeEpoch(w.Epoch), "stage": w.Stage, "revision": w.Revision,
		"reread_limit": w.RereadLimit, "eviction_limit": w.EvictionLimit,
		"paths": paths, "rereads": w.rereads, "evictions": w.evictions,
		"notified": sortedKeys(w.notified), "notice_seen": w.noticeSeen,
	}
	encoded, err := json.Marshal(state)
	if err != nil {
		return nil
	}
	return encoded
}

// Restore rebuilds a watch from a Snapshot so restart and recovery keep the
// dedup record. Corrupt state is an error, never a panic: the detection
// bounds must be positive whole numbers when present.
func Restore(state []byte) (*Watch, error) {
	var decoded map[string]any
	if err := json.Unmarshal(state, &decoded); err != nil {
		return nil, err
	}
	rereadLimit := DefaultRereadLimit
	if v, err := limitField(decoded, "reread_limit"); err != nil {
		return nil, err
	} else if v != nil {
		rereadLimit = *v
	}
	evictionLimit := DefaultEvictionLimit
	if v, err := limitField(decoded, "eviction_limit"); err != nil {
		return nil, err
	} else if v != nil {
		evictionLimit = *v
	}
	w := NewWatchLimits(
		stringField(decoded, "task"), decoded["epoch"], rereadLimit, evictionLimit)
	w.Stage = stringField(decoded, "stage")
	w.Revision = stringField(decoded, "revision")
	if paths, ok := decoded["paths"].([]any); ok {
		for _, path := range paths {
			if s, ok := path.(string); ok {
				w.paths[s] = true
			}
		}
	}
	if v, ok := decoded["rereads"].(float64); ok {
		w.rereads = int(v)
	}
	if v, ok := decoded["evictions"].(float64); ok {
		w.evictions = int(v)
	}
	if notified, ok := decoded["notified"].([]any); ok {
		for _, key := range notified {
			if s, ok := key.(string); ok {
				w.notified[s] = true
			}
		}
	}
	if v, ok := decoded["notice_seen"].(bool); ok {
		w.noticeSeen = v
	}
	return w, nil
}

// limitField reads one detection bound from decoded state. A missing key is
// nil, nil (the default applies). A non-numeric, fractional or nonpositive
// bound is corrupt state and returns an error instead of panicking later.
func limitField(state map[string]any, name string) (*int, error) {
	raw, present := state[name]
	if !present || raw == nil {
		return nil, nil
	}
	number, ok := raw.(float64)
	if !ok || number != math.Trunc(number) || number < 1 || number > math.MaxInt32 {
		return nil, fmt.Errorf("loopwatch: corrupt state: %s must be a positive whole number", name)
	}
	limit := int(number)
	return &limit, nil
}

func stringField(state map[string]any, name string) string {
	s, _ := state[name].(string)
	return s
}

func sortedKeys(set map[string]bool) []string {
	keys := make([]string, 0, len(set))
	for key := range set {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

// Doctor is the advisory Factory Doctor notifier (#6082). It pipes one
// bounded private incident to the doctor on stdin and validates the response
// keys. It never cancels work and never fails a launch: any problem is
// returned as an error for the launcher to record privately.
type Doctor func(incident *DoctorRequest) error

// EnvDoctor builds the doctor notifier from MW_DOCTOR, or nil when it is
// absent. This is the documented fallback: without a doctor the incident
// stays recorded privately and the session continues.
func EnvDoctor(environ []string) Doctor {
	value := ""
	for _, entry := range environ {
		if len(entry) > len(DoctorEnv)+1 && entry[:len(DoctorEnv)] == DoctorEnv && entry[len(DoctorEnv)] == '=' {
			value = entry[len(DoctorEnv)+1:]
		}
	}
	if value == "" || !filepath.IsAbs(value) {
		return nil
	}
	return func(incident *DoctorRequest) error {
		encoded, err := json.Marshal(incident)
		if err != nil {
			return err
		}
		probeCtx, cancel := context.WithTimeout(context.Background(), DoctorTimeout)
		defer cancel()
		probe := exec.CommandContext(probeCtx, value)
		probe.Stdin = bytes.NewReader(encoded)
		var stdout bytes.Buffer
		probe.Stdout = &stdout
		// A killed script can orphan children that inherit the stdout pipe;
		// WaitDelay bounds the wait so a slow doctor never blocks a launcher.
		probe.WaitDelay = 2 * time.Second
		if err := probe.Run(); err != nil {
			return fmt.Errorf("the doctor could not be run: %w", err)
		}
		var response DoctorResponse
		if err := json.Unmarshal(stdout.Bytes(), &response); err != nil {
			return fmt.Errorf("the doctor response is not JSON: %w", err)
		}
		return response.Validate()
	}
}

// DoctorFromEnvironment is EnvDoctor over the process environment.
func DoctorFromEnvironment() Doctor { return EnvDoctor(os.Environ()) }
