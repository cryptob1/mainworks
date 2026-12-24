package promote

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"mainworks.local/v3/internal/ledger"
)

// Synthetic revisions only. rev0 stands for a legacy production revision
// that never passed staging; rev1 to rev4 passed staging Live in order.
var history = []string{
	"1000000000000000000000000000000000000000",
	"2000000000000000000000000000000000000000",
	"3000000000000000000000000000000000000000",
	"4000000000000000000000000000000000000000",
	"5000000000000000000000000000000000000000",
}
var rev0, rev1, rev2, rev3, rev4 = history[0], history[1], history[2], history[3], history[4]

var errAny = errors.New("any error")

// fakeLedger keeps the production record in memory, all or nothing, and
// enforces the same invariants as the database.
type fakeLedger struct {
	staging    map[string]bool
	approvals  []ledger.PromotionApproval
	promotions []ledger.Promotion
	events     []ledger.PromotionEvent
	next       int64
}

func (f *fakeLedger) Production(_ context.Context, target, rev string, fn func(*ledger.ProductionState) error) error {
	st := ledger.ProductionState{Target: target, Revision: rev, StagingLive: rev != "" && f.staging[rev],
		Approvals: slices.Clone(f.approvals), Promotions: slices.Clone(f.promotions), Events: slices.Clone(f.events)}
	if err := fn(&st); err != nil {
		return err
	}
	nonces, used := map[string]bool{}, map[int64]bool{}
	for i := range st.Approvals {
		a := &st.Approvals[i]
		if nonces[a.RelayedBy+"/"+a.Nonce] {
			return errors.New("duplicate nonce")
		}
		nonces[a.RelayedBy+"/"+a.Nonce] = true
		if a.ID == 0 {
			f.next++
			a.ID = f.next
		} else if i < len(f.approvals) && f.approvals[i].Used && !a.Used {
			return errors.New("approval reopened")
		}
		used[a.ID] = a.Used
	}
	seen := map[int64]bool{}
	for i := range st.Promotions {
		p := &st.Promotions[i]
		if !used[p.Approval] || seen[p.Approval] {
			return errors.New("a production record needs its own consumed approval")
		}
		seen[p.Approval] = true
		if p.ID == 0 {
			f.next++
			p.ID = f.next
		}
	}
	for i := range st.Events {
		if st.Events[i].ID == 0 {
			f.next++
			st.Events[i].ID = f.next
		}
	}
	f.approvals, f.promotions, f.events = st.Approvals, st.Promotions, st.Events
	return nil
}

type fixture struct {
	t   *testing.T
	dir string
	key ed25519.PrivateKey
	led *fakeLedger
	r   *Runner
}

// Fake production adapters share one "current" file. Mode files steer them:
// deploy-mode, observe-mode (observations of a new revision), drift-mode
// (observations of the recorded production revision) and rollback-mode.
func newFixture(t *testing.T) *fixture {
	dir := t.TempDir()
	path := func(name string) string { return filepath.Join(dir, name) }
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	f := &fixture{t: t, dir: dir, key: key, led: &fakeLedger{staging: map[string]bool{rev1: true, rev2: true, rev3: true, rev4: true}}}
	f.write("current", rev0+"\n")
	c := Config{Enabled: true, Project: "synthetic", Repo: "/srv/synthetic.git", Target: "production", Owners: []string{"owner"},
		Relays: map[string]RelayKey{"claude-b": {PublicKey: hex.EncodeToString(pub), Fingerprint: Fingerprint(pub)}}, Seconds: 10,
		Deploy: fmt.Sprintf(`echo "$MW_REVISION $MW_LEDGER_LIVE $MW_ENVIRONMENT" >> %[1]q
test -n "$MW_LEDGER_LIVE" && test "$(cat %[3]q)" = "$MW_LEDGER_LIVE" || exit 75
mode=$(cat %[2]q 2>/dev/null || true)
case "$mode" in
refuse) exit 75 ;;
fail) printf '%%s\n' "$MW_REVISION" > %[3]q; exit 1 ;;
fail-other) printf '%%s\n' %[4]q > %[3]q; exit 1 ;;
uncertain) printf '%%s\n' "$MW_REVISION" > %[3]q; exit 75 ;;
noreceipt) printf '%%s\n' "$MW_REVISION" > %[3]q; exit 0 ;;
esac
printf '%%s\n' "$MW_REVISION" > %[3]q
cp %[3]q "$MW_OBSERVED_REVISION"`, path("deploy.log"), path("deploy-mode"), path("current"), rev4),
		Observe: fmt.Sprintf(`echo "$MW_REVISION|$MW_LEDGER_LIVE" >> %[1]q
if [ "$MW_REVISION" = "$MW_LEDGER_LIVE" ]; then mode=$(cat %[2]q 2>/dev/null || true); else mode=$(cat %[3]q 2>/dev/null || true); fi
case "$mode" in
75) exit 75 ;;
noreceipt) exit 0 ;;
1) cp %[4]q "$MW_OBSERVED_REVISION"; exit 1 ;;
1-noreceipt) exit 1 ;;
1-malformed) printf 'abc1234 not a revision\n' > "$MW_OBSERVED_REVISION"; exit 1 ;;
esac
cur=$(cat %[4]q)
printf '%%s\n' "$cur" > "$MW_OBSERVED_REVISION"
test "$cur" = "$MW_REVISION" || exit 1`, path("observe.log"), path("drift-mode"), path("observe-mode"), path("current")),
		Rollback: fmt.Sprintf(`echo "$MW_FAILED_REVISION $MW_REVISION $MW_LEDGER_LIVE" >> %[1]q
test "$(cat %[2]q)" = "$MW_FAILED_REVISION" || exit 75
test ! -e %[3]q || exit 1
printf '%%s\n' "$MW_REVISION" > %[2]q
cp %[2]q "$MW_OBSERVED_REVISION"`, path("rollback.log"), path("current"), path("rollback-mode"))}
	f.r = &Runner{Config: c, Ledger: f.led, Out: io.Discard, Lock: path("lock"),
		Checkout: func(_ context.Context, _, dir string) error { return os.MkdirAll(dir, 0700) },
		Descends: func(_ context.Context, a, b string) (bool, error) { return slices.Index(history, a) < slices.Index(history, b), nil }}
	return f
}

