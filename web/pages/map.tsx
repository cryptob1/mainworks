import './map.css';
import { useEffect, useMemo, useState, type ReactNode } from 'react';
import type { Knowledge, KnowledgeComponent, RuledEdge } from '../../src/architecture/knowledge';
import type { AskView } from '../../src/architecture/rulings';
import { layoutArchitecture, SIZE_CLASS_THRESHOLDS, SLOT_SPACING, type ArchitectureLayout, type ComponentPlacement, type SizeClass } from '../../src/architecture/layout';
import type { Work } from '../../src/model';
import type { Figure, Overlays } from '../../src/architecture/overlays';
import { shippedCounts } from '../../src/model/board';
import type { Dashboard } from './dashboard';
import { EmptyState, MoreDetails, PageHeader } from '../components/page-layout';

/** Pipeline stations the factory building shows, from the same work snapshot Work reads. */
export const lineStations = ['Ready', 'Build', 'Review', 'Merge', 'Gate', 'Live'] as const;
export type LineStation = typeof lineStations[number];

const FACTORY_ID = 'mainworks-line';

/** Build progress while the loop is reading a repository's blobs across passes. */
export type ArchitectureProgress = {
  revision: string | null;
  blobs: number;
  read: number;
  remaining: number;
  at?: string | null;
};

/** What GET /api/architecture answers: what serves, and the knowledge base at the shown revision. */
export type ArchitectureReply = {
  repository: string;
  served: string | null;
  shown: string | null;
  pending: string | null;
  rolledBackFrom: string | null;
  main: string | null;
  knowledge: Knowledge | null;
  progress?: ArchitectureProgress | null;
  readError?: string | null;
  nextRetryAt?: string | null;
  emptyReason?: string | null;
};

type Zoom = { kind: 'campus' } | { kind: 'district'; id: string };

type Selection =
  | { kind: 'building'; id: string }
  | { kind: 'factory' }
  | null;

