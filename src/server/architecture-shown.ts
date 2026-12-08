import type { Services } from './routes.js';
import { mainworksRepository } from '../scenarios.js';
import { servingReport } from '../deploy-watch.js';
import type { ArchitectureDocument } from '../architecture/extract.js';
import { knowledgeAt } from '../architecture/knowledge.js';
import { readBriefs, readRulings } from './architecture-rulings.js';
import { servingCheckout } from './serving-checkout.js';

/**
 * GY-5113: what the Map shows and the knowledge base for it, read wherever the Map's knowledge is read —
 * the Map's own routes, and an ask that starts its investigator with the digest `mainworks map` prints.
 * A leaf beside the routes (it imports none), so a route inside the status routes' import cycle reads it too.
 */

/** How far back from the served revision the map looks for a stored graph. */
const ancestorWindow = 1000;
export const sameRepository = (a: string, b: string) => a.toLowerCase() === b.toLowerCase();
const defaultEmptyReason = 'The map appears here once the main branch has been read.';
const readFailedEmptyReason = 'Could not read the main branch — check that main exists and the loop can fetch it.';

/** What serves and the graph stored for it: the served revision's, else its nearest stored ancestor's. GY-4979's overlays draw on the same graph. */
export async function shownArchitecture(services: Services, repository: string) {
  const { engine } = services;
  const own = sameRepository(repository, services.repository);
  const isMainworks = sameRepository(repository, mainworksRepository);
  const { servingRoot, read } = servingCheckout(engine);
  const serving = own ? await servingReport(servingRoot, repository, engine.baseBranch, read && (async args => (await read(args)).trim())) : null;
  // ProductionWatch observes the Mainworks control plane's own release, never another connected repository's.
  const watched = own && isMainworks ? services.production?.status() : null;
  const served = serving?.commit ?? (watched?.observedAt && !watched.error ? watched.serving ?? null : null);
  const target = served ?? serving?.main ?? null;
  const pool = engine.store.pool;
  // GY-5166: pick the graph by revision alone and load only its document; reading every stored document in the window
  // to pick one made each Map read take seconds per few hundred merges, so on the live install it never answered.
  let row: { revision: string; same_as: string | null } | undefined;
  let ancestors: string[] = [];
  if (target && read) {
    ancestors = (await read(['rev-list', `--max-count=${ancestorWindow}`, target]).catch(() => '')).split('\n').map(line => line.trim()).filter(Boolean);
    if (ancestors.length) {
      const rows = (await pool.query('SELECT revision, same_as FROM architecture_graphs WHERE repository = $1 AND revision = ANY($2)', [repository, ancestors])).rows;
      const byRevision = new Map(rows.map(entry => [entry.revision, entry]));
      row = ancestors.map(revision => byRevision.get(revision)).find(Boolean);
    }
  }
  if (!row && (!served || !ancestors.length)) {
    row = (await pool.query('SELECT revision, same_as FROM architecture_graphs WHERE repository = $1 ORDER BY created_at DESC LIMIT 1', [repository])).rows[0];
  }
  const graph: ArchitectureDocument | null = row ? (await pool.query('SELECT document FROM architecture_graphs WHERE repository = $1 AND revision = $2', [repository, row.same_as ?? row.revision])).rows[0]?.document ?? null : null;
  return { own, servingRoot, read, serving, served, target, ancestors, row, graph };
}

/** What serves, the knowledge base for it, and how the loop's last pass went: the whole of the Map's reply that comes from storage. */
export async function shownKnowledge(services: Services, repository: string) {
  const shown = await shownArchitecture(services, repository);
  const { read, graph } = shown;
  const stateRows = (await services.engine.store.pool.query(
    "SELECT kind, data FROM loop_state WHERE scope = 'architecture' AND kind IN ('error', 'progress') AND id = $1",
    [repository.toLowerCase()],
  )).rows as { kind: string; data: Record<string, unknown> }[];
  const errorData = stateRows.find(entry => entry.kind === 'error')?.data;
  const progressData = stateRows.find(entry => entry.kind === 'progress')?.data;
  const readError = typeof errorData?.error === 'string' && errorData.error ? errorData.error : null;
  const nextRetryAt = readError && typeof errorData?.nextRetryAt === 'string' ? errorData.nextRetryAt : null;
  const progress = progressData && typeof progressData.blobs === 'number' && typeof progressData.read === 'number' && typeof progressData.remaining === 'number'
    ? {
        revision: typeof progressData.revision === 'string' ? progressData.revision : null,
        blobs: progressData.blobs,
        read: progressData.read,
        remaining: progressData.remaining,
        at: typeof progressData.at === 'string' ? progressData.at : null,
      }
    : null;
  const [{ rulings, asks }, briefs] = await Promise.all([readRulings(services, repository), readBriefs(services, repository)]);
  const mergesBehind = new Map<string, number>();
  if (graph && read && briefs.length) {
    const staleRevisions = new Set<string>();
    for (const component of graph.components) {
      if (component.fingerprint && briefs.some(entry => entry.component_id === component.id && entry.fingerprint === component.fingerprint)) continue;
      const latest = briefs.find(entry => entry.component_id === component.id);
      if (latest && latest.revision !== graph.revision) staleRevisions.add(latest.revision);
    }
    for (const revision of staleRevisions) {
      const isAncestor = await read(['merge-base', '--is-ancestor', revision, graph.revision]).then(() => true, () => false);
      if (!isAncestor) continue;
      const count = await read(['rev-list', '--first-parent', '--count', `${revision}..${graph.revision}`]).then(out => Number.parseInt(out.trim(), 10), () => Number.NaN);
      if (Number.isFinite(count) && count >= 0) mergesBehind.set(revision, count);
    }
  }
  const knowledge = graph ? knowledgeAt(graph, rulings, asks, briefs, mergesBehind) : null;
  return { ...shown, knowledge, progress, readError, nextRetryAt, emptyReason: graph ? null : (readError ? readFailedEmptyReason : defaultEmptyReason) };
}
