// Concern: GY-5267 — after deploys that changed web/, the loop launches the QA walk of the live
// dashboard (src/qa-walk.ts), at most once an hour: deploys inside the hour after a walk are coalesced
// into the next one, which opens every page they changed. The served commit is read as the goal review reads it.
import type { Cycle } from './cycle.js';
import { changedRoutes, qaWalkIntervalMs, walkPages } from '../model/qa-walk.js';

let running = false;

/** Launches the QA walk this cycle owes, beside the cycle; answers the launched run. */
export async function qaWalkStep(cycle: Pick<Cycle, 'config' | 'state' | 'effects' | 'snapshot' | 'clock' | 'log'>): Promise<Promise<unknown>[]> {
  const { config, state, effects, snapshot, clock, log } = cycle;
  const reads = effects.mergeWriter, launch = effects.qaWalk;
  if (config.forPerson || !launch || !reads?.git) return [];
  const cursor = state.qaWalk, before = JSON.stringify(cursor);
  const served = (await reads.serveRecord?.().catch(() => null))?.commit ?? (await Promise.resolve(effects.servingCommit?.()).catch(() => null)) ?? null;
  if (served && served !== cursor.served) {
    // The first served commit the loop reads is where it starts; a checkout that has not fetched a deploy reads it again next cycle.
    const changed = cursor.served ? await reads.git(['diff', '--name-only', `${cursor.served}..${served}`, '--', 'web/']).catch(() => null) : '';
    if (changed !== null) {
      const files = changed.split('\n').map(line => line.trim()).filter(Boolean);
      if (files.length) { cursor.since ??= cursor.served; cursor.pages = [...new Set([...cursor.pages, ...changedRoutes(files)])]; cursor.owed = true; }
      cursor.served = served;
    }
  }
  if (JSON.stringify(cursor) !== before) await effects.persist(state);
  if (!cursor.owed || running || (cursor.lastAt && clock - Date.parse(cursor.lastAt) < qaWalkIntervalMs) || !cursor.served) return [];
  const sha = cursor.served, pages = walkPages(cursor.pages, cursor.walks);
  const deployed = new Set((await reads.git(['rev-list', `${cursor.since}..${sha}`]).catch(() => '')).split('\n').map(line => line.trim()).filter(Boolean));
  const items = snapshot.work.filter(item => item.delivery?.mergeSha && deployed.has(item.delivery.mergeSha));
  Object.assign(cursor, { owed: false, pages: [], since: null, lastAt: new Date(clock).toISOString(), walks: cursor.walks + 1 });
  await effects.persist(state);
  running = true;
  log(`[mainworks-master] cycle ${state.cycle}: QA walk of ${sha.slice(0, 12)} launched on ${pages.join(', ')}`);
  return [Promise.resolve().then(() => launch({ sha, pages, items, work: snapshot.work }))
    .then(result => log(`[mainworks-master] QA walk of ${sha.slice(0, 12)}: ${result.defects.length} defect(s), filed ${result.filed.join(', ') || 'none'}, noted on ${result.noted.join(', ') || 'none'}, refused ${result.refused.length} write(s)`))
    .catch(error => log(`[mainworks-master] QA walk of ${sha.slice(0, 12)} failed: ${error instanceof Error ? error.message : String(error)}`))
    .finally(() => { running = false; })];
}
