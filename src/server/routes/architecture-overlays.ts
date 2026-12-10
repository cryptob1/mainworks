import { z } from 'zod';
import { demand, type Work } from '../../model.js';
import { defineRoutes, parseJson } from '../routes.js';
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
    async handle({ services, operatorVisible }) {
      const now = Date.now();
      const rows = (await services.engine.store.pool.query(`SELECT data FROM loop_state WHERE scope='architecture' AND kind='overlay'`)).rows.map(row => row.data as Overlay);
      const byWork = new Map(rows.map(row => [row.work, row]));
      const work = operatorVisible(await services.engine.store.fleet());
      const items = work.filter(item => item.stage !== 'done' && item.lease && Date.parse(item.lease.expiresAt) > now).map(item => {
        const overlay = byWork.get(item.id), space = item.workspaces?.find(entry => entry.epoch === item.lease!.epoch);
        const lobby = overlay?.components.length ? null
          : overlay?.paths.length ? 'Its changes touch no mapped component yet'
          : overlay ? 'Its worktree has no changes yet'
          : space ? `No files observed: no loop has read its worktree on ${space.host}`
          : 'No files observed: it has not registered a worktree yet';
        return { id: item.id, key: item.key, title: item.title, host: overlay?.host ?? space?.host ?? null, components: overlay?.components ?? [], paths: overlay?.paths ?? [], observedAt: overlay?.at ?? null, lobby };
      });
      const { servingRoot, read, serving, graph } = (await architectureMap(services, services.repository)).shown;
      const reading = new Map(items.map(({ id, ...item }) => [id, item]));
      // GY-5428: counted from the commit Delivery counts 'awaiting release' from, as /api/status counts it.
      const live = graph && servingRoot && read ? await liveRelease(servingRoot, await countedServing(servingRoot, serving?.commit ?? null), serving?.main ?? null, work, read) : null;
      const merged = (await Promise.all((live?.waiting ?? []).map(key => services.engine.store.workDocument(key)))).filter((item): item is Work => !!item);
      const map = graph ? architectureOverlays({
        document: graph, work, merged, now: new Date(now),
        nameOf: id => services.principals.find(({ actor }) => actor.id === id)?.actor.displayName ?? id,
        worktree: id => reading.get(id),
      }) : { revision: null, buildings: [], figures: [], lobby: [], changed: [] };
      return { repository: services.repository, items: [...reading.values()], ...map };
    },
  },
]);