func (f *fixture) write(name, text string) {
	if err := os.WriteFile(filepath.Join(f.dir, name), []byte(text), 0600); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) remove(name string) {
	if err := os.Remove(filepath.Join(f.dir, name)); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) current() string {
	data, _ := os.ReadFile(filepath.Join(f.dir, "current"))
	return strings.TrimSpace(string(data))
}

func (f *fixture) lines(name string) []string {
	data, _ := os.ReadFile(filepath.Join(f.dir, name))
	return strings.FieldsFunc(string(data), func(r rune) bool { return r == '\n' })
}

func (f *fixture) seal(kind, rev string, change func(*Decision)) []byte {
	d := Decision{Scope: Scope, Kind: kind, Project: "synthetic", Target: "production", Revision: rev, DecidedBy: "owner", RelayedBy: "claude-b",
		Words: "Promote this exact revision to production.", Nonce: rand.Text(), At: time.Now()}
	if change != nil {
		change(&d)
	}
	data, err := Sign(d, f.key)
	if err != nil {
		f.t.Fatal(err)
	}
	return data
}

func (f *fixture) approve(kind, rev string) {
	f.t.Helper()
	if _, err := f.r.Approve(f.t.Context(), f.seal(kind, rev, nil), time.Now()); err != nil {
		f.t.Fatal(err)
	}
}

// bind records the initial production binding: the legacy revision rev0,
// observed read-only with an empty MW_LEDGER_LIVE.
func (f *fixture) bind() {
	f.t.Helper()
	f.approve("baseline", rev0)
	if err := f.r.Baseline(f.t.Context(), rev0); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) run(rev string, want error, state string) {
	f.t.Helper()
	err := f.r.Run(f.t.Context(), rev)
	if (want == nil) != (err == nil) || want != nil && want != errAny && !errors.Is(err, want) {
		f.t.Fatalf("run %s: %v", rev, err)
	}
	if got := f.state(rev); got != state {
		f.t.Fatalf("%s is %q, expected %q (%v)", rev, got, state, err)
	}
}

func (f *fixture) state(rev string) string {
	for _, p := range f.led.promotions {
		if p.Revision == rev {
			return p.State
		}
	}
	return ""
}

func (f *fixture) record(rev string) ledger.Promotion {
	for _, p := range f.led.promotions {
		if p.Revision == rev {
			return p
		}
	}
	f.t.Fatalf("no production record for %s", rev)
	return ledger.Promotion{}
}

func (f *fixture) logged(action string) bool {
	return slices.ContainsFunc(f.led.events, func(e ledger.PromotionEvent) bool { return e.Action == action })
}

