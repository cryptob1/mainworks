// Package promote moves one exact staging-Live revision to a production
// target through the operator's production deploy, observe and rollback
// adapters. The ledger records every decision and outcome. Staging work
// items never change: a production outcome is a separate record, and
// MW_LEDGER_LIVE always comes from verified production history.
package promote

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"mainworks.local/v3/internal/job"
	"mainworks.local/v3/internal/ledger"
)

// Production states. Live is the only verified production outcome.
const (
	Deploying      = "deploying"
	Deployed       = "deployed"
	Inconclusive   = "inconclusive"
	NotDeployed    = "not-deployed"
	Live           = "live"
	Failed         = "failed"
	RollingBack    = "rolling-back"
	RolledBack     = "rolled-back"
	RollbackFailed = "rollback-failed"
)

// Adapter verdicts. Exit 0 needs an exact receipt, exit 1 is a real failure
// and every other result (exit 75, a timeout, a missing or partial receipt)
// gives no verdict. Observation also fails on a well-formed wrong revision,
// following docs/rollout.md.
const (
	passed    = "passed"
	failed    = "failed"
	noVerdict = "inconclusive"
)

var (
	ErrDisabled     = errors.New("production promotion is disabled: the operator sets Enabled only after the owner approves this installation")
	ErrNoRelays     = errors.New("no relay is enrolled: enroll an owner-authorized relay before approving, baselining or promoting (docs/promotion.md)")
	ErrInconclusive = errors.New("production outcome is inconclusive")
	ErrFailed       = errors.New("production promotion failed")
	ErrNotDeployed  = errors.New("production deployment did not take effect")
)

// Ledger is the transactional production record. *ledger.Store implements it.
type Ledger interface {
	Production(ctx context.Context, target, revision string, fn func(*ledger.ProductionState) error) error
}

// Runner is the Coordinator side of one production target.
type Runner struct {
	Config   Config
	Ledger   Ledger
	Out      io.Writer
	Lock     string // local lock file serializing promotions of this target
	Checkout func(ctx context.Context, revision, dir string) error
	Descends func(ctx context.Context, older, newer string) (bool, error)
}

func (r *Runner) say(format string, args ...any) {
	if r.Out != nil {
		fmt.Fprintf(r.Out, format+"\n", args...)
	}
}

func (r *Runner) tx(ctx context.Context, rev string, fn func(*ledger.ProductionState) error) error {
	return r.Ledger.Production(ctx, r.Config.Target, rev, fn)
}

func (r *Runner) lock() (func(), error) {
	if r.Lock == "" {
		return func() {}, nil
	}
	f, err := os.OpenFile(r.Lock, os.O_CREATE|os.O_RDONLY|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return nil, err
	}
	if err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, fmt.Errorf("another production promotion of %s is running: %w", r.Config.Target, err)
	}
	return func() { f.Close() }, nil
}

func find(st *ledger.ProductionState, rev string) *ledger.Promotion {
	for i := range st.Promotions {
		if st.Promotions[i].Revision == rev {
			return &st.Promotions[i]
		}
	}
	return nil
}

func latest(st *ledger.ProductionState) *ledger.Promotion {
	if len(st.Promotions) == 0 {
		return nil
	}
	return &st.Promotions[len(st.Promotions)-1]
}

// verified is the newest revision that passed production observation. It
// is the only source of MW_LEDGER_LIVE and of every rollback target.
func verified(st *ledger.ProductionState) string {
	for i := len(st.Promotions) - 1; i >= 0; i-- {
		if st.Promotions[i].State == Live {
			return st.Promotions[i].Revision
		}
	}
	return ""
}

// unused finds a recorded decision that no production record consumed yet.
func unused(st *ledger.ProductionState, kind, rev string) *ledger.PromotionApproval {
	for i := range st.Approvals {
		a := &st.Approvals[i]
		if a.ID != 0 && !a.Used && a.Kind == kind && a.Revision == rev {
			return a
		}
	}
	return nil
}

