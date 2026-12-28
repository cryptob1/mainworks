package main

// An operator-owned ordered list of approved goals lets an idle factory pick
// up the next approved product goal once. MW_APPROVED_GOALS names a JSON file
// outside the checkout, like MW_PLANNER and MW_LEAD_DIR. The loop reads it on
// idle and hands the first goal without work to the configured project Lead
// through the same planGoalIDs path as `mw goal`. Everything then passes the
// usual planning and delivery gates. There is no separate scheduler: the list
// is only consulted when the queue is empty, drain stays finite, and a paused
// or blocked queue commissions nothing. The file is never written by mw.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"mainworks.local/v3/internal/ledger"
	"mainworks.local/v3/internal/runner"
)

const approvedGoalsEnv = "MW_APPROVED_GOALS"

const approvedGoalsLimit = 64 << 10

// approvedGoalsPath resolves the operator-owned list. An unset variable
// disables the feature. A configured path must be an absolute regular-file
// path outside the bare repository, like every other operator-owned input.
func approvedGoalsPath(p runner.Project) (string, error) {
	path := os.Getenv(approvedGoalsEnv)
	if path == "" {
		return "", nil
	}
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return "", fmt.Errorf("%s must be an absolute path to an operator-owned JSON file outside the repository", approvedGoalsEnv)
	}
	if rel, err := filepath.Rel(filepath.Clean(p.Repo), path); err == nil && filepath.IsLocal(rel) {
		return "", fmt.Errorf("%s must stay outside the repository %s", approvedGoalsEnv, p.Repo)
	}
	return path, nil
}

// readApprovedGoals reads the ordered list. The order is the operator's; the
// loop never infers priorities. An empty or absent list is valid and plans
// nothing: an empty list never reaches the planner.
func readApprovedGoals(path string) ([]string, error) {
	info, err := os.Lstat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("not a regular file")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if len(data) > approvedGoalsLimit {
		return nil, fmt.Errorf("the list is larger than %d bytes", approvedGoalsLimit)
	}
	var goals []string
	if err = json.Unmarshal(data, &goals); err != nil {
		return nil, fmt.Errorf("expected one JSON array of goal strings: %w", err)
	}
	for i, goal := range goals {
		goal = strings.TrimSpace(goal)
		if goal == "" || len(goal) > 8192 || !utf8.ValidString(goal) {
			return nil, fmt.Errorf("goal %d needs nonempty plain text of at most 8 KiB", i+1)
		}
		goals[i] = goal
	}
	return goals, nil
}

// goalBackoff keeps the planner off the network after a failure. The wait
// grows with consecutive failures for the same goal and resets when the
// operator replaces the list with a different first unplanned goal. One
// goalBackoff is shared by every worker of a loop process, so a failing
// planner is not retried by the next idle worker.
type goalBackoff struct {
	until time.Time
	fails int
	goal  string
}

func commissionBackoff(fails int) time.Duration {
	if fails < 1 {
		fails = 1
	}
	d := time.Minute << uint(min(fails-1, 5))
	return min(d, 30*time.Minute)
}

// goalSummary clips a goal for one status line.
func goalSummary(goal string) string {
	goal = strings.ReplaceAll(goal, "\n", " ")
	if len(goal) > 60 {
		goal = goal[:57] + "..."
	}
	return strconv.Quote(goal)
}

// workStall reports whether open work is parked or blocked, with its stage
// for the idle reason. Ordinary in-progress work is not stalled.
func workStall(w ledger.Work) (status string, stalled bool) {
	status = w.Stage
	switch {
	case w.Parked():
		return status + ", parked", true
	case w.Attention != "":
		return status + ", needs attention: " + w.Attention, true
	case w.Waiting != "":
		return status + ", waiting: " + w.Waiting, true
	}
	return status, false
}

