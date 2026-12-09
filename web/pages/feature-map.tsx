import './feature-map.css';
import { useEffect, useMemo, useState } from 'react';
import type { Feature, FeatureMapDocument, FeatureStatus } from '../../src/model/feature-map';
import { age } from '../../src/model/format';
import type { Dashboard } from './dashboard';
import { EmptyState, PageHeader } from '../components/page-layout';

const statusLabel: Record<FeatureStatus, string> = { live: 'Live', building: 'Building', planned: 'Planned' };
type Filter = 'all' | FeatureStatus;
/** A Story Map column or Directory list shows its first five cards; the rest are one click away. */
const listRows = 5;
const toggle = (set: Set<string>, name: string) => { const next = new Set(set); if (!next.delete(name)) next.add(name); return next; };

/**
 * GY-5393: the Feature Map at #features — what the product does, read from GET /api/feature-map. The
 * Story Map lays each pillar out as a column of one-line feature cards, five until asked for more; the
 * Directory lists every feature as a row, likewise five until asked for more. Status chips and search narrow both, and a card opens the inspector on the right.
 */
export default function FeatureMapPage({ api, work, status, setSelected, setCreating }: Dashboard) {
  const [map, setMap] = useState<FeatureMapDocument | null>(null);
  const [error, setError] = useState('');
  const [attempt, setAttempt] = useState(0);
  const [view, setView] = useState<'story' | 'directory'>('story');
  const [filter, setFilter] = useState<Filter>('all');
  const [query, setQuery] = useState('');
  const [open, setOpen] = useState<Set<string>>(new Set());
  const [picked, setPicked] = useState<string | null>(null);
  const [long, setLong] = useState<Set<string>>(new Set());
  const [directoryAll, setDirectoryAll] = useState(false);
  // Read again when the work changes, so a live update lands while the page is open; the last map stays meanwhile.
  const changes = useMemo(() => work.map(item => `${item.key}:${item.stage}:${item.updatedAt}`).join(), [work]);
  useEffect(() => {
    let active = true;
    void api('feature-map').then((body: FeatureMapDocument) => { if (active) { setMap(body); setError(''); } },
      (failure: Error) => { if (active) setError(failure.message); });
    return () => { active = false; };
  }, [api, changes, attempt]);

  const features = useMemo(() => (map?.pillars ?? []).flatMap(pillar => pillar.features.map(feature => ({ pillar: pillar.name, feature }))), [map]);
  const words = query.trim().toLowerCase();
  const shows = (feature: Feature) => (filter === 'all' || feature.status === filter)
    && (!words || `${feature.name} ${feature.summary} ${feature.capabilities.map(capability => capability.label).join(' ')}`.toLowerCase().includes(words));
  const selected = features.find(entry => entry.feature.name === picked) ?? null;
  const count = (value: Filter) => value === 'all' ? features.length : features.filter(entry => entry.feature.status === value).length;
  const now = Date.now();

  const fact = !map && !error ? 'Reading features…'
    : !map ? 'Feature map unavailable'
    : `${features.length} features${map.omittedFeatures ? ` · ${map.omittedFeatures} more not shown` : ''}`;
  const card = (pillar: string, feature: Feature) => {
    const expanded = open.has(feature.name);
    return <li key={feature.name}>
      <div className={`fm-card${picked === feature.name ? ' picked' : ''}`} data-feature-card={feature.name}>
        <button type="button" className="fm-card-open" onClick={() => setPicked(feature.name)} aria-label={`${feature.name}, ${statusLabel[feature.status]}`}>
          <span className={`fm-dot ${feature.status}`} aria-hidden="true"/>
          <span className="fm-card-name">{feature.name}</span>
          {view === 'directory' && <span className="fm-card-pillar">{pillar}</span>}
          {view === 'directory' && <span className="fm-card-status">{statusLabel[feature.status]}</span>}
        </button>
        {view === 'story' && feature.capabilities.length > 0 && <button type="button" className="fm-card-more" aria-expanded={expanded} aria-label={`${expanded ? 'Hide' : 'Show'} capabilities of ${feature.name}`}
          onClick={() => setOpen(toggle(open, feature.name))}>{expanded ? '▾' : '▸'} {feature.capabilities.length}</button>}
      </div>
      {view === 'story' && expanded && <ul className="fm-capabilities" data-capabilities={feature.name}>
        {feature.capabilities.map(capability => <li key={capability.key ?? capability.label}>{capability.label}</li>)}
      </ul>}
    </li>;
  };

  let body;
  if (!map && error) body = <EmptyState title={`Could not read the feature map: ${error}`} action={<button type="button" onClick={() => setAttempt(n => n + 1)}>Try again</button>}/>;
  else if (!map) body = null;
  else if (!features.length) body = <EmptyState title="No features yet">A goal becomes a feature once its first work item is filed.</EmptyState>;
  else if (!features.some(entry => shows(entry.feature))) body = <EmptyState title="No features match" action={<button type="button" onClick={() => { setFilter('all'); setQuery(''); }}>Clear filters</button>}/>;
  else if (view === 'story') body = <div className="fm-board">
    {map.pillars.map(pillar => {
      const shown = pillar.features.filter(shows), whole = long.has(pillar.name);
      return shown.length > 0 && <section key={pillar.name} className="fm-pillar" aria-label={pillar.name}>
        <h2>{pillar.name} <span className="count">{shown.length}</span></h2>
        <ul className="fm-list">{(whole ? shown : shown.slice(0, listRows)).map(feature => card(pillar.name, feature))}</ul>
        {shown.length > listRows && <button type="button" className="text-button fm-more" onClick={() => setLong(toggle(long, pillar.name))}>
          {whole ? 'Show fewer' : `Show ${shown.length - listRows} more`}</button>}
      </section>;
    })}
  </div>;
  else {
    const shown = features.filter(entry => shows(entry.feature));
    body = <section className="fm-directory" aria-label="Feature directory">
      <ul className="fm-list">{(directoryAll ? shown : shown.slice(0, listRows)).map(entry => card(entry.pillar, entry.feature))}</ul>
      {shown.length > listRows && <button type="button" className="text-button fm-more" onClick={() => setDirectoryAll(all => !all)}>
        {directoryAll ? 'Show fewer' : `Show ${shown.length - listRows} more`}</button>}
    </section>;
  }

  return <div className="feature-map">
    <PageHeader title="Features" fact={fact}/>
    {map && features.length > 0 && <div className="fm-toolbar">
      <div className="fm-toggle" role="group" aria-label="View">
        <button type="button" className="chip" aria-pressed={view === 'story'} onClick={() => setView('story')}>Story Map</button>
        <button type="button" className="chip" aria-pressed={view === 'directory'} onClick={() => setView('directory')}>Directory</button>
      </div>
      <input type="search" aria-label="Search features" placeholder="Search features" value={query} onChange={event => setQuery(event.currentTarget.value)}/>
      <div className="fm-chips" role="group" aria-label="Status">
        {(['all', 'live', 'building', 'planned'] as const).filter(value => value === 'all' || count(value) > 0).map(value => <button key={value} type="button" className="chip" aria-pressed={filter === value} onClick={() => setFilter(value)}>
          {value === 'all' ? 'All' : statusLabel[value]} {count(value)}</button>)}
      </div>
    </div>}
    {map && error && <p className="notice">Showing the last map read; the latest read failed: {error}</p>}
    {body}
    {selected && <aside className="fm-inspector" aria-label="Feature details">
      <button type="button" className="close" aria-label="Close" onClick={() => setPicked(null)}>×</button>
      <h2>{selected.feature.name}</h2>
      <p className="fm-meta"><span className={`fm-dot ${selected.feature.status}`} aria-hidden="true"/>{statusLabel[selected.feature.status]} · {selected.pillar}{selected.feature.updatedAt && ` · updated ${age(selected.feature.updatedAt, now)} ago`}</p>
      {selected.feature.summary && <p>{selected.feature.summary}</p>}
      {status?.actor?.role === 'admin' && <button type="button" onClick={() => setCreating(true, selected.feature.goal)}>+ File work here</button>}
      {selected.feature.capabilities.length > 0 && <><h3>Capabilities</h3><ul className="fm-rows">
        {selected.feature.capabilities.map(capability => {
          const changed = selected.feature.recentChanges.find(change => change.key === capability.key);
          return <li key={capability.key ?? capability.label}>
            {capability.key ? <a href={`#${capability.key}`} onClick={event => { const id = work.find(item => item.key === capability.key)?.id; if (id) { event.preventDefault(); setSelected(id); } }}>{capability.label}</a> : <span>{capability.label}</span>}
            {(changed || capability.e2e) && <small>{[changed && `${age(changed.at, now)} ago`, capability.e2e && `proved by ${capability.e2e}`].filter(Boolean).join(' · ')}</small>}
          </li>;
        })}
      </ul></>}
    </aside>}
  </div>;
}
