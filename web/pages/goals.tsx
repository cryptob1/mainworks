import './goals.css';
import { useEffect, useState, type ReactNode } from 'react';
import { referenceStateWords, type GoalReference, type ReferenceDecision } from '../../src/model/goal-reference';
import type { Work } from '../../src/model';
import { formatAge, formatDuration } from '../../src/model/duration';
import { plainStage, serveView } from '../../src/model/plain-stage';
import { flowTarget } from '../../src/flow-numbers';
import type { FlowReport } from '../../src/server/flow';
import { evidenceProves } from '../../src/model/mechanical-proofs';
import { postDeployProof, postDeployProofPrefix } from '../../src/model/post-merge-proofs';
import { releaseView, verifiedLive, type ReleaseView } from '../../src/model/release';
import { goalAnchor, goalItems, goalReviewLine, goalReviewOn, reviewCoversItems, reviewMatchesOutcome, type GoalReview } from '../../src/model/goal-review';
import { seamLines } from '../../src/model/goal-seam';
import { EmptyState, MoreDetails, PageHeader } from '../components/page-layout';
import { Agent } from '../fun';
import { ProductScreenshot } from './work-details';
import type { Dashboard } from './dashboard';

/** Default rows before a list expands; any longer list shows this many and a count. */
const preview = 5;
/** The most items a goal panel lists once expanded; Open in Work shows them all. */
const panelCap = 20;

/** A short list: five rows, then a count that expands to the rest. */
function ShortList({ items, label, render }: { items: string[]; label: string; render: (id: string) => ReactNode }) {
  const [expanded, setExpanded] = useState(false);
  const shown = expanded ? items : items.slice(0, preview);
  return <section className="panel goal-rows" aria-label={label}>
    <ul>{shown.map(render)}</ul>
    {items.length > preview && <button type="button" className="text-button" aria-expanded={expanded} onClick={() => setExpanded(!expanded)}>{expanded ? 'Show fewer' : `Show ${items.length - preview} more`}</button>}
  </section>;
}

/**
 * GY-4953, GY-4956: the Goals destination. Each open goal is one row: its name and how many of its
 * changes are verified live. A row opens the goal: its target, verified live and the outcome check as
 * two separate facts, its reference design when it carries one (GY-5107), and its items with their
 * status.
 */
export default function GoalsPage(dashboard: Dashboard) {
  const { counts, status, setDelegating } = dashboard;
  const [open, setOpen] = useState<string | null>(null);
  // GY-5243: a goal opens from its top, however far down the list its row was; so does the list it returns to.
  useEffect(() => { window.scrollTo?.(0, 0); }, [open]);
  // GY-5348: the list is the snapshot's per-goal summary, which the server counts over every item, so the page
  // never downloads the done ones. GY-5214: delivered needs the review's verdict and every item verified live;
  // every other goal the week keeps is open (src/model/goal-review.ts).
  if (!counts) return <PageHeader title="Goals" fact="Loading goals…"/>;
  const listed = Object.entries(counts.goals).sort(([a], [b]) => a.localeCompare(b));
  const goals = listed.filter(([, goal]) => goal.state === 'open').map(([name]) => name);
  const delivered = listed.filter(([, goal]) => goal.state === 'delivered').map(([name]) => name);
  if (open && counts.goals[open]?.state) return <GoalPanel key={open} dashboard={dashboard} goal={open} tally={counts.goals[open]} onBack={() => setOpen(null)}/>;
  const admin = status?.actor?.role === 'admin';
  const row = (goal: string) => { const { verifiedLive: verified = 0, total, review } = counts.goals[goal]!;
    return <li key={goal}><button type="button" className="goal-row" data-goal={goal} onClick={() => setOpen(goal)}>
      <span className="goal-name">{goal}<span className="track" aria-hidden="true"><b style={{ width: `${total ? verified / total * 100 : 0}%` }}/></span></span>
      <span className="muted">{review && review !== 'Delivered' ? review : `${verified}/${total} verified live`} ›</span>
    </button></li>; };
  return <>
    <PageHeader title="Goals" fact={`${goals.length} open · ${delivered.length} delivered`}/>
    {goals.length ? <ShortList items={goals} label="Open goals" render={row}/>
      : <EmptyState title="No open goals." action={admin && <button type="button" onClick={() => setDelegating(true)}>Delegate goal</button>}/>}
    {delivered.length > 0 && <><h2 className="goal-heading">Delivered</h2><ShortList items={delivered} label="Delivered goals" render={row}/></>}
  </>;
}

