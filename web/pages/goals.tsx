import './goals.css';
import { useEffect, useState, type ReactNode } from 'react';
import { goalName } from '../../src/model/project-memory';
import { referenceStateWords, type GoalReference, type ReferenceDecision } from '../../src/model/goal-reference';
import { isClosed, type Work } from '../../src/model';
import { formatAge, formatDuration } from '../../src/model/duration';
import { plainStage, serveView } from '../../src/model/plain-stage';
import { verifiedLive } from '../../src/model/dashboard-snapshot';
import { releaseView } from '../../src/model/release';
import { goalAnchor, goalDelivered, goalItems, goalReviewLine, goalReviewLookbackMs, goalReviewOn } from '../../src/model/goal-review';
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
  const { work, counts, status, setDelegating } = dashboard;
  const [open, setOpen] = useState<string | null>(null);
  const release = releaseView(status);
  const tally = (goal: string) => {
    const all = work.filter(w => w.goal && goalName(w.goal) === goal && !isClosed(w));
    return counts?.goals[goal] ?? { shipped: all.filter(w => w.stage === 'done').length, total: all.length, verifiedLive: all.filter(w => verifiedLive(w, release.environment, release)).length };
  };
  // GY-5104: a goal stays open until its goal review on the live install finds no shortfall; one merged
  // within the week the loop reviews (goalReviewLookbackMs), or one a review has looked at, waits for its
  // review, while older unreviewed goals rest as they did before.
  const now = Number.isNaN(dashboard.observedAt) ? Date.now() : dashboard.observedAt;
  const all = [...new Set(work.flatMap(w => w.goal && !isClosed(w) ? [goalName(w.goal)] : []))].sort((a, b) => a.localeCompare(b));
  const goals = all.filter(goal => goalOpen(work, goal, now));
  const delivered = all.filter(goal => goalDelivered(work, goal));
  if (open && (goals.includes(open) || delivered.includes(open))) return <GoalPanel key={open} dashboard={dashboard} goal={open} tally={tally(open)} onBack={() => setOpen(null)}/>;
  const admin = status?.actor?.role === 'admin';
  const row = (goal: string) => { const { verifiedLive: verified = 0, total } = tally(goal), review = goalReviewLine(work, goal);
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

/** GY-5104: open while an item is, and after the last merge until the goal review delivers it — unless it merged before the week the loop reviews. */
function goalOpen(work: Work[], goal: string, now: number): boolean {
  const items = goalItems(work, goal);
  if (items.some(w => w.stage !== 'done')) return true;
  if (goalDelivered(work, goal)) return false;
  return !!goalReviewOn(work, goal) || items.some(w => now - Date.parse(w.delivery?.mergedAt ?? w.stageEnteredAt ?? w.updatedAt) < goalReviewLookbackMs);
}

type Outcome = 'Not measured' | 'Pending' | 'Failing' | 'Met';

/**
 * The outcome check: the goal's criteria that state its success criterion. Met once every item carrying
 * one is delivered, failing when a trusted check of one failed on the current head, else pending; not
 * measured while no item carries it. Verified live is the separate delivery fact.
 */
export function outcomeCheck(items: Work[], target: string | null): Outcome {
  const wanted = target?.trim().toLowerCase();
  const carrying = wanted ? items.filter(w => w.criteria.some(ac => ac.text.trim().toLowerCase() === wanted)) : [];
  if (!carrying.length) return 'Not measured';
  if (carrying.every(w => w.stage === 'done')) return 'Met';
  const failing = carrying.some(w => w.criteria.filter(ac => ac.text.trim().toLowerCase() === wanted).some(ac => ac.proofs.some(proof =>
    w.evidence?.findLast(e => e.proof === proof && e.trusted && e.sha === w.candidate?.sha)?.result === 'fail')));
  return failing ? 'Failing' : 'Pending';
}

function GoalPanel({ dashboard, goal, tally, onBack }: { dashboard: Dashboard; goal: string; tally: { shipped: number; total: number; verifiedLive?: number }; onBack(): void }) {
  const { work, status, observedAt, api, setSelected, setQuery, setView } = dashboard;
  const now = Number.isNaN(observedAt) ? Date.now() : observedAt;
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
  const [expanded, setExpanded] = useState(false);
  useEffect(() => {
    if (!first) return;
    let active = true;
    void api(`work/${encodeURIComponent(first.key)}`).then((item: Work) => {
      if (active) setTarget(item.why?.trim() || null);
    }, () => {});
    return () => { active = false; };
  }, [first?.key, api]);
  const outcome = outcomeCheck(items, target);
  const line = goalReviewLine(work, goal), reviewed = goalReviewOn(work, goal);
  const open = items.filter(w => w.stage !== 'done');
  const merged = (w: Work) => w.delivery?.mergedAt ?? w.stageEnteredAt ?? '';
  const ordered = [...open, ...items.filter(w => w.stage === 'done').sort((a, b) => merged(b).localeCompare(merged(a)))].slice(0, panelCap);
  const listed = expanded ? ordered : ordered.slice(0, preview);
  const openInWork = () => { setQuery(goal); setView('work'); };
  return <>
    <PageHeader title={goal} fact={`${open.length} open · ${tally.shipped} merged`} actions={<button type="button" className="text-button" onClick={onBack}>← All goals</button>}/>
    <section className="panel goal-panel" aria-label="Goal">
      <dl className="goal-facts">
        <dt>Target</dt><dd>{target ?? 'Not set'}</dd>
        <dt>Verified live</dt><dd data-fact="verified">{tally.verifiedLive ?? 0} of {tally.total} changes</dd>
        <dt>Outcome check</dt><dd data-fact="outcome">{outcome}</dd>
      </dl>
    </section>
    {reference && <ReferencePanel goal={goal} reference={reference} admin={status?.actor?.role === 'admin'} now={now} api={api} onDecided={setReference}/>}
    {(reviewed ?? first) && (reviewed?.goalReview || line) && <GoalReviewPanel dashboard={dashboard} carrier={(reviewed ?? first)!} line={line}/>}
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