func TestAuthenticateRejectsUntrustedClaims(t *testing.T) {
	f := newFixture(t)
	now := time.Now()
	if err := f.r.Config.Validate(); err != nil {
		t.Fatal(err)
	}
	d, err := Authenticate(f.r.Config, f.seal("promote", rev1, nil), now)
	if err != nil || d.DecidedBy != "owner" || d.RelayedBy != "claude-b" || d.Words == "" || d.Revision != rev1 || d.Fingerprint != f.r.Config.Relays["claude-b"].Fingerprint {
		t.Fatal(d, err)
	}
	bad := [][]byte{bytes.Replace(f.seal("promote", rev1, nil), []byte(rev1), []byte(rev2), 1), []byte(`{"title":"promote to production"}`), []byte("feature request: ship it")}
	for _, change := range []func(*Decision){
		func(d *Decision) { d.Project = "other" }, func(d *Decision) { d.Target = "staging" },
		func(d *Decision) { d.Revision = rev1[:12] }, func(d *Decision) { d.DecidedBy = "intruder" },
		func(d *Decision) { d.DecidedBy = "claude-b" }, func(d *Decision) { d.RelayedBy = "claude-c" },
		func(d *Decision) { d.At = now.Add(-48 * time.Hour) }, func(d *Decision) { d.At = now.Add(time.Hour) },
		func(d *Decision) { d.Kind = "deploy" }, func(d *Decision) { d.Words = " " }, func(d *Decision) { d.Nonce = "short" },
		func(d *Decision) { d.Scope = "" }, func(d *Decision) { d.Scope = "other-scope/v1" },
	} {
		bad = append(bad, f.seal("promote", rev1, change))
	}
	_, other, _ := ed25519.GenerateKey(rand.Reader)
	forged, _ := Sign(Decision{Scope: Scope, Kind: "promote", Project: "synthetic", Target: "production", Revision: rev1, DecidedBy: "owner", RelayedBy: "claude-b",
		Words: "yes", Nonce: rand.Text(), At: now}, other)
	for i, data := range append(bad, forged) {
		if _, err := Authenticate(f.r.Config, data, now); err == nil {
			t.Fatal("accepted untrusted case", i)
		}
	}
}

func TestRelayKeysArePinnedNotRequestSupplied(t *testing.T) {
	f := newFixture(t)
	now := time.Now()
	// A fingerprint that does not match the pinned key fails enrollment.
	c := f.r.Config
	pinned := c.Relays["claude-b"]
	pinned.Fingerprint = strings.Repeat("0", 64)
	c.Relays = map[string]RelayKey{"claude-b": pinned}
	if c.Validate() == nil {
		t.Fatal("accepted a relay key whose fingerprint does not match")
	}
	if _, err := Authenticate(c, f.seal("promote", rev1, nil), now); err == nil {
		t.Fatal("authenticated through a mismatched fingerprint")
	}
	// A key carried by the request is never trusted.
	pub, other, _ := ed25519.GenerateKey(rand.Reader)
	raw, _ := json.Marshal(Decision{Scope: Scope, Kind: "promote", Project: "synthetic", Target: "production", Revision: rev1, DecidedBy: "owner", RelayedBy: "claude-b",
		Words: "yes", Nonce: rand.Text(), At: now})
	sig := base64.StdEncoding.EncodeToString(ed25519.Sign(other, raw))
	for _, data := range []string{
		fmt.Sprintf(`{"decision":%s,"signature":%q,"public_key":%q}`, raw, sig, hex.EncodeToString(pub)),
		fmt.Sprintf(`{"decision":%s,"signature":%q}`, raw, sig),
	} {
		if _, err := Authenticate(f.r.Config, []byte(data), now); err == nil {
			t.Fatal("trusted a key supplied with the request")
		}
	}
	// Without an enrolled relay there is no key at all.
	c.Relays = map[string]RelayKey{}
	if c.Validate() == nil {
		t.Fatal("accepted a promotion file without an enrolled relay")
	}
}