/** GY-5220: the most checks each state of a goal's outcome line names before it counts the rest. */
const namedChecks = 3;

/**
 * The outcome check of a goal whose target names no flow number. While an item stating the target as
 * one of its criteria is still open, that criterion decides: failing when a trusted check of it failed
 * on the current head, else pending. Every other goal is read by its items' delivery (`deliveryCheck`),
 * and reads Met only from a passing goal review taken against that same outcome text (GY-5427).
 */
export function outcomeCheck(items: Work[], target: string | null, release: ReleaseView, review?: GoalReview | null): string {
  const wanted = target?.trim().toLowerCase();
  const carrying = wanted ? items.filter(w => w.criteria.some(ac => ac.text.trim().toLowerCase() === wanted)) : [];
  if (carrying.some(w => w.stage !== 'done')) {
    const failing = carrying.some(w => w.criteria.filter(ac => ac.text.trim().toLowerCase() === wanted).some(ac => ac.proofs.some(proof =>
      w.evidence?.findLast(e => e.proof === proof && e.trusted && e.sha === w.candidate?.sha)?.result === 'fail')));
    return failing ? 'Failing' : 'Pending';
  }
  return deliveryCheck(items, release, target, review);
}

/**
 * GY-5220, GY-5427: a goal is read by its items' delivery and its goal review: once every item is live
 * and each post-deploy check passed, it reads Met only from a passing goal review taken against that
 * same outcome text (else Not yet reviewed, or Failing when that review found shortfalls). Otherwise it
 * shows how many items are live and which checks are failing or pending.
 */
export function deliveryCheck(items: Work[], release: ReleaseView, target: string | null = null, review?: GoalReview | null): string {
  if (!items.length) return 'Not measured';
  const live = items.filter(w => verifiedLive(w, release.environment, release)).length;
  const owed = new Map<string, 'Failing' | 'Pending'>();
  for (const w of items) for (const proof of new Set(w.criteria.flatMap(ac => ac.proofs).filter(postDeployProof))) {
    const newest = w.evidence?.findLast(e => e.proof === proof && e.trusted && !e.revocation && e.policyRevision === w.policyRevision);
    if (newest && evidenceProves(proof, newest)) continue;
    if (owed.get(proof) !== 'Failing') owed.set(proof, newest ? 'Failing' : 'Pending');
  }
  if (live === items.length && !owed.size) {
    // As the Goals list reads it (src/model/goal-review.ts, standsFor): a review that walked each item and, where the goal records an outcome, judged that same text.
    if (!review || !reviewCoversItems(review, items) || (!!target?.trim() && !reviewMatchesOutcome(review, target))) return 'Not yet reviewed';
    if (review.state === 'delivered') return 'Met';
    if (review.state === 'shortfalls') return 'Failing';
    return 'Not yet reviewed';
  }
  const named = (state: 'Failing' | 'Pending') => {
    const checks = [...owed].filter(([, how]) => how === state).map(([proof]) => proof.slice(postDeployProofPrefix.length));
    return checks.length ? `${state}: ${checks.slice(0, namedChecks).join(', ')}${checks.length > namedChecks ? ` + ${checks.length - namedChecks} more` : ''}` : null;
  };
  return [`${live} of ${items.length} live`, named('Failing'), named('Pending')].filter(Boolean).join(' · ');
}