// commissionApproved runs when an idle loop worker finds the queue empty.
// Only the first worker of a loop process calls it, so the planner sees one
// caller per process and the shared backoff holds for all of them. It
// returns a one-time event, a stable idle reason or an error. Only a store
// failure is an error; operator input problems become reasons and never
// create work. At most one unplanned goal is commissioned per call, through
// planGoalIDs, so planning and delivery stay exactly as configured.
func commissionApproved(ctx context.Context, s *ledger.Store, p runner.Project, bo *goalBackoff) (event, reason string, err error) {
	return commissionApprovedGate(ctx, s, p, bo, nil)
}

// commissionApprovedGate is commissionApproved with a test seam. The gate,
// when set, runs inside the commissioning critical section after the goal
// lock is held, so a test can observe concurrent commissioning attempts
// without changing any production behavior.
func commissionApprovedGate(ctx context.Context, s *ledger.Store, p runner.Project, bo *goalBackoff, inCriticalSection func()) (event, reason string, err error) {
	path, err := approvedGoalsPath(p)
	if err != nil {
		return "", "", err
	}
	if path == "" {
		return "", "", nil
	}
	goals, err := readApprovedGoals(path)
	if err != nil {
		return "", "the approved goals file is unusable: " + err.Error(), nil
	}
	if len(goals) == 0 {
		// An empty list never reaches the planner, paused or not.
		return "", "", nil
	}
	paused, err := s.Paused(ctx)
	if err != nil {
		return "", "", err
	}
	if paused {
		return "", "dispatch is paused, the next approved goal waits for the operator", nil
	}
	// The commissioning right covers the reads below, not only planning:
	// while this loop holds it, no other commissioning loop can plan or
	// commit, so the open-work snapshot cannot miss work that another
	// commissioning loop is committing right now. A stale snapshot would
	// count a goal as delivered while its work is still open. Creators
	// outside the commissioning path (`mw goal` and the Lead hand-over,
	// through planGoalIDs) do not take this lock, so every listed goal's
	// IDs are read before the open-work snapshot: work they commit in
	// between is then present in the snapshot as open, never as delivered.
	unlock, ok, err := s.TryGoalLock(ctx)
	if err != nil {
		return "", "", err
	}
	if !ok {
		return "", "another loop is commissioning an approved goal", nil
	}
	defer unlock()
	if inCriticalSection != nil {
		inCriticalSection()
	}
	type listedGoal struct {
		goal string
		ids  []int64
	}
	listed := make([]listedGoal, 0, len(goals))
	for _, goal := range goals {
		ids, err := s.Goal(ctx, goal)
		if err != nil {
			return "", "", err
		}
		listed = append(listed, listedGoal{goal, ids})
	}
	open, err := s.FollowUp(ctx)
	if err != nil {
		return "", "", err
	}
	// Parked or blocked work anywhere in the project stays unresolved. The
	// idle reason explains the status with its work ID instead of masking it
	// or planning past it, whether or not its goal is on the list.
	unresolved := map[int64]ledger.Work{}
	for _, w := range open {
		unresolved[w.ID] = w
		if status, stuck := workStall(w); stuck {
			return "", fmt.Sprintf("work #%d for %s is unresolved (%s) and stays for the operator", w.ID, goalSummary(w.Goal), status), nil
		}
	}
	for _, g := range listed {
		if len(g.ids) == 0 {
			// The first goal without work. This loop already holds
			// the commissioning right, so racing loops and a restart
			// plan the goal once through the configured Lead planner.
			if time.Now().Before(bo.until) {
				if bo.goal != g.goal {
					// The operator replaced the list while this
					// worker was in backoff; start fresh.
					*bo = goalBackoff{}
				} else {
					return "", fmt.Sprintf("the planner was unavailable, %s is retried after a backoff of %s", goalSummary(g.goal), commissionBackoff(max(bo.fails, 1))), nil
				}
			}
			_, _, err = planGoalIDs(ctx, s, p, g.goal)
			if err != nil {
				if bo.goal != g.goal {
					bo.fails = 0
				}
				bo.goal = g.goal
				bo.fails++
				bo.until = time.Now().Add(commissionBackoff(bo.fails))
				return "", fmt.Sprintf("commissioning an approved goal failed, %s is retried in %s: %v", goalSummary(g.goal), commissionBackoff(bo.fails), err), nil
			}
			*bo = goalBackoff{}
			return "commissioned approved goal " + goalSummary(g.goal), "", nil
		}
		// Work for this goal exists. Delivered goals fall through to the
		// next one; anything still open holds the ordered list.
		for _, id := range g.ids {
			if w, ok := unresolved[id]; ok {
				status, stuck := workStall(w)
				if stuck {
					return "", fmt.Sprintf("approved goal %s is unresolved as #%d (%s)", goalSummary(g.goal), w.ID, status), nil
				}
				return "", fmt.Sprintf("approved goal %s is in progress as #%d (%s) and stays unresolved until it is delivered", goalSummary(g.goal), w.ID, status), nil
			}
		}
	}
	return "", "", nil
}

