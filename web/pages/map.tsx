import './map.css';
import { useEffect, useMemo, useRef, useState, type ComponentType, type CSSProperties, type KeyboardEvent as ReactKeyboardEvent, type MouseEvent as ReactMouseEvent, type PointerEvent as ReactPointerEvent, type ReactNode } from 'react';
import type { Knowledge, KnowledgeComponent, RuledEdge } from '../../src/architecture/knowledge';
import type { AskView } from '../../src/architecture/rulings';
import { layoutArchitecture, type ArchitectureLayout } from '../../src/architecture/layout';
import type { Work } from '../../src/model';
import type { Overlays } from '../../src/architecture/overlays';
import { shippedCounts } from '../../src/model/board';
import { poll } from '../poll';
import { DEFAULT_MAP_PREFERENCE, MAP_THEMES, keepsMapLook, mapPreferenceSchema, type MapPreference, type MapTheme, type MapView } from '../../src/model/map-preferences';
import type { Dashboard } from './dashboard';
import { EmptyState, MoreDetails, PageHeader } from '../components/page-layout';
import {
  FACTORY_ID, LINE_STATIONS as lineStations, buildTown, knowledgeFingerprint, linksOf, navigationFor, webglAvailable,
  type LineStation, type MapSelection, type MapZoom, type SceneProps, type Town,
} from './map-town';
import { mapTheme, mapThemeStyle, type MapThemeTokens } from './map-themes';
import MapScene2D from './map-2d';
import { GateAlarm, LiveLayer } from './map-parts';
import { COLLAPSE_KEYS, useCollapsed } from './map-collapse';
import { DEFAULT_PANEL, HEIGHT_RANGE, PANEL_RANGE, useMapSize } from './map-size';
import { gateAlarm, isNight, mergeArrival, stuckTags, traceItem, traceLine, traceSteps, type GateCheck, type MergeTrain, type TraceStep } from './map-live';

export { lineStations };
export type { LineStation };

type Scene3DProps = SceneProps & { seed?: string; insetRight?: number; theme: MapThemeTokens; onUnavailable?(): void };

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