func consume(st *ledger.ProductionState, id int64) {
	for i := range st.Approvals {
		if st.Approvals[i].ID == id {
			st.Approvals[i].Used = true
		}
	}
}

func event(st *ledger.ProductionState, rev, action, detail string) {
	st.Events = append(st.Events, ledger.PromotionEvent{Revision: rev, Actor: "Coordinator", Action: action, Detail: detail})
}

// blocking reports a production record that must be observed, rolled back
// or recovered before any other revision may start. Only verified Live, a
// completed rollback and a deployment that never took effect are settled.
func blocking(p ledger.Promotion) bool {
	switch p.State {
	case Live, RolledBack, NotDeployed:
		return false
	}
	return true
}

// Approve authenticates one relayed owner decision and records it bound to
// this project, target and exact revision.
func (r *Runner) Approve(ctx context.Context, data []byte, now time.Time) (Decision, error) {
	if len(r.Config.Relays) == 0 {
		return Decision{}, ErrNoRelays
	}
	d, err := Authenticate(r.Config, data, now)
	if err != nil {
		return Decision{}, err
	}
	err = r.tx(ctx, d.Revision, func(st *ledger.ProductionState) error { return approve(st, d) })
	return d, err
}

func approve(st *ledger.ProductionState, d Decision) error {
	for _, a := range st.Approvals {
		if a.Nonce == d.Nonce && a.RelayedBy == d.RelayedBy {
			return errors.New("this decision was already recorded; a replay approves nothing")
		}
	}
	if unused(st, d.Kind, d.Revision) != nil {
		return fmt.Errorf("an unused %s decision for %s is already recorded", d.Kind, d.Revision)
	}
	switch d.Kind {
	case "promote":
		if !st.StagingLive {
			return fmt.Errorf("%s has not passed staging Live in this project; only a staging-Live revision can be promoted", d.Revision)
		}
		if p := find(st, d.Revision); p != nil && p.State != NotDeployed {
			return fmt.Errorf("%s already has a production record (%s); a new decision cannot reopen it", d.Revision, p.State)
		}
	case "baseline":
		if len(st.Promotions) > 0 {
			return errors.New("production history exists; a baseline only binds the initial production revision")
		}
	}
	st.Approvals = append(st.Approvals, ledger.PromotionApproval{Kind: d.Kind, Revision: d.Revision,
		DecidedBy: d.DecidedBy, RelayedBy: d.RelayedBy, Words: d.Words, Nonce: d.Nonce, DecidedAt: d.At})
	st.Events = append(st.Events, ledger.PromotionEvent{Revision: d.Revision, Actor: d.DecidedBy,
		Action: "approved " + d.Kind, Detail: "decided by " + d.DecidedBy + ", relayed by " + d.RelayedBy + " (key " + d.Fingerprint + "), decided at " + d.At.UTC().Format(time.RFC3339)})
	return nil
}

// plan checks a new attempt and returns the verified production revision it
// replaces and the decision it consumes. Without verified production
// history it fails closed: there is no empty prior.
func plan(st *ledger.ProductionState, c Config, rev string, descends func(string) (bool, error)) (string, int64, error) {
	if !st.StagingLive {
		return "", 0, fmt.Errorf("%s has not passed staging Live in this project", rev)
	}
	a := unused(st, "promote", rev)
	if a == nil {
		return "", 0, fmt.Errorf("no unused recorded owner approval promotes %s to %s", rev, c.Target)
	}
	if l := latest(st); l != nil {
		if blocking(*l) {
			return "", 0, fmt.Errorf("the production record of %s is %s: run mw promote run %s to observe or recover it first", l.Revision, l.State, l.Revision)
		}
		if l.Revision != rev {
			ok, err := descends(l.Revision)
			if err != nil {
				return "", 0, err
			}
			if !ok {
				return "", 0, fmt.Errorf("refusing stale revision %s: it does not descend from %s, the latest production record", rev, l.Revision)
			}
		}
	}
	prior := verified(st)
	if prior == "" {
		return "", 0, errors.New("no verified production revision: bind what production serves with mw promote baseline first")
	}
	return prior, a.ID, nil
}

