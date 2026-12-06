import './map.css';
import { useEffect, useMemo, useState, type ReactNode } from 'react';
import type { ArchitectureDocument, Component } from '../../src/architecture/extract';
import type { ArchitectureView, AskView, RuledEdge, Ruling } from '../../src/architecture/rulings';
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

type ArchitectureReply = {
  repository: string;
  served: string | null;
  shown: string | null;
  pending: string | null;
  rolledBackFrom: string | null;
  main: string | null;
  graph: ArchitectureDocument | null;
  readError?: string | null;
  emptyReason?: string | null;
  rulings?: Ruling[];
  asks?: AskView[];
  view?: ArchitectureView | null;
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

/** Which architecture building a work item lands on, else the lobby (factory). */
export function buildingForItem(item: Work, graph: ArchitectureDocument | null): string | null {
  if (!graph) return null;
  const paths = [...(item.observation?.files ?? []), ...(item.plannedFiles ?? [])];
  if (!paths.length) return null;
  const internals = graph.components.filter(component => component.kind !== 'external');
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

/** Header line for what the map shows vs what serves; empty while no map is shown. */
export function mapHeaderLabel(reply: Pick<ArchitectureReply, 'shown' | 'pending' | 'rolledBackFrom'>): string {
  if (!reply.shown) return '';
  const shown = shortRev(reply.shown);
  if (reply.pending) return `map of ${shown} · update pending for ${shortRev(reply.pending)}`;
  if (reply.rolledBackFrom) return `map of ${shown} · rolled back from ${shortRev(reply.rolledBackFrom)}`;
  return `map of ${shown}`;
}

const MAX_READ_ERROR_DETAIL = 240;

/** Plain empty-state explanation when no graph exists for the repository yet. */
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

function componentOf(graph: ArchitectureDocument, id: string): Component | undefined {
  return graph.components.find(entry => entry.id === id);
}

function edgesOf(graph: ArchitectureView, id: string): RuledEdge[] {
  return graph.edges.filter(edge => edge.from === id || edge.to === id);
}

const edgeId = (edge: { from: string; to: string; kind: string; table?: string }) => `${edge.from}:${edge.to}:${edge.kind}:${edge.table ?? ''}`;

/**
 * GY-4978: Map — seventh shell destination. Top-down campus from GET /api/architecture: district
 * zones, buildings by size class, links as roads, one factory for the Mainworks line.
 */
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

  const view: ArchitectureView | null = useMemo(() => {
    if (reply?.view) return reply.view;
    return reply?.graph ? { ...reply.graph, ruled_out: [] } : null;
  }, [reply]);
  const canInvestigate = status?.actor?.role !== 'reader' && status?.actor?.role !== 'reporter';

  const layout: ArchitectureLayout | null = useMemo(() => {
    if (!reply?.graph) return null;
    return layoutArchitecture(reply.graph, null, { seed: reply.repository || 'map' });
  }, [reply?.graph, reply?.repository]);

  // A building opened from a link (Work's Map row) zooms to its district once the layout is known.
  const linkedDistrict = selection?.kind === 'building' && zoom.kind === 'campus' ? layout?.placements.find(entry => entry.id === selection.id)?.district : undefined;
  useEffect(() => { if (linkedDistrict) setZoom({ kind: 'district', id: linkedDistrict }); }, [linkedDistrict]);

  const now = Number.isNaN(observedAt) ? Date.now() : observedAt;
  const line = useMemo(() => lineCounts(work, status?.live, now), [work, status?.live, now]);
  const lineTotal = lineStations.reduce((sum, station) => sum + line[station].length, 0);

  const panel: ReactNode = (() => {
    if (!reply?.graph || !layout) return null;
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
    const component = componentOf(reply.graph, selection.id);
    if (!placement || !panelData || !component || !view) return <aside className="panel map-panel" data-map-panel="missing"><p className="muted">That building is not on this revision's map.</p></aside>;
    const edges = edgesOf(view, selection.id);
    const ruledOut = view.ruled_out.filter(edge => edge.from === selection.id || edge.to === selection.id);
    const rev = reply.shown!;
    const names = new Map((overlays?.buildings ?? []).map(entry => [entry.id, entry.name]));
    const working = overlays?.figures.filter(figure => figure.counts.some(entry => entry.building === selection.id)) ?? [];
    const changed = overlays?.changed.filter(entry => entry.buildings.includes(selection.id)) ?? [];
    const runInvestigate = (edge: RuledEdge) => {
      const key = edgeId(edge);
      setInvestigating(key);
      setInvestigateError('');
      void api('architecture/investigate', {
        repository: reply.repository, revision: rev,
        edge: { from: edge.from, to: edge.to, kind: edge.kind, table: edge.table ?? null },
      }).then((body: { view: ArchitectureView }) => {
        setReply(prev => prev ? { ...prev, view: body.view } : prev);
      }, (err: Error) => {
        setInvestigateError(err.message);
      }).finally(() => setInvestigating(null));
    };
    return <aside className="panel map-panel" data-map-panel="building" data-building={selection.id} aria-label={component.name}>
      <h2 data-building-name>{component.name}</h2>
      <p className="page-fact" data-size-class={placement.size_class}>{panelData.size_summary}</p>
      <p data-responsibility>{panelData.responsibility.text}</p>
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
          <li key={path}><button type="button" className="text-button mono" data-source-path={path} onClick={() => {
            setSource({ path, text: 'Reading…' });
            void api(`architecture/blob?revision=${rev}&path=${encodeURIComponent(path)}`).then(
              (body: { text: string }) => setSource({ path, text: body.text }),
              (err: Error) => setSource({ path, text: err.message }));
          }}>{path}</button></li>
        )}</FirstFive>
        {source && <pre className="map-source" data-source-text={source.path}><strong>{source.path} at {shortRev(rev)}</strong>{'\n'}{source.text}</pre>}
      </section>
      <section aria-label="Links"><h3>Links</h3>
        {investigateError && <p className="error" role="alert">{investigateError}</p>}
        {!edges.length && <p className="muted">No edges.</p>}
        <FirstFive items={edges} className="map-edges" data="data-edges">{edge => {
          const otherId = edge.from === selection.id ? edge.to : edge.from;
          const other = componentOf(reply.graph!, otherId);
          const evidence = edge.evidence[0];
          const key = edgeId(edge);
          return <li key={key} data-edge={`${edge.from}->${edge.to}`} data-confidence={edge.confidence}>
            <div className="map-edge-row">
              <button type="button" className="text-button" data-trace-edge onClick={() => go({ kind: 'district', id: layout.placements.find(entry => entry.id === otherId)?.district ?? placement.district }, { kind: 'building', id: otherId })}>
                {edge.from === selection.id ? '→' : '←'} {other?.name ?? otherId} · {edge.kind}{edge.table ? ` (${edge.table})` : ''}
              </button>
              {edge.confidence === 'inferred' && (edge.ask
                ? <span className="muted" data-ask-state={edge.ask.state}>Investigating…</span>
                : canInvestigate && <button type="button" className="text-button" data-investigate disabled={investigating === key} onClick={() => runInvestigate(edge)}>{investigating === key ? 'Starting…' : 'Investigate'}</button>)}
              {edge.confidence === 'confirmed' && edge.ruling?.ask && <button type="button" className="text-button" data-ask-link={edge.ruling.ask.id} onClick={() => setOpenAsk(openAsk?.id === edge.ruling!.ask.id ? null : edge.ruling!.ask)}>Ask</button>}
            </div>
            {evidence && <small className="mono" data-evidence>{evidence.path}:{evidence.line}</small>}
          </li>;
        }}</FirstFive>
      </section>
      {ruledOut.length > 0 && <section aria-label="Ruled out" data-ruled-out><h3>Ruled out ({ruledOut.length})</h3>
        <FirstFive items={ruledOut} className="map-edges" data="data-ruled-out-edges">{edge => {
          const otherId = edge.from === selection.id ? edge.to : edge.from;
          const other = componentOf(reply.graph!, otherId);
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
      actions={zoom.kind === 'district' && <button type="button" onClick={() => go({ kind: 'campus' }, null)}>Campus</button>}/>
    <div className="map-stage" data-map-stage>
      {reply && !reply.graph && <EmptyState title="No map yet" action={(() => {
        const detail = mapReadErrorDetail(reply);
        return detail ? <MoreDetails summary="Details"><pre className="map-source" data-map-read-error>{detail}</pre></MoreDetails> : undefined;
      })()}>{mapEmptyMessage(reply)}</EmptyState>}
      {layout && view && <CampusCanvas
        layout={layout}
        graph={view}
        zoom={zoom}
        selection={selection}
        lineTotal={lineTotal}
        line={line}
        figures={overlays?.figures ?? []}
        onDistrict={id => go({ kind: 'district', id }, null)}
        onBuilding={(id, district) => go(zoom.kind === 'campus' ? { kind: 'district', id: district } : zoom, { kind: 'building', id })}
        onFactory={() => go({ kind: 'campus' }, { kind: 'factory' })}
      />}
      {panel}
    </div>
    {reply?.graph && overlays && overlays.lobby.length > 0 && <section className="panel map-lobby" aria-label="Lobby"><h2>Lobby · {overlays.lobby.length}</h2>
      <FirstFive items={overlays.lobby} className="map-working">{entry => <li key={`${entry.key}-${entry.role}`} data-lobby={entry.key}><strong>{entry.key}</strong> {entry.role} {entry.name}: {entry.reason}</li>}</FirstFive>
    </section>}
  </div>;
}

function CampusCanvas({ layout, graph, zoom, selection, lineTotal, line, figures, onDistrict, onBuilding, onFactory }: {
  layout: ArchitectureLayout;
  graph: ArchitectureView;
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
    : layout.placements.filter(entry => entry.district === zoom.id && entry.kind !== 'external');
  const byId = new Map(placements.map(entry => [entry.id, entry]));
  const districts = layout.districts.filter(entry => entry.id !== 'external');
  const viewBox = zoom.kind === 'campus'
    ? campusViewBox(districts.map(d => ({ x: d.x, y: d.y })))
    : districtViewBox(placements, districts.find(entry => entry.id === zoom.id));
  const roads = zoom.kind === 'district'
    ? graph.edges.filter(edge => byId.has(edge.from) && byId.has(edge.to))
    : [];

  return <svg className="map-canvas" data-map-canvas data-zoom={zoom.kind} viewBox={viewBox} role="img" aria-label={zoom.kind === 'campus' ? 'Campus map' : `District ${zoom.id}`}>
    {roads.map(edge => {
      const from = byId.get(edge.from)!, to = byId.get(edge.to)!;
      return <line key={edgeId(edge)} className={edge.confidence === 'inferred' ? 'map-road map-road-inferred' : 'map-road'} data-road={`${edge.from}->${edge.to}`} data-confidence={edge.confidence} x1={from.x} y1={from.y} x2={to.x} y2={to.y}/>;
    })}
    {zoom.kind === 'campus' && districts.map(district => (
      <g key={district.id} data-district={district.id} className="map-district" transform={`translate(${district.x - 320},${district.y - 220})`} onClick={() => onDistrict(district.id)} style={{ cursor: 'pointer' }}>
        <rect width="640" height="440" rx="24" className="map-zone"/>
        <text x="32" y="80" className="map-zone-label">{district.label}</text>
        <text x="32" y="140" className="map-zone-meta">{district.occupied_slots} building{district.occupied_slots === 1 ? '' : 's'}</text>
      </g>
    ))}
    {zoom.kind === 'district' && placements.map(building => <Building key={building.id} building={building} figures={figures} selected={selection?.kind === 'building' && selection.id === building.id} onSelect={() => onBuilding(building.id, building.district)}/>)}
    {zoom.kind === 'campus' && <Factory x={(districts[0]?.x ?? 0) - 320} y={(districts[0]?.y ?? 0) + 260} selected={selection?.kind === 'factory'} lineTotal={lineTotal} line={line} onSelect={onFactory}/>}
  </svg>;
}

/** A building with the agents standing at it below its name, and a marker for each item that also touches it. */
function Building({ building, figures, selected, onSelect }: { building: ComponentPlacement; figures: Figure[]; selected: boolean; onSelect(): void }) {
  const size = footprint(building.size_class);
  const here = figures.filter(figure => figure.at === building.id);
  const markers = figures.filter(figure => figure.at !== building.id && figure.counts.some(entry => entry.building === building.id));
  // Keep canvas figure labels inside the building's slot bounds (SLOT_SPACING - 6) so adjacent buildings never overlap.
  const labelWidth = SLOT_SPACING - 6;
  const lineCount = here.reduce((sum, figure) => sum + 1 + (figure.previous ? 1 : 0) + (figure.contested.length ? 1 : 0), 0) + markers.length;
  return <g data-building={building.id} data-name={building.name} data-size-class={building.size_class} className={selected ? 'map-building selected' : 'map-building'} transform={`translate(${building.x - size.width / 2},${building.y - size.height / 2})`} onClick={onSelect} style={{ cursor: 'pointer' }}>
    <rect width={size.width} height={size.height} rx="6" className={`map-footprint map-${building.size_class}`}/>
    <text x={size.width / 2} y={size.height + 16} textAnchor="middle" className="map-building-label">{building.name.split('/').pop()}</text>
    {lineCount > 0 && <foreignObject x={size.width / 2 - labelWidth / 2} y={size.height + 19} width={labelWidth} height={lineCount * 11 + 4} className="map-figure-box">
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
function Factory({ x, y, selected, lineTotal, line, onSelect }: { x: number; y: number; selected: boolean; lineTotal: number; line: Record<LineStation, Work[]>; onSelect(): void }) {
  return <g data-building={FACTORY_ID} data-factory="true" className={selected ? 'map-factory selected' : 'map-factory'} transform={`translate(${x},${y})`} onClick={onSelect} style={{ cursor: 'pointer' }}>
    <rect width="640" height="300" rx="24" className="map-footprint map-factory-body"/>
    <text x="32" y="64" className="map-zone-label">Mainworks line · {lineTotal}</text>
    {lineStations.map((station, index) => <text key={station} x={32 + (index % 3) * 200} y={index < 3 ? 160 : 240} className="map-zone-meta" data-station-count={station}>{station} {line[station].length}</text>)}
  </g>;
}

function campusViewBox(points: { x: number; y: number }[]) {
  if (!points.length) return '-400 -300 800 600';
  const xs = points.map(p => p.x), ys = points.map(p => p.y);
  const minX = Math.min(...xs) - 400, minY = Math.min(...ys) - 300;
  const maxX = Math.max(...xs) + 400, maxY = Math.max(...ys) + 600;
  return `${minX} ${minY} ${maxX - minX} ${maxY - minY}`;
}

function districtViewBox(placements: ComponentPlacement[], district?: { x: number; y: number }) {
  if (!placements.length) {
    const x = district?.x ?? 0, y = district?.y ?? 0;
    return `${x - 400} ${y - 300} 800 600`;
  }
  const xs = placements.map(p => p.x), ys = placements.map(p => p.y);
  const minX = Math.min(...xs) - 120, minY = Math.min(...ys) - 120;
  const maxX = Math.max(...xs) + 120, maxY = Math.max(...ys) + 160;
  return `${minX} ${minY} ${Math.max(400, maxX - minX)} ${Math.max(300, maxY - minY)}`;
}