/** Map destination hash: `#map`, `#map/lobby`, `#map/building/<id>`, `#map/district/<id>`. */
export function mapFocus(hash = typeof location !== 'undefined' ? location.hash : '#map'): { zoom: MapZoom; selection: MapSelection } {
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

export function mapHash(zoom: MapZoom, selection: MapSelection): string {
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

/** GY-5166: how long a Map read waits before the header says the control plane has not answered, and how long before it is given up as failed. */
const mapReadSlowMs = 10_000, mapReadGiveUpMs = 60_000;
/** Plain header line while the Map's read has waited past `mapReadSlowMs` and nothing is drawn yet; it keeps the 'Reading…' the goal review's capture waits past. */
const mapSlowLabel = `Reading the map… The control plane has not answered in ${mapReadSlowMs / 1000} seconds; it keeps waiting.`;

/**
 * GY-5166: one Map read whose wait is seen. `waiting` turns true once `mapReadSlowMs` passed without an
 * answer and false when the read ends; a read still unanswered at `mapReadGiveUpMs` fails as 'no answer
 * in N seconds', so the page never sits on one read forever. A slow answer is kept: it still draws.
 */
async function mapRead<T>(api: Dashboard['api'], path: string, waiting: (value: boolean) => void = () => {}): Promise<T> {
  const controller = new AbortController();
  const slow = setTimeout(() => waiting(true), mapReadSlowMs), giveUp = setTimeout(() => controller.abort(), mapReadGiveUpMs);
  try { const body: T = await api(path, undefined, controller.signal); return body; }
  catch (error) {
    if (controller.signal.aborted) throw new Error(`no answer in ${mapReadGiveUpMs / 1000} seconds`);
    throw error;
  } finally { clearTimeout(slow); clearTimeout(giveUp); waiting(false); }
}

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
  /** GY-5166: that read has waited past 10 seconds without an answer and nothing is drawn yet. */
  waiting?: boolean;
  /** Who is changing which building, read live; null until it answers. */
  overlays: Overlays | null;
  /** GY-5166: why the overlays read failed, when it did; it retries every 5 seconds. */
  overlaysError?: string;
  zoom: MapZoom;
  selection: MapSelection;
  /** The Work snapshot and what is live, for the factory's stations. */
  work: Work[];
  live: { commit?: unknown; waiting?: unknown } | null | undefined;
  observedAt: number;
  /** GY-5119: the items the stall detector names (GET /api/not-moving), each with how long it has not moved. */
  notMoving?: readonly { key: string; ageMs: number }[];
  /** Whether `work` holds the line's deliveries yet: until it does, no merge is new. */
  mergesKnown?: boolean;
  /** The batch gate's check on main, and the merges it judged, from GET /api/status. */
  gate?: GateCheck | null;
  gateMerges?: readonly { sha: string; item: string; reverted: boolean }[];
  /** For Trace: the item whole, with its histories (the snapshot keeps a summary of a settled one), and when it was released (GET /api/work/:id, /timings). */
  readTraced?(id: string): Promise<{ item: Work; releasedAt: string | null }>;
  /** Whether this actor may file an investigation; a viewer reads rulings. */
  canInvestigate: boolean;
  /** The open panel's state: a source file shown, an investigation starting and its error, and the ask whose detail is open. */
  source: { path: string; revision?: string; text: string } | null;
  openAsk: AskView | null;
  investigating: string | null;
  investigateError: string;
  onNavigate(zoom: MapZoom, selection: MapSelection): void;
  onSource(path: string, revision?: string): void;
  onInvestigate(edge: RuledEdge): void;
  onAsk(ask: AskView): void;
  /** GY-5118: the viewer's theme, and the view they chose (drawn from above while the browser cannot draw 3D); the default look unless given. */
  theme?: MapTheme;
  view?: MapView;
  /** Whether anything may move: never under prefers-reduced-motion, not while the viewer paused it. Off unless given. */
  motion?: boolean;
  /** The device asks for reduced motion: nothing moves, and Resume is not offered. */
  reduced?: boolean;
  /** Why the viewer's look is not the one kept for them — a read that failed, or a choice that could not be saved — in one line; empty while all is well. */
  saveError?: string;
  onPreference?(preference: MapPreference): void;
  onPause?(): void;
}

/** The side card's width on a wide screen, which the scene keeps the base clear of. */
export const CARD_WIDTH = 356;

/**
 * GY-4978: Map — seventh shell destination. GY-5109: everything it draws comes from the knowledge
 * base at the shown revision (`reply.knowledge`): every district, building, name, text and link; who
 * is working where is the overlays', read live. GY-5117: the base is a 3D scene (design/map) drawn
 * from the layout engine's districts, with the 2D view from above for a browser without WebGL.
 * GY-5118: the top bar switches the theme and the view and pauses the base; the page carries the
 * theme's colours as CSS variables for the HUD and the 2D view, and the town carries its roofs.
 */
export function MapView({ reply, error, waiting = false, overlays, overlaysError = '', zoom, selection, work, live, observedAt, notMoving = [], mergesKnown = true, gate = null, gateMerges = [], readTraced, canInvestigate, source, openAsk, investigating, investigateError, onNavigate, onSource, onInvestigate, onAsk, theme = DEFAULT_MAP_PREFERENCE.theme, view: chosen = '3d', motion = false, reduced = false, saveError = '', onPreference = () => {}, onPause = () => {} }: MapViewProps) {
  const knowledge = reply?.knowledge ?? null;
  const repository = reply?.repository || 'map';
  const fingerprint = knowledge ? knowledgeFingerprint(knowledge) : '';
  const tokens = mapTheme(theme);
  const { town, layout } = useMemo<{ town: Town | null; layout: ArchitectureLayout | null }>(() => {
    if (!knowledge) return { town: null, layout: null };
    const layout = layoutArchitecture(knowledge, null, { seed: repository });
    return { town: buildTown(knowledge, layout, tokens), layout };
  }, [fingerprint, repository, tokens]);
  const figures = useMemo(() => overlays?.figures ?? [], [(overlays?.figures ?? []).map(figure => `${figure.key} ${figure.role} ${figure.at} ${figure.previous ?? ''} ${figure.contested.join(',')}`).join('\n')]);
  const sizeClasses = useMemo<Record<string, string>>(() => Object.fromEntries(layout?.placements.map(entry => [entry.id, entry.size_class]) ?? []), [layout]);

  // A building opened from a link (Work's Map row, a shared address) arrives with the whole base in view: the view flies to its district
  // once the layout is known. Whole base later keeps the card and stays wide, so this follows the selected building alone, not the zoom.
  const linkedBuilding = selection?.kind === 'building' ? selection.id : null;
  const linkedDistrict = linkedBuilding ? layout?.placements.find(entry => entry.id === linkedBuilding)?.district : undefined;
  useEffect(() => {
    if (linkedDistrict && zoom.kind === 'campus') onNavigate({ kind: 'district', id: linkedDistrict }, selection);
  }, [linkedBuilding, linkedDistrict]); // eslint-disable-line react-hooks/exhaustive-deps
  // Every change of zoom or selection — a click, a link, the Whole base button — is one more place for the view to fly to.
  useEffect(() => { setFocus(count => count + 1); }, [zoom, selection]);

  const [webgl, setWebgl] = useState<'available' | 'pending' | 'failed'>(() => webglAvailable() ? 'available' : 'pending');
  // The view as this browser can draw it: without WebGL every choice is seen from above.
  const view: MapView = webgl === 'available' && chosen === '3d' ? '3d' : '2d';
  const [Scene3D, setScene3D] = useState<ComponentType<Scene3DProps> | null>(null);
  const [note, setNote] = useState('');
  const [wide, setWide] = useState(() => typeof window === 'undefined' || window.innerWidth >= 900);
  const [focus, setFocus] = useState(0);
  const cameraMark = useMemo<{ current: SVGGElement | null }>(() => ({ current: null }), []);
  const minimap = useMemo<{ current: SVGSVGElement | null }>(() => ({ current: null }), []);

  // The 3D scene is a chunk of the dashboard's own bundle: it loads from the same server, only when a browser can draw it.
  useEffect(() => {
    if (webgl !== 'available') { setNote(current => current || 'This browser cannot draw 3D, so the map is shown from above.'); return; }
    let alive = true;
    import('./map-3d').then(
      module => { if (alive) setScene3D(() => module.default); },
      () => { if (alive) { setWebgl('failed'); setNote('The 3D view could not load, so the map is shown from above. Reload the page to try again.'); } });
    return () => { alive = false; };
  }, [webgl]);
  // GY-5293: the browser is asked for WebGL the moment the Map opens, while the page is at its busiest. A browser whose 3D
  // is not ready at that one ask (its GPU process still starting, on a loaded machine) can draw it a moment later, so a
  // refused ask is asked again each second until one is answered, and the 2D view shown meanwhile gives way to 3D.
  // GY-5398: the 3D scene reporting it cannot draw (renderer refused or context lost, as under load) is such a refusal too.
  useEffect(() => {
    if (webgl !== 'pending') return;
    const asks = setInterval(() => { if (webglAvailable()) { setWebgl('available'); setNote(''); } }, 1000);
    return () => clearInterval(asks);
  }, [webgl]);
  useEffect(() => {
    const update = () => setWide(window.innerWidth >= 900);
    addEventListener('resize', update);
    return () => removeEventListener('resize', update);
  }, []);

  const now = Number.isNaN(observedAt) ? Date.now() : observedAt;
  // GY-5119: the base reacts to the line. Stuck tags from the stall detector; a merge recorded since the last refresh plays the train with a banner; main red brings the storm and the gate alarm; night follows the clock.
  const stuck = useMemo(() => stuckTags(notMoving), [notMoving.map(row => `${row.key} ${row.ageMs}`).join(',')]);
  const seen = useRef<Set<string> | null>(null);
  const [train, setTrain] = useState<MergeTrain | null>(null);
  useEffect(() => {
    if (!mergesKnown) return;
    const next = mergeArrival(seen.current, work);
    seen.current = next.seen;
    if (next.train) setTrain(next.train);
  }, [work, mergesKnown]);
  useEffect(() => {
    if (!train) return;
    const timer = setTimeout(() => setTrain(null), 20_000);
    return () => clearTimeout(timer);
  }, [train]);
  const alarm = gateAlarm(gate);
  const night = isNight(new Date(now));
  // Trace an item: the newest merged item's recorded stations, one step a press, the view flying to the building that did each.
  const [trace, setTrace] = useState<{ item: Work; steps: TraceStep[]; index: number } | null>(null);
  const traced = traceItem(work);
  const stepTrace = async () => {
    if (!town || !knowledge || !traced) return;
    if (trace && trace.index === trace.steps.length - 1) { setTrace(null); return; }
    const read = trace ? null : await readTraced?.(traced.id).catch(() => null);
    const item = read?.item ?? traced;
    const current = trace ?? { item, steps: traceSteps(item, { releasedAt: read?.releasedAt ?? null, gateMerges, live }, knowledge, town), index: -1 };
    const index = current.index + 1;
    setTrace({ ...current, index });
    const next = navigationFor(town, current.steps[index]!.place);
    onNavigate(next.zoom, next.selection);
  };
  const line = useMemo(() => lineCounts(work, live, now), [work, live, now]);
  const lineTotal = lineStations.reduce((sum, station) => sum + line[station].length, 0);
  const stations = useMemo(() => Object.fromEntries(lineStations.map(station => [station, line[station].length])) as Record<LineStation, number>, [line]);
  /** Released items with no files yet wait in the yard, and so does whoever holds one with nothing observed. */
  const waitingItems = useMemo(() => [
    ...(overlays?.lobby ?? []).map(entry => ({ key: entry.key, role: entry.role, name: entry.name, reason: entry.reason, lobby: true })),
    ...work.filter(item => item.stage === 'ready' && !buildingForItem(item, knowledge)).map(item => ({ key: item.key, role: '', name: '', reason: 'No planned files yet', lobby: false })),
  ], [overlays?.lobby, work, fingerprint]);
  const sourceRef = useRef<HTMLPreElement>(null);
  useEffect(() => {
    if (source) sourceRef.current?.scrollIntoView?.({ block: 'nearest' });
  }, [source?.path, source?.revision]);

  // The side card can be minimised to a Details pill, kept in this browser; choosing something new opens it again.
  const [panelCollapsed, setPanelCollapsed] = useCollapsed(COLLAPSE_KEYS.panel);
  const selectionKey = selection ? JSON.stringify(selection) : '';
  const lastChosen = useRef(selectionKey);
  useEffect(() => { if (selectionKey && selectionKey !== lastChosen.current && panelCollapsed) setPanelCollapsed(false); lastChosen.current = selectionKey; }, [selectionKey]); // eslint-disable-line react-hooks/exhaustive-deps
  const go = onNavigate;
  const panel: ReactNode = (() => {
    if (!knowledge || !reply || !layout || !town) return null;
    const missing = <aside className="panel map-panel" data-map-panel="missing"><p className="muted">That building is not on this revision's map.</p></aside>;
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
    if (selection?.kind === 'yard') {
      return <aside className="panel map-panel" data-map-panel="yard" aria-label="Waiting yard">
        <h2>Waiting yard · {waitingItems.length}</h2>
        <p className="page-fact">Released items with no files yet. A crate leaves when dispatch picks an account for it.</p>
        <FirstFive items={waitingItems} className="map-working">{entry => <li key={`${entry.key}-${entry.role}`} data-lobby={entry.key}>
          <strong>{entry.key}</strong>{entry.role ? ` ${entry.role} ${entry.name}` : ''}: {entry.reason}
        </li>}</FirstFive>
      </aside>;
    }
    if (selection?.kind === 'block') {
      const block = town.blocks.find(entry => entry.district === selection.id);
      const lot = town.districts.find(entry => entry.id === selection.id);
      if (!block || !lot) return missing;
      const members = block.ids.map(id => componentOf(knowledge, id)!).sort((a, b) => a.name.localeCompare(b.name));
      return <aside className="panel map-panel" data-map-panel="block" data-block={selection.id} aria-label={`More buildings in ${lot.label}`}>
        <h2>{block.count} more in {lot.label}</h2>
        <p className="page-fact">The smaller buildings of {lot.label} share one block. Each is one click from its own card.</p>
        <FirstFive items={members} className="map-working">{component => <li key={component.id}>
          <button type="button" className="text-button" data-block-building={component.id} onClick={() => onNavigate({ kind: 'district', id: selection.id }, { kind: 'building', id: component.id })}>{component.name}</button>
          <br/><small>{component.size.lines.toLocaleString('en-US')} lines · {component.purpose}</small>
        </li>}</FirstFive>
      </aside>;
    }
    if (selection?.kind !== 'building') return null;
    const panelData = layout.panels.find(entry => entry.id === selection.id);
    const component = componentOf(knowledge, selection.id);
    if (!panelData || !component) return missing;
    const edges = edgesOf(knowledge, selection.id);
    const { uses, usedBy } = linksOf(edges, selection.id);
    const ruledOut = knowledge.ruled_out.filter(edge => edge.from === selection.id || edge.to === selection.id);
    const rev = reply.shown!;
    const names = new Map((overlays?.buildings ?? []).map(entry => [entry.id, entry.name]));
    const working = (overlays?.figures ?? []).filter(figure => figure.counts.some(entry => entry.building === selection.id));
    const changed = (overlays?.changed ?? []).filter(entry => entry.buildings.includes(selection.id));
    return <aside className="panel map-panel" data-map-panel="building" data-building={selection.id} aria-label={component.name}>
      <h2 data-building-name>{component.name}</h2>
      <p className="page-fact" data-size-class={panelData.size_class}>{panelData.size_summary}</p>
      <p data-responsibility>{component.purpose}</p>
      {component.brief?.stale && component.brief.label && <p className="muted" data-brief-stale>{component.brief.label}</p>}
      {component.responsibilities && component.responsibilities.length > 0 && <section aria-label="Responsibilities"><h3>Responsibilities</h3>
        <FirstFive items={component.responsibilities} data="data-brief-responsibilities">{item => <li key={item}>{item}</li>}</FirstFive>
      </section>}
      {component.gotchas && component.gotchas.length > 0 && <section aria-label="Gotchas"><h3>Gotchas</h3>
        <FirstFive items={component.gotchas} data="data-brief-gotchas">{item => <li key={item}>{item}</li>}</FirstFive>
      </section>}
      {component.brief && component.brief.evidence.length > 0 && <section aria-label="Brief evidence"><h3>Evidence</h3>
        <FirstFive items={component.brief.evidence} className="map-sources" data="data-brief-evidence">{ref => {
          const path = ref.replace(/:\d+(?:-\d+)?$/, '');
          return <li key={ref}><button type="button" className="text-button mono" data-brief-evidence-ref={ref} onClick={() => onSource(path, component.brief!.revision)}>{ref}</button></li>;
        }}</FirstFive>
      </section>}
      {/* GY-5166: nobody is named until who is working has answered; the page's own line says it is being read. */}
      {overlays && <section aria-label="Working here"><h3>Working here</h3>
        {working.length ? <FirstFive items={working} className="map-working">{figure => <li key={`${figure.key}-${figure.role}`} data-working={figure.key}>
          <strong>{figure.role} {figure.name}</strong>{figure.previous && <> · previously {figure.previous}</>} · {figure.key} {figure.title}
          <br/><small>{figure.counts.map(entry => `${names.get(entry.building) ?? entry.building} ${entry.files}`).join(' · ')}{figure.source === 'planned' ? ' (planned)' : ''}</small>
          {figure.contested.length > 0 && <><br/><small className="contested">Shared file: {figure.contested.join(', ')}</small></>}
        </li>}</FirstFive> : <p className="muted">Nobody is changing it now.</p>}
      </section>}
      {changed.length > 0 && <section aria-label="Changed since served"><h3>Changed since served</h3>
        <FirstFive items={changed} className="map-working">{entry => <li key={entry.key} data-changed={entry.key}>{entry.key} {entry.title}</li>}</FirstFive>
      </section>}
      <section aria-label="Source paths"><h3>Source</h3>
        <FirstFive items={component.modules.length ? component.modules : component.paths} className="map-sources" data="data-sources">{path => (
          <li key={path}><button type="button" className="text-button mono" data-source-path={path} onClick={() => onSource(path)}>{path}</button></li>
        )}</FirstFive>
        {source && <pre ref={sourceRef} className="map-source" data-source-text={source.path} data-source-revision={source.revision ?? rev}><strong>{source.path} at {shortRev(source.revision ?? rev)}</strong>{'\n'}{source.text}</pre>}
      </section>
      <section aria-label="Links"><h3>Links</h3>
        {investigateError && <p className="error" role="alert">{investigateError}</p>}
        {!edges.length && <p className="muted">No edges.</p>}
        {/* What it uses, then what uses it: the flow lines the scene lights for this building, each direction with its count. */}
        {([['out', `Uses → · ${uses.length}`, uses], ['in', `← Used by · ${usedBy.length}`, usedBy]] as const).map(([direction, heading, list]) => list.length > 0 && <div key={direction} data-links={direction}>
        <h4 className="map-links-dir" data-links-count={list.length}>{heading}</h4>
        <FirstFive items={list} className="map-edges" data="data-edges">{edge => {
          const otherId = edge.from === selection.id ? edge.to : edge.from;
          const other = componentOf(knowledge, otherId);
          const evidence = edge.evidence[0];
          const key = edgeId(edge);
          return <li key={key} data-edge={`${edge.from}->${edge.to}`} data-confidence={edge.confidence}>
            <div className="map-edge-row">
              <button type="button" className="text-button" data-trace-edge onClick={() => onNavigate({ kind: 'district', id: layout.placements.find(entry => entry.id === otherId)?.district ?? panelData.district }, { kind: 'building', id: otherId })}>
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
        </div>)}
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

  const panelShown = Boolean(panel) && !panelCollapsed;
  // On a wide screen the side card stands beside the base, not over it, so the camera frames only what shows.
  const inset = 0;
  // The base's height and the side card's width, dragged by their handles (or arrow keys on them), kept in this browser; a double-click resets one.
  const sized = useMapSize();
  const stageRef = useRef<HTMLDivElement>(null);
  const panelWidth = sized.size.panel ?? DEFAULT_PANEL;
  const sceneHeight = () => stageRef.current?.querySelector('[data-map-scene]')?.getBoundingClientRect().height ?? 600;
  const startDrag = (event: ReactPointerEvent, axes: { y: boolean; x: boolean }) => {
    if (event.button !== 0) return;
    event.preventDefault();
    const from = { x: event.clientX, y: event.clientY, height: sceneHeight(), panel: panelWidth, kept: sized.size };
    const move = (next: PointerEvent) => sized.drag({ height: axes.y ? from.height + next.clientY - from.y : from.kept.height, panel: axes.x ? from.panel - (next.clientX - from.x) : from.kept.panel });
    const up = () => { removeEventListener('pointermove', move); removeEventListener('pointerup', up); };
    addEventListener('pointermove', move);
    addEventListener('pointerup', up);
  };
  const heightKeys = (event: ReactKeyboardEvent) => {
    const step = event.key === 'ArrowUp' ? -20 : event.key === 'ArrowDown' ? 20 : 0;
    if (step) { event.preventDefault(); sized.set({ ...sized.size, height: sceneHeight() + step }); }
  };
  const panelKeys = (event: ReactKeyboardEvent) => {
    const step = event.key === 'ArrowLeft' ? 20 : event.key === 'ArrowRight' ? -20 : 0;
    if (step) { event.preventDefault(); sized.set({ ...sized.size, panel: panelWidth + step }); }
  };
  const [fullscreen, setFullscreen] = useState(false);
  useEffect(() => {
    const follow = () => setFullscreen(typeof document !== 'undefined' && document.fullscreenElement === stageRef.current && !!stageRef.current);
    document.addEventListener('fullscreenchange', follow);
    return () => document.removeEventListener('fullscreenchange', follow);
  }, []);
  const toggleFullscreen = () => { if (document.fullscreenElement) void document.exitFullscreen(); else void stageRef.current?.requestFullscreen?.(); };
  const scene = town && knowledge && layout && <div className="map-scene" data-map-scene data-night={night ? 'true' : 'false'} data-storm={alarm ? 'true' : 'false'}>
    {view === '3d' && Scene3D
      ? <Scene3D town={town} knowledge={knowledge} figures={figures} stuck={stuck} zoom={zoom} selection={selection} waiting={waitingItems.length} stations={stations} lineTotal={lineTotal}
        sizeClasses={sizeClasses} focus={focus} cameraMark={cameraMark} minimap={minimap} seed={repository} insetRight={inset} onNavigate={go}
        theme={tokens} motion={motion} onUnavailable={() => { setWebgl('pending'); setNote('This browser cannot draw 3D, so the map is shown from above.'); }}/>
      : <MapScene2D town={town} knowledge={knowledge} figures={figures} stuck={stuck} zoom={zoom} selection={selection} waiting={waitingItems.length} stations={stations} lineTotal={lineTotal}
        sizeClasses={sizeClasses} focus={focus} cameraMark={cameraMark} minimap={minimap} insetRight={inset} onNavigate={go} motion={motion}/>}
    <LiveLayer train={train} alarm={alarm} night={night} motion={motion} insetRight={inset} alarmElsewhere={wide}/>
    <Minimap town={town} selection={selection} cameraMark={cameraMark} minimap={minimap} onPick={go}/>
  </div>;

  return <div className="map-page" data-map-page data-theme={theme} data-motion={motion ? 'on' : 'off'} style={mapThemeStyle(theme)}>
    <PageHeader title="Map" fact={<span data-map-header>{error || (reply ? mapHeaderLabel(reply) : waiting ? mapSlowLabel : 'Reading the map…')}</span>}
      actions={town && <>
        <div className="map-switch" role="group" aria-label="Theme">
          {MAP_THEMES.map(key => <button key={key} type="button" data-map-theme={key} aria-pressed={theme === key} onClick={() => onPreference({ theme: key, view: chosen })}>{mapTheme(key).name}</button>)}
        </div>
        <div className="map-switch" role="group" aria-label="View">
          <button type="button" data-map-view="2d" aria-pressed={view === '2d'} onClick={() => onPreference({ theme, view: '2d' })}>2D</button>
          <button type="button" data-map-view="3d" aria-pressed={view === '3d'} disabled={webgl !== 'available'} title={webgl === 'available' ? 'The base in 3D' : 'This browser cannot draw 3D'} onClick={() => onPreference({ theme, view: '3d' })}>3D</button>
        </div>
        <button type="button" data-map-pause aria-pressed={!motion} disabled={reduced} title={reduced ? 'Nothing moves: this device asks for reduced motion' : undefined} onClick={onPause}>{reduced ? 'Motion off' : motion ? 'Pause motion' : 'Resume motion'}</button>
        <button type="button" data-map-trace-button disabled={!traced} title={traced ? undefined : 'Nothing has merged yet'} onClick={() => { void stepTrace(); }}>
          {!trace ? 'Trace an item' : trace.index === trace.steps.length - 1 ? 'Finish trace' : 'Next step'}</button>
        <button type="button" onClick={() => onNavigate({ kind: 'campus' }, selection)}>Whole base</button>
        <button type="button" data-map-fullscreen aria-pressed={fullscreen} onClick={toggleFullscreen}>{fullscreen ? 'Exit full screen' : 'Full screen'}</button>
      </>}/>
    {/* GY-5166: who is working is its own read, the slow one on a busy control plane; until it answers this line says so, and a failed read says that. */}
    {knowledge && (overlaysError || !overlays) && <p className="map-note" data-map-who>{overlaysError || 'Reading who is working…'}</p>}
    {saveError && <p className="map-note error" role="alert" data-map-save-error>{saveError}</p>}
    {trace && <p className="map-trace" data-map-trace={trace.item.key} data-trace-station={trace.steps[trace.index]!.station} data-trace-place={trace.steps[trace.index]!.place}
      data-trace-reached={trace.steps[trace.index]!.reached ? 'true' : 'false'}>{traceLine(trace.item, trace.steps, trace.index)}</p>}
    {view === '2d' && note && <p className="map-note" data-map-fallback>{note}</p>}
    <div ref={stageRef} className={panelShown ? 'map-stage has-panel' : 'map-stage'} data-map-stage
      style={{ ...(sized.size.height ? { '--map-height': `${sized.size.height}px` } : {}), '--panel-width': `${panelWidth}px` } as CSSProperties}>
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
      {scene}
      {scene && <div className="map-resize" role="separator" aria-orientation="horizontal" aria-label="Map height" tabIndex={0} data-map-resize="height"
        aria-valuemin={HEIGHT_RANGE.min} aria-valuemax={HEIGHT_RANGE.max} aria-valuenow={sized.size.height ?? undefined} title="Drag to resize the map; double-click to reset"
        onPointerDown={event => startDrag(event, { y: true, x: false })} onKeyDown={heightKeys} onDoubleClick={() => sized.set({ ...sized.size, height: null })}/>}
      {scene && <div className="map-resize-corner" aria-hidden="true" data-map-resize="corner" onPointerDown={event => startDrag(event, { y: true, x: wide && panelShown })}
        onDoubleClick={() => sized.set({ height: null, panel: null })}/>}
      {scene && wide && panelShown && <div className="map-split" role="separator" aria-orientation="vertical" aria-label="Side card width" tabIndex={0} data-map-resize="panel"
        aria-valuemin={PANEL_RANGE.min} aria-valuemax={PANEL_RANGE.max} aria-valuenow={panelWidth} title="Drag to resize the side card; double-click to reset"
        onPointerDown={event => startDrag(event, { y: false, x: true })} onKeyDown={panelKeys} onDoubleClick={() => sized.set({ ...sized.size, panel: null })}/>}
      {panel && (panelCollapsed
        ? <button type="button" className="map-panel-pill" aria-expanded={false} data-map-panel-toggle onClick={() => setPanelCollapsed(false)}>Details ›</button>
        : <>{panel}<button type="button" className="map-minimise map-panel-minimise" aria-expanded={true} aria-label="Minimise details" title="Minimise" data-map-panel-toggle onClick={() => setPanelCollapsed(true)}>–</button></>)}
      {/* GY-5331: the top left corner holds the gate alarm on a wide screen while main is red; the base is framed clear of it. */}
      {scene && wide && alarm && <div className="map-corner" data-map-corner><GateAlarm alarm={alarm}/></div>}
    </div>
    {knowledge && (overlays?.lobby?.length ?? 0) > 0 && selection?.kind !== 'yard' && <section className="panel map-lobby" aria-label="Lobby"><h2>Lobby · {overlays!.lobby.length}</h2>
      <FirstFive items={overlays!.lobby} className="map-working">{entry => <li key={`${entry.key}-${entry.role}`} data-lobby={entry.key}><strong>{entry.key}</strong> {entry.role} {entry.name}: {entry.reason}</li>}</FirstFive>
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

/** The whole base at a glance, bottom left: its lots and buildings, what is selected, and where the camera looks. A click flies to the nearest thing. The scenes read its box, so the base and its labels keep clear of it. */
function Minimap({ town, selection, cameraMark, minimap, onPick }: { town: Town; selection: MapSelection; cameraMark: { current: SVGGElement | null }; minimap: { current: SVGSVGElement | null }; onPick(zoom: MapZoom, selection: MapSelection): void }) {
  const bounds = town.bounds, width = Math.max(1, bounds.maxX - bounds.minX), depth = Math.max(1, bounds.maxZ - bounds.minZ);
  const selected = selection?.kind === 'building' ? selection.id : selection?.kind === 'block' ? `block:${selection.id}` : selection?.kind === 'factory' ? FACTORY_ID : selection?.kind === 'yard' ? 'yard' : null;
  const lots = new Map(town.districts.map(lot => [lot.id, lot]));
  const click = (event: ReactMouseEvent<SVGSVGElement>) => {
    const rect = event.currentTarget.getBoundingClientRect();
    const x = bounds.minX + (event.clientX - rect.left) / rect.width * width, z = bounds.minZ + (event.clientY - rect.top) / rect.height * depth;
    const near = [...town.buildings.map(entry => ({ id: entry.id, x: entry.x, z: entry.z, district: entry.district, kind: 'building' as const })),
      ...town.blocks.map(entry => ({ id: `block:${entry.district}`, x: entry.x, z: entry.z, district: entry.district, kind: 'block' as const })),
      { id: FACTORY_ID, x: town.factory.x, z: town.factory.z, district: '', kind: 'factory' as const }, { id: 'yard', x: town.yard.x, z: town.yard.z, district: '', kind: 'yard' as const }]
      .sort((a, b) => (a.x - x) ** 2 + (a.z - z) ** 2 - ((b.x - x) ** 2 + (b.z - z) ** 2))[0]!;
    onPick(near.kind === 'building' || near.kind === 'block' ? { kind: 'district', id: near.district } : { kind: 'campus' }, { kind: near.kind, id: near.id.replace(/^block:/, '') } as MapSelection);
  };
  return <svg ref={minimap} className="map-minimap" data-map-minimap viewBox={`${bounds.minX} ${bounds.minZ} ${width} ${depth}`} role="img" aria-label="Minimap of the base" onClick={click}>
    <rect x={bounds.minX} y={bounds.minZ} width={width} height={depth} className="map-mini-ground"/>
    {town.roads.filter(road => road.primary).map(road => <line key={`${road.from}->${road.to}`} className="map-mini-road" x1={road.x.from} y1={road.z.from} x2={road.x.to} y2={road.z.to}/>)}
    {town.districts.map(lot => <rect key={lot.id} data-minimap-lot={lot.id} className="map-mini-lot" x={lot.x - lot.half} y={lot.z - lot.halfDepth} width={lot.half * 2} height={lot.halfDepth * 2} style={{ '--lot': lot.colour } as CSSProperties}/>)}
    {town.buildings.map(entry => <rect key={entry.id} data-minimap-building={entry.id} className={entry.id === selected ? 'map-mini-building selected' : 'map-mini-building'}
      fill={lots.get(entry.district)!.colour} x={entry.x - entry.size.width / 2} y={entry.z - entry.size.depth / 2} width={entry.size.width} height={entry.size.depth}/>)}
    {town.blocks.map(entry => <rect key={entry.district} data-minimap-building={`block:${entry.district}`} className={`map-mini-building${`block:${entry.district}` === selected ? ' selected' : ''}`}
      fill={lots.get(entry.district)!.colour} x={entry.x - entry.size.width / 2} y={entry.z - entry.size.depth / 2} width={entry.size.width} height={entry.size.depth}/>)}
    <rect data-minimap-factory="true" className={FACTORY_ID === selected ? 'map-mini-building selected' : 'map-mini-building'} fill={town.line} x={town.factory.x - town.factory.width / 2} y={town.factory.z - town.factory.depth / 2} width={town.factory.width} height={town.factory.depth}/>
    <rect data-minimap-yard="true" className={'yard' === selected ? 'map-mini-building selected' : 'map-mini-building'} fill={town.line} x={town.yard.x - town.yard.width / 2} y={town.yard.z - town.yard.depth / 2} width={town.yard.width} height={town.yard.depth}/>
    <g ref={cameraMark} className="map-mini-camera"><circle r={Math.max(2, width / 60)} className="map-mini-dot"/><circle r={Math.max(5, width / 16)} className="map-mini-ring"/></g>
  </svg>;
}

/** The Map page: it reads the knowledge base every 5 seconds and draws it through {@link MapView}; nothing else reaches the drawing. GY-5118: the top bar switches the theme and the view (kept for the viewer by the control plane) and pauses the base. */
export default function MapPage(dashboard: Dashboard) {
  const { api, token, work, status, observedAt } = dashboard;
  const [reply, setReply] = useState<ArchitectureReply | null>(null);
  const [error, setError] = useState('');
  const initial = mapFocus();
  const [zoom, setZoom] = useState<MapZoom>(initial.zoom);
  const [selection, setSelection] = useState<MapSelection>(initial.selection);
  const [source, setSource] = useState<{ path: string; revision: string; text: string } | null>(null);
  // GY-4979: who is changing which building, read live; it never touches the layout, zoom or selection.
  const [overlays, setOverlays] = useState<Overlays | null>(null);
  const [overlaysError, setOverlaysError] = useState('');
  const [waiting, setWaiting] = useState(false);
  const [notMoving, setNotMoving] = useState<{ key: string; ageMs: number }[]>([]);
  const [closed, setClosed] = useState<Work[] | null>(null);
  const line = useMemo(() => closed && [...work, ...closed.filter(item => !work.some(open => open.id === item.id))], [work, closed]);
  const [openAsk, setOpenAsk] = useState<AskView | null>(null);
  const [investigating, setInvestigating] = useState<string | null>(null);
  const [investigateError, setInvestigateError] = useState('');
  // GY-5118: the viewer's theme and view. Null until the control plane answers, so the scene is built once, in the right look.
  const [preference, setPreference] = useState<MapPreference | null>(null);
  const [saveError, setSaveError] = useState('');
  const [paused, setPaused] = useState(false);
  // GY-5118: each save waits for the one before it, so two quick choices are kept in the order made and the last one is what survives.
  const saving = useRef<Promise<unknown>>(Promise.resolve());
  const [reduced, setReduced] = useState(() => typeof matchMedia !== 'undefined' && matchMedia('(prefers-reduced-motion: reduce)').matches);
  // The device's setting is followed live: turned on while the Map is open, the base stops at once, as the stylesheet's own animations do.
  useEffect(() => {
    if (typeof matchMedia === 'undefined') return;
    const query = matchMedia('(prefers-reduced-motion: reduce)');
    const follow = (event: MediaQueryListEvent) => setReduced(event.matches);
    query.addEventListener('change', follow);
    return () => query.removeEventListener('change', follow);
  }, []);

  // The choice is read once per sign-in, never on the poll, so a slow answer can never undo a choice just made.
  useEffect(() => {
    let active = true;
    void api('map-preferences').then(
      (body: unknown) => { if (active) setPreference(mapPreferenceSchema.safeParse(body).data ?? { ...DEFAULT_MAP_PREFERENCE }); },
      () => { if (active) { setPreference({ ...DEFAULT_MAP_PREFERENCE }); setSaveError('Your saved look could not be read, so the default is shown. Choose a look to save it.'); } });
    return () => { active = false; };
  }, [api]);

  /** Show the choice at once and keep it for the viewer; one line says so when it could not be kept. */
  const choose = (next: MapPreference) => {
    setPreference(next);
    setSaveError('');
    // A viewer's look lasts this visit; a tokenless owner (GY-5349) keeps theirs as a signed-in session does.
    if (!keepsMapLook(token, status?.actor?.role)) return;
    const save = saving.current.then(() => api('map-preferences', next));
    // A save that lands clears an earlier one's notice; the last choice's own answer is the one left showing.
    saving.current = save.then(() => setSaveError(''), () => setSaveError('Your choice could not be saved, so it lasts this visit only. Choose it again to retry.'));
  };

  // GY-5166: each read is asked again 5 seconds after its last run began, never on top of one still waiting (web/poll),
  // so a busy control plane is not buried under the reads queued behind the first; each read's wait and failure show on the page.
  useEffect(() => {
    let active = true;
    const read = <T,>(path: string, keep: (body: T) => void, fail: (message: string) => void = () => {}, waitFor: (value: boolean) => void = () => {}) => () =>
      mapRead<T>(api, path, value => { if (active) waitFor(value); }).then(
        body => { if (active) keep(body); },
        (err: Error) => { if (active) fail(err.message); },
      );
    const map = poll(read<ArchitectureReply>('architecture', body => { if (body && !Array.isArray(body) && typeof body === 'object') { setReply(body); setError(''); } },
      message => setError(`The map could not be read (${message}); it retries every 5 seconds.`), setWaiting), 5000);
    const who = poll(read<Overlays>('architecture/overlays', body => {
      if (body && Array.isArray(body.figures) && Array.isArray(body.lobby) && Array.isArray(body.changed) && Array.isArray(body.buildings)) setOverlays(body);
      setOverlaysError('');
    }, message => setOverlaysError(`Who is working could not be read (${message}); it retries every 5 seconds.`)), 5000);
    const stuck = poll(read<{ notMoving?: { key: string; ageMs: number }[] }>('not-moving', body => setNotMoving(Array.isArray(body?.notMoving) ? body.notMoving : [])), 5000);
    return () => { active = false; map.stop(); who.stop(); stuck.stop(); };
  }, [api]);

  // The dashboard's snapshot holds open items; the week's deliveries are read beside it whenever the delivered count moves, so a merge and the factory's Gate and Live counts show here without polling closed work when nothing has merged.
  useEffect(() => {
    if (dashboard.counts?.delivered === 0) { setClosed([]); return; }
    let active = true;
    void api(`work-snapshot?view=closed&after=${encodeURIComponent(new Date(Date.now() - 7 * 24 * 3_600_000).toISOString())}`).then(
      (body: { work?: Work[] }) => { if (active) setClosed(Array.isArray(body?.work) ? body.work : []); },
      (err: Error & { status?: number }) => { if (active && err.status === 403) dashboard.setError(err.message); },
    );
    return () => { active = false; };
  }, [api, dashboard.counts?.delivered]);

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

  const go = (nextZoom: MapZoom, nextSelection: MapSelection) => {
    setZoom(nextZoom);
    setSelection(nextSelection);
    setSource(null);
    setOpenAsk(null);
    setInvestigateError('');
    if (typeof history !== 'undefined') history.replaceState(null, '', `${location.pathname}${location.search}${mapHash(nextZoom, nextSelection)}`);
  };

  const openSource = (path: string, revision?: string) => {
    const targetRev = revision ?? reply?.shown ?? '';
    setSource({ path, revision: targetRev, text: 'Reading…' });
    void api(`architecture/blob?revision=${targetRev}&path=${encodeURIComponent(path)}`).then(
      (body: { text: string }) => setSource({ path, revision: targetRev, text: body.text }),
      (err: Error) => setSource({ path, revision: targetRev, text: err.message }));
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

  // Until the viewer's choice is known there is nothing to draw in it: the page says it is reading.
  if (!preference) return <div className="map-page" data-map-page aria-busy="true"><PageHeader title="Map" fact="Reading the map…"/></div>;
  const { theme, view } = preference;

  return <MapView
    reply={reply}
    error={error}
    waiting={waiting}
    overlays={overlays}
    overlaysError={overlaysError}
    zoom={zoom}
    selection={selection}
    work={line ?? work}
    mergesKnown={!!line}
    live={status?.live}
    observedAt={observedAt}
    notMoving={notMoving}
    gate={status?.deliveryStatus?.check ?? null}
    gateMerges={status?.gateMerges ?? []}
    readTraced={id => Promise.all([api(`work/${encodeURIComponent(id)}`), api(`work/${encodeURIComponent(id)}/timings`)])
      .then(([item, timings]: [Work, { releasedAt?: string | null }]) => ({ item, releasedAt: timings?.releasedAt ?? null }))}
    canInvestigate={status?.actor?.role !== 'reader' && status?.actor?.role !== 'reporter'}
    source={source}
    openAsk={openAsk}
    investigating={investigating}
    investigateError={investigateError}
    theme={theme}
    view={view}
    motion={!reduced && !paused}
    reduced={reduced}
    saveError={saveError}
    onPreference={choose}
    onPause={() => setPaused(current => !current)}
    onNavigate={go}
    onSource={openSource}
    onInvestigate={investigate}
    // Ask opens an investigation's summary on its link, and Ask again closes it.
    onAsk={ask => setOpenAsk(open => open?.id === ask.id ? null : ask)}
  />;
}