// Run promotes rev, or resumes its existing record with the same revision.
func (r *Runner) Run(ctx context.Context, rev string) error {
	if len(r.Config.Relays) == 0 {
		return ErrNoRelays
	}
	if !r.Config.Enabled {
		return ErrDisabled
	}
	if !Revision.MatchString(rev) {
		return errors.New("expected one exact full revision")
	}
	unlock, err := r.lock()
	if err != nil {
		return err
	}
	defer unlock()
	descends := func(old string) (bool, error) { return r.Descends(ctx, old, rev) }
	var p ledger.Promotion
	var existing bool
	var prior string
	var approval int64
	err = r.tx(ctx, rev, func(st *ledger.ProductionState) error {
		if q := find(st, rev); q != nil {
			if l := latest(st); l != q {
				return fmt.Errorf("a newer production record (%s) exists; %s is left unchanged", l.Revision, rev)
			}
			if q.State != NotDeployed {
				p, existing = *q, true
				return nil
			}
		}
		var e error
		prior, approval, e = plan(st, r.Config, rev, descends)
		return e
	})
	if err != nil {
		return err
	}
	if existing {
		return r.resume(ctx, p, false)
	}
	// Fail closed unless production still verifiably serves the recorded
	// production revision. Drift, a mismatch or no receipt changes nothing.
	if verdict, _, detail := r.observe(ctx, prior, prior); verdict != passed {
		err = fmt.Errorf("production drift: %s did not verifiably serve the recorded production revision %s (%s); nothing was deployed or rolled back", r.Config.Target, prior, verdict)
		return errors.Join(err, r.note(ctx, rev, "drift", detail))
	}
	err = r.tx(ctx, rev, func(st *ledger.ProductionState) error {
		again, id, e := plan(st, r.Config, rev, descends)
		if e != nil {
			return e
		}
		if again != prior || id != approval {
			return errors.New("production history changed during the drift check; nothing was deployed")
		}
		consume(st, id)
		if q := find(st, rev); q != nil {
			if q.State != NotDeployed {
				return errors.New("another process started this promotion")
			}
			q.State, q.Prior, q.Approval, q.Confirmed = Deploying, prior, id, false
			q.Attempts++
			p = *q
		} else {
			st.Promotions = append(st.Promotions, ledger.Promotion{Kind: "promote", Revision: rev, Prior: prior, State: Deploying, Approval: id, Attempts: 1})
			p = st.Promotions[len(st.Promotions)-1]
		}
		event(st, rev, Deploying, fmt.Sprintf("attempt %d · approval %d · MW_LEDGER_LIVE %s from verified production", p.Attempts, id, prior))
		return nil
	})
	if err != nil {
		return err
	}
	return r.resume(ctx, p, true)
}