/** GY-5177: a target naming a flow measure lead status reports reads its 6 h and 24 h values; Met while both meet it, pending while a window has none. */
export function flowOutcome(target: string | null, flow: FlowReport | null): string | null {
  const bound = target ? flowTarget(target) : null;
  if (!bound || !flow) return null;
  const values = [flow['6h'], flow['24h']].map(window => bound.read(window) ?? null);
  const meets = (value: number | null) => value !== null && (bound.below ? value < bound.value : value >= bound.value);
  const shown = (value: number | null) => value === null ? '—' : String(Math.round(value * 10) / 10);
  const state = values.includes(null) ? 'Pending' : values.every(meets) ? 'Met' : 'Failing';
  return `${state} · ${shown(values[0])} over 6 h · ${shown(values[1])} over 24 h`;
}

function GoalPanel({ dashboard, goal, tally, onBack }: { dashboard: Dashboard; goal: string; tally: { shipped: number; total: number; verifiedLive?: number; review?: string | null }; onBack(): void }) {
  const { status, observedAt, api, setSelected, setQuery, setView } = dashboard;
  const now = Number.isNaN(observedAt) ? Date.now() : observedAt;
  // GY-5348: the goal's own done items, read again when a delivery lands; the open ones are the snapshot's.
  // GY-5455: and when the goal's review line moves (a review started, or its verdict landed), so the page open says so.
  const [done, setDone] = useState<Work[] | null>(null);
  useEffect(() => {
    let active = true;
    void api(`work-snapshot?view=closed&goal=${encodeURIComponent(goal)}`).then(result => { if (active) setDone(result.work); }, error => { if (active) dashboard.setError(error.message); });
    return () => { active = false; };
  }, [goal, api, dashboard.counts?.delivered, dashboard.counts?.closed, tally.review]);
  const work = [...dashboard.work, ...(done ?? []).filter(w => !dashboard.work.some(o => o.id === w.id))];
  const release = releaseView(status), serve = serveView(status);
  // The goal's items and its first — the item Delegate goal filed, titled as the goal — are the loop's own (src/model/goal-review.ts).
  const items = goalItems(work, goal), first = goalAnchor(items);
  // GY-5107: the goal's reference design, read again with each poll, so a decision the Lead records from chat shows here as it would from this page.
  const [reference, setReference] = useState<GoalReference | null>(null);
  useEffect(() => {
    let active = true;
    void api(`goal-references?goal=${encodeURIComponent(goal)}`).then((result: { references: GoalReference[] }) => { if (active) setReference(result.references[0] ?? null); }, () => {});
    return () => { active = false; };
  }, [goal, api, observedAt]);
  const [target, setTarget] = useState<string | null>(null);
  const [seam, setSeam] = useState<string | null>(null);
  const [expanded, setExpanded] = useState(false);
  const ready = done !== null;
  useEffect(() => {
    if (!ready || !first) return;
    let active = true;
    setTarget(first.why?.trim() || null);
    setSeam(first.goalSeam?.trim() || null);
    void api(`work/${encodeURIComponent(first.key)}`).then((item: Work) => {
      if (active) { setTarget(item.why?.trim() || null); setSeam(item.goalSeam?.trim() || null); }
    }, () => {});
    return () => { active = false; };
  }, [ready, first?.key, first?.revision, first?.updatedAt, api]);
  // GY-5177: the flow numbers, for a target that names one of them.
  const [flow, setFlow] = useState<FlowReport | null>(null);
  useEffect(() => {
    let active = true;
    void api('flow').then((value: FlowReport) => { if (active) setFlow(value); }, () => {});
    return () => { active = false; };
  }, [api]);
  const reviewed = goalReviewOn(work, goal);
  const outcome = flowOutcome(target, flow) ?? outcomeCheck(items, target, release, reviewed?.goalReview);
  const line = goalReviewLine(work, goal, release, target);
  const open = items.filter(w => w.stage !== 'done');
  const merged = (w: Work) => w.delivery?.mergedAt ?? w.stageEnteredAt ?? '';
  const ordered = [...open, ...items.filter(w => w.stage === 'done').sort((a, b) => merged(b).localeCompare(merged(a)))].slice(0, panelCap);
  const listed = expanded ? ordered : ordered.slice(0, preview);
  const openInWork = () => { setQuery(goal); setView('work'); };
  if (!done) return <PageHeader title={goal} fact="Loading goal…" actions={<button type="button" className="text-button" onClick={onBack}>← All goals</button>}/>;
  return <>
    <PageHeader title={goal} fact={`${open.length} open · ${tally.shipped} merged`} actions={<button type="button" className="text-button" onClick={onBack}>← All goals</button>}/>
    <section className="panel goal-panel" aria-label="Goal">
      <dl className="goal-facts">
        <dt>Target</dt><dd>{target ?? 'Not set'}</dd>
        <dt>Verified live</dt><dd data-fact="verified">{tally.verifiedLive ?? 0} of {tally.total} changes</dd>
        <dt>Outcome check</dt><dd data-fact="outcome">{outcome}</dd>
      </dl>
    </section>
    {seam && <GoalSeam seam={seam}/>}
    {reference && <ReferencePanel goal={goal} reference={reference} admin={status?.actor?.role === 'admin'} now={now} api={api} onDecided={setReference}/>}
    {(reviewed ?? first) && (reviewed?.goalReview || line) && <GoalReviewPanel dashboard={{ ...dashboard, work }} carrier={(reviewed ?? first)!} line={line}/>}
    <section className="panel goal-rows" aria-label="Goal items"><ul>{listed.map(w => {
      const since = Date.parse(w.stageEnteredAt ?? w.updatedAt);
      return <li key={w.id}><button type="button" className="goal-row" data-item={w.key} onClick={() => setSelected(w.id)}>
        <span className="goal-name">{w.title}</span>
        <span className="muted">{plainStage(w, now, release, serve)}{Number.isFinite(since) && ` · ${formatDuration((now - since) / 60000)}`}</span>
      </button></li>; })}</ul>
      {ordered.length > preview && <button type="button" className="text-button" aria-expanded={expanded} onClick={() => setExpanded(!expanded)}>{expanded ? 'Show fewer' : `Show ${ordered.length - preview} more`}</button>}
      <button type="button" className="text-button" onClick={openInWork}>Open in Work ›</button>
    </section>
    <MoreDetails summary="Details"><p>{first && `Filed as ${first.key} · `}{listed.length} of {tally.total} items listed</p></MoreDetails>
  </>;
}

