import { useEffect, useState, type ReactNode } from 'react';
import { goalName } from '../../src/model/project-memory';
import { isClosed, type Work } from '../../src/model';
import type { Dashboard } from './dashboard';
import { PageHeader } from '../components/page-layout';
import { hostOwnerAddKind, itemHumanOnlyRows, openHumanOnly } from '../../src/model/human-request';
import { humanAsk } from '../../src/model/human-ask';
import { incidentsFromStatus } from '../../src/model/incidents';
import { formatDuration } from '../../src/model/duration';
import { classify } from '../groups';
import { workState } from '../work-state';
import HomeBrief from '../components/home-brief';
import { HomeStatus } from '../components/home';
import { hasMergedWork } from '../../src/model/first-run';
import FirstRunPage from './first-run';
import { hostsNeedingUpdate, hostUpdateCommand } from '../components/top-bar';
import { machineName } from '../../src/model/machine-load';
import FirstTimeChecklist, { checklistShown } from '../components/home-checklist';
import { friendlyName } from '../fun';
import { dashboardCounts, verifiedLive } from '../../src/model/dashboard-snapshot';
import { releaseView } from '../../src/model/release';
import type { FlowReport } from '../../src/server/flow';

const states = ['Building', 'In review', 'Queued', 'Held', 'Awaiting release'] as const;
type State = typeof states[number];

function OverviewItems({ items, renderItem }: { items: Work[]; renderItem: (item: Work) => ReactNode }) {
  const [expanded, setExpanded] = useState(false);
  return <><ul className="overview-items">{items.slice(0, expanded ? items.length : 5).map(renderItem)}</ul>
    {items.length > 5 && <button type="button" className="text-button" aria-expanded={expanded} onClick={() => setExpanded(!expanded)}>{expanded ? 'Show fewer' : `Show ${items.length - 5} more`}</button>}
  </>;
}