// resume drives an existing record. A deployment with an unknown outcome
// is only observed: it is never redeployed and never rolled back on doubt.
func (r *Runner) resume(ctx context.Context, p ledger.Promotion, started bool) error {
	var err error
	for {
		switch p.State {
		case Live:
			r.say("%s is verified in production on %s", p.Revision, r.Config.Target)
			return nil
		case RolledBack:
			return fmt.Errorf("%w: %s was rolled back to the prior verified production revision %s and stays fenced", ErrFailed, p.Revision, p.Prior)
		case NotDeployed:
			return fmt.Errorf("%w: %s; production still serves the verified revision %s and nothing was rolled back. A new owner decision is needed to try again", ErrNotDeployed, p.Revision, p.Prior)
		case Deploying:
			if !started {
				// An interrupted deployment may already have changed production.
				if p, err = r.move(ctx, p.Revision, []string{Deploying}, Inconclusive, "an earlier deployment was interrupted; its outcome is unknown, so it is observed and never redeployed", nil); err != nil {
					return err
				}
				continue
			}
			started = false
			verdict, detail := r.deploy(ctx, p)
			next := map[string]string{passed: Deployed, failed: Failed, noVerdict: Inconclusive}[verdict]
			confirm := func(q *ledger.Promotion) { q.Confirmed = verdict == passed }
			if p, err = r.move(ctx, p.Revision, []string{Deploying}, next, "deploy "+detail, confirm); err != nil {
				return err
			}
			if next == Inconclusive {
				return fmt.Errorf("%w: the deployment of %s gave no verdict and may have changed production; nothing was retried or rolled back. Run mw promote run %s later to observe it", ErrInconclusive, p.Revision, p.Revision)
			}
		case Deployed, Inconclusive:
			verdict, observed, detail := r.observe(ctx, p.Revision, p.Prior)
			next := map[string]string{passed: Live, failed: Failed, noVerdict: Inconclusive}[verdict]
			if !p.Confirmed && verdict == failed {
				// The deployment was never confirmed, so a failure is only
				// attributed to this revision when the observation names it.
				switch observed {
				case p.Revision:
					// The candidate serves and fails real checks: keep the
					// guarded recovery.
				case "":
					next = Inconclusive
					detail = "no valid observed revision after an unconfirmed deployment; the failure is not attributed to " + p.Revision + " and nothing is rolled back\n" + detail
				case p.Prior:
					next = NotDeployed
					detail = "production still serves the prior verified revision " + p.Prior + "; the unconfirmed deployment did not take effect\n" + detail
				default:
					next = Inconclusive
					detail = "drift: production serves " + observed + ", neither " + p.Revision + " nor the prior verified revision " + p.Prior + "; nothing is rolled back\n" + detail
				}
			}
			if p, err = r.move(ctx, p.Revision, []string{Deployed, Inconclusive}, next, "observe "+detail, nil); err != nil {
				return err
			}
			if next == Inconclusive {
				return fmt.Errorf("%w: production observation of %s gave no verdict; nothing was rolled back. Run mw promote run %s later to observe again", ErrInconclusive, p.Revision, p.Revision)
			}
		case Failed, RollingBack, RollbackFailed:
			if p, err = r.move(ctx, p.Revision, []string{Failed, RollingBack, RollbackFailed}, RollingBack, "restoring the prior verified production revision "+p.Prior+", guarded by MW_FAILED_REVISION "+p.Revision, nil); err != nil {
				return err
			}
			verdict, detail := r.rollback(ctx, p)
			if verdict != passed {
				// The guard refuses when production does not serve the failed
				// revision. Settle only on an independent observation of prior.
				check, _, checked := r.observe(ctx, p.Prior, p.Prior)
				if check != passed {
					_, e := r.move(ctx, p.Revision, []string{RollingBack}, RollbackFailed, "rollback "+detail+"\nobserve "+checked, nil)
					return errors.Join(fmt.Errorf("%w: %s and the guarded rollback to %s did not complete; a newer or unexpected production revision is never overwritten. Investigate, then rerun mw promote run %s", ErrFailed, p.Revision, p.Prior, p.Revision), e)
				}
				detail += "\nthe rollback adapter did not restore; an independent observation confirms production serves " + p.Prior + "\n" + checked
			}
			if p, err = r.move(ctx, p.Revision, []string{RollingBack}, RolledBack, "rollback "+detail, nil); err != nil {
				return err
			}
		default:
			return fmt.Errorf("unknown production state %q", p.State)
		}
	}
}

// move changes the state of the latest production record only, so a
// retry or rollback never overwrites a newer deployment.
func (r *Runner) move(ctx context.Context, rev string, from []string, to, detail string, set func(*ledger.Promotion)) (ledger.Promotion, error) {
	var out ledger.Promotion
	err := r.tx(ctx, rev, func(st *ledger.ProductionState) error {
		q := find(st, rev)
		if q == nil {
			return fmt.Errorf("no production record for %s", rev)
		}
		if l := latest(st); l != q {
			return fmt.Errorf("a newer production record (%s) exists; %s is left unchanged", l.Revision, rev)
		}
		if !slices.Contains(from, q.State) {
			return fmt.Errorf("the production record of %s is %s, expected one of %v", rev, q.State, from)
		}
		q.State = to
		if set != nil {
			set(q)
		}
		event(st, rev, to, detail)
		out = *q
		return nil
	})
	return out, err
}

