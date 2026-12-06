import { readFileSync } from 'node:fs';
import { join } from 'node:path';
import { z } from 'zod';
import { defineRoutes, parseJson, type Services } from '../routes.js';
import { demand } from '../../model.js';
import { servingReport } from '../../deploy-watch.js';
import { stateDirectory } from '../../install/layout.js';
import { servingCheckout } from './status.js';
import type { ArchitectureDocument } from '../../architecture/extract.js';
import { applyRulings } from '../../architecture/rulings.js';
import { investigate, listRulings, readRulings } from '../architecture-rulings.js';

// GY-4975: architecture graphs keyed by (repository, revision), joined to what serves. The map shows the
// served revision's graph, else its nearest ancestor's with the served revision named as pending.

const sha = z.string().regex(/^[0-9a-f]{40}$/);
const postSchema = z.object({
  repository: z.string().regex(/^[\w.-]+\/[\w.-]+$/),
  revision: sha,
  document: z.object({ schema: z.literal('mainworks.architecture/1'), components: z.array(z.object({ id: z.string(), name: z.string(), paths: z.array(z.string()) }).passthrough()) }).passthrough().optional(),
  sameAs: sha.optional(),
  /** GY-4976: a loop pass that met its read bound: how far the first extraction has read; nothing is stored. */
  partial: z.literal(true).optional(),
  counts: z.object({ blobs: z.number().int().min(0), read: z.number().int().min(0), remaining: z.number().int().min(0) }).strict().optional(),
}).refine(body => [body.document, body.sameAs, body.partial].filter(Boolean).length === 1 && !body.partial === !body.counts, 'Send one of document, sameAs, or partial with counts');

/** How far back from the served revision the map looks for a stored graph. */
const ancestorWindow = 1000;
const sameRepository = (a: string, b: string) => a.toLowerCase() === b.toLowerCase();

/** The serve history's last commit other than `served` — a rollback when `served` is its ancestor. */
function previousServed(root: string, served: string): string | null {
  let lines: string[];
  try { lines = readFileSync(join(stateDirectory(root), 'serve-history.jsonl'), 'utf8').split('\n'); } catch { return null; }
  for (const line of lines.reverse()) {
    try { const commit = (JSON.parse(line) as { commit?: unknown }).commit; if (typeof commit === 'string' && commit !== served) return commit; } catch { /* blank or malformed */ }
  }
  return null;
}

/** What serves and the graph the map shows for it: the served revision's, else its nearest stored ancestor's. GY-4979's overlays draw on the same graph. */
export async function shownArchitecture(services: Services, repository: string) {
  const { engine } = services;
  const own = sameRepository(repository, services.repository);
  const { servingRoot, read } = servingCheckout(engine);
  const serving = own ? await servingReport(servingRoot, repository, engine.baseBranch, read && (async args => (await read(args)).trim())) : null;
  const watched = own ? services.production?.status() : null;
  const served = serving?.commit ?? (watched?.observedAt && !watched.error ? watched.serving ?? null : null);
  const pool = engine.store.pool;
  let row: { revision: string; document: ArchitectureDocument | null; same_as: string | null } | undefined;
  if (served && read) {
    const ancestors = (await read(['rev-list', `--max-count=${ancestorWindow}`, served]).catch(() => '')).split('\n').map(line => line.trim()).filter(Boolean);
    const rows = (await pool.query('SELECT revision, document, same_as FROM architecture_graphs WHERE repository = $1 AND revision = ANY($2)', [repository, ancestors])).rows;
    const byRevision = new Map(rows.map(entry => [entry.revision, entry]));
    row = ancestors.map(revision => byRevision.get(revision)).find(Boolean);
  } else {
    row = (await pool.query('SELECT revision, document, same_as FROM architecture_graphs WHERE repository = $1 ORDER BY created_at DESC LIMIT 1', [repository])).rows[0];
  }
  const graph: ArchitectureDocument | null = row ? row.document ?? (await pool.query('SELECT document FROM architecture_graphs WHERE repository = $1 AND revision = $2', [repository, row.same_as])).rows[0]?.document ?? null : null;
  return { servingRoot, read, serving, served, row, graph };
}

export const architectureRoutes = defineRoutes('architecture', [
  { method: 'POST', path: '/api/architecture/graphs', async handle(context) {
    const { actor, services } = context;
    demand(actor.role === 'operator-agent' || actor.role === 'coordinator' || actor.role === 'admin', 'Architecture graphs are posted by the loop', 403);
    const body = postSchema.parse(await parseJson(context, 64_000_000));
    if (body.partial) return { repository: body.repository, revision: body.revision, stored: false, partial: true, counts: body.counts };
    const pool = services.engine.store.pool;
    let sameAs = body.sameAs ?? null;
    if (sameAs) {
      const target = (await pool.query('SELECT same_as FROM architecture_graphs WHERE repository = $1 AND revision = $2', [body.repository, sameAs])).rows[0];
      demand(target, `No graph is stored for ${sameAs.slice(0, 12)}; post its document first`, 409);
      sameAs = target.same_as ?? sameAs;
    }
    const inserted = await pool.query(`INSERT INTO architecture_graphs(repository, revision, document, same_as) VALUES ($1, $2, $3, $4)
      ON CONFLICT (repository, revision) DO NOTHING RETURNING revision`, [body.repository, body.revision, body.document ? JSON.stringify(body.document) : null, sameAs]);
    if (inserted.rowCount && body.document) {
      const components = body.document.components;
      await pool.query(`INSERT INTO architecture_components(repository, id, name, roots, first_revision, last_revision)
        SELECT $1, c.id, c.name, c.roots, $2, $2 FROM jsonb_to_recordset($3::jsonb) AS c(id text, name text, roots jsonb)
        ON CONFLICT (repository, id) DO UPDATE SET name = EXCLUDED.name, roots = EXCLUDED.roots, last_revision = EXCLUDED.last_revision`,
      [body.repository, body.revision, JSON.stringify(components.map(component => ({ id: component.id, name: component.name, roots: component.paths })))]);
    }
    return { repository: body.repository, revision: body.revision, stored: inserted.rowCount === 1 };
  } },
  { method: 'GET', path: '/api/architecture', async handle({ url, services }) {
    const repository = url.searchParams.get('repository') || services.repository;
    const { servingRoot, read, serving, served, row, graph } = await shownArchitecture(services, repository);
    const previous = served && servingRoot ? previousServed(servingRoot, served) : null;
    const rolledBackFrom = previous && read && await read(['merge-base', '--is-ancestor', served!, previous]).then(() => true, () => false) ? previous : null;
    const { rulings, asks } = await readRulings(services, repository);
    return {
      repository, main: serving?.main ?? null, served, shown: row?.revision ?? null,
      pending: served && row?.revision !== served ? served : null, rolledBackFrom,
      sameAs: row?.same_as ?? null, graph, rulings, asks,
      view: graph ? applyRulings(graph, rulings, asks) : null,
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
