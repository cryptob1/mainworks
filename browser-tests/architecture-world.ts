import { randomUUID } from 'node:crypto';
import { writeFile, mkdir } from 'node:fs/promises';
import { dirname, join } from 'node:path';
import type { BrowserContext } from '@playwright/test';
import { adminToken, git, pipelineWorld, type World } from '../tests/helpers/pipeline-world';
import { pointRepositoryRoot } from '../tests/helpers/repository-root';
import type { Principal, Work } from '../src/model';
import { extractArchitecture } from '../src/architecture/extract';

// GY-4979: the Map's browser world, with agents at work. A real plane over a real checkout (pipeline-world):
// every item is a real commit submitted and observed from the checkout, claimed by named accounts,
// with the loop's session observations recorded through the session command, as the loop records them.

export const operator: Principal = { id: 'operator', role: 'admin' };
const coordinator: Principal = { id: 'coordinator', role: 'coordinator' };
export const account = (id: string, displayName: string): Principal => ({ id, role: 'worker', displayName });
export const source = (name: string) => `export const ${name} = '${name}';\n`;
/** Three components: src/store is the largest (4 modules), src/server has 3, src/merge-writer 2. */
const files = {
  'src/store/a.ts': source('a'), 'src/store/b.ts': source('b'), 'src/store/c.ts': source('c'), 'src/store/d.ts': source('d'),
  'src/server/a.ts': source('a'), 'src/server/b.ts': source('b'), 'src/server/c.ts': source('c'),
  'src/merge-writer/a.ts': source('a'), 'src/merge-writer/b.ts': source('b'),
};

export async function architectureWorld(context: BrowserContext, label: string) {
  const world = await pipelineWorld(label, files);
  const restore = pointRepositoryRoot(world.checkout);
  // The loop posts main's graph, as it does after a release; the Map draws it and the overlays stand on it.
  const revision = git(world.checkout, 'rev-parse', 'main');
  const posted = await fetch(`${world.url}/api/architecture/graphs`, { method: 'POST', headers: { Authorization: `Bearer ${adminToken}`, 'Content-Type': 'application/json', 'Idempotency-Key': randomUUID() },
    body: JSON.stringify({ repository: world.config.repository, revision, document: await extractArchitecture({ repo: world.checkout, revision }) }) });
  if (!posted.ok) throw new Error(`posting the graph answered ${posted.status}: ${await posted.text()}`);
  await context.route('**/*', async route => {
    const { pathname, search } = new URL(route.request().url());
    await route.fetch(pathname.startsWith('/api/') ? { url: world.url + pathname + search } : {})
      .then(response => route.fulfill({ response }), () => route.abort('connectionrefused')).catch(() => {});
  });
  const run = (actor: Principal, command: string, item: Work, data: Record<string, unknown>) => world.engine.execute(actor, command as never, item.id, data, randomUUID());
  /** The loop sees `who`'s session on the item working, as its session report records it. */
  const working = async (item: Work, handle: { id: string; kind: 'implementation' | 'review'; principal?: string; head?: string }) =>
    run(coordinator, 'session', item, { ...handle, runtime: 'claude', host: 'fixture', subject: item.title, observed: 'working', observedAt: new Date().toISOString() });
  return {
    world, run,
    /** A submitted item sent back for rework and claimed by `who`, whose implementation session the loop sees working. */
    async reworkedBy(item: Work, who: Principal) {
      await run(operator, 'rework', item, { reason: 'Picked up by another account', previousWorkerStopped: true });
      return this.claimedBy(item, who);
    },
    async claimedBy(item: Work, who: Principal) {
      const claimed = await run(who, 'claim', item, {});
      await run(who, 'session', claimed, { id: `${who.id}:${claimed.epoch}`, kind: 'implementation', epoch: claimed.epoch, runtime: 'claude', host: 'fixture', subject: claimed.title });
      await working(claimed, { id: `${who.id}:${claimed.epoch}`, kind: 'implementation' });
      return claimed;
    },
    /** A claimed item with nothing observed or planned. */
    async unplaced(title: string, who: Principal) {
      let item = await world.engine.execute(operator, 'create', null, { type: 'chore', title, criteria: [{ id: 'AC-1', text: 'Works', proofs: ['unit:declared', 'e2e:fixture'] }] }, randomUUID());
      item = await run(operator, 'ready', item, {});
      return this.claimedBy(item, who);
    },
    /** `who` commits `changes` on the reworked item's branch and submits the head, as `complete` does. */
    async submittedBy(item: Work, who: Principal, changes: Record<string, string>) {
      // A rework continues on the item's linked branch, in a fresh workspace.
      const branch = item.candidate!.branch;
      git(world.checkout, 'checkout', '-q', branch);
      for (const [path, content] of Object.entries(changes)) { await mkdir(dirname(join(world.checkout, path)), { recursive: true }); await writeFile(join(world.checkout, path), content); }
      git(world.checkout, 'add', '-A'); git(world.checkout, 'commit', '-qm', item.title);
      const head = git(world.checkout, 'rev-parse', 'HEAD');
      git(world.checkout, 'checkout', '-q', '--detach');
      await run(who, 'workspace', item, { epoch: item.epoch, host: 'fixture', path: join(world.root, `${branch}-${item.epoch}`), branch });
      return run(who, 'submit', item, { epoch: item.epoch, head });
    },
    /** A reviewer session bound to the item's submitted head, seen working. */
    reviewing: (item: Work) => working(item, { id: `review-${item.key}-${item.candidate!.sha.slice(0, 7)}`, kind: 'review', principal: 'reviewer', head: item.candidate!.sha }),
    async signIn(page: import('@playwright/test').Page) {
      const { code } = await (await fetch(`${world.url}/api/sign-in-links`, { method: 'POST', headers: { Authorization: `Bearer ${adminToken}` } })).json() as { code: string };
      await page.goto(`/#sign-in=${code}&work`);
      await page.getByRole('navigation', { name: 'Main' }).waitFor({ timeout: 15_000 });
      await page.evaluate(() => { location.hash = 'map'; });
      await page.locator('[data-map-canvas]').waitFor({ timeout: 15_000 });
    },
    /** Opens `name`'s building from its map link, which zooms to its district and selects it. */
    async open(page: import('@playwright/test').Page, name: string) {
      const { buildings } = await (await fetch(`${world.url}/api/architecture/overlays`, { headers: { Authorization: `Bearer ${adminToken}` } })).json() as { buildings: { id: string; name: string }[] };
      const id = buildings.find(entry => entry.name === name)!.id;
      await page.evaluate(link => { location.hash = link; }, `map/building/${encodeURIComponent(id)}`);
      await page.locator(`[data-map-panel="building"][data-building="${id}"]`).waitFor({ timeout: 15_000 });
      await page.locator('[data-map-canvas][data-zoom="district"]').waitFor({ timeout: 15_000 });
    },
    close: async () => { await context.unrouteAll(); restore(); await world.close(); },
  };
}
export type ArchitectureWorld = Awaited<ReturnType<typeof architectureWorld>>;
export type { World };
