import { readFileSync } from 'node:fs';
import { join } from 'node:path';
import { z } from 'zod';
import { defineRoutes, parseJson, type Services } from '../routes.js';
import { demand } from '../../model.js';
import { mainworksRepository } from '../../scenarios.js';
import { servingReport } from '../../deploy-watch.js';
import { stateDirectory } from '../../install/layout.js';
import { servingCheckout } from './status.js';
import type { ArchitectureDocument } from '../../architecture/extract.js';
import { knowledgeAt } from '../../architecture/knowledge.js';
import { investigate, listRulings, readRulings } from '../architecture-rulings.js';

// GY-4975: architecture graphs keyed by (repository, revision), joined to what serves. The map shows the
// served revision's graph, else its nearest ancestor's with the served revision named as pending.
// GY-5109: what it answers is that graph as the knowledge base — its components in their districts and
// its links with the rulings applied — the one read the Map and the agents share.

const sha = z.string().regex(/^[0-9a-f]{40}$/);
const postSchema = z.object({
  repository: z.string().regex(/^[\w.-]+\/[\w.-]+$/),
  revision: sha.optional(),
  document: z.object({ schema: z.literal('mainworks.architecture/1'), components: z.array(z.object({ id: z.string(), name: z.string(), paths: z.array(z.string()) }).passthrough()) }).passthrough().optional(),
  sameAs: sha.optional(),
  /** GY-4976: a loop pass that met its read bound: how far the first extraction has read; nothing is stored. */
  partial: z.literal(true).optional(),
  counts: z.object({ blobs: z.number().int().min(0), read: z.number().int().min(0), remaining: z.number().int().min(0) }).strict().optional(),
  /** GY-5057: the loop's last read failure for this repository, shown until a graph or partial pass succeeds. */
  error: z.string().min(1).max(2000).optional(),
  /** GY-5121: ISO timestamp when the loop will retry a failed knowledge build. */
  nextRetryAt: z.string().datetime().optional(),
}).refine(
  body => [body.document, body.sameAs, body.partial, body.error].filter(Boolean).length === 1
    && !body.partial === !body.counts
    && (body.error !== undefined || body.revision !== undefined)
    && (!body.nextRetryAt || body.error !== undefined),
  'Send one of document, sameAs, partial with counts (with revision), or error',
);

/** How far back from the served revision the map looks for a stored graph. */
const ancestorWindow = 1000;
const sameRepository = (a: string, b: string) => a.toLowerCase() === b.toLowerCase();
const defaultEmptyReason = 'The map appears here once the main branch has been read.';
const readFailedEmptyReason = 'Could not read the main branch — check that main exists and the loop can fetch it.';

/** The serve history's last commit other than `served` — a rollback when `served` is its ancestor. */
function previousServed(root: string, served: string): string | null {
  let lines: string[];
  try { lines = readFileSync(join(stateDirectory(root), 'serve-history.jsonl'), 'utf8').split('\n'); } catch { return null; }
  for (const line of lines.reverse()) {
    try { const commit = (JSON.parse(line) as { commit?: unknown }).commit; if (typeof commit === 'string' && commit !== served) return commit; } catch { /* blank or malformed */ }
  }
  return null;
}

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
  let row: { revision: string; document: ArchitectureDocument | null; same_as: string | null } | undefined;
  let ancestors: string[] = [];
  if (target && read) {
    ancestors = (await read(['rev-list', `--max-count=${ancestorWindow}`, target]).catch(() => '')).split('\n').map(line => line.trim()).filter(Boolean);
    if (ancestors.length) {
      const rows = (await pool.query('SELECT revision, document, same_as FROM architecture_graphs WHERE repository = $1 AND revision = ANY($2)', [repository, ancestors])).rows;
      const byRevision = new Map(rows.map(entry => [entry.revision, entry]));
      row = ancestors.map(revision => byRevision.get(revision)).find(Boolean);
    }
  }
  if (!row && (!served || !ancestors.length)) {
    row = (await pool.query('SELECT revision, document, same_as FROM architecture_graphs WHERE repository = $1 ORDER BY created_at DESC LIMIT 1', [repository])).rows[0];
  }
  const graph: ArchitectureDocument | null = row ? row.document ?? (await pool.query('SELECT document FROM architecture_graphs WHERE repository = $1 AND revision = $2', [repository, row.same_as])).rows[0]?.document ?? null : null;
  return { own, servingRoot, read, serving, served, target, ancestors, row, graph };
}