/** Map destination hash: `#map`, `#map/lobby`, `#map/building/<id>`, `#map/district/<id>`. */
export function mapFocus(hash = typeof location !== 'undefined' ? location.hash : '#map'): { zoom: Zoom; selection: Selection } {
  const rest = hash.replace(/^#map\/?/, '');
  if (!rest) return { zoom: { kind: 'campus' }, selection: null };
  if (rest === 'lobby') return { zoom: { kind: 'campus' }, selection: { kind: 'factory' } };
  const cut = rest.indexOf('/');
  const kind = cut < 0 ? rest : rest.slice(0, cut);
  const id = cut < 0 ? '' : decodeURIComponent(rest.slice(cut + 1));
  if (kind === 'building' && id) return { zoom: { kind: 'campus' }, selection: { kind: 'building', id } };
  if (kind === 'district' && id) return { zoom: { kind: 'district', id }, selection: null };
  return { zoom: { kind: 'campus' }, selection: null };
}

export function mapHash(zoom: Zoom, selection: Selection): string {
  if (selection?.kind === 'factory') return '#map/lobby';
  if (selection?.kind === 'building') return `#map/building/${encodeURIComponent(selection.id)}`;
  if (zoom.kind === 'district') return `#map/district/${encodeURIComponent(zoom.id)}`;
  return '#map';
}

/** Which knowledge base building a work item lands on, else the lobby (factory). */
export function buildingForItem(item: Work, knowledge: Knowledge | null): string | null {
  if (!knowledge) return null;
  const paths = [...(item.observation?.files ?? []), ...(item.plannedFiles ?? [])];
  if (!paths.length) return null;
  const internals = knowledge.components.filter(component => component.kind !== 'external');
  let best: { id: string; score: number } | null = null;
  for (const component of internals) {
    const score = paths.filter(path => component.modules.includes(path) || (component.rule !== 'root-modules' && component.paths.some(root => path.startsWith(`${root}/`)))).length;
    if (score && (!best || score > best.score)) best = { id: component.id, score };
  }
  return best?.id ?? null;
}

/**
 * Items at each factory station, from the Work page's snapshot: open stages by stage; merged items
 * waiting to go live sit at Gate, and the week's merges the live commit carries are Live.
 */
export function lineCounts(work: Work[], live: { commit?: unknown; waiting?: unknown } | null | undefined, now: number): Record<LineStation, Work[]> {
  const { shipped, waiting } = shippedCounts(work, live, now);
  const at = (...stages: Work['stage'][]) => work.filter(item => stages.includes(item.stage));
  return { Ready: at('ready'), Build: at('build'), Review: at('review'), Merge: at('test', 'acceptance', 'merge'), Gate: waiting, Live: shipped };
}

function shortRev(sha: string) {
  return sha.slice(0, 12);
}

/** Plain-word header line for what the map shows and whether an update is pending; revision ids live under Details. */
export function mapHeaderLabel(reply: Pick<ArchitectureReply, 'shown' | 'pending' | 'rolledBackFrom'> & { served?: string | null; knowledge?: Knowledge | null; progress?: ArchitectureProgress | null }): string {
  if (!reply.shown) return reply.progress ? mapProgressLabel(reply.progress) : '';
  const state = reply.progress
    ? mapProgressLabel(reply.progress)
    : reply.pending
      ? 'Update pending · showing previous revision'
      : reply.rolledBackFrom
        ? 'Rolled back · showing earlier revision'
        : reply.served
          ? 'Live revision'
          : 'Main branch';
  if (!reply.knowledge) return state;
  const internals = reply.knowledge.components.filter(component => component.kind !== 'external');
  const districts = new Set(internals.map(component => component.district)).size;
  return `${state} · ${districts} district${districts === 1 ? '' : 's'} · ${internals.length} building${internals.length === 1 ? '' : 's'}`;
}

const MAX_READ_ERROR_DETAIL = 240;

/** Plain build-progress line while the loop is reading the repository across passes. */
export function mapProgressLabel(progress: ArchitectureProgress): string {
  if (progress.blobs <= 0) return 'Building map…';
  const pct = Math.min(100, Math.round((progress.read / progress.blobs) * 100));
  return `Building map · ${progress.read} of ${progress.blobs} files (${pct}%)`;
}

/** Plain next-retry line for a failed knowledge build. */
export function mapRetryLabel(nextRetryAt: string | null | undefined, now = Date.now()): string {
  if (!nextRetryAt) return 'Retries on the next loop pass.';
  const target = Date.parse(nextRetryAt);
  if (!Number.isFinite(target)) return 'Retries on the next loop pass.';
  const utc = new Date(target).toISOString().slice(11, 19);
  const seconds = Math.max(0, Math.round((target - now) / 1000));
  if (seconds > 0 && seconds < 3600) return `Next retry in ${seconds}s (${utc} UTC).`;
  return `Next retry at ${utc} UTC.`;
}

/** Plain empty-state explanation when no knowledge base exists for the repository yet. */
export function mapEmptyMessage(reply: Pick<ArchitectureReply, 'emptyReason' | 'readError'>): string {
  if (reply.readError) return 'Could not read the main branch — check that main exists and the loop can fetch it.';
  if (reply.emptyReason) return reply.emptyReason;
  return 'The map appears here once the main branch has been read.';
}

/** Shortened raw read error for the collapsed Details disclosure, or null when none. */
export function mapReadErrorDetail(reply: Pick<ArchitectureReply, 'readError'>): string | null {
  const raw = reply.readError?.trim();
  if (!raw) return null;
  return raw.length > MAX_READ_ERROR_DETAIL ? `${raw.slice(0, MAX_READ_ERROR_DETAIL - 1)}…` : raw;
}

/** A list over five rows shows five and a count that expands. */
function FirstFive<T>({ items, className, data, children }: { items: T[]; className?: string; data?: string; children(item: T): ReactNode }) {
  const [expanded, setExpanded] = useState(false);
  return <>
    <ul className={className} {...(data ? { [data]: true } : {})}>{items.slice(0, expanded ? items.length : 5).map(children)}</ul>
    {items.length > 5 && <button type="button" className="text-button" aria-expanded={expanded} onClick={() => setExpanded(!expanded)}>{expanded ? 'Show fewer' : `Show ${items.length - 5} more`}</button>}
  </>;
}

const footprint = (size: SizeClass) => SIZE_CLASS_THRESHOLDS.find(entry => entry.size_class === size)!.footprint;

function componentOf(knowledge: Knowledge, id: string): KnowledgeComponent | undefined {
  return knowledge.components.find(entry => entry.id === id);
}

function edgesOf(knowledge: Knowledge, id: string): RuledEdge[] {
  return knowledge.edges.filter(edge => edge.from === id || edge.to === id);
}

const edgeId = (edge: { from: string; to: string; kind: string; table?: string }) => `${edge.from}:${edge.to}:${edge.kind}:${edge.table ?? ''}`;

export interface MapViewProps {
  /** What GET /api/architecture last answered, with the knowledge base at the shown revision. */
  reply: ArchitectureReply | null;
  /** Why that read failed, when it did; it retries every 5 seconds. */
  error: string;
  /** Who is changing which building, read live; null until it answers. */
  overlays: Overlays | null;
  zoom: Zoom;
  selection: Selection;
  /** The Work snapshot and what is live, for the factory's stations. */
  work: Work[];
  live: { commit?: unknown; waiting?: unknown } | null | undefined;
  observedAt: number;
  /** Whether this actor may file an investigation; a viewer reads rulings. */
  canInvestigate: boolean;
  /** The open panel's state: a source file shown, an investigation starting and its error, and the ask whose detail is open. */
  source: { path: string; text: string } | null;
  openAsk: AskView | null;
  investigating: string | null;
  investigateError: string;
  onNavigate(zoom: Zoom, selection: Selection): void;
  onSource(path: string): void;
  onInvestigate(edge: RuledEdge): void;
  onAsk(ask: AskView): void;
}

/**
 * GY-4978: Map — seventh shell destination. Top-down campus: district zones, buildings by size class,
 * links as roads, one factory for the Mainworks line.
 * GY-5109: everything it draws comes from the knowledge base at the shown revision (`reply.knowledge`):
 * every district, building, name, text and link. Who is working where is the overlays', read live.
 */
export function MapView({ reply, error, overlays, zoom, selection, work, live, observedAt, canInvestigate, source, openAsk, investigating, investigateError, onNavigate, onSource, onInvestigate, onAsk }: MapViewProps) {
  const knowledge = reply?.knowledge ?? null;
  const layout: ArchitectureLayout | null = useMemo(() => knowledge ? layoutArchitecture(knowledge, null, { seed: reply!.repository || 'map' }) : null, [knowledge, reply?.repository]);

  // A building opened from a link (Work's Map row) zooms to its district once the layout is known.
  const linkedDistrict = selection?.kind === 'building' && zoom.kind === 'campus' ? layout?.placements.find(entry => entry.id === selection.id)?.district : undefined;
  useEffect(() => { if (linkedDistrict) onNavigate({ kind: 'district', id: linkedDistrict }, selection); }, [linkedDistrict]);

  const now = Number.isNaN(observedAt) ? Date.now() : observedAt;
  const line = useMemo(() => lineCounts(work, live, now), [work, live, now]);
  const lineTotal = lineStations.reduce((sum, station) => sum + line[station].length, 0);

  const panel: ReactNode = (() => {
    if (!knowledge || !reply || !layout) return null;
    if (selection?.kind === 'factory') {
      return <aside className="panel map-panel" data-map-panel="factory" aria-label="Mainworks line">
        <h2>Mainworks line</h2>
        <p className="page-fact">{lineTotal} item{lineTotal === 1 ? '' : 's'} on the line</p>
        <ul className="map-line-stations" data-line-stations>
          {lineStations.map(station => <li key={station} data-station={station}><strong>{station}</strong> · <span data-count>{line[station].length}</span>
            {line[station].length > 0 && <FirstFive items={line[station]}>{item => <li key={item.id}>
              <button type="button" className="text-button" onClick={() => { location.hash = `#${item.key}`; }}>{item.key} · {item.title}</button>
            </li>}</FirstFive>}
          </li>)}
        </ul>
      </aside>;
    }
    if (selection?.kind !== 'building') return null;
    const placement = layout.placements.find(entry => entry.id === selection.id);
    const panelData = layout.panels.find(entry => entry.id === selection.id);
    const component = componentOf(knowledge, selection.id);
    if (!placement || !panelData || !component) return <aside className="panel map-panel" data-map-panel="missing"><p className="muted">That building is not on this revision's map.</p></aside>;
    const edges = edgesOf(knowledge, selection.id);
    const ruledOut = knowledge.ruled_out.filter(edge => edge.from === selection.id || edge.to === selection.id);
    const rev = reply.shown!;
    const names = new Map((overlays?.buildings ?? []).map(entry => [entry.id, entry.name]));
    const working = overlays?.figures.filter(figure => figure.counts.some(entry => entry.building === selection.id)) ?? [];
    const changed = overlays?.changed.filter(entry => entry.buildings.includes(selection.id)) ?? [];
    return <aside className="panel map-panel" data-map-panel="building" data-building={selection.id} aria-label={component.name}>
      <h2 data-building-name>{component.name}</h2>
      <p className="page-fact" data-size-class={placement.size_class}>{panelData.size_summary}</p>
      <p data-responsibility>{component.purpose}</p>
      <section aria-label="Working here"><h3>Working here</h3>
        {working.length ? <FirstFive items={working} className="map-working">{figure => <li key={`${figure.key}-${figure.role}`} data-working={figure.key}>
          <strong>{figure.role} {figure.name}</strong>{figure.previous && <> · previously {figure.previous}</>} · {figure.key} {figure.title}
          <br/><small>{figure.counts.map(entry => `${names.get(entry.building) ?? entry.building} ${entry.files}`).join(' · ')}{figure.source === 'planned' ? ' (planned)' : ''}</small>
          {figure.contested.length > 0 && <><br/><small className="contested">Shared file: {figure.contested.join(', ')}</small></>}
        </li>}</FirstFive> : <p className="muted">Nobody is changing it now.</p>}
      </section>
      {changed.length > 0 && <section aria-label="Changed since served"><h3>Changed since served</h3>
        <FirstFive items={changed} className="map-working">{entry => <li key={entry.key} data-changed={entry.key}>{entry.key} {entry.title}</li>}</FirstFive>
      </section>}
      <section aria-label="Source paths"><h3>Source</h3>
        <FirstFive items={component.modules.length ? component.modules : component.paths} className="map-sources" data="data-sources">{path => (
          <li key={path}><button type="button" className="text-button mono" data-source-path={path} onClick={() => onSource(path)}>{path}</button></li>
        )}</FirstFive>
        {source && <pre className="map-source" data-source-text={source.path}><strong>{source.path} at {shortRev(rev)}</strong>{'\n'}{source.text}</pre>}
      </section>
      <section aria-label="Links"><h3>Links</h3>
        {investigateError && <p className="error" role="alert">{investigateError}</p>}
        {!edges.length && <p className="muted">No edges.</p>}
        <FirstFive items={edges} className="map-edges" data="data-edges">{edge => {
          const otherId = edge.from === selection.id ? edge.to : edge.from;
          const other = componentOf(knowledge, otherId);
          const evidence = edge.evidence[0];
          const key = edgeId(edge);
          return <li key={key} data-edge={`${edge.from}->${edge.to}`} data-confidence={edge.confidence}>
            <div className="map-edge-row">
              <button type="button" className="text-button" data-trace-edge onClick={() => onNavigate({ kind: 'district', id: layout.placements.find(entry => entry.id === otherId)?.district ?? placement.district }, { kind: 'building', id: otherId })}>
                {edge.from === selection.id ? '→' : '←'} {other?.name ?? otherId} · {edge.kind}{edge.table ? ` (${edge.table})` : ''}
              </button>
              {edge.confidence === 'inferred' && (edge.ask
                ? <span className="muted" data-ask-state={edge.ask.state}>Investigating…</span>
                : canInvestigate && <button type="button" className="text-button" data-investigate disabled={investigating === key} onClick={() => onInvestigate(edge)}>{investigating === key ? 'Starting…' : 'Investigate'}</button>)}
              {edge.confidence === 'confirmed' && edge.ruling?.ask && <button type="button" className="text-button" data-ask-link={edge.ruling.ask.id} onClick={() => onAsk(edge.ruling!.ask)}>Ask</button>}
            </div>
            {evidence && <small className="mono" data-evidence>{evidence.path}:{evidence.line}</small>}
          </li>;
        }}</FirstFive>
      </section>
      {ruledOut.length > 0 && <section aria-label="Ruled out" data-ruled-out><h3>Ruled out ({ruledOut.length})</h3>
        <FirstFive items={ruledOut} className="map-edges" data="data-ruled-out-edges">{edge => {
          const otherId = edge.from === selection.id ? edge.to : edge.from;
          const other = componentOf(knowledge, otherId);
          return <li key={edgeId(edge)} data-ruled-out-edge={`${edge.from}->${edge.to}`}>
            <div className="map-edge-row">
              <span>{edge.from === selection.id ? '→' : '←'} {other?.name ?? otherId} · {edge.kind}{edge.table ? ` (${edge.table})` : ''}</span>
            </div>
            <small className="muted" data-ruled-out-reason>{edge.ruling.reason}</small>
          </li>;
        }}</FirstFive>
      </section>}
      {openAsk && <div className="map-source" data-ask-detail={openAsk.id}>
        <strong>{openAsk.from_name} → {openAsk.to_name}</strong>
        <p data-ask-reason>{openAsk.note && 'summary' in openAsk.note ? openAsk.note.summary : openAsk.question}</p>
      </div>}
    </aside>;
  })();

  return <div className="map-page" data-map-page>
    <PageHeader title="Map" fact={<span data-map-header>{error || (reply ? mapHeaderLabel(reply) : 'Reading the map…')}</span>}
      actions={zoom.kind === 'district' && <button type="button" onClick={() => onNavigate({ kind: 'campus' }, null)}>Campus</button>}/>
    <div className={panel ? 'map-stage has-panel' : 'map-stage'} data-map-stage>
      {reply && !knowledge && reply.progress && <EmptyState title="Reading repository">
        <p data-map-progress-text>The map appears here automatically once all files are read.</p>
        <progress className="map-progress" data-map-progress value={reply.progress.read} max={Math.max(1, reply.progress.blobs)}/>
      </EmptyState>}
      {reply && !knowledge && !reply.progress && <EmptyState title={reply.readError ? 'Map build failed' : 'No map yet'} action={(() => {
        const detail = mapReadErrorDetail(reply);
        return detail ? <MoreDetails summary="Details"><pre className="map-source" data-map-read-error>{detail}</pre></MoreDetails> : undefined;
      })()}>
        <p data-map-error-reason>{mapEmptyMessage(reply)}</p>
        {reply.readError && <p className="muted" data-map-next-retry>{mapRetryLabel(reply.nextRetryAt, now)}</p>}
      </EmptyState>}
      {reply && knowledge && reply.readError && <div className="panel map-error-banner" role="alert" data-map-refresh-error>
        <p data-map-error-reason>{mapEmptyMessage(reply)}</p>
        <p className="muted" data-map-next-retry>{mapRetryLabel(reply.nextRetryAt, now)}</p>
        {(() => {
          const detail = mapReadErrorDetail(reply);
          return detail ? <MoreDetails summary="Details"><pre className="map-source" data-map-read-error>{detail}</pre></MoreDetails> : null;
        })()}
      </div>}
      {layout && knowledge && <CampusCanvas
        layout={layout}
        knowledge={knowledge}
        zoom={zoom}
        selection={selection}
        lineTotal={lineTotal}
        line={line}
        figures={overlays?.figures ?? []}
        onDistrict={id => onNavigate({ kind: 'district', id }, null)}
        onBuilding={(id, district) => onNavigate(zoom.kind === 'campus' ? { kind: 'district', id: district } : zoom, { kind: 'building', id })}
        onFactory={() => onNavigate({ kind: 'campus' }, { kind: 'factory' })}
      />}
      {panel}
    </div>
    {knowledge && overlays && overlays.lobby.length > 0 && <section className="panel map-lobby" aria-label="Lobby"><h2>Lobby · {overlays.lobby.length}</h2>
      <FirstFive items={overlays.lobby} className="map-working">{entry => <li key={`${entry.key}-${entry.role}`} data-lobby={entry.key}><strong>{entry.key}</strong> {entry.role} {entry.name}: {entry.reason}</li>}</FirstFive>
    </section>}
    {reply?.shown && knowledge && <MoreDetails summary="Details" className="map-details">
      <dl className="facts" data-map-revision-details>
        <div><dt>Shown</dt><dd><code className="mono" data-map-rev-shown>{shortRev(reply.shown)}</code></dd></div>
        {reply.pending && <div><dt>Update pending</dt><dd><code className="mono" data-map-rev-pending>{shortRev(reply.pending)}</code></dd></div>}
        {reply.rolledBackFrom && <div><dt>Rolled back from</dt><dd><code className="mono" data-map-rev-rolled-back>{shortRev(reply.rolledBackFrom)}</code></dd></div>}
        {reply.served && reply.served !== reply.shown && <div><dt>Served</dt><dd><code className="mono" data-map-rev-served>{shortRev(reply.served)}</code></dd></div>}
      </dl>
    </MoreDetails>}
  </div>;
}

/** The Map page: it reads the knowledge base every 5 seconds and draws it through {@link MapView}; nothing else reaches the drawing. */
export default function MapPage(dashboard: Dashboard) {
  const { api, work, status, observedAt } = dashboard;
  const [reply, setReply] = useState<ArchitectureReply | null>(null);
  const [error, setError] = useState('');
  const initial = mapFocus();
  const [zoom, setZoom] = useState<Zoom>(initial.zoom);
  const [selection, setSelection] = useState<Selection>(initial.selection);
  const [source, setSource] = useState<{ path: string; text: string } | null>(null);
  // GY-4979: who is changing which building, read on the same poll; it never touches the layout, zoom or selection.
  const [overlays, setOverlays] = useState<Overlays | null>(null);
  const [openAsk, setOpenAsk] = useState<AskView | null>(null);
  const [investigating, setInvestigating] = useState<string | null>(null);
  const [investigateError, setInvestigateError] = useState('');

  useEffect(() => {
    let active = true;
    const load = () => {
      void api('architecture').then((body: ArchitectureReply) => {
        if (!active) return;
        setReply(body);
        setError('');
      }, (err: Error) => { if (active) setError(`The map could not be read (${err.message}); it retries every 5 seconds.`); });
      void api('architecture/overlays').then((body: Overlays) => { if (active) setOverlays(body); }, () => {});
    };
    load();
    const timer = setInterval(load, 5000);
    return () => { active = false; clearInterval(timer); };
  }, [api]);

  // Deep links from Work's Map row (and browser back) update zoom/selection without wiping state on poll.
  useEffect(() => {
    const follow = () => {
      const next = mapFocus(location.hash);
      setZoom(next.zoom);
      setSelection(next.selection);
    };
    addEventListener('hashchange', follow);
    return () => removeEventListener('hashchange', follow);
  }, []);

  const go = (nextZoom: Zoom, nextSelection: Selection) => {
    setZoom(nextZoom);
    setSelection(nextSelection);
    setSource(null);
    setOpenAsk(null);
    setInvestigateError('');
    if (typeof history !== 'undefined') history.replaceState(null, '', `${location.pathname}${location.search}${mapHash(nextZoom, nextSelection)}`);
  };

  const openSource = (path: string) => {
    setSource({ path, text: 'Reading…' });
    void api(`architecture/blob?revision=${reply?.shown}&path=${encodeURIComponent(path)}`).then(
      (body: { text: string }) => setSource({ path, text: body.text }),
      (err: Error) => setSource({ path, text: err.message }));
  };

  // An investigation is filed, and the knowledge base is read again: its link then carries the open ask.
  const investigate = (edge: RuledEdge) => {
    setInvestigating(edgeId(edge));
    setInvestigateError('');
    void api('architecture/investigate', {
      repository: reply!.repository, revision: reply!.shown,
      edge: { from: edge.from, to: edge.to, kind: edge.kind, table: edge.table ?? null },
    }).then(() => api('architecture')).then((body: ArchitectureReply) => {
      setReply(body);
      setError('');
    }, (err: Error) => setInvestigateError(err.message)).finally(() => setInvestigating(null));
  };

  return <MapView
    reply={reply}
    error={error}
    overlays={overlays}
    zoom={zoom}
    selection={selection}
    work={work}
    live={status?.live}
    observedAt={observedAt}
    canInvestigate={status?.actor?.role !== 'reader' && status?.actor?.role !== 'reporter'}
    source={source}
    openAsk={openAsk}
    investigating={investigating}
    investigateError={investigateError}
    onNavigate={go}
    onSource={openSource}
    onInvestigate={investigate}
    // Ask opens an investigation's summary on its link, and Ask again closes it.
    onAsk={ask => setOpenAsk(open => open?.id === ask.id ? null : ask)}
  />;
}

const ZONE_WIDTH = 240;
const ZONE_HEIGHT = 92;
const ZONE_GAP = 16;
const CAMPUS_PAD = 16;
const FACTORY_HEIGHT = 116;
/** Scales district slot coordinates so building labels sit in open space between footprints instead of under the next row. */
export const DISTRICT_SCALE = 1.45;

function campusGrid(count: number) {
  const cols = count <= 4 ? Math.max(2, count) : 3;
  const rows = Math.max(1, Math.ceil(count / cols));
  const contentWidth = cols * ZONE_WIDTH + (cols - 1) * ZONE_GAP;
  const width = contentWidth + CAMPUS_PAD * 2;
  const factoryY = CAMPUS_PAD + rows * ZONE_HEIGHT + rows * ZONE_GAP;
  const height = factoryY + FACTORY_HEIGHT + CAMPUS_PAD;
  return { cols, contentWidth, width, height, factoryY };
}

function CampusCanvas({ layout, knowledge, zoom, selection, lineTotal, line, figures, onDistrict, onBuilding, onFactory }: {
  layout: ArchitectureLayout;
  knowledge: Knowledge;
  zoom: Zoom;
  selection: Selection;
  lineTotal: number;
  line: Record<LineStation, Work[]>;
  figures: Figure[];
  onDistrict(id: string): void;
  onBuilding(id: string, district: string): void;
  onFactory(): void;
}) {
  const placements = zoom.kind === 'campus'
    ? []
    : layout.placements
      .filter(entry => entry.district === zoom.id && entry.kind !== 'external')
      .map(entry => ({ ...entry, x: Math.round(entry.x * DISTRICT_SCALE), y: Math.round(entry.y * DISTRICT_SCALE) }));
  const byId = new Map(placements.map(entry => [entry.id, entry]));
  const districts = layout.districts.filter(entry => entry.id !== 'external');
  const grid = campusGrid(districts.length);
  const districtBox = zoom.kind === 'district' ? districtBounds(placements, districts.find(entry => entry.id === zoom.id)) : null;
  const viewBox = zoom.kind === 'campus'
    ? `0 0 ${grid.width} ${grid.height}`
    : `${districtBox!.x} ${districtBox!.y} ${districtBox!.width} ${districtBox!.height}`;
  const minWidth = districtBox && districtBox.width > 560 ? `${Math.round(districtBox.width * (12 / 18))}px` : undefined;
  const roads = zoom.kind === 'district'
    ? knowledge.edges.filter(edge => byId.has(edge.from) && byId.has(edge.to))
    : [];

  return <div className="map-canvas-wrap">
    <svg className="map-canvas" data-map-canvas data-zoom={zoom.kind} viewBox={viewBox} style={minWidth ? { minWidth } : undefined} role="img" aria-label={zoom.kind === 'campus' ? 'Campus map' : `District ${zoom.id}`}>
      {roads.map(edge => {
        const from = byId.get(edge.from)!, to = byId.get(edge.to)!;
        return <line key={edgeId(edge)} className={edge.confidence === 'inferred' ? 'map-road map-road-inferred' : 'map-road'} data-road={`${edge.from}->${edge.to}`} data-confidence={edge.confidence} x1={from.x} y1={from.y} x2={to.x} y2={to.y}/>;
      })}
      {zoom.kind === 'campus' && districts.map((district, index) => {
        const x = CAMPUS_PAD + (index % grid.cols) * (ZONE_WIDTH + ZONE_GAP);
        const y = CAMPUS_PAD + Math.floor(index / grid.cols) * (ZONE_HEIGHT + ZONE_GAP);
        return <g key={district.id} data-district={district.id} className="map-district" transform={`translate(${x},${y})`} onClick={() => onDistrict(district.id)} style={{ cursor: 'pointer' }}>
          <rect width={ZONE_WIDTH} height={ZONE_HEIGHT} rx="12" className="map-zone"/>
          <text x="16" y="40" className="map-zone-label">{district.label}</text>
          <text x="16" y="74" className="map-zone-meta">{district.occupied_slots} building{district.occupied_slots === 1 ? '' : 's'}</text>
        </g>;
      })}
      {zoom.kind === 'district' && placements.map(building => <Building key={building.id} building={building} figures={figures} selected={selection?.kind === 'building' && selection.id === building.id} onSelect={() => onBuilding(building.id, building.district)}/>)}
      {zoom.kind === 'campus' && <Factory x={CAMPUS_PAD} y={grid.factoryY} width={grid.contentWidth} selected={selection?.kind === 'factory'} lineTotal={lineTotal} line={line} onSelect={onFactory}/>}
    </svg>
  </div>;
}

/** A building with the agents standing at it below its name, and a marker for each item that also touches it. */
function Building({ building, figures, selected, onSelect }: { building: ComponentPlacement; figures: Figure[]; selected: boolean; onSelect(): void }) {
  const size = footprint(building.size_class);
  const here = figures.filter(figure => figure.at === building.id);
  const markers = figures.filter(figure => figure.at !== building.id && figure.counts.some(entry => entry.building === building.id));
  // Keep canvas figure labels inside the building's scaled slot bounds so adjacent buildings never overlap.
  const labelWidth = Math.round(SLOT_SPACING * DISTRICT_SCALE) - 6;
  const lineCount = here.reduce((sum, figure) => sum + 1 + (figure.previous ? 1 : 0) + (figure.contested.length ? 1 : 0), 0) + markers.length;
  return <g data-building={building.id} data-name={building.name} data-size-class={building.size_class} className={selected ? 'map-building selected' : 'map-building'} transform={`translate(${building.x - size.width / 2},${building.y - size.height / 2})`} onClick={onSelect} style={{ cursor: 'pointer' }}>
    <rect width={size.width} height={size.height} rx="6" className={`map-footprint map-${building.size_class}`}/>
    <text x={size.width / 2} y={size.height + 19} textAnchor="middle" className="map-building-label">{building.name.split('/').pop()}</text>
    {lineCount > 0 && <foreignObject x={size.width / 2 - labelWidth / 2} y={size.height + 24} width={labelWidth} height={lineCount * 11 + 4} className="map-figure-box">
      <div className="map-figures">
        {here.map(figure => <div key={`${figure.key}-${figure.role}`} className="map-figure" data-figure={figure.key}>
          <div className="map-figure-line" title={`${figure.role} ${figure.name}`}>{figure.role} {figure.name}</div>
          {figure.previous && <div className="map-figure-line map-figure-note" title={`previously ${figure.previous}`}>previously {figure.previous}</div>}
          {figure.contested.length > 0 && <div className="map-figure-line map-figure-note contested" title={`Shared file: ${figure.contested.join(', ')}`}>Shared file: {figure.contested.join(', ')}</div>}
        </div>)}
        {markers.map(figure => <div key={`${figure.key}-${figure.role}`} className="map-figure-line map-marker" data-marker={figure.key} title={`${figure.key} ${figure.title}`}>◆ {figure.key}</div>)}
      </div>
    </foreignObject>}
  </g>;
}

/** The Mainworks line as one factory building: its stations in two rows of three, each with its count. */
function Factory({ x, y, width, selected, lineTotal, line, onSelect }: { x: number; y: number; width: number; selected: boolean; lineTotal: number; line: Record<LineStation, Work[]>; onSelect(): void }) {
  const colWidth = Math.floor((width - 32) / 3);
  return <g data-building={FACTORY_ID} data-factory="true" className={selected ? 'map-factory selected' : 'map-factory'} transform={`translate(${x},${y})`} onClick={onSelect} style={{ cursor: 'pointer' }}>
    <rect width={width} height={FACTORY_HEIGHT} rx="12" className="map-footprint map-factory-body"/>
    <text x="16" y="38" className="map-zone-label">Mainworks line · {lineTotal}</text>
    {lineStations.map((station, index) => <text key={station} x={16 + (index % 3) * colWidth} y={index < 3 ? 74 : 104} className="map-zone-meta" data-station-count={station}>{station} {line[station].length}</text>)}
  </g>;
}

function districtBounds(placements: ComponentPlacement[], district?: { x: number; y: number }) {
  if (!placements.length) {
    const x = Math.round((district?.x ?? 0) * DISTRICT_SCALE), y = Math.round((district?.y ?? 0) * DISTRICT_SCALE);
    return { x: x - 160, y: y - 100, width: 320, height: 200 };
  }
  const xs = placements.map(p => p.x), ys = placements.map(p => p.y);
  const minX = Math.min(...xs) - 72, minY = Math.min(...ys) - 56;
  const maxX = Math.max(...xs) + 72, maxY = Math.max(...ys) + 78;
  const width = Math.max(320, maxX - minX);
  const height = Math.max(220, maxY - minY);
  return {
    x: Math.round((minX + maxX - width) / 2),
    y: Math.round((minY + maxY - height) / 2),
    width: Math.round(width),
    height: Math.round(height),
  };
}