func (r *Runner) note(ctx context.Context, rev, action, detail string) error {
	return r.tx(ctx, rev, func(st *ledger.ProductionState) error {
		event(st, rev, action, detail)
		return nil
	})
}

// Baseline binds the revision production serves today as verified history,
// once, after an owner decision and a passing read-only observation with
// an empty MW_LEDGER_LIVE. The revision need not have passed staging, so a
// legacy production revision can be bound. Staging is never consulted.
func (r *Runner) Baseline(ctx context.Context, rev string) error {
	if len(r.Config.Relays) == 0 {
		return ErrNoRelays
	}
	if !Revision.MatchString(rev) {
		return errors.New("expected one exact full revision")
	}
	unlock, err := r.lock()
	if err != nil {
		return err
	}
	defer unlock()
	check := func(st *ledger.ProductionState) (int64, error) {
		if len(st.Promotions) > 0 {
			return 0, errors.New("production history exists; the initial binding is recorded only once")
		}
		a := unused(st, "baseline", rev)
		if a == nil {
			return 0, fmt.Errorf("no recorded owner decision binds %s as the production revision of %s", rev, r.Config.Target)
		}
		return a.ID, nil
	}
	var approval int64
	if err = r.tx(ctx, rev, func(st *ledger.ProductionState) error {
		var e error
		approval, e = check(st)
		return e
	}); err != nil {
		return err
	}
	verdict, _, detail := r.observe(ctx, rev, "")
	if verdict != passed {
		err = fmt.Errorf("baseline observation %s: %s is not bound as verified production", verdict, rev)
		return errors.Join(err, r.note(ctx, rev, "baseline "+verdict, detail))
	}
	err = r.tx(ctx, rev, func(st *ledger.ProductionState) error {
		id, e := check(st)
		if e != nil {
			return e
		}
		if id != approval {
			return errors.New("the recorded decisions changed during the observation")
		}
		consume(st, id)
		st.Promotions = append(st.Promotions, ledger.Promotion{Kind: "baseline", Revision: rev, State: Live, Approval: id, Confirmed: true})
		event(st, rev, Live, "initial binding verified by a read-only observation · "+detail)
		return nil
	})
	if err == nil {
		r.say("%s is bound as verified production on %s", rev, r.Config.Target)
	}
	return err
}

// Status is the production record of one target.
type Status struct {
	Enabled        bool                       `json:"enabled"`
	EnrolledRelays int                        `json:"enrolled_relays"`
	Target         string                     `json:"target"`
	Verified       string                     `json:"verified_production"`
	Promotions     []ledger.Promotion         `json:"promotions"`
	Approvals      []ledger.PromotionApproval `json:"approvals"`
	Events         []ledger.PromotionEvent    `json:"events"`
}

func (r *Runner) Status(ctx context.Context) (Status, error) {
	out := Status{Enabled: r.Config.Enabled, EnrolledRelays: len(r.Config.Relays), Target: r.Config.Target}
	err := r.tx(ctx, "", func(st *ledger.ProductionState) error {
		out.Verified = verified(st)
		out.Promotions, out.Approvals, out.Events = st.Promotions, st.Approvals, st.Events
		return nil
	})
	return out, err
}

// deploy hands the exact revision to the production deploy adapter with
// MW_LEDGER_LIVE from verified production history, never staging.
func (r *Runner) deploy(ctx context.Context, p ledger.Promotion) (string, string) {
	if p.Prior == "" {
		return noVerdict, "no verified production revision; the deploy adapter was not run"
	}
	home, err := os.MkdirTemp("", "mw-production-tree-")
	if err != nil {
		return noVerdict, "checkout: " + err.Error()
	}
	defer os.RemoveAll(home)
	tree := filepath.Join(home, "tree")
	if err = r.Checkout(ctx, p.Revision, tree); err != nil {
		return noVerdict, "checkout: " + err.Error()
	}
	o := r.adapter(ctx, r.Config.Deploy, tree, "MW_REVISION="+p.Revision, "MW_LEDGER_LIVE="+p.Prior)
	verdict := noVerdict
	switch {
	case o.code == 0 && o.observed == p.Revision:
		verdict = passed
	case o.code == 1:
		verdict = failed
	}
	return verdict, o.detail(verdict, p.Revision)
}