export const architectureRoutes = defineRoutes('architecture', [
  { method: 'POST', path: '/api/architecture/graphs', async handle(context) {
    const { actor, services } = context;
    demand(actor.role === 'operator-agent' || actor.role === 'coordinator' || actor.role === 'admin', 'Architecture graphs are posted by the loop', 403);
    const body = postSchema.parse(await parseJson(context, 64_000_000));
    const pool = services.engine.store.pool;
    if (body.error) {
      await pool.query(
        `INSERT INTO loop_state(scope, kind, id, data) VALUES ('architecture', 'error', $1, $2::jsonb)
         ON CONFLICT (scope, kind, id) DO UPDATE SET data = EXCLUDED.data`,
        [body.repository.toLowerCase(), JSON.stringify({
          repository: body.repository,
          revision: body.revision ?? null,
          error: body.error,
          nextRetryAt: body.nextRetryAt ?? null,
          at: new Date().toISOString(),
        })],
      );
      await pool.query("DELETE FROM loop_state WHERE scope = 'architecture' AND kind = 'progress' AND id = $1", [body.repository.toLowerCase()]);
      return { repository: body.repository, revision: body.revision ?? null, stored: false, error: body.error, nextRetryAt: body.nextRetryAt ?? null };
    }
    const revision = body.revision!;
    if (body.partial) {
      await pool.query(
        `INSERT INTO loop_state(scope, kind, id, data) VALUES ('architecture', 'progress', $1, $2::jsonb)
         ON CONFLICT (scope, kind, id) DO UPDATE SET data = EXCLUDED.data`,
        [body.repository.toLowerCase(), JSON.stringify({
          repository: body.repository,
          revision,
          ...body.counts!,
          at: new Date().toISOString(),
        })],
      );
      await pool.query("DELETE FROM loop_state WHERE scope = 'architecture' AND kind = 'error' AND id = $1", [body.repository.toLowerCase()]);
      return { repository: body.repository, revision, stored: false, partial: true, counts: body.counts };
    }
    let sameAs = body.sameAs ?? null;
    if (sameAs) {
      const target = (await pool.query('SELECT same_as FROM architecture_graphs WHERE repository = $1 AND revision = $2', [body.repository, sameAs])).rows[0];
      demand(target, `No graph is stored for ${sameAs.slice(0, 12)}; post its document first`, 409);
      sameAs = target.same_as ?? sameAs;
    }
    const inserted = await pool.query(`INSERT INTO architecture_graphs(repository, revision, document, same_as) VALUES ($1, $2, $3, $4)
      ON CONFLICT (repository, revision) DO NOTHING RETURNING revision`, [body.repository, revision, body.document ? JSON.stringify(body.document) : null, sameAs]);
    await pool.query("DELETE FROM loop_state WHERE scope = 'architecture' AND kind IN ('error', 'progress') AND id = $1", [body.repository.toLowerCase()]);
    if (inserted.rowCount && body.document) {
      const components = body.document.components;
      await pool.query(`INSERT INTO architecture_components(repository, id, name, roots, first_revision, last_revision)
        SELECT $1, c.id, c.name, c.roots, $2, $2 FROM jsonb_to_recordset($3::jsonb) AS c(id text, name text, roots jsonb)
        ON CONFLICT (repository, id) DO UPDATE SET name = EXCLUDED.name, roots = EXCLUDED.roots, last_revision = EXCLUDED.last_revision`,
      [body.repository, revision, JSON.stringify(components.map(component => ({ id: component.id, name: component.name, roots: component.paths })))]);
    }
    return { repository: body.repository, revision, stored: inserted.rowCount === 1 };
  } },
  { method: 'GET', path: '/api/architecture', async handle({ url, services }) {
    const repository = url.searchParams.get('repository') || services.repository;
    const { servingRoot, read, serving, served, target, ancestors, row, graph } = await shownArchitecture(services, repository);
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
    const previous = served && servingRoot ? previousServed(servingRoot, served) : null;
    const rolledBackFrom = previous && read && await read(['merge-base', '--is-ancestor', served!, previous]).then(() => true, () => false) ? previous : null;
    const { rulings, asks } = await readRulings(services, repository);
    const inAncestors = !!row && ancestors.includes(row.revision);
    return {
      repository, main: serving?.main ?? null, served, shown: row?.revision ?? null,
      pending: row && target && row.revision !== target && (served || inAncestors) ? target : null, rolledBackFrom,
      sameAs: row?.same_as ?? null,
      knowledge: graph ? knowledgeAt(graph, rulings, asks) : null,
      progress,
      readError,
      nextRetryAt,
      emptyReason: graph ? null : (readError ? readFailedEmptyReason : defaultEmptyReason),
    };
  } },
  // GY-4980: rulings on inferred links, and the Investigate control / loop pass that files read-only asks.
  { method: 'GET', path: '/api/architecture/rulings', async handle({ services, actor, url }) {
    return listRulings(services, actor, url.searchParams.get('repository') ?? services.repository);
  } },
  { method: 'POST', path: '/api/architecture/investigate', async handle(context) {
    return investigate(context.services, context.actor, await parseJson(context, 8_000_000));
  } },
  // A file at a revision, read from the served checkout, so the map can open a link's evidence.
  { method: 'GET', path: '/api/architecture/blob', async handle({ url, services }) {
    const revision = sha.parse(url.searchParams.get('revision'));
    const path = z.string().min(1).parse(url.searchParams.get('path'));
    const repository = url.searchParams.get('repository') || services.repository;
    demand(sameRepository(repository, services.repository), `Only ${services.repository}'s files are readable here`, 404);
    const { read } = servingCheckout(services.engine);
    demand(read, 'No checkout to read from', 404);
    const text = await read!(['show', `${revision}:${path}`]).catch(() => null);
    demand(text !== null, `${path} is not in ${revision.slice(0, 12)}`, 404);
    return { repository, revision, path, text };
  } },
]);