export default function HomePage(dashboard: Dashboard) {
  const { work, status, observedAt, api, setView, setFilter, setSelected } = dashboard;
  const [detail, setDetail] = useState<string | null>(() => checklistShown() && ((dashboard.counts?.delivered ?? 0) > 0 || hasMergedWork(work)) ? 'Guide' : null);
  const [closed, setClosed] = useState<Work[]>([]);
  const [loading, setLoading] = useState(false), [failed, setFailed] = useState(false);
  const [flow, setFlow] = useState<FlowReport | null>(null);
  const [moreOpen, setMoreOpen] = useState(false);
  const now = Number.isNaN(observedAt) ? Date.now() : observedAt;
  const age = (at: string) => formatDuration(Math.max(0, now - Date.parse(at)) / 60000);
  const unfinished = !(dashboard.counts?.delivered ?? 0) && !hasMergedWork(work);
  const humanRows = [...(status?.humanOnly ?? openHumanOnly(work.map(item => ({ work: item })), now))].sort((a, b) => b.waitedMs - a.waitedMs);
  const requests = itemHumanOnlyRows(humanRows);
  const ownerAdds = humanRows.filter(row => row.rule === hostOwnerAddKind);
  const outdated = hostsNeedingUpdate(status);
  const local = status?.hosts?.find((host: { local?: boolean }) => host.local)?.host;
  const coordinator = local ? machineName(local) : 'the main machine';
  const groups = classify(work, now).byGroup;
  const grouped = new Map(Object.entries(groups).flatMap(([group, items]) => items.map(item => [item.id, group] as const)));
  const queues = new Set(Object.values(dashboard.board?.groups ?? {}).flat().filter(item => item.queue).map(item => item.id));
  const label = (item: Work) => workState(item, grouped.get(item.id) as Parameters<typeof workState>[1] ?? null, now, { queued: queues.has(item.id) });
  const open = work.filter(item => item.stage !== 'done' && !isClosed(item));
  const waiting = Array.isArray(status?.live?.waiting) ? new Set<string>(status.live.waiting) : null;
  const release = releaseView(status);
  const counts = dashboard.counts ?? dashboardCounts(work, now, now, release);
  const waitingCount = waiting?.size ?? counts.awaitingRelease ?? counts.delivered;
  const awaitsRelease = (item: Work) => item.stage === 'done' && !isClosed(item) && (waiting ? waiting.has(item.key) : !verifiedLive(item, release.environment));
  const all = [...work, ...closed.filter(item => !work.some(w => w.id === item.id))];
  const lists: Record<State, Work[]> = { Building: [], 'In review': [], Queued: [], Held: [], 'Awaiting release': all.filter(awaitsRelease) };
  for (const item of open) {
    const state = label(item);
    if (state.blocked || item.hold) lists.Held.push(item);
    else if (state.label === 'Needs you') continue;
    else if (state.label === 'Building') lists.Building.push(item);
    else if (['In review', 'Waiting for review'].includes(state.label)) lists['In review'].push(item);
    else lists.Queued.push(item);
  }
  const goals = [...new Set(open.flatMap(item => item.goal ? [goalName(item.goal)] : []))].sort().map(goal => ({ goal, verifiedLive: 0, ...(counts.goals[goal] ?? { shipped: 0, total: 0 }) }));
  // A Lead's hold is deliberate: only a real blocker raises the banner, aged by the oldest one.
  const held = lists.Held.filter(item => label(item).blocked).sort((a, b) => (a.blockedAt ?? a.stageEnteredAt).localeCompare(b.blockedAt ?? b.stageEnteredAt));
  const incident = incidentsFromStatus(status ?? {}, work, now)[0];
  const releaseSince = incident?.kind === 'release-check' ? status?.releaseCheck?.since : null;
  const incidentItem = work.find(item => item.id === incident?.action?.item);
  const incidentNames = { 'release-check': 'Release delayed', 'not-pushed': 'Push delayed', accounts: 'Builder accounts held', 'machine-away': 'Test machine offline', 'no-merge': 'Merges delayed', 'repeated-failure': 'Repeated failure', 'loop-failing': 'Loop stopped', login: 'Account signed out' };
  const incidentHost = status?.hosts?.find((host: { away?: boolean; update?: boolean }) => host.away && !host.update);
  const bottleneck = releaseSince ? { title: 'Release delayed', at: releaseSince, owner: 'Lead', count: waitingCount, list: 'Awaiting release' }
    : held.length ? { title: 'Work blocked', at: held[0].blockedAt ?? held[0].stageEnteredAt,
      owner: held[0].lease && Date.parse(held[0].lease.expiresAt) > now ? friendlyName(held[0].lease.owner) ?? held[0].lease.owner : 'Lead', count: held.length, list: 'Held' }
    : status?.setup?.stallAlarm ? { title: 'Work stalled', at: null, owner: 'Lead', count: open.length, list: 'Queued' } : incident ? { title: incidentNames[incident.kind], at: incidentItem?.stageEnteredAt ?? (incident.kind === 'machine-away' ? incidentHost?.since ?? incidentHost?.at : null), owner: incidentItem?.lease && Date.parse(incidentItem.lease.expiresAt) > now ? friendlyName(incidentItem.lease.owner) ?? incidentItem.lease.owner : ['accounts', 'login'].includes(incident.kind) ? 'Caretaker' : 'Lead', count: open.length, list: 'Work' } : null;

  useEffect(() => {
    if (detail !== 'Awaiting release' && !detail?.startsWith('goal:')) return;
    let active = true;
    setLoading(true); setFailed(false);
    void api('work-snapshot?view=closed').then(result => { if (active) setClosed(result.work); }, () => { if (active) setFailed(true); }).finally(() => { if (active) setLoading(false); });
    return () => { active = false; };
  }, [detail, api, dashboard.counts?.delivered]);
  useEffect(() => {
    if (detail !== 'Diagnostics') return;
    let active = true;
    void api('flow').then(value => { if (active) setFlow(value); }, () => {});
    return () => { active = false; };
  }, [detail, api]);
  const needsClosed = detail === 'Awaiting release' || !!detail?.startsWith('goal:');
  const rows = detail?.startsWith('goal:') ? all.filter(item => item.goal && goalName(item.goal) === detail.slice(5) && !isClosed(item)) : lists[detail as State];
  const itemRows = (items: Work[]) => <OverviewItems key={detail} items={items} renderItem={item => <li key={item.id}><button type="button" className="overview-row" onClick={() => setSelected(item.id)}><span>{item.title}</span><span>{label(item).label} · {age(item.stageEnteredAt)} ›</span></button></li>}/>;
  return <div className="overview-console">
    <PageHeader title="Overview" fact=""/>
    {bottleneck && <div role="alert"><button type="button" className="overview-alert overview-row" data-overview-alert onClick={() => setDetail('Recovery')}><span>{bottleneck.title} · {bottleneck.at ? age(bottleneck.at) : 'Age unknown'}</span><span>{bottleneck.owner} · {bottleneck.count} affected ›</span></button></div>}
    <section className="overview-stations" aria-label="Changes by state">{states.map(state => <button type="button" key={state} aria-pressed={detail === state} onClick={() => setDetail(state)}><strong>{state === 'Awaiting release' ? waitingCount : lists[state].length}</strong> {state}</button>)}</section>
    <section aria-label="Human decisions" className="overview-decisions">
      {requests.length ? <>{requests.slice(0, 3).map(row => <button key={row.request.id} type="button" className="overview-row" onClick={() => setSelected(row.id)}><span>{humanAsk(row.request)}</span><span>Decision · {formatDuration(row.waitedMs / 60000)} ›</span></button>)}<button type="button" className="text-button" onClick={() => setView('needs-you')}>Open all requests ({requests.length})</button></> : <button type="button" className="overview-row" onClick={() => setView('needs-you')}><span>Human decisions</span><span>0 open ›</span></button>}
    </section>
    <section aria-label="Active goals" className="overview-goals"><h2>Active goals</h2>{goals.length ? goals.slice(0, 3).map(({ goal, shipped, total, verifiedLive }) => <button type="button" className="overview-row" key={goal} data-goal={goal} onClick={() => setDetail(`goal:${goal}`)}><span>{goal}<span className="track" aria-hidden="true"><b style={{ width: `${total ? shipped / total * 100 : 0}%` }}/></span></span><span>{shipped} of {total} merged · {verifiedLive} live-verified ›</span></button>) : <p className="muted">No active goals; delegate a goal to start.</p>}{goals.length > 3 && <button type="button" className="text-button" onClick={() => setView('goals')}>Open all goals ({goals.length})</button>}</section>
    {/* One disclosure: its summary opens the links and the chosen detail beneath them, and closing it closes both. */}
    <details className="panel overview-more" open={moreOpen || Boolean(detail)} onToggle={event => { const open = event.currentTarget.open; setMoreOpen(open); if (!open) setDetail(null); }}><summary>Details</summary><div className="overview-detail-links">
      {['Diagnostics', 'Activity', 'Work'].map(name => <button type="button" key={name} aria-pressed={detail === name} onClick={() => setDetail(name)}>{name === 'Diagnostics' ? 'Incidents and health' : name === 'Activity' ? 'Activity since last visit' : 'Work lists'}</button>)}
      {unfinished && <button type="button" aria-pressed={detail === 'Onboarding'} onClick={() => setDetail('Onboarding')}>Onboarding</button>}
      <button type="button" aria-pressed={detail === 'Guide'} onClick={() => setDetail('Guide')}>Manager guide</button>
      {(outdated.length > 0 || ownerAdds.length > 0) && <button type="button" aria-pressed={detail === 'Machines'} onClick={() => setDetail('Machines')}>Machine setup</button>}
    </div>
    <section className="overview-details" aria-label="Details" hidden={!detail}>{detail && <h2>{detail.startsWith('goal:') ? detail.slice(5) : detail}</h2>}
      {detail === 'Recovery' && bottleneck && <><dl className="facts"><dt>Recovery owner</dt><dd>{bottleneck.owner}</dd><dt>Affected work</dt><dd>{bottleneck.count}</dd></dl>{status?.setup?.stallAlarm && <p>{status.setup.stallAlarm}</p>}<div className="overview-actions"><button type="button" onClick={() => setView('lead')}>Open Lead</button><button type="button" onClick={() => setDetail(bottleneck.list)}>Open affected work</button></div></>}
      {rows && <>{needsClosed && loading ? <p role="status">Loading work…</p> : needsClosed && failed ? <p role="status">Could not load work. Close Details and reopen to retry.</p> : rows.length ? itemRows(rows) : <p className="muted">No changes.</p>}</>}
      {detail === 'Diagnostics' && <HomeStatus counts={dashboard.counts} work={work} status={status} now={now} flow={flow} setView={setView} setSelected={setSelected}/>}
      {detail === 'Work' && <><div className="overview-actions"><button type="button" onClick={() => { setFilter('in-flight'); setView('work'); }}>View active work</button><button type="button" onClick={() => { setFilter('blocked'); setView('work'); }}>Open blocked work</button></div>{itemRows(open)}</>}
      {detail === 'Onboarding' && unfinished && <FirstRunPage {...dashboard}/>}
      {detail === 'Guide' && <FirstTimeChecklist force/>}
      <div hidden={detail !== 'Machines'}>{outdated.map(host => <p key={host} data-host-action={host}>{machineName(host)} · Takes no test work until a one-time update; updating it moves test work off {coordinator}. Run <code>{hostUpdateCommand(host)}</code> in a terminal.</p>)}{ownerAdds.map(row => <p key={row.work} data-host-owner-add={row.work}>{row.work} · <code>{row.request.needed}</code></p>)}</div>
      {/* Keep the visit recorder mounted on Overview entry, including while Details is closed. */}
      <div hidden={detail !== 'Activity'}><HomeBrief counts={dashboard.counts} work={work} status={status} now={now} api={api}/></div>
    </section></details>
  </div>;
}