func (r *Runner) observe(ctx context.Context, rev, ledgerLive string) (string, string, string) {
	o := r.adapter(ctx, r.Config.Observe, "", "MW_REVISION="+rev, "MW_LEDGER_LIVE="+ledgerLive)
	verdict := noVerdict
	switch {
	case o.code == 0 && o.observed == rev:
		verdict = passed
	case o.code == 1, o.code == 0 && o.observed != "":
		verdict = failed
	}
	return verdict, o.observed, o.detail(verdict, rev)
}

// rollback restores the prior verified revision only while production
// still serves the exact failed revision, which the adapter checks.
func (r *Runner) rollback(ctx context.Context, p ledger.Promotion) (string, string) {
	o := r.adapter(ctx, r.Config.Rollback, "", "MW_REVISION="+p.Prior, "MW_FAILED_REVISION="+p.Revision, "MW_LEDGER_LIVE="+p.Prior)
	verdict := noVerdict
	if o.code == 0 && o.observed == p.Prior {
		verdict = passed
	}
	return verdict, o.detail(verdict, p.Prior)
}

type outcome struct {
	code     int    // exit status, -1 for a timeout or a start failure
	observed string // full revision in the receipt, empty when missing or partial
	log      string
}

func (o outcome) detail(verdict, want string) string {
	observed := o.observed
	if observed == "" {
		observed = "no full revision"
	}
	detail := fmt.Sprintf("%s · exit %d · observed %s · expected %s\n%s", verdict, o.code, observed, want, o.log)
	return strings.ToValidUTF8(strings.ReplaceAll(detail, "\x00", ""), "\ufffd")
}

// adapter runs one trusted production command with a fresh absolute
// receipt path and the operator's timeout.
func (r *Runner) adapter(ctx context.Context, script, dir string, env ...string) outcome {
	home, err := os.MkdirTemp("", "mw-production-")
	if err != nil {
		return outcome{code: -1, log: err.Error()}
	}
	defer os.RemoveAll(home)
	if abs, e := filepath.Abs(home); e == nil {
		home = abs
	}
	if dir == "" {
		dir = home
	}
	receipt := filepath.Join(home, "observed-revision")
	run, cancel := context.WithTimeout(ctx, time.Duration(r.Config.Seconds)*time.Second)
	defer cancel()
	cmd := exec.CommandContext(run, "/bin/sh", "-ec", script)
	cmd.Dir = dir
	cmd.Env = append([]string{"PATH=/usr/local/bin:/usr/bin:/bin", "HOME=" + home, "MW_OBSERVED_REVISION=" + receipt,
		"MW_ENVIRONMENT=production", "MW_TARGET=" + r.Config.Target}, env...)
	var out tail
	cmd.Stdout, cmd.Stderr = &out, &out
	err = job.Run(cmd)
	o := outcome{}
	if err != nil {
		o.code = -1
		var ex *exec.ExitError
		if run.Err() == nil && errors.As(err, &ex) {
			o.code = ex.ExitCode()
		}
	}
	if data, e := job.ReadRegular(receipt, 256); e == nil {
		if s := strings.TrimSpace(string(data)); Revision.MatchString(s) {
			o.observed = s
		}
	}
	o.log = out.String()
	return o
}

// tail keeps the end of adapter output, where failures are reported.
type tail struct{ b []byte }

func (t *tail) Write(p []byte) (int, error) {
	t.b = append(t.b, p...)
	if len(t.b) > 2048 {
		t.b = t.b[len(t.b)-2048:]
	}
	return len(p), nil
}

func (t *tail) String() string { return string(t.b) }
