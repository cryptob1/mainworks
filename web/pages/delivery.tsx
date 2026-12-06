import './delivery.css';
import type { Dashboard } from './dashboard';
import { PageHeader } from '../components/page-layout';
import ReleasesView from '../releases';
import TestsPage from './tests';
import ScenarioLibrary from '../scenarios';
import { formatAge } from '../../src/model/duration';

/** The same three facts for every installation; a deploy record never stands in for a health observation. */
export default function DeliveryPage(dashboard: Dashboard) {
  const { status, view, api, work, observedAt, setView, setSelected, token } = dashboard;
  const facts = status?.deliveryStatus;
  const now = Number.isNaN(observedAt) ? Date.now() : observedAt;
  const age = (at?: string | null) => at ? `${formatAge(at, now)} ago` : '—';
  const short = (sha?: string | null) => sha ? sha.slice(0, 8) : 'Unknown';
  const results = Object.entries(facts?.check?.cases ?? {});
  const admin = status?.actor?.role === 'admin';
  const tests = <TestsPage compact api={api} token={token} canEdit={admin} setView={setView} openItem={setSelected}/>;
  return <section className="delivery-page" aria-label="Delivery">
    <PageHeader title="Delivery" fact={null}/>
    {view === 'releases' && <>
      <dl className="delivery-facts">
        <div aria-label="Merged on main"><dt>Merged on main</dt><dd>{short(facts?.main)} <small>{facts?.pending == null ? 'Awaiting observation' : `${facts.pending} awaiting release`}</small></dd></div>
        <div aria-label="Observed serving"><dt>Observed serving</dt><dd>{short(facts?.observed?.commit)} <small>{facts?.observed?.stale ? 'Stale · ' : ''}{age(facts?.observed?.at)}</small></dd></div>
        <div aria-label="Verified live"><dt>Verified live</dt><dd>{facts?.verified ? short(facts.verified.commit) : 'Not verified'} <small>{age(facts?.verified?.at)}</small></dd></div>
      </dl>
      <details className="delivery-row"><summary><strong>Release check</strong><span>{facts?.check?.state ?? 'Unknown'} · {age(facts?.check?.at)}</span></summary>
        <p>{facts?.check?.reason ?? 'The release check runs automatically.'}</p>
        {admin && <button type="button" onClick={() => setView('release')}>Release settings</button>}
      </details>
      <details className="delivery-row"><summary><strong>Candidate evidence</strong><span>{results.length} {results.length === 1 ? 'result' : 'results'} · {age(facts?.check?.at)}</span></summary>
        {facts?.check?.commit && <p>Candidate <code>{facts.check.commit}</code></p>}
        {results.length > 0 && <ul>{results.map(([id, result]) => <li key={id}>{id} · {String(result)}</li>)}</ul>}
        <button type="button" onClick={() => setView('tests')}>Open test evidence</button>
      </details>
      <ReleasesView api={api} work={work} reverts={status?.thisWeek?.reverts ?? 0} revertedItems={status?.thisWeek?.revertedItems ?? []}/>
    </>}
    {view === 'tests' && tests}
    {view === 'scenarios' && <ScenarioLibrary api={api} canEdit={admin}/>}
  </section>;
}