// approvedGoalsLines reports the list and the idle reason for the Lead
// status. It is read-only: it never plans, never starts the planner and never
// writes anything. Work that is merely in progress is reported as such; only
// genuinely idle situations get an "Idle reason" line. The goal IDs are read
// before the open-work snapshot, so work another loop commits between the two
// reads is seen as open, never as delivered.
func approvedGoalsLines(ctx context.Context, s *ledger.Store, p runner.Project) []string {
	path, err := approvedGoalsPath(p)
	if err != nil {
		return []string{"Approved goals: " + err.Error()}
	}
	if path == "" {
		return nil
	}
	goals, err := readApprovedGoals(path)
	if err != nil {
		return []string{"Approved goals: the file is unusable: " + err.Error()}
	}
	if len(goals) == 0 {
		return []string{"Approved goals: the list is empty"}
	}
	type listedGoal struct {
		goal string
		ids  []int64
	}
	listed := make([]listedGoal, 0, len(goals))
	for _, goal := range goals {
		ids, err := s.Goal(ctx, goal)
		if err != nil {
			return []string{"Approved goals: unavailable: " + err.Error()}
		}
		listed = append(listed, listedGoal{goal, ids})
	}
	open, err := s.FollowUp(ctx)
	if err != nil {
		return []string{"Approved goals: unavailable: " + err.Error()}
	}
	paused, err := s.Paused(ctx)
	if err != nil {
		return []string{"Approved goals: unavailable: " + err.Error()}
	}
	unresolved := map[int64]ledger.Work{}
	for _, w := range open {
		unresolved[w.ID] = w
	}
	inList := map[int64]bool{}
	delivered, inProgress, unplanned := 0, 0, 0
	var stallLine string
	for _, g := range listed {
		if len(g.ids) == 0 {
			unplanned++
			continue
		}
		open_ := false
		for _, id := range g.ids {
			w, ok := unresolved[id]
			if !ok {
				continue
			}
			inList[id] = true
			open_ = true
			if stallLine == "" {
				if status, stuck := workStall(w); stuck {
					stallLine = fmt.Sprintf("Idle reason: approved goal %s is unresolved as #%d (%s)", goalSummary(g.goal), w.ID, status)
				}
			}
		}
		if open_ {
			inProgress++
		} else {
			delivered++
		}
	}
	// Parked or blocked project work whose goal is not on the list holds the
	// factory the same way and is reported here with its work ID.
	for _, w := range open {
		if status, stuck := workStall(w); stuck && !inList[w.ID] {
			stallLine = fmt.Sprintf("Idle reason: work #%d for %s is unresolved (%s)", w.ID, goalSummary(w.Goal), status)
			break
		}
	}
	lines := []string{fmt.Sprintf("Approved goals: %d (%d delivered, %d in progress, %d unplanned)", len(goals), delivered, inProgress, unplanned)}
	switch {
	case stallLine != "":
		lines = append(lines, stallLine)
	case unplanned > 0:
		if paused {
			lines = append(lines, "Idle reason: dispatch is paused, the next approved goal waits for the operator")
		} else {
			lines = append(lines, "Idle reason: the next approved goal is commissioned once through the Lead planner when a loop is idle")
		}
	case inProgress == 0:
		lines = append(lines, "Idle reason: every approved goal is delivered")
	}
	return lines
}
