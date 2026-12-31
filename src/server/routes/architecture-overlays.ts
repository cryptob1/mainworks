import { z } from 'zod';
import { demand, type Work } from '../../model.js';
import { sessionObservationFreshMs, sessionView } from '../../model/session-state.js';
import { defineRoutes, parseJson, Sent, type Services } from '../routes.js';
import { countedServing, liveRelease } from '../../deploy-watch.js';
import { architectureOverlays } from '../../architecture/overlays.js';
import { architectureMap } from '../architecture-shown.js';

const overlaySchema = z.object({
  work: z.string().min(1).max(80), key: z.string().min(1).max(80), host: z.string().min(1).max(200),
  paths: z.array(z.string().max(1000)).max(500), components: z.array(z.object({ id: z.string().min(1).max(200), name: z.string().min(1).max(300) }).strict()).max(200),
}).strict();
const postSchema = z.object({ repository: z.string().min(1).max(200), host: z.string().min(1).max(200), overlays: z.array(overlaySchema).max(500) }).strict();
type Overlay = z.infer<typeof overlaySchema> & { at: string };

/**
 * Digest of every work item (open and done, without opening any document) and active overlays in one
 * query, so writes to done items (delivery.mergeSha, observation.files, closure) invalidate both the
 * cached fleet/documents and the cached overlay response.
 */
const overlayStampSql = `SELECT
  count(*) || '|' || coalesce(sum(number), 0) || '|' || coalesce(sum(xmin::text::bigint), 0) || '|' || coalesce(max(xmin::text::bigint), 0) AS work_stamp,
  (SELECT count(*) || '|' || md5(COALESCE(string_agg(id || ':' || xmin::text, ',' ORDER BY id), ''))
   FROM loop_state WHERE scope = 'architecture' AND kind = 'overlay') AS overlay_stamp
FROM work_items`;
type FleetEntry = { stamp: string; fleet: Work[]; documents: Map<string, Work | undefined> };
const fleets = new WeakMap<Services, FleetEntry>();
type OverlayCacheEntry = { key: string; graph: unknown; body: string; cachedAt: number; validUntil: number };
const cachedResponses = new WeakMap<Services, Map<string, OverlayCacheEntry>>();

/**
 * GY-5659: the fleet the overlays read places, reread only when a work item changed (store.fleet() over the live
 * install's thousands of items took most of a second).
 */
async function fleetFor(services: Services, stamp: string): Promise<FleetEntry> {
  const hit = fleets.get(services);
  if (hit?.stamp === stamp) return hit;
  const entry = { stamp, fleet: await services.engine.store.fleet(), documents: new Map<string, Work | undefined>() };
  fleets.set(services, entry);
  return entry;
}

/**
 * GY-4976: where each in-flight item stands on the architecture map. The loop posts the paths the
 * live attempt worktrees on its host changed, with the components they fall in; an item whose
 * worktree no loop reads, or that changed nothing yet, waits in the lobby with the reason.
 * GY-4979: the read also places every agent at work on the graph the map shows (figures, lobby, and
 * the merged items the served revision does not contain yet).
 */