/** GY-5234: the goal's seam spec — where its code goes, what to reuse, what is out of scope — one line per row, as its reviewers check it. */
export function GoalSeam({ seam }: { seam: string }) {
  return <section className="panel goal-seam" aria-label="Seam spec">
    <h2>Seam spec</h2>
    <ul>{seamLines(seam).map((line, index) => <li key={index}>{line}</li>)}</ul>
  </section>;
}

/**
 * GY-5107: the goal's reference design — the picture the owner approves and product reviews judge
 * against — in a frame, with its state, Approve and Request changes, and the history of decisions.
 */
function ReferencePanel({ goal, reference, admin, now, api, onDecided }: { goal: string; reference: GoalReference; admin: boolean; now: number; api: Dashboard['api']; onDecided(reference: GoalReference): void }) {
  const [note, setNote] = useState(''), [busy, setBusy] = useState(false), [failure, setFailure] = useState('');
  const latest = reference.history.at(-1);
  const decide = async (decision: ReferenceDecision) => {
    setBusy(true); setFailure('');
    try { onDecided(await api('goal-references', { goal, decision, note: note.trim() })); setNote(''); }
    catch (error) { setFailure((error as Error).message); }
    finally { setBusy(false); }
  };
  return <section className="panel goal-reference" aria-label="Reference design">
    <div className="goal-reference-head">
      <h2>Reference design</h2>
      <span className="badge" data-reference-state={reference.state}>{referenceStateWords[reference.state]}</span>
    </div>
    <iframe className="goal-reference-frame" title={`Reference design for ${goal}`} sandbox="allow-scripts" src={`/reference/${reference.path.split('/').pop()}`}/>
    {reference.state === 'draft' && latest && <p className="muted">The reference was edited after its last decision, so it waits for a new one.</p>}
    {admin && <form className="goal-reference-decide" onSubmit={event => { event.preventDefault(); if (!busy) void decide('approved'); }}>
      <input value={note} onChange={event => setNote(event.target.value)} placeholder="What is right or wrong with it" aria-label="Note"/>
      <button type="submit" disabled={busy}>Approve</button>
      <button type="button" disabled={busy || !note.trim()} onClick={() => void decide('changes-requested')}>Request changes</button>
    </form>}
    {failure && <p role="alert" className="danger">{failure}</p>}
    {reference.history.length > 0 && <ol className="goal-reference-history" aria-label="Reference history">
      {reference.history.map(entry => <li key={entry.at} data-reference-decision={entry.decision}><strong>{referenceStateWords[entry.decision]}</strong>{entry.note && ` · ${entry.note}`} · <Agent id={entry.by}/> · {formatAge(entry.at, now)} ago</li>)}
    </ol>}
  </section>;
}

