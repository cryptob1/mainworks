package runner

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"mainworks.local/v3/internal/doctor"
	"mainworks.local/v3/internal/ledger"
	"mainworks.local/v3/internal/loopwatch"
)

// Reread-loop supervision (#6012) for every launcher the runner starts. The
// launcher appends count events to a private per-job MW_LOOP_PROGRESS file;
// the runner tails it while the command runs, feeds a loopwatch.Watch and,
// on the first sustained loop of a task and epoch, records one private
// incident and asks the Factory Doctor through the #6082 protocol
// (doctor.Call). The verdict is advice only: nothing here touches the
// command, the lease, the assignment or any gate, and no turn cap exists.

// loopPollInterval is how often the progress file is read. Tests shorten it.
var loopPollInterval = 2 * time.Second

type loopSupervisor struct {
	cancel context.CancelFunc
	done   chan struct{}
	watch  *loopwatch.Watch
	state  string
	active bool
	mu     sync.Mutex
	notes  []string
}

// loopDoctor is the Factory Doctor for reread-loop incidents: the project's
// Doctor setting, else an absolute MW_DOCTOR on the runner process, else
// none, which keeps the private-only fallback.
func (p Project) loopDoctor() string {
	if p.Doctor != "" {
		return p.Doctor
	}
	if env := os.Getenv(loopwatch.DoctorEnv); filepath.IsAbs(env) && filepath.Clean(env) == env {
		return env
	}
	return ""
}

// loopState is the private dedup record of one work item: beside the doctor
// history when it is configured, else beside the recovery checkpoint.
func (p Project) loopState(id int64) string {
	if dir := p.doctorDir(); dir != "" {
		return filepath.Join(dir, "loopwatch", fmt.Sprintf("%d.json", id))
	}
	return p.recovery(id) + ".loopwatch.json"
}

// loopRequest maps a watch incident onto the shared #6082 doctor.Request:
// identifiers, stage and counts only, never paths or content.
func loopRequest(inc *loopwatch.DoctorRequest, id, epoch int64) doctor.Request {
	evidence := []string{fmt.Sprintf("events:work/%d", id)}
	for _, key := range []string{"rereads", "evictions", "reread_limit", "eviction_limit"} {
		evidence = append(evidence, fmt.Sprintf("%s:%v", key, inc.Evidence[key]))
	}
	return doctor.Request{Task: id, Stage: inc.Stage, Epoch: epoch, Revision: inc.Revision,
		Trigger: inc.Trigger, Incident: fmt.Sprintf("%s-%d-%d", inc.Trigger, id, epoch),
		Actor: inc.Actor, Cause: inc.Cause, Summary: inc.Summary, Evidence: evidence}
}

// superviseLoop starts following progress for one assignment. A restarted
// runner resumes the recorded dedup, a newer epoch is a new question and a
// stale epoch is never supervised.
func (p Project) superviseLoop(ctx context.Context, a ledger.Assignment, revision, progress string) *loopSupervisor {
	task := strconv.FormatInt(a.ID, 10)
	s := &loopSupervisor{done: make(chan struct{}), state: p.loopState(a.ID)}
	w := loopwatch.NewWatch(task, a.Epoch)
	if raw, err := os.ReadFile(s.state); err == nil {
		prior, err := loopwatch.Restore(raw)
		switch {
		case err != nil || prior.Task != task:
			// Corrupt or foreign state: start fresh.
		case prior.SetEpoch(a.Epoch) != nil:
			s.notes = append(s.notes, fmt.Sprintf("Reread-loop supervision skipped: epoch %d is older than the recorded epoch.", a.Epoch))
			close(s.done)
			return s
		default:
			w = prior
		}
	}
	w.Stage, w.Revision = a.Stage, revision
	s.watch = w
	run, cancel := context.WithCancel(ctx)
	s.cancel = cancel
	go s.follow(run, progress, p.loopDoctor(), a.ID, a.Epoch)
	return s
}

func (s *loopSupervisor) note(line string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.notes = append(s.notes, line)
}

func (s *loopSupervisor) follow(ctx context.Context, progress, doctorPath string, id, epoch int64) {
	defer close(s.done)
	tail := loopwatch.NewTail(progress)
	apply := func(e loopwatch.Event) {
		s.active = true
		s.watch.Apply(e)
	}
	ticker := time.NewTicker(loopPollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		if err := tail.Poll(apply); err != nil {
			continue
		}
		inc := s.watch.Incident()
		if inc == nil {
			continue
		}
		s.save()
		s.note(fmt.Sprintf("Reread-loop incident for work %d epoch %d: %s. The launcher asks the model once to summarize its findings or narrow its reads; the work continues under its lease.", id, epoch, inc.Cause))
		if doctorPath == "" {
			s.note("No Factory Doctor is configured; the incident stays recorded privately.")
			continue
		}
		verdict, err := doctor.Call(ctx, doctorPath, loopRequest(inc, id, epoch))
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			s.note("Factory Doctor not reached: " + doctor.ClampLine(err.Error(), 200))
			continue
		}
		s.note(fmt.Sprintf("Factory Doctor advice %s (%s) is advisory only; the assignment and its lease are unchanged.", verdict.Code, verdict.Action))
	}
}

// Stop ends the supervision when the command finished. Completion clears
// the counts, the dedup record is kept, and the private notes return for
// the assignment's log.
func (s *loopSupervisor) Stop() string {
	if s == nil {
		return ""
	}
	if s.cancel != nil {
		s.cancel()
	}
	<-s.done
	if s.watch != nil && s.active {
		s.watch.ClearCounts()
		s.save()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.notes) == 0 {
		return ""
	}
	return "\n" + strings.Join(s.notes, "\n")
}

func (s *loopSupervisor) save() {
	data := s.watch.Snapshot()
	if data == nil || os.MkdirAll(filepath.Dir(s.state), 0o700) != nil {
		return
	}
	tmp := s.state + ".tmp"
	if os.WriteFile(tmp, data, 0o600) == nil {
		_ = os.Rename(tmp, s.state)
	}
}