export const architectureOverlayRoutes = defineRoutes('architecture-overlays', [
  {
    method: 'POST', path: '/api/architecture/overlays',
    async handle(context) {
      const { actor, services } = context;
      demand(actor.role === 'coordinator' || actor.role === 'admin', 'Overlays are posted by the loop (a coordinator identity)', 403);
      const body = postSchema.parse(await parseJson(context, 4_000_000));
      const at = new Date().toISOString();
      await services.engine.store.transaction(async db => {
        await db.query(`DELETE FROM loop_state WHERE scope='architecture' AND kind='overlay' AND data->>'host' = $1`, [body.host]);
        for (const overlay of body.overlays) await db.query(`INSERT INTO loop_state(scope,kind,id,data) VALUES('architecture','overlay',$1,$2)
          ON CONFLICT(scope,kind,id) DO UPDATE SET data=EXCLUDED.data`, [overlay.work, JSON.stringify({ ...overlay, at })]);
      }, { coordinationLock: false });
      return { recorded: body.overlays.length };
    },
  },
  {
    method: 'GET', path: '/api/architecture/overlays',
    async handle({ res, actor, services, operatorVisible }) {
      const now = Date.now();
      const [{ shown: { servingRoot, read, serving, graph } }, stampResult] = await Promise.all([
        architectureMap(services, services.repository),
        services.engine.store.pool.query(overlayStampSql),
      ]);
      const { work_stamp: workStamp, overlay_stamp: overlayStamp } = stampResult.rows[0] as { work_stamp: string; overlay_stamp: string };
      // GY-5428: counted from the commit Delivery counts 'awaiting release' from, as /api/status counts it.
      const counted = graph && servingRoot && read ? await countedServing(servingRoot, serving?.commit ?? null, now) : null;
      const scopeKey = actor.role === 'operator-agent' ? JSON.stringify([actor.id, (actor as { scope?: unknown }).scope ?? null]) : '*';
      const cacheKey = JSON.stringify([workStamp, overlayStamp, serving?.commit ?? null, serving?.main ?? null, counted, graph?.revision ?? null]);
      const scoped = cachedResponses.get(services) ?? new Map<string, OverlayCacheEntry>();
      cachedResponses.set(services, scoped);
      const hit = scoped.get(scopeKey);
      if (hit && hit.key === cacheKey && hit.graph === graph && now >= hit.cachedAt && now < hit.validUntil) {
        res.writeHead(200, { 'Content-Type': 'application/json' }).end(hit.body);
        return Sent;
      }
      const [{ fleet, documents }, overlays] = await Promise.all([
        fleetFor(services, workStamp),
        services.engine.store.pool.query(`SELECT data FROM loop_state WHERE scope='architecture' AND kind='overlay'`),
      ]);
      const rows = overlays.rows.map(row => row.data as Overlay);
      const byWork = new Map(rows.map(row => [row.work, row]));
      const work = operatorVisible(fleet);
      const nowDate = new Date(now);
      let validUntil = now + 5_000;
      for (const item of work) {
        if (item.stage === 'done') continue;
        if (item.lease) {
          const expires = Date.parse(item.lease.expiresAt);
          if (expires > now && expires < validUntil) validUntil = expires;
        }
        for (const handle of item.sessions ?? []) {
          if (handle.kind !== 'review' && handle.kind !== 'proof') continue;
          const view = sessionView(handle, nowDate);
          if (!view.live || !view.seenAt) continue;
          const at = Date.parse(view.seenAt);
          if (Number.isFinite(at)) validUntil = Math.min(validUntil, at + sessionObservationFreshMs + 1);
        }
      }
      const items = work.filter(item => item.stage !== 'done' && item.lease && Date.parse(item.lease.expiresAt) > now).map(item => {
        const overlay = byWork.get(item.id), space = item.workspaces?.find(entry => entry.epoch === item.lease!.epoch);
        const lobby = overlay?.components.length ? null
          : overlay?.paths.length ? 'Its changes touch no mapped component yet'
          : overlay ? 'Its worktree has no changes yet'
          : space ? `No files observed: no loop has read its worktree on ${space.host}`
          : 'No files observed: it has not registered a worktree yet';
        return { id: item.id, key: item.key, title: item.title, host: overlay?.host ?? space?.host ?? null, components: overlay?.components ?? [], paths: overlay?.paths ?? [], observedAt: overlay?.at ?? null, lobby };
      });
      const reading = new Map(items.map(({ id, ...item }) => [id, item]));
      const live = graph && servingRoot && read ? await liveRelease(servingRoot, counted, serving?.main ?? null, work, read, { now }) : null;
      const merged = (await Promise.all((live?.waiting ?? []).map(async key => documents.get(key) ?? documents.set(key, await services.engine.store.workDocument(key)).get(key))))
        .filter((item): item is Work => !!item);
      const map = graph ? architectureOverlays({
        document: graph, work, merged, now: nowDate,
        nameOf: id => services.principals.find(({ actor }) => actor.id === id)?.actor.displayName ?? id,
        worktree: id => reading.get(id),
      }) : { revision: null, buildings: [], figures: [], lobby: [], changed: [] };
      const body = JSON.stringify({ repository: services.repository, items: [...reading.values()], ...map });
      if (scoped.size >= 64) scoped.clear();
      scoped.set(scopeKey, { key: cacheKey, graph, body, cachedAt: now, validUntil });
      res.writeHead(200, { 'Content-Type': 'application/json' }).end(body);
      return Sent;
    },
  },
]);