/** GY-5104: the goal review on the live install — its verdict, the screenshots it took and each shortfall with the item it filed; `carrier` is the item keeping it. */
function GoalReviewPanel({ dashboard, carrier, line }: { dashboard: Dashboard; carrier: Work; line: string | null }) {
  const { token, work, setSelected, observedAt, status } = dashboard;
  const now = Number.isNaN(observedAt) ? Date.now() : observedAt;
  const review = carrier.goalReview;
  const found = review?.shortfalls.length ?? 0;
  // GY-5427: a review that does not count for the goal's outcome — one taken against an outcome edited since, or
  // one stored before reviews recorded the outcome they judged. The Outcome check already says Not yet reviewed; the
  // card says which it is, and that review's findings and screenshots fold into Details.
  if (line === 'Not yet reviewed') {
    const earlier = !!review?.outcome;
    return <section className="panel goal-review" aria-label="Goal review">
      <h2>Goal review</h2>
      <p data-fact="goal-review">{earlier ? 'Its last review judged an earlier outcome' : 'Its last review did not record which outcome it judged · it reviews again'}</p>
      {review && (review.shortfalls.length > 0 || review.screenshots.length > 0) && <MoreDetails summary={earlier ? 'Review of the earlier outcome' : 'Review before outcomes were recorded'}>
        {review.outcome && <p className="muted">{review.outcome}</p>}
        {review.shortfalls.length > 0 && <ul className="goal-shortfalls">{review.shortfalls.map((shortfall, index) => <li key={`${index}:${shortfall.text}`}>{shortfall.text}</li>)}</ul>}
        {review.screenshots.length > 0 && <div className="product-screenshots">{review.screenshots.map(name => <ProductScreenshot key={`${review.at}:${name}`} item={carrier} name={name} token={token} label="Earlier goal review screenshot"/>)}</div>}
      </MoreDetails>}
    </section>;
  }
  return <section className="panel goal-review" aria-label="Goal review">
    <h2>Goal review</h2>
    <p data-fact="goal-review">{line === 'Goal review could not run' ? 'Goal review could not run · it runs again within the hour' : line ?? (!found ? 'Reviewed again once every item is live' : `${found} shortfall${found === 1 ? '' : 's'} found; ${found === 1 ? 'its item is' : 'their items are'} open`)}</p>
    {review?.state === 'could-not-run' && review.reason && <MoreDetails summary="Why it could not run"><p className="mono">{review.reason}</p></MoreDetails>}
    {review && found > 0 && <ul className="goal-shortfalls">{review.shortfalls.map((shortfall, index) => { const filed = shortfall.key ? work.find(w => w.key === shortfall.key) : undefined;
      return <li key={`${index}:${shortfall.text}`}>
        <span>{shortfall.text}</span>
        {filed ? <button type="button" className="text-button" data-item={filed.key} onClick={() => setSelected(filed.id)}>Its item: {plainStage(filed, now, releaseView(status), serveView(status))} ›</button> : null}
        <small className="muted">Seen in {shortfall.screenshot}</small>
      </li>; })}</ul>}
    {review && review.screenshots.length > 0 && <div className="product-screenshots">{review.screenshots.map(name => <ProductScreenshot key={`${review.at}:${name}`} item={carrier} name={name} token={token} label="Goal review screenshot"/>)}</div>}
  </section>;
}
