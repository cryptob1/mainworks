package ledger

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"mainworks.local/v3/internal/pgtest"
)

// Run with MW_REQUIRE_DATABASE_TESTS=1 go test ./internal/ledger -run TestPublicHold -v

// publicWork returns the shared view of one work item by id.
func publicWork(t *testing.T, s *Store, id int64) Work {
	t.Helper()
	st, _, err := s.Dashboard(t.Context(), false, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range st.Work {
		if w.ID == id {
			return w
		}
	}
	t.Fatal("work missing from the shared view", id)
	return Work{}
}

// assertPrivate holds: the shared view publishes the safe explanation with
// who acts next, and never the raw attention, private log, retry command or
// epoch guidance.
func assertPublicHold(t *testing.T, w Work, state string) string {
	t.Helper()
	if w.Hold == nil || w.Hold.State != state {
		t.Fatal("wrong public hold state", w.Hold, state)
	}
	if w.Hold.Detail == "" {
		t.Fatal("the public hold does not say what QA could not verify")
	}
	public := w.Attention
	if !strings.Contains(public, "Nothing was approved") {
		t.Fatal("the public hold implies a pass", public)
	}
	for _, banned := range []string{"qa-retry", "mw ", "wrapper exit", "The preview never started", "the Coordinator"} {
		if strings.Contains(public, banned) {
			t.Fatal("the public hold leaks private guidance", banned, public)
		}
	}
	return public
}

func TestPublicHoldStatesAndPrivacy(t *testing.T) {
	ctx := t.Context()
	s, held := holdStore(t)
	// The raw hold names the operator command and epoch; it stays private.
	raw := "Interactive QA did not confirm the candidate revision. Nothing was approved. Inspect the private log, then run: mw qa-retry " + strconv.FormatInt(held.ID, 10) + " " + strconv.FormatInt(held.Epoch, 10) + " 'what changed'." + holdLeadSentence
	if _, err := s.db.Exec(ctx, "UPDATE mw3_work SET body=jsonb_set(body,'{attention}',to_jsonb($2::text)) WHERE id=$1", held.ID, raw); err != nil {
		t.Fatal(err)
	}

	// Pending: nobody investigated yet.
	pub := publicWork(t, s, held.ID)
	text := assertPublicHold(t, pub, HoldPending)
	if !strings.Contains(text, "could not verify") && !strings.Contains(text, "did not report the assigned revision identifier") {
		t.Fatal("the public hold does not say what QA could not verify", text)
	}
	if !strings.Contains(text, "No QA media was archived") {
		t.Fatal("missing evidence must be stated", text)
	}
	data, err := json.Marshal(pub)
	if err != nil || strings.Contains(string(data), "qa-retry") || strings.Contains(string(data), strconv.FormatInt(held.Epoch, 10)+" 'what") {
		t.Fatal("shared view leaks the raw hold", string(data), err)
	}
	// The private state keeps the raw hold for operators.
	private, err := s.State(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range private.Work {
		if w.ID == held.ID && w.Attention != raw {
			t.Fatal("private state lost the raw hold", w.Attention)
		}
	}

	// Investigating: the Lead claimed the hold.
	claimed, err := s.ClaimHold(ctx, held.ID)
	if err != nil {
		t.Fatal(err)
	}
	assertPublicHold(t, publicWork(t, s, held.ID), HoldInvestigating)

	// Waiting: a genuine Lead decision keeps the hold for a person. The
	// diagnosis stays private and no retry is offered.
	if err = s.LeadHold(ctx, claimed, HoldDecision{Action: "wait", Diagnosis: "Preview server is not installed"}); err != nil {
		t.Fatal(err)
	}
	text = assertPublicHold(t, publicWork(t, s, held.ID), HoldWaiting)
	if !strings.Contains(text, "the factory operator compares the private QA record with this item's checks and investigates the preview") || !strings.Contains(text, "not listed on this shared view") {
		t.Fatal("the public hold does not name the acting role and concrete next step", text)
	}
	if !strings.Contains(text, "only if an owner explicitly requests one") {
		t.Fatal("the public hold must not claim an owner decision was requested", text)
	}
	shared, _, err := s.Dashboard(ctx, false, "")
	if err != nil {
		t.Fatal(err)
	}
	blob, _ := json.Marshal(shared)
	if strings.Contains(string(blob), "Preview server is not installed") {
		t.Fatal("the Lead diagnosis leaked to the shared view")
	}

	// Normal operator action: resolving the hold clears it everywhere.
	if err = s.ResolveAttention(ctx, held.ID, held.Epoch, "Restarted the preview"); err != nil {
		t.Fatal(err)
	}
	if done := publicWork(t, s, held.ID); done.Attention != "" || done.Hold != nil {
		t.Fatal("resolution left the hold public", done.Attention, done.Hold)
	}
}

func TestPublicHoldRepairAndEvidence(t *testing.T) {
	ctx := t.Context()
	s, held := holdStore(t)
	// Archived QA media: the held attempt archived two screenshots and a
	// recording. The media themselves stay in the private archive; only the
	// count is public.
	if _, err := s.db.Exec(ctx, `UPDATE mw3_events SET result=result||jsonb_build_object('qa_path','work-x-test','qa_interactive',
 jsonb_build_object('qa_verdict','blocked','qa_reason','r','qa_files',jsonb_build_array('1.png','2.png','run.webm')))
 WHERE work_id=$1 AND epoch=$2 AND action='attention'`, held.ID, held.Epoch); err != nil {
		t.Fatal(err)
	}
	// An earlier attempt also archived media. It must not be attributed to
	// the held attempt, which archived its own files.
	priorEpoch := held.Epoch - 1
	if _, err := s.db.Exec(ctx, `INSERT INTO mw3_events(work_id,at,actor,action,stage,detail,epoch,result)
 VALUES ($1,now(),'Validator','failed','testing','x',$2,
 jsonb_build_object('qa_path','work-x-older','qa',jsonb_build_object('qa_files',jsonb_build_array('old.png'))))`, held.ID, priorEpoch); err != nil {
		t.Fatal(err)
	}
	text := assertPublicHold(t, publicWork(t, s, held.ID), HoldPending)
	if !strings.Contains(text, "2 screenshots and 1 recording of this attempt stay in the private archive") {
		t.Fatal("archived evidence not stated", text)
	}
	// Only the held attempt's media counts: drop its evidence references and
	// the view must say no media exists, not fall back to the earlier attempt.
	if _, err := s.db.Exec(ctx, `UPDATE mw3_events SET result=result-'qa_path' WHERE work_id=$1 AND epoch=$2 AND action='attention'`, held.ID, held.Epoch); err != nil {
		t.Fatal(err)
	}
	text = assertPublicHold(t, publicWork(t, s, held.ID), HoldPending)
	if !strings.Contains(text, "No QA media was archived for this attempt") {
		t.Fatal("earlier attempt's media attributed to the held attempt", text)
	}
	// Restore the held attempt's evidence for the rest of the test.
	if _, err := s.db.Exec(ctx, `UPDATE mw3_events SET result=result||jsonb_build_object('qa_path','work-x-test','qa_interactive',
 jsonb_build_object('qa_verdict','blocked','qa_reason','r','qa_files',jsonb_build_array('1.png','2.png','run.webm')))
 WHERE work_id=$1 AND epoch=$2 AND action='attention'`, held.ID, held.Epoch); err != nil {
		t.Fatal(err)
	}
	claimed, err := s.ClaimHold(ctx, held.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.LeadHold(ctx, claimed, HoldDecision{Action: "repair", Diagnosis: "Missing preview fixture",
		RepairTitle: "Install the preview fixture", RepairCriteria: "The preview fixture serves any candidate"}); err != nil {
		t.Fatal(err)
	}
	after, err := s.Preview(ctx, held.ID)
	if err != nil {
		t.Fatal(err)
	}
	// Repair in progress: the public hold names the linked repair and the
	// automatic recheck, and never offers a retry.
	text = assertPublicHold(t, publicWork(t, s, held.ID), HoldRepairing)
	t.Log("needle:", "repair (#"+strconv.FormatInt(after.HoldRepair, 10)+") is in progress", "after:", after.HoldRepair)
	if !strings.Contains(text, "repair (#"+strconv.FormatInt(after.HoldRepair, 10)+") is in progress") || !strings.Contains(text, "rerun automatically once the repair verifies live") {
		t.Fatal("repair state not explained", text)
	}
	// Confirmed replacement: the repair verified live.
	pass := Result{Outcome: "passed", Base: "base", Head: "fix"}
	for _, r := range []Result{pass, {Outcome: "passed", Base: "base", Candidate: "fixed"}, pass, pass, pass, pass, pass} {
		ra, err := s.Claim(ctx, after.HoldRepair, time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		if err = s.Finish(ctx, ra, r); err != nil {
			t.Fatal(err)
		}
	}
	text = assertPublicHold(t, publicWork(t, s, held.ID), HoldRecheck)
	if !strings.Contains(text, "verified live") {
		t.Fatal("confirmed replacement not stated", text)
	}
	// The hold never clears itself without the recheck, and the recheck
	// still needs the ledger's own epoch protection.
	if err = s.RecheckHold(ctx, after, "Fixture installed and verified live"); err != nil {
		t.Fatal(err)
	}
	if done := publicWork(t, s, held.ID); done.Attention != "" || done.Hold != nil {
		t.Fatal("recheck left the hold public", done.Attention, done.Hold)
	}
}

// An undecided Lead claim whose claim window ran out must read as pending
// again (Lead review is needed), not as operator waiting.
func TestPublicHoldExpiredClaim(t *testing.T) {
	ctx := t.Context()
	s, held := holdStore(t)
	if _, err := s.ClaimHold(ctx, held.ID); err != nil {
		t.Fatal(err)
	}
	assertPublicHold(t, publicWork(t, s, held.ID), HoldInvestigating)
	if _, err := s.db.Exec(ctx, "UPDATE mw3_work SET body=jsonb_set(body,'{hold_at}',to_jsonb(now()-interval '11 minutes')) WHERE id=$1", held.ID); err != nil {
		t.Fatal(err)
	}
	text := assertPublicHold(t, publicWork(t, s, held.ID), HoldPending)
	if !strings.Contains(text, "ran out of time without a decision") || !strings.Contains(text, "runs again on its own pass") {
		t.Fatal("expired undecided claim not explained as pending", text)
	}
	if strings.Contains(text, "factory operator") {
		t.Fatal("expired undecided claim misclassified as operator waiting", text)
	}
}

// A genuine owner request must be distinguished from the ordinary waiting
// hold: the public view names the owner as the next actor only after the
// request exists, and the request note itself stays private.
func TestPublicHoldOwnerRequest(t *testing.T) {
	ctx := t.Context()
	s, held := holdStore(t)
	claimed, err := s.ClaimHold(ctx, held.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.LeadHold(ctx, claimed, HoldDecision{Action: "wait", Diagnosis: "Preview server is not installed"}); err != nil {
		t.Fatal(err)
	}
	// Before any request: the view names the operator and never claims an
	// owner decision is pending.
	text := assertPublicHold(t, publicWork(t, s, held.ID), HoldWaiting)
	if strings.Contains(text, "The owner asked for a decision") {
		t.Fatal("the view claims an owner request nobody made", text)
	}
	if err = s.RequestHoldOwner(ctx, held.ID, held.Epoch, "Decide whether to rerun on a newer preview"); err != nil {
		t.Fatal(err)
	}
	text = assertPublicHold(t, publicWork(t, s, held.ID), HoldOwnerRequested)
	if !strings.Contains(text, "The owner asked for a decision") || !strings.Contains(text, "the owner reviews the recorded evidence and decides") {
		t.Fatal("the owner request is not explained", text)
	}
	shared, _, err := s.Dashboard(ctx, false, "")
	if err != nil {
		t.Fatal(err)
	}
	blob, _ := json.Marshal(shared)
	if strings.Contains(string(blob), "Decide whether to rerun on a newer preview") {
		t.Fatal("the owner's note leaked to the shared view")
	}
	// The hold stays blocked: a request never resolves or approves anything.
	if w := publicWork(t, s, held.ID); w.Hold == nil || w.Attention == "" {
		t.Fatal("the owner request cleared the hold", w.Attention, w.Hold)
	}
}

// An owner request recorded on an earlier resolved epoch must not classify a
// later hold on the same work item as owner-requested: the lookup is scoped
// to the held epoch.
func TestPublicHoldOwnerRequestEpoch(t *testing.T) {
	ctx := t.Context()
	s, held := holdStore(t)
	claimed, err := s.ClaimHold(ctx, held.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.LeadHold(ctx, claimed, HoldDecision{Action: "wait", Diagnosis: "d"}); err != nil {
		t.Fatal(err)
	}
	// A request from an earlier epoch of the same work item exists in the
	// ledger, but was never made for this hold.
	if _, err := s.db.Exec(ctx, `INSERT INTO mw3_events(work_id,at,actor,action,stage,detail,epoch,result)
 VALUES ($1,now(),'Owner','hold-owner-request','validation','older',$2,'{}'::jsonb)`, held.ID, held.Epoch-1); err != nil {
		t.Fatal(err)
	}
	text := assertPublicHold(t, publicWork(t, s, held.ID), HoldWaiting)
	if strings.Contains(text, "The owner asked for a decision") {
		t.Fatal("an owner request from an earlier epoch leaked into this hold", text)
	}
	if err = s.RequestHoldOwner(ctx, held.ID, held.Epoch, "Decide now"); err != nil {
		t.Fatal(err)
	}
	assertPublicHold(t, publicWork(t, s, held.ID), HoldOwnerRequested)
}

// A linked repair that is archived or missing must not read as a repair in
// progress: it will not verify live or trigger the automatic rerun.
func TestPublicHoldArchivedRepair(t *testing.T) {
	ctx := t.Context()
	s, held := holdStore(t)
	claimed, err := s.ClaimHold(ctx, held.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.LeadHold(ctx, claimed, HoldDecision{Action: "repair", Diagnosis: "d",
		RepairTitle: "Fix the fixture", RepairCriteria: "The fixture serves any candidate"}); err != nil {
		t.Fatal(err)
	}
	after, err := s.Preview(ctx, held.ID)
	if err != nil {
		t.Fatal(err)
	}
	assertPublicHold(t, publicWork(t, s, held.ID), HoldRepairing)
	for _, stage := range []string{"archived", ""} {
		if _, err := s.db.Exec(ctx, "UPDATE mw3_work SET body=jsonb_set(body,'{stage}',to_jsonb($2::text)) WHERE id=$1", after.HoldRepair, stage); err != nil {
			t.Fatal(err)
		}
		text := assertPublicHold(t, publicWork(t, s, held.ID), HoldPending)
		if strings.Contains(text, "is in progress") {
			t.Fatal("archived or missing repair misclassified as in progress", text)
		}
		if !strings.Contains(text, "missing or archived") || !strings.Contains(text, "cannot rerun automatically") {
			t.Fatal("archived repair state not explained", stage, text)
		}
	}
	// The dead repair makes the hold pending review again: a new ClaimHold
	// wins and the Lead is asked to relink a live repair.
	reclaimed, err := s.ClaimHold(ctx, held.ID)
	if err != nil {
		t.Fatal("the hold with a dead linked repair was never asked again", err)
	}
	if reclaimed.HoldRepair != 0 || reclaimed.HoldAt == nil {
		t.Fatal("the re-claim did not reset the investigation markers", reclaimed.HoldRepair, reclaimed.HoldAt)
	}
}

// When a trusted code names the missing checks, the waiting explanation
// names them and never also claims they are not listed on this shared view.
func TestPublicHoldWaitingCodeNamesChecks(t *testing.T) {
	ctx := t.Context()
	s, held := holdStore(t)
	if _, err := s.db.Exec(ctx, `UPDATE mw3_events SET result=result||jsonb_build_object('qa_interactive',
 jsonb_build_object('qa_code','the automated proof for the mapped fixture checks is missing: mobile-campaign desktop-suite'))
 WHERE work_id=$1 AND epoch=$2 AND action='attention'`, held.ID, held.Epoch); err != nil {
		t.Fatal(err)
	}
	claimed, err := s.ClaimHold(ctx, held.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.LeadHold(ctx, claimed, HoldDecision{Action: "wait", Diagnosis: "Preview server is not installed"}); err != nil {
		t.Fatal(err)
	}
	text := assertPublicHold(t, publicWork(t, s, held.ID), HoldWaiting)
	if !strings.Contains(text, "the automated proof for the mapped fixture checks is missing: mobile-campaign desktop-suite") {
		t.Fatal("the code did not reach the waiting hold", text)
	}
	if strings.Contains(text, "not listed on this shared view") {
		t.Fatal("the waiting explanation contradicts its own code", text)
	}
	if !strings.Contains(text, "the factory operator compares the private QA record") {
		t.Fatal("the acting role disappeared", text)
	}
}

// Without Lead QA or Factory Doctor the runner leaves the hold for the
// operator, so the shared view must name the operator as the next actor
// instead of promising an automatic investigation that will never run.
func TestPublicHoldUnconfiguredOperator(t *testing.T) {
	ctx := t.Context()
	s, held := holdStore(t)
	// The trusted current setup: neither an automatic investigator exists.
	s.LeadQA, s.Doctor = false, false
	// Rewrite the raw attention without the Coordinator sentence: the exact
	// raw hold an unconfigured project records.
	raw := "Interactive QA was blocked. Nothing was approved. Inspect the private log, then run: mw qa-retry " + strconv.FormatInt(held.ID, 10) + " " + strconv.FormatInt(held.Epoch, 10) + " 'what changed'."
	if _, err := s.db.Exec(ctx, "UPDATE mw3_work SET body=jsonb_set(body,'{attention}',to_jsonb($2::text)) WHERE id=$1", held.ID, raw); err != nil {
		t.Fatal(err)
	}
	text := assertPublicHold(t, publicWork(t, s, held.ID), HoldWaiting)
	if !strings.Contains(text, "No Lead QA or Factory Doctor is configured for this project") || !strings.Contains(text, "No decision has been recorded yet") {
		t.Fatal("the unconfigured hold does not name the operator", text)
	}
	if strings.Contains(text, "Lead QA investigation runs") {
		t.Fatal("an unconfigured project promises a Lead investigation", text)
	}
	if !strings.Contains(text, "the factory operator compares the private QA record") {
		t.Fatal("the unconfigured hold does not name the concrete next step", text)
	}
	// The private state keeps the raw hold for operators.
	private, err := s.State(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range private.Work {
		if w.ID == held.ID && w.Attention != raw {
			t.Fatal("private state lost the raw hold", w.Attention)
		}
	}
	shared, _, err := s.Dashboard(ctx, false, "")
	if err != nil {
		t.Fatal(err)
	}
	blob, _ := json.Marshal(shared)
	if strings.Contains(string(blob), "qa-retry") || strings.Contains(string(blob), holdLeadSentence) {
		t.Fatal("the shared view leaked the raw hold or its private guidance")
	}
}

// Without Lead QA a dead linked repair cannot be relinked by a Lead
// investigation either: the shared view names the operator.
func TestPublicHoldUnconfiguredDeadRepair(t *testing.T) {
	ctx := t.Context()
	s, held := holdStore(t)
	// The trusted current setup: neither investigator configured.
	s.LeadQA, s.Doctor = false, false
	// Point the hold at a missing repair and strip the Coordinator sentence:
	// a decided hold in a project whose Lead QA was never configured.
	if _, err := s.db.Exec(ctx, `UPDATE mw3_work SET body=jsonb_set(jsonb_set(jsonb_set(body,'{hold_repair}','424242'),'{hold_seen}',to_jsonb($2::text)),'{hold_at}','null') WHERE id=$1`, held.ID, held.HoldKey()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(ctx, "UPDATE mw3_work SET body=jsonb_set(body,'{attention}',to_jsonb('No Lead QA hold'::text)) WHERE id=$1", held.ID); err != nil {
		t.Fatal(err)
	}
	// The generic detail survives the stripped attention; only the actor
	// wording changes.
	text := assertPublicHold(t, publicWork(t, s, held.ID), HoldPending)
	if !strings.Contains(text, "missing or archived") || !strings.Contains(text, "No Lead QA or Factory Doctor is configured") {
		t.Fatal("the dead-repair hold does not name the operator", text)
	}
	if strings.Contains(text, "Lead QA investigation runs") {
		t.Fatal("an unconfigured dead-repair hold promises a Lead investigation", text)
	}
}

// An expired undecided claim follows the trusted setup too: in a
// Doctor-only project the Factory Doctor investigates again, never a Lead
// QA that does not exist.
func TestPublicHoldExpiredClaimDoctor(t *testing.T) {
	ctx := t.Context()
	s, held := holdStore(t)
	s.LeadQA, s.Doctor = false, true
	if _, err := s.ClaimHold(ctx, held.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(ctx, "UPDATE mw3_work SET body=jsonb_set(body,'{hold_at}',to_jsonb(now()-interval '11 minutes')) WHERE id=$1", held.ID); err != nil {
		t.Fatal(err)
	}
	text := assertPublicHold(t, publicWork(t, s, held.ID), HoldPending)
	if !strings.Contains(text, "ran out of time without a decision") || !strings.Contains(text, "The Factory Doctor") {
		t.Fatal("the Doctor-only expired claim does not name the Doctor", text)
	}
	if strings.Contains(text, "Lead QA") {
		t.Fatal("the Doctor-only expired claim names a Lead QA", text)
	}
	if pub := publicWork(t, s, held.ID); pub.Hold.Actor != "doctor" {
		t.Fatal("the expired claim actor is not the Doctor", pub.Hold)
	}
}

// An expired undecided claim with neither investigator configured must not
// promise an automatic Lead investigation: nothing will ever run, so the
// operator acts next.
func TestPublicHoldExpiredClaimUnconfigured(t *testing.T) {
	ctx := t.Context()
	s, held := holdStore(t)
	s.LeadQA, s.Doctor = false, false
	if _, err := s.ClaimHold(ctx, held.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(ctx, "UPDATE mw3_work SET body=jsonb_set(body,'{hold_at}',to_jsonb(now()-interval '11 minutes')) WHERE id=$1", held.ID); err != nil {
		t.Fatal(err)
	}
	text := assertPublicHold(t, publicWork(t, s, held.ID), HoldWaiting)
	if !strings.Contains(text, "ran out without a decision") || !strings.Contains(text, "No Lead QA or Factory Doctor is configured") {
		t.Fatal("the unconfigured expired claim does not name the operator", text)
	}
	if strings.Contains(text, "Lead QA investigation runs") {
		t.Fatal("the unconfigured expired claim promises a Lead investigation", text)
	}
	if pub := publicWork(t, s, held.ID); pub.Hold.Actor != "operator" {
		t.Fatal("the unconfigured expired claim actor is not the operator", pub.Hold)
	}
}

// With a Factory Doctor and no Lead QA, holds belong to the Doctor: the
// shared view names the Factory Doctor as the actor in the pending,
// investigating and dead-repair branches, never a Lead QA that does not
// exist and never an operator who need not act. The actor comes from the
// trusted setup, not from the hold text, so the same stripped attention a
// Doctor-only project records renders safely.
func TestPublicHoldDoctorConfiguration(t *testing.T) {
	ctx := t.Context()
	s, held := holdStore(t)
	s.LeadQA, s.Doctor = false, true
	// The raw hold a Doctor-only project records: no Coordinator sentence.
	raw := "Interactive QA was blocked. Nothing was approved. Inspect the private log, then run: mw qa-retry " + strconv.FormatInt(held.ID, 10) + " " + strconv.FormatInt(held.Epoch, 10) + " 'what changed'."
	if _, err := s.db.Exec(ctx, "UPDATE mw3_work SET body=jsonb_set(body,'{attention}',to_jsonb($2::text)) WHERE id=$1", held.ID, raw); err != nil {
		t.Fatal(err)
	}
	// Undecided: the Doctor investigates on its own pass.
	text := assertPublicHold(t, publicWork(t, s, held.ID), HoldPending)
	if !strings.Contains(text, "The Factory Doctor investigates this hold on its own pass") {
		t.Fatal("the Doctor-only hold does not name the Doctor", text)
	}
	if strings.Contains(text, "Lead QA") || strings.Contains(text, "factory operator compares") {
		t.Fatal("the Doctor-only hold names a Lead QA or the operator", text)
	}
	if pub := publicWork(t, s, held.ID); pub.Hold.Actor != "doctor" {
		t.Fatal("the public hold actor is not the Doctor", pub.Hold)
	}
	// Investigating: the Doctor claimed the hold through ClaimHold, the same
	// path the Lead uses.
	if _, err := s.ClaimHold(ctx, held.ID); err != nil {
		t.Fatal(err)
	}
	text = assertPublicHold(t, publicWork(t, s, held.ID), HoldInvestigating)
	if !strings.Contains(text, "The Factory Doctor is investigating this hold now") {
		t.Fatal("the investigating hold does not name the Doctor", text)
	}
	if strings.Contains(text, "The Lead QA is investigating") {
		t.Fatal("the investigating hold names a Lead QA that does not exist", text)
	}
	if pub := publicWork(t, s, held.ID); pub.Hold.Actor != "doctor" {
		t.Fatal("the investigating actor is not the Doctor", pub.Hold)
	}
	// Dead linked repair: honest escalation. The Doctor's pass cannot
	// relink a dead link, so the view names the operator instead of
	// promising a Doctor action it never takes.
	if _, err := s.db.Exec(ctx, `UPDATE mw3_work SET body=jsonb_set(jsonb_set(jsonb_set(body,'{hold_repair}','424242'),'{hold_seen}',to_jsonb($2::text)),'{hold_at}','null') WHERE id=$1`, held.ID, held.HoldKey()); err != nil {
		t.Fatal(err)
	}
	text = assertPublicHold(t, publicWork(t, s, held.ID), HoldPending)
	if !strings.Contains(text, "The Factory Doctor cannot relink a missing or archived repair") || !strings.Contains(text, "factory operator relinks a live repair or resolves this hold") {
		t.Fatal("the dead-repair hold does not escalate to the operator honestly", text)
	}
	if strings.Contains(text, "adopts a live repair") {
		t.Fatal("the Doctor-only dead-repair hold promises a Doctor action", text)
	}
	if pub := publicWork(t, s, held.ID); pub.Hold.Actor != "operator" {
		t.Fatal("the dead-repair actor is not the operator", pub.Hold)
	}
	// The recorded hold-event actor stays the safe structured fact on the
	// shared view, and the shared blob never leaks the raw hold.
	shared, _, err := s.Dashboard(ctx, false, "")
	if err != nil {
		t.Fatal(err)
	}
	blob, _ := json.Marshal(shared)
	if strings.Contains(string(blob), "qa-retry") || strings.Contains(string(blob), holdLeadSentence) {
		t.Fatal("the shared view leaked the raw hold or its private guidance")
	}
}

// holdDetail collapses unknown or private wording to the generic sentence.
func TestHoldDetailFallback(t *testing.T) {
	for _, raw := range []string{
		"Interactive QA was blocked. showed the private campaign Acme. Nothing was approved. mw qa-retry 1 1 'x'",
		"Wrapper exited 3 and the log said hunter2",
		"",
	} {
		if got := holdDetail(raw); got != "the browser check could not finish" {
			t.Fatal("untrusted hold wording passed through", raw, got)
		}
	}
	if got := holdDetail("Interactive QA stopped on a fixture setup failure for scenario mobile-campaign. Nothing was approved. mw qa-retry 1 2 'x'"); got != "the fixture for scenario mobile-campaign did not set up its expected state" {
		t.Fatal("safe scenario label lost", got)
	}
	if got := holdDetail("Interactive QA stopped on a fixture setup failure for scenario Bad Label. Nothing was approved."); got != "the browser check could not finish" {
		t.Fatal("unsafe scenario label passed through", got)
	}
	if got := holdDetail("Interactive QA did not confirm the candidate revision. Nothing was approved. mw qa-retry 4 7 'x'"); got != "the preview did not report the assigned revision identifier" {
		t.Fatal("trusted kind not mapped", got)
	}
}

// A shared snapshot must never wait on a second pool connection while its
// own snapshot transaction is open. publicHolds reads through the same
// transaction, so even pool_max_conns=1 serves a bounded shared request.
func TestPublicHoldSingleConnection(t *testing.T) {
	ctx := t.Context()
	url := pgtest.URL(t)
	if strings.Contains(url, "?") {
		url += "&pool_max_conns=1"
	} else {
		url += "?pool_max_conns=1"
	}
	s, err := Open(ctx, url, rand.Text())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	if s.db.Config().MaxConns != 1 {
		t.Fatal("the pool did not apply one connection", s.db.Config().MaxConns)
	}
	_, held := holdStorePool(t, s)
	bounded, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	st, _, err := s.Dashboard(bounded, false, "")
	if err != nil {
		t.Fatal("shared snapshot deadlocked on one connection", err)
	}
	for _, w := range st.Work {
		if w.ID == held.ID && (w.Hold == nil || w.Attention == "") {
			t.Fatal("the shared view lost the public hold", w.Attention, w.Hold)
		}
	}
}

// holdStorePool drives a store's one item to a validation attention hold.
func holdStorePool(t *testing.T, s *Store) (*Store, Work) {
	t.Helper()
	ctx := t.Context()
	w, err := s.Create(ctx, "Details toggle", "Opening details shows them", 1, 0)
	if err != nil {
		t.Fatal(err)
	}
	pass := Result{Outcome: "passed", Base: "base", Head: "head"}
	for _, r := range []Result{pass, {Outcome: "passed", Base: "base", Candidate: "tested"}, pass} {
		a, err := s.Claim(ctx, w.ID, time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		if err = s.Finish(ctx, a, r); err != nil {
			t.Fatal(err)
		}
	}
	a, err := s.Claim(ctx, w.ID, time.Minute)
	if err != nil || a.Stage != "validation" {
		t.Fatal(a.Work, err)
	}
	hold := Result{Outcome: "attention", Candidate: "tested", Attention: "Interactive QA was blocked. The preview never started", Detail: "wrapper exit 3"}
	if err = s.Finish(ctx, a, hold); err != nil {
		t.Fatal(err)
	}
	held, err := s.Preview(ctx, w.ID)
	if err != nil {
		t.Fatal(err)
	}
	return s, held
}

// The evidence sentence agrees in number, including the single-screenshot case.
func TestHoldPublicEvidenceGrammar(t *testing.T) {
	for _, tc := range []struct {
		shots, recordings int
		want              string
	}{
		{0, 0, "No QA media was archived for this attempt."},
		{1, 0, "1 screenshot of this attempt stays in the private archive."},
		{2, 0, "2 screenshots of this attempt stay in the private archive."},
		{0, 1, "1 recording of this attempt stays in the private archive."},
		{1, 1, "1 screenshot and 1 recording of this attempt stay in the private archive."},
	} {
		if got := holdPublicEvidence(tc.shots, tc.recordings); got != tc.want {
			t.Fatal("evidence sentence:", got, "want", tc.want)
		}
	}
}

// HoldCode maps only the shipped wrapper's and driver's fixed stop wording
// to a safe sentence, publishing only the receipt-validated flow and suite
// pairs: the reason's own assertion names are model-supplied wording and
// never pass through, even for names the receipts do not hold.
func TestHoldCode(t *testing.T) {
	trusted := map[string]map[string]SuiteProof{
		"mobile-campaign": {"desktop-suite": {Status: "passed", Cases: 3, Assertions: []string{"other-check"}}},
	}
	// An unlisted assertion with a recognized flow and suite: the pair is
	// published (a trusted receipt fact), the model-supplied assertion name
	// SYNTHETIC-MARKER is not.
	if got := HoldCode("Automated proof is missing for mapped fixture assertions: mobile-campaign desktop-suite SYNTHETIC-MARKER-zz86", trusted); got != "the automated proof for the mapped fixture checks is missing: mobile-campaign desktop-suite" {
		t.Fatal("missing-proof code lost or leaked the assertion name:", got)
	}
	// Duplicate triples for the same pair collapse to one published pair.
	if got := HoldCode("Automated proof is stale for mapped fixture assertions: mobile-campaign desktop-suite one, mobile-campaign desktop-suite two", trusted); got != "the automated proof for the mapped fixture checks is stale: mobile-campaign desktop-suite" {
		t.Fatal("multi-triple code not deduplicated:", got)
	}
	if got := HoldCode("Wrong version", trusted); got != "the preview did not report the assigned revision identifier" {
		t.Fatal("wrong-version code lost:", got)
	}
	if got := HoldCode("The preview stopped during the run", trusted); got != "the preview stopped during the browser run" {
		t.Fatal("preview-stopped code lost:", got)
	}
	for _, raw := range []string{
		"",
		"  ",
		"the model saw the private campaign Acme at hunter2",
		"Automated proof is missing for mapped fixture assertions: ",
		"Automated proof is missing for mapped fixture assertions: bad_name!",
		"Automated proof is missing for mapped fixture assertions: flow-1 ok but !stray",
		"Automated proof is gone for mapped fixture assertions: flow-1",
		"Wrong Version",
		// Multi-word prose behind the trusted prefix: no triple shape, and no
		// journey or suite the receipts hold, so nothing can pass through.
		"Automated proof is missing for mapped fixture assertions: private campaign Acme password hunter2",
		"Automated proof is missing for mapped fixture assertions: mobile-campaign desktop-suite ok, prose with six long words here",
		// Recognized pair, but the third word breaks the pair-only sentence:
		// the assertion name is never published, so a two-name read guard is
		// the only shape that can ever result.
		"Automated proof is missing for mapped fixture assertions: unknown-journey desktop-suite fill-help",
		"Automated proof is missing for mapped fixture assertions: mobile-campaign unknown-suite fill-help",
	} {
		if got := HoldCode(raw, trusted); got != "" {
			t.Fatal("untrusted wording produced a code:", raw, got)
		}
	}
	// Without receipts no proof wording can pass at all: the fixed sentences stay.
	if got := HoldCode("Automated proof is missing for mapped fixture assertions: mobile-campaign desktop-suite SYNTHETIC-MARKER-zz86", nil); got != "" {
		t.Fatal("proof wording passed without trusted receipts:", got)
	}
	if got := HoldCode("Wrong version", nil); got == "" {
		t.Fatal("fixed sentence lost without receipts")
	}
	// The read-path guard accepts only the fixed sentences HoldCode produces.
	for _, code := range []string{
		"the preview did not report the assigned revision identifier",
		"the preview stopped during the browser run",
		"the automated proof for the mapped fixture checks is missing: mobile-campaign desktop-suite",
	} {
		if !safeHoldCode(code) {
			t.Fatal("a produced sentence was rejected on read:", code)
		}
	}
	for _, code := range []string{
		"",
		"the model saw the private campaign Acme at hunter2",
		// Any third word behind the prefix is prose, never an assertion identity.
		"the automated proof for the mapped fixture checks is missing: mobile-campaign desktop-suite SYNTHETIC-MARKER-zz86",
		"the automated proof for the mapped fixture checks is missing: private campaign Acme password hunter2",
		"the automated proof for the mapped fixture checks is gone: mobile-campaign desktop-suite",
		"the automated proof for the mapped fixture checks is missing",
	} {
		if safeHoldCode(code) {
			t.Fatal("a tampered or prose value passed the read guard:", code)
		}
	}
}

// A trusted reason code recorded on the held attempt says what the browser
// run could not verify: here the automated proof for the desktop-suite
// checks on the mobile campaign was missing. The model-supplied assertion
// name is never published, and a tampered value with one behind the prefix
// is rejected on read.
func TestPublicHoldTrustedReasonCode(t *testing.T) {
	ctx := t.Context()
	s, held := holdStore(t)
	if _, err := s.db.Exec(ctx, `UPDATE mw3_events SET result=result||jsonb_build_object('qa_interactive',
 jsonb_build_object('qa_code','the automated proof for the mapped fixture checks is missing: mobile-campaign desktop-suite'))
 WHERE work_id=$1 AND epoch=$2 AND action='attention'`, held.ID, held.Epoch); err != nil {
		t.Fatal(err)
	}
	text := assertPublicHold(t, publicWork(t, s, held.ID), HoldPending)
	if !strings.Contains(text, "the automated proof for the mapped fixture checks is missing: mobile-campaign desktop-suite") {
		t.Fatal("the trusted reason code is not published", text)
	}
	if strings.Contains(text, "the browser check could not finish") {
		t.Fatal("the generic sentence replaced the trusted code", text)
	}
	shared, _, err := s.Dashboard(ctx, false, "")
	if err != nil {
		t.Fatal(err)
	}
	blob, _ := json.Marshal(shared)
	if strings.Contains(string(blob), "qa_code") && !strings.Contains(string(blob), `"code":"the`) {
		t.Fatal("the shared view exposes the raw code field", string(blob))
	}
	// A tampered ledger value with prose behind the trusted prefix never
	// publishes: the read path re-checks the fixed sentence shape.
	if _, err := s.db.Exec(ctx, `UPDATE mw3_events SET result=jsonb_set(result,'{qa_interactive,qa_code}',
 to_jsonb('the automated proof for the mapped fixture checks is missing: mobile-campaign desktop-suite SYNTHETIC-MARKER-zz86'::text))
 WHERE work_id=$1 AND epoch=$2 AND action='attention'`, held.ID, held.Epoch); err != nil {
		t.Fatal(err)
	}
	text = assertPublicHold(t, publicWork(t, s, held.ID), HoldPending)
	if strings.Contains(text, "SYNTHETIC-MARKER") || strings.Contains(text, "Acme") {
		t.Fatal("a tampered code reached the shared view", text)
	}
	if !strings.Contains(text, "the browser check could not finish") {
		t.Fatal("the rejected code did not fall back to the generic sentence", text)
	}
}

// A shared client holding the previous ETag must never keep a stale hold
// state: claiming a hold moves the dashboard stamp, and the time-based
// investigating-to-pending flip changes the claim count in the tag.
func TestPublicHoldTagChangesWithState(t *testing.T) {
	ctx := t.Context()
	s, held := holdStore(t)
	_, before, err := s.Dashboard(ctx, false, "")
	if err != nil {
		t.Fatal(err)
	}
	claimed, err := s.ClaimHold(ctx, held.ID)
	if err != nil {
		t.Fatal(err)
	}
	_, after, err := s.Dashboard(ctx, false, before)
	if err != nil {
		t.Fatal(err)
	}
	if after == before {
		t.Fatal("a claimed hold kept the stale shared tag", before)
	}
	if pub := publicWork(t, s, held.ID); pub.Hold == nil || pub.Hold.State != HoldInvestigating {
		t.Fatal("a fresh shared view still says pending", pub.Hold)
	}
	if err = s.LeadHold(ctx, claimed, HoldDecision{Action: "wait", Diagnosis: "d"}); err != nil {
		t.Fatal(err)
	}
	_, waiting, err := s.Dashboard(ctx, false, after)
	if err != nil {
		t.Fatal(err)
	}
	if waiting == after {
		t.Fatal("a decided hold kept the stale shared tag", after)
	}
	// The waiting view is stable while nothing changes.
	if _, same, err := s.Dashboard(ctx, false, waiting); err != nil || same != waiting {
		t.Fatal("the tag drifted without a change", same, waiting, err)
	}
}

// A second owner request on the same hold is refused with a clear sentence,
// never a raw uniqueness error, and the hold stays blocked either way.
func TestPublicHoldOwnerRequestOnce(t *testing.T) {
	ctx := t.Context()
	s, held := holdStore(t)
	claimed, err := s.ClaimHold(ctx, held.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.LeadHold(ctx, claimed, HoldDecision{Action: "wait", Diagnosis: "d"}); err != nil {
		t.Fatal(err)
	}
	if err := s.RequestHoldOwner(ctx, held.ID, held.Epoch, "Decide now"); err != nil {
		t.Fatal(err)
	}
	err = s.RequestHoldOwner(ctx, held.ID, held.Epoch, "Decide again")
	if err == nil || strings.Contains(err.Error(), "SQLSTATE") || strings.Contains(err.Error(), "duplicate key") {
		t.Fatal("a repeated owner request was not refused clearly:", err)
	}
	assertPublicHold(t, publicWork(t, s, held.ID), HoldOwnerRequested)
}

// Repeated repair decisions on one hold epoch never collide: the first
// commissioning records hold-repair, further links record hold-relink and
// distinct suffixed actions, every decision is kept in the append-only
// history, and the stale protections still apply.
func TestHoldRelinkActionsStayUnique(t *testing.T) {
	ctx := t.Context()
	s, held := holdStore(t)
	archive := func(id int64) {
		t.Helper()
		if _, err := s.db.Exec(ctx, "UPDATE mw3_work SET body=jsonb_set(body,'{stage}',to_jsonb('archived'::text)) WHERE id=$1", id); err != nil {
			t.Fatal(err)
		}
	}
	// First decision: the Lead commissions a repair (hold-repair).
	claimed, err := s.ClaimHold(ctx, held.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.LeadHold(ctx, claimed, HoldDecision{Action: "repair", Diagnosis: "d",
		RepairTitle: "Fix the fixture", RepairCriteria: "The fixture serves any candidate"}); err != nil {
		t.Fatal(err)
	}
	after, err := s.Preview(ctx, held.ID)
	if err != nil {
		t.Fatal(err)
	}
	first := after.HoldRepair
	// The first repair goes dead: the hold is re-asked and links an already
	// commissioned repair (hold-relink).
	archive(first)
	b, err := s.Create(ctx, "Second fixture repair", "The second repair serves any candidate", 1, 0)
	if err != nil {
		t.Fatal(err)
	}
	seen, err := s.ClaimHold(ctx, held.ID)
	if err != nil {
		t.Fatal("the dead-linked hold was not re-asked:", err)
	}
	if err = s.LinkHoldRepair(ctx, seen, b.ID, "Second repair covers the hold"); err != nil {
		t.Fatal(err)
	}
	// The second repair goes dead too: a third link at the same epoch must
	// record hold-relink-2, not collide on the uniqueness key.
	archive(b.ID)
	c, err := s.Create(ctx, "Third fixture repair", "The third repair serves any candidate", 1, 0)
	if err != nil {
		t.Fatal(err)
	}
	seen, err = s.ClaimHold(ctx, held.ID)
	if err != nil {
		t.Fatal("the second dead link was not re-asked:", err)
	}
	if err = s.LinkHoldRepair(ctx, seen, c.ID, "Third repair covers the hold"); err != nil {
		t.Fatal("a third link on one hold epoch collided:", err)
	}
	// Every decision event survives under its own action name.
	var actions []string
	if err = s.db.QueryRow(ctx, `SELECT array(SELECT action FROM mw3_events WHERE work_id=$1 AND epoch=$2 AND actor='Lead' AND (action='hold-repair' OR action LIKE 'hold-relink%') ORDER BY id)`, held.ID, held.Epoch).Scan(&actions); err != nil {
		t.Fatal(err)
	}
	want := []string{"hold-repair", "hold-relink", "hold-relink-2"}
	if len(actions) != len(want) {
		t.Fatalf("decision events %v, want %v", actions, want)
	}
	for i := range want {
		if actions[i] != want[i] {
			t.Fatalf("decision events %v, want %v", actions, want)
		}
	}
	// The hold follows the newest live repair and stays blocked; a decided
	// hold with a live link is never claimed again.
	if after, err = s.Preview(ctx, held.ID); err != nil || after.HoldRepair != c.ID {
		t.Fatal("the hold did not follow the third repair:", after.HoldRepair, err)
	}
	if _, err = s.ClaimHold(ctx, held.ID); !errors.Is(err, ErrStale) {
		t.Fatal("a decided hold was claimed again:", err)
	}
}

// An attention hold outside the QA stages (merged here, live and deploy the
// same) is not a browser QA hold: the shared view carries no qa_hold view and
// no raw attention text, while the private state keeps the raw hold with its
// operator command and epoch intact.
func TestPublicHoldNonValidationStage(t *testing.T) {
	ctx := t.Context()
	s, held := holdStore(t)
	raw := "PRIVATE-CANARY-merged mw qa-retry " + strconv.FormatInt(held.ID, 10) + " " + strconv.FormatInt(held.Epoch, 10) + " 'what changed'"
	if _, err := s.db.Exec(ctx, `UPDATE mw3_work SET body=jsonb_set(jsonb_set(body,'{stage}','"merged"'),'{attention}',to_jsonb($2::text)) WHERE id=$1`, held.ID, raw); err != nil {
		t.Fatal(err)
	}
	shared, _, err := s.Dashboard(ctx, false, "")
	if err != nil {
		t.Fatal(err)
	}
	var pub *Work
	for i := range shared.Work {
		if shared.Work[i].ID == held.ID {
			pub = &shared.Work[i]
		}
	}
	if pub == nil {
		t.Fatal("the merged held item left the shared view")
	}
	if pub.Hold != nil {
		t.Fatal("a non-QA hold must not carry a qa_hold browser view", pub.Hold)
	}
	if strings.Contains(pub.Attention, "PRIVATE-CANARY") || strings.Contains(pub.Attention, "qa-retry") || strings.Contains(pub.Attention, "what changed") {
		t.Fatal("the shared view leaked the raw hold text", pub.Attention)
	}
	if pub.Attention == "" || !strings.Contains(pub.Attention, "needs human attention") {
		t.Fatal("the shared view lost a visible safe hold note", pub.Attention)
	}
	blob, err := json.Marshal(shared)
	if err != nil || strings.Contains(string(blob), "PRIVATE-CANARY") {
		t.Fatal("the shared blob leaked the raw hold", string(blob), err)
	}
	// The private state keeps the raw hold for operators.
	private, err := s.State(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range private.Work {
		if w.ID == held.ID && w.Attention != raw {
			t.Fatal("private state lost the raw hold", w.Attention)
		}
	}
}