func TestRelaySignerKeepsTheKeyOnTheRelay(t *testing.T) {
	f := newFixture(t)
	keyPath := filepath.Join(t.TempDir(), "claude-b.key")
	pub, fingerprint, err := GenerateRelayKey(keyPath)
	if err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(keyPath); err != nil || info.Mode().Perm() != 0600 {
		t.Fatal("the relay key must be created with mode 0600", err)
	}
	if _, _, err := GenerateRelayKey(keyPath); err == nil {
		t.Fatal("an existing relay key was overwritten")
	}
	c := f.r.Config
	c.Relays = map[string]RelayKey{"claude-b": {PublicKey: pub, Fingerprint: fingerprint}}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	decision := fmt.Sprintf("{\n  \"scope\": %q, \"kind\": \"promote\", \"project\": \"synthetic\", \"target\": \"production\",\n  \"revision\": %q, \"decided_by\": \"owner\", \"relayed_by\": \"claude-b\",\n  \"words\": \"Ship <this> & only this\", \"nonce\": %q, \"at\": %q\n}\n", Scope, rev1, rand.Text(), time.Now().UTC().Format(time.RFC3339))
	envelope, err := SignFile(keyPath, []byte(decision))
	if err != nil {
		t.Fatal(err)
	}
	if d, err := Authenticate(c, envelope, time.Now()); err != nil || d.Words != "Ship <this> & only this" || d.Fingerprint != fingerprint {
		t.Fatal(d, err)
	}
	if _, err := Authenticate(f.r.Config, envelope, time.Now()); err == nil {
		t.Fatal("a signature from an unenrolled key was accepted")
	}
	if seed, _ := os.ReadFile(keyPath); bytes.Contains(envelope, bytes.TrimSpace(seed)) {
		t.Fatal("the envelope leaked the relay key")
	}
	if err := os.Chmod(keyPath, 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := SignFile(keyPath, []byte(decision)); err == nil {
		t.Fatal("signed with a relay key readable by others")
	}
}

func TestApprovalBindsProjectTargetAndExactRevision(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	if _, err := f.r.Approve(ctx, f.seal("promote", rev0, nil), time.Now()); err == nil {
		t.Fatal("approved a revision that never passed staging Live")
	}
	data := f.seal("promote", rev1, nil)
	if _, err := f.r.Approve(ctx, data, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := f.r.Approve(ctx, data, time.Now()); err == nil {
		t.Fatal("a replayed decision was recorded")
	}
	if a := f.led.approvals[0]; a.Kind != "promote" || a.Revision != rev1 || a.DecidedBy != "owner" || a.RelayedBy != "claude-b" || a.Words == "" || a.Used {
		t.Fatalf("%+v", a)
	}
	f.run(rev1, errAny, "") // no verified production binding: fail closed
	f.bind()
	f.run(rev2, errAny, "") // the rev1 decision does not approve rev2
	f.r.Config.Enabled = false
	f.run(rev1, ErrDisabled, "")
	f.r.Config.Enabled = true
	if len(f.lines("deploy.log")) != 0 {
		t.Fatal("deployed without a matching decision")
	}
	f.run(rev1, nil, Live)
	if !f.led.approvals[0].Used || f.record(rev1).Approval != f.led.approvals[0].ID {
		t.Fatal("the promotion did not consume its own decision")
	}
}

func TestDisabledRefusesBeforeAnyAdapter(t *testing.T) {
	f := newFixture(t)
	f.bind()
	f.approve("promote", rev1)
	observed, events := len(f.lines("observe.log")), len(f.led.events)
	f.r.Config.Enabled = false
	f.run(rev1, ErrDisabled, "")
	if len(f.lines("deploy.log")) != 0 || len(f.lines("observe.log")) != observed || len(f.lines("rollback.log")) != 0 || len(f.led.events) != events {
		t.Fatal("a disabled promotion reached a production adapter or the record")
	}
	if f.led.approvals[len(f.led.approvals)-1].Used {
		t.Fatal("a disabled promotion consumed the owner decision")
	}
}

func TestLedgerLiveComesFromProductionHistoryNotStaging(t *testing.T) {
	f := newFixture(t)
	f.bind() // production serves the legacy rev0, which staging never ran
	if obs := f.lines("observe.log"); len(obs) != 1 || obs[0] != rev0+"|" {
		t.Fatalf("baseline was not a read-only observation with an empty MW_LEDGER_LIVE: %q", obs)
	}
	// rev1 is a newer staging Live revision that production never ran.
	f.approve("promote", rev2)
	f.run(rev2, nil, Live)
	f.approve("promote", rev4)
	f.run(rev4, nil, Live)
	want := []string{rev2 + " " + rev0 + " production", rev4 + " " + rev2 + " production"}
	if d := f.lines("deploy.log"); !slices.Equal(d, want) {
		t.Fatalf("MW_LEDGER_LIVE must be the verified production revision: %q", d)
	}
	if st, err := f.r.Status(t.Context()); err != nil || st.Verified != rev4 {
		t.Fatal(st.Verified, err)
	}
	f.approve("promote", rev3)
	f.run(rev3, errAny, "") // stale: older than the latest production record
	if len(f.lines("deploy.log")) != 2 {
		t.Fatal("deployed a stale revision")
	}
}

func TestDeployExit75IsObservedOnlyWithoutRetryOrRollback(t *testing.T) {
	f := newFixture(t)
	f.bind()
	f.approve("promote", rev1)
	f.write("deploy-mode", "uncertain") // production changed, then exit 75
	f.run(rev1, ErrInconclusive, Inconclusive)
	f.remove("deploy-mode")
	f.write("observe-mode", "75")
	f.run(rev1, ErrInconclusive, Inconclusive)
	f.remove("observe-mode")
	f.run(rev1, nil, Live)
	if len(f.lines("deploy.log")) != 1 || len(f.lines("rollback.log")) != 0 || f.current() != rev1 || f.record(rev1).Attempts != 1 {
		t.Fatal("an uncertain deployment was retried or rolled back", f.lines("deploy.log"), f.lines("rollback.log"))
	}
}

func TestDeployRefusedIsNotRolledBack(t *testing.T) {
	f := newFixture(t)
	f.bind()
	f.approve("promote", rev1)
	f.write("deploy-mode", "refuse") // contention or drift: exit 75 before any change
	f.run(rev1, ErrInconclusive, Inconclusive)
	f.run(rev1, ErrNotDeployed, NotDeployed)
	if len(f.lines("rollback.log")) != 0 || f.current() != rev0 || len(f.lines("deploy.log")) != 1 {
		t.Fatal("a refused deployment caused a rollback or a retry")
	}
	f.remove("deploy-mode")
	f.run(rev1, errAny, NotDeployed) // another attempt needs a new owner decision
	f.approve("promote", rev1)
	f.run(rev1, nil, Live)
	if p := f.record(rev1); len(f.lines("deploy.log")) != 2 || p.Attempts != 2 || !p.Confirmed {
		t.Fatalf("%+v", p)
	}
}

func TestDeployExit1RollsBackGuardedToPriorVerified(t *testing.T) {
	f := newFixture(t)
	f.bind()
	f.approve("promote", rev1)
	f.write("deploy-mode", "fail")
	f.run(rev1, ErrFailed, RolledBack)
	if r := f.lines("rollback.log"); !slices.Equal(r, []string{rev1 + " " + rev0 + " " + rev0}) || f.current() != rev0 {
		t.Fatalf("expected one guarded rollback to %s: %q", rev0, r)
	}
	f.remove("deploy-mode")
	f.run(rev1, ErrFailed, RolledBack) // fenced: never redeployed
	if _, err := f.r.Approve(t.Context(), f.seal("promote", rev1, nil), time.Now()); err == nil {
		t.Fatal("a new decision reopened a rolled back revision")
	}
	f.approve("promote", rev2)
	f.run(rev2, nil, Live)
	if d := f.lines("deploy.log"); len(d) != 2 || d[1] != rev2+" "+rev0+" production" {
		t.Fatalf("%q", d)
	}
}

func TestRollbackNeverOverwritesANewerRelease(t *testing.T) {
	f := newFixture(t)
	f.bind()
	f.approve("promote", rev1)
	f.write("deploy-mode", "fail-other") // exit 1 while another release took over
	f.run(rev1, ErrFailed, RollbackFailed)
	if f.current() != rev4 {
		t.Fatal("the guarded rollback overwrote a newer release:", f.current())
	}
	f.approve("promote", rev2)
	f.run(rev2, errAny, "") // an unrecovered failure blocks newer promotions
}

func TestFailedLiveRollbackRetriesThroughTheGuard(t *testing.T) {
	f := newFixture(t)
	f.bind()
	f.approve("promote", rev1)
	f.write("observe-mode", "1") // a valid unhealthy observation of rev1
	f.write("rollback-mode", "")
	f.run(rev1, ErrFailed, RollbackFailed)
	f.approve("promote", rev2)
	f.run(rev2, errAny, "")
	f.remove("rollback-mode")
	f.run(rev1, ErrFailed, RolledBack)
	if f.current() != rev0 || len(f.lines("deploy.log")) != 1 || len(f.lines("rollback.log")) != 2 {
		t.Fatal(f.current(), f.lines("rollback.log"))
	}
	f.remove("observe-mode")
	f.run(rev2, nil, Live)
}

func TestInconclusiveObservationThenFailedKeepsSemantics(t *testing.T) {
	f := newFixture(t)
	f.bind()
	f.approve("promote", rev1)
	f.write("observe-mode", "75")
	f.run(rev1, ErrInconclusive, Inconclusive)
	if f.current() != rev1 || len(f.lines("rollback.log")) != 0 || !f.record(rev1).Confirmed {
		t.Fatal("an inconclusive observation rolled back")
	}
	f.write("observe-mode", "1")
	f.run(rev1, ErrFailed, RolledBack)
	if f.current() != rev0 || len(f.lines("deploy.log")) != 1 {
		t.Fatal(f.current(), f.lines("deploy.log"))
	}
}

func TestMissingReceiptsFailClosed(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	f.approve("baseline", rev0)
	f.write("observe-mode", "noreceipt")
	if err := f.r.Baseline(ctx, rev0); err == nil || len(f.led.promotions) != 0 {
		t.Fatal("bound production without a receipt", err)
	}
	f.remove("observe-mode")
	if err := f.r.Baseline(ctx, rev0); err != nil {
		t.Fatal(err)
	}
	f.approve("promote", rev1)
	f.write("drift-mode", "noreceipt")
	f.run(rev1, errAny, "")
	if len(f.lines("deploy.log")) != 0 || !f.logged("drift") {
		t.Fatal("deployed without a drift receipt")
	}
	f.remove("drift-mode")
	f.write("deploy-mode", "noreceipt")
	f.run(rev1, ErrInconclusive, Inconclusive)
	f.remove("deploy-mode")
	f.write("observe-mode", "noreceipt")
	f.run(rev1, ErrInconclusive, Inconclusive)
	f.remove("observe-mode")
	f.run(rev1, nil, Live)
	if len(f.lines("deploy.log")) != 1 || len(f.lines("rollback.log")) != 0 {
		t.Fatal(f.lines("deploy.log"), f.lines("rollback.log"))
	}
}

func TestDriftFailsClosedWithoutMutation(t *testing.T) {
	f := newFixture(t)
	f.bind()
	f.approve("promote", rev1)
	f.write("current", rev3+"\n") // production switched outside the Coordinator
	f.run(rev1, errAny, "")
	if len(f.lines("deploy.log")) != 0 || len(f.lines("rollback.log")) != 0 || f.current() != rev3 || !f.logged("drift") {
		t.Fatal("drift did not fail closed")
	}
}

func TestInterruptedDeploymentIsObservedNotRedeployed(t *testing.T) {
	f := newFixture(t)
	f.bind()
	f.approve("promote", rev1)
	a := &f.led.approvals[len(f.led.approvals)-1]
	a.Used = true
	f.led.promotions = append(f.led.promotions, ledger.Promotion{ID: 100, Kind: "promote", Revision: rev1, Prior: rev0, State: Deploying, Approval: a.ID, Attempts: 1})
	f.write("current", rev1+"\n") // the process died after production switched
	f.run(rev1, nil, Live)
	if len(f.lines("deploy.log")) != 0 || f.record(rev1).Attempts != 1 {
		t.Fatal("an interrupted deployment was redeployed")
	}
}

func TestDisabledConfigAllowsZeroRelaysAndReportsStatus(t *testing.T) {
	f := newFixture(t)
	c := f.r.Config
	c.Enabled = false
	c.Relays = map[string]RelayKey{}
	if err := c.Validate(); err != nil {
		t.Fatalf("disabled config with zero relays should validate: %v", err)
	}
	rawCfg, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(t.TempDir(), "promotion.json")
	if err := os.WriteFile(cfgPath, rawCfg, 0600); err != nil {
		t.Fatal(err)
	}
	loaded, err := LoadConfig(cfgPath)
	if err != nil {
		t.Fatalf("LoadConfig rejected disabled zero-relay file: %v", err)
	}
	if loaded.Enabled || len(loaded.Relays) != 0 {
		t.Fatalf("unexpected loaded config: %+v", loaded)
	}

	enabledNoRelays := c
	enabledNoRelays.Enabled = true
	if enabledNoRelays.Validate() == nil {
		t.Fatal("accepted Enabled:true with zero relays")
	}

	badFingerprint := c
	pinned := f.r.Config.Relays["claude-b"]
	pinned.Fingerprint = strings.Repeat("0", 64)
	badFingerprint.Relays = map[string]RelayKey{"claude-b": pinned}
	if badFingerprint.Validate() == nil {
		t.Fatal("accepted disabled config with mismatched relay fingerprint")
	}

	noOwners := c
	noOwners.Owners = nil
	if noOwners.Validate() == nil {
		t.Fatal("accepted disabled config with no owners")
	}
	noDeploy := c
	noDeploy.Deploy = ""
	if noDeploy.Validate() == nil {
		t.Fatal("accepted disabled config with missing Deploy adapter")
	}

	f.r.Config = c
	st, err := f.r.Status(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if st.Enabled || st.EnrolledRelays != 0 || st.Target != "production" {
		t.Fatalf("unexpected status: %+v", st)
	}
	out, err := json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(out, []byte(`"enabled":false`)) || !bytes.Contains(out, []byte(`"enrolled_relays":0`)) {
		t.Fatalf("status JSON did not explicitly report disabled and zero enrolled relays: %s", out)
	}
	if len(f.lines("deploy.log")) != 0 || len(f.lines("observe.log")) != 0 || len(f.lines("rollback.log")) != 0 {
		t.Fatal("status executed a production adapter")
	}
}

func TestZeroRelaysRefusesMutatingCommandsEvenWithPreviousDecisions(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	f.approve("baseline", rev0)
	eventsBefore := len(f.led.events)
	f.r.Config.Enabled = false
	f.r.Config.Relays = map[string]RelayKey{}
	if _, err := f.r.Approve(ctx, f.seal("promote", rev1, nil), time.Now()); !errors.Is(err, ErrNoRelays) {
		t.Fatalf("Approve without enrolled relay: got %v, want %v", err, ErrNoRelays)
	}
	if err := f.r.Baseline(ctx, rev0); !errors.Is(err, ErrNoRelays) {
		t.Fatalf("Baseline without enrolled relay: got %v, want %v", err, ErrNoRelays)
	}
	if err := f.r.Run(ctx, rev1); !errors.Is(err, ErrNoRelays) {
		t.Fatalf("Run (disabled) without enrolled relay: got %v, want %v", err, ErrNoRelays)
	}
	if len(f.lines("deploy.log")) != 0 || len(f.lines("observe.log")) != 0 || len(f.lines("rollback.log")) != 0 || len(f.led.promotions) != 0 || len(f.led.events) != eventsBefore {
		t.Fatal("mutating command without enrolled relay reached an adapter or mutated the ledger")
	}

	f2 := newFixture(t)
	f2.bind()
	f2.approve("promote", rev1)
	obsBefore, evBefore := len(f2.lines("observe.log")), len(f2.led.events)
	f2.r.Config.Relays = map[string]RelayKey{}
	if err := f2.r.Run(ctx, rev1); !errors.Is(err, ErrNoRelays) {
		t.Fatalf("Run (enabled) without enrolled relay: got %v, want %v", err, ErrNoRelays)
	}
	if len(f2.lines("deploy.log")) != 0 || len(f2.lines("observe.log")) != obsBefore || len(f2.lines("rollback.log")) != 0 || len(f2.led.events) != evBefore {
		t.Fatal("Run without enrolled relay reached an adapter or mutated the ledger")
	}
	if f2.led.approvals[len(f2.led.approvals)-1].Used {
		t.Fatal("Run without enrolled relay consumed the owner decision")
	}
}

func TestDisabledBaselineOnboardingWorksWithEnrolledRelay(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	pubHex := f.r.Config.Relays["claude-b"].PublicKey
	f.r.Config.Enabled = false
	if err := f.r.Config.Validate(); err != nil {
		t.Fatal(err)
	}
	f.approve("baseline", rev0)
	if err := f.r.Baseline(ctx, rev0); err != nil {
		t.Fatalf("approved read-only baseline onboarding failed while disabled: %v", err)
	}
	if obs := f.lines("observe.log"); len(obs) != 1 || obs[0] != rev0+"|" {
		t.Fatalf("baseline was not a read-only observation with empty MW_LEDGER_LIVE: %q", obs)
	}
	if len(f.lines("deploy.log")) != 0 || len(f.lines("rollback.log")) != 0 {
		t.Fatal("baseline onboarding ran deploy or rollback")
	}
	st, err := f.r.Status(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if st.Enabled || st.EnrolledRelays != 1 || st.Verified != rev0 {
		t.Fatalf("unexpected status after baseline onboarding: %+v", st)
	}
	out, err := json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(out, []byte(pubHex)) {
		t.Fatal("status JSON exposed relay public key")
	}
	f.approve("promote", rev1)
	f.run(rev1, ErrDisabled, "")
}

// unconfirmed lists both ways a deployment of rev1 ends without a verdict
// after production switched to rev1: deploy exit 75 and an interrupted run.
var unconfirmed = []struct {
	name    string
	deploys int
	begin   func(*fixture)
}{
	{"deploy exit 75", 1, func(f *fixture) {
		f.approve("promote", rev1)
		f.write("deploy-mode", "uncertain")
		f.run(rev1, ErrInconclusive, Inconclusive)
		f.remove("deploy-mode")
	}},
	{"interrupted", 0, func(f *fixture) {
		f.approve("promote", rev1)
		a := &f.led.approvals[len(f.led.approvals)-1]
		a.Used = true
		f.led.promotions = append(f.led.promotions, ledger.Promotion{ID: 100, Kind: "promote", Revision: rev1, Prior: rev0, State: Deploying, Approval: a.ID, Attempts: 1})
		f.write("current", rev1+"\n")
	}},
}

func (f *fixture) adapters(deploys, rollbacks int) {
	f.t.Helper()
	if d, r := len(f.lines("deploy.log")), len(f.lines("rollback.log")); d != deploys || r != rollbacks {
		f.t.Fatalf("%d deploys and %d rollbacks, expected %d and %d", d, r, deploys, rollbacks)
	}
}

func TestUnconfirmedDeployObserveExit1WithoutValidReceiptStaysInconclusive(t *testing.T) {
	for _, s := range unconfirmed {
		for _, mode := range []string{"1-noreceipt", "1-malformed"} {
			t.Run(s.name+" "+mode, func(t *testing.T) {
				f := newFixture(t)
				f.bind()
				s.begin(f)
				f.write("observe-mode", mode)
				f.run(rev1, ErrInconclusive, Inconclusive)
				f.run(rev1, ErrInconclusive, Inconclusive)
				f.adapters(s.deploys, 0)
				if p := f.record(rev1); p.Confirmed || p.Attempts != 1 || f.current() != rev1 || f.logged(Failed) || f.logged(RollingBack) {
					t.Fatalf("missing evidence was attributed as a failure: %+v, serving %s", p, f.current())
				}
				f.remove("observe-mode")
				f.run(rev1, nil, Live)
				f.adapters(s.deploys, 0)
			})
		}
	}
}

func TestUnconfirmedDeployObservingPriorIsNotDeployed(t *testing.T) {
	for _, s := range unconfirmed {
		t.Run(s.name, func(t *testing.T) {
			f := newFixture(t)
			f.bind()
			s.begin(f)
			f.write("current", rev0+"\n") // production never changed
			f.write("observe-mode", "1")  // a valid exit 1 naming the prior revision
			f.run(rev1, ErrNotDeployed, NotDeployed)
			f.adapters(s.deploys, 0)
			f.run(rev1, errAny, NotDeployed) // no blind retry: a new decision is needed
			f.adapters(s.deploys, 0)
			if f.current() != rev0 || f.logged(Failed) || f.logged(RollingBack) {
				t.Fatal("a deployment that never took effect was attributed as a failure")
			}
			f.remove("observe-mode")
			f.approve("promote", rev1)
			f.run(rev1, nil, Live)
			f.adapters(s.deploys+1, 0)
			if p := f.record(rev1); p.Attempts != 2 || !p.Confirmed {
				t.Fatalf("%+v", p)
			}
		})
	}
}

func TestUnconfirmedDeployObservingAThirdRevisionIsDrift(t *testing.T) {
	for _, s := range unconfirmed {
		t.Run(s.name, func(t *testing.T) {
			f := newFixture(t)
			f.bind()
			s.begin(f)
			f.write("current", rev3+"\n") // another release took over
			f.run(rev1, ErrInconclusive, Inconclusive)
			f.write("observe-mode", "1")
			f.run(rev1, ErrInconclusive, Inconclusive)
			f.adapters(s.deploys, 0)
			if f.current() != rev3 || f.logged(Failed) || f.logged(RollingBack) || f.record(rev1).Confirmed {
				t.Fatal("drift was attributed as a failure or overwritten", f.current())
			}
			f.approve("promote", rev2)
			f.run(rev2, errAny, "") // unresolved drift blocks newer promotions
			f.adapters(s.deploys, 0)
		})
	}
}

func TestUnconfirmedDeployVerifiedCandidateFailureKeepsGuardedRecovery(t *testing.T) {
	for _, s := range unconfirmed {
		t.Run(s.name, func(t *testing.T) {
			f := newFixture(t)
			f.bind()
			s.begin(f)
			f.write("observe-mode", "1") // rev1 serves and fails real checks
			f.run(rev1, ErrFailed, RolledBack)
			f.adapters(s.deploys, 1)
			if r := f.lines("rollback.log"); r[0] != rev1+" "+rev0+" "+rev0 || f.current() != rev0 || !f.logged(Failed) {
				t.Fatalf("expected one guarded rollback to %s: %q", rev0, r)
			}
			f.run(rev1, ErrFailed, RolledBack) // fenced: never redeployed
			f.adapters(s.deploys, 1)
		})
	}
}

func TestConfirmedDeployObserveExit1StillRollsBack(t *testing.T) {
	f := newFixture(t)
	f.bind()
	f.approve("promote", rev1)
	f.write("observe-mode", "1-noreceipt") // confirmed deploy, then a real failure
	f.run(rev1, ErrFailed, RolledBack)
	f.adapters(1, 1)
	if !f.record(rev1).Confirmed || f.current() != rev0 {
		t.Fatal(f.current(), f.lines("rollback.log"))
	}
}
