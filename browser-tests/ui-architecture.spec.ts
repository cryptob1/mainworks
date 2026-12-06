import { test, expect, type Page } from '@playwright/test';
import { execFileSync } from 'node:child_process';
import { mkdirSync, writeFileSync } from 'node:fs';
import { join } from 'node:path';
import { temporaryDirectory } from '../tests/helpers/temp-dirs';
import { patchEnv } from '../tests/helpers/env';
import { servingFixture } from '../tests/helpers/architecture-serve';
import { extractArchitecture, type ArchitectureDocument } from '../src/architecture/extract';
import { layoutArchitecture } from '../src/architecture/layout';
import { repositoryPolicyAssignment } from '../src/model-boundary/repository-policy';
import { makeRevisions } from '../fixtures/architecture-world/make-revisions.mjs';
import { openLivePlane, signIn, signInWithLink } from './signed-in';
import { VERIFY_TIMEOUT_MS } from '../web/pages/login';
import { mapFocus, mapHash } from '../web/pages/map';

// e2e:ui-architecture — GY-4978: Map, the seventh shell destination, over a real control plane serving
// the Architecture world fixture through the real serve pass. Campus zoom shows district zones, a
// district's buildings draw at their size class, a building's panel opens its files at the shown
// revision and traces an edge to the other building; the header follows what serves (pending, then
// rollback) keeping zoom and selection; the factory building counts the Work snapshot's items per
// station and a Work item's Map row opens the map. Screenshots at workshop, districts and shrink.

const destinations = ['Overview', 'Work', 'Goals', 'Delivery', 'Map', 'Lead', 'Settings'] as const;
const shots = 'test-results/screenshots/ui-architecture';
const repository = 'fixture/shop';
const principals = [
  { id: 'operator', displayName: 'Avery', role: 'admin', sessionKind: 'human', token: 'test-human-operator' },
  { id: 'viewer', displayName: 'Vic', role: 'reader', sessionKind: 'human', token: 'test-viewer' },
  { id: 'worker', role: 'worker', sessionKind: 'ai', token: 'test-worker' },
  { id: 'loop', role: 'operator-agent', sessionKind: 'ai', token: 'test-loop', scope: { repositories: [repository], workItems: ['*'] } },
];

const nav = (page: Page) => page.getByRole('navigation', { name: 'Main' });
const destination = (page: Page, name: string) => nav(page).getByRole('link', { name: new RegExp(`^${name}(\\s+\\d+)?$`) });
const header = (page: Page) => page.locator('[data-map-header]');
const short = (sha: string) => sha.slice(0, 12);

async function noSideScroll(page: Page, label: string) {
  expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth), `${label} scrolls sideways`).toBeLessThanOrEqual(0);
}

test.describe.configure({ mode: 'serial' });

for (const viewport of [{ width: 1280, height: 800 }, { width: 390, height: 844 }] as const) {
  test(`e2e:ui-architecture — Map destination, zoom, building panel, trace, factory line, pending and rollback at ${viewport.width}x${viewport.height}`, async ({ page, context }) => {
    test.setTimeout(300_000);
    await page.setViewportSize(viewport);
    mkdirSync(shots, { recursive: true });
    const shot = (name: string) => page.screenshot({ path: `${shots}/${name}-${viewport.width}.png`, fullPage: true });

    const world = makeRevisions(await temporaryDirectory(`ui-architecture-${viewport.width}`));
    const named = (name: string) => world.revisions.find(entry => entry.name === name)!.sha;
    const [workshop, districts, shrink] = [named('workshop'), named('growth'), named('shrink')];
    // A release after the shrink whose graph the loop has not posted yet.
    const gitEnv = { ...process.env, GIT_AUTHOR_NAME: 'Fixture', GIT_AUTHOR_EMAIL: 'fixture@mainworks.invalid', GIT_COMMITTER_NAME: 'Fixture', GIT_COMMITTER_EMAIL: 'fixture@mainworks.invalid', GIT_CONFIG_GLOBAL: '/dev/null', GIT_CONFIG_NOSYSTEM: '1' };
    writeFileSync(join(world.root, 'NOTES.md'), '# Notes\n');
    execFileSync('git', ['-C', world.root, 'add', 'NOTES.md'], { env: gitEnv });
    execFileSync('git', ['-C', world.root, 'commit', '-qm', 'notes'], { env: gitEnv });
    const pending = execFileSync('git', ['-C', world.root, 'rev-parse', 'HEAD'], { encoding: 'utf8' }).trim();

    // The fixture declares how a head serves, so its items may carry e2e proofs.
    const policy = repositoryPolicyAssignment({ e2e: { serve: { command: 'node serve.js', url: 'http://127.0.0.1:{port}/', readySeconds: 10 } } });
    const restoreEnv = patchEnv({ MAINWORKS_REPOSITORY_ROOT: world.root, [policy.variable]: policy.value });
    const serve = servingFixture(world.root);
    const plane = await openLivePlane(context, `ui_architecture_${viewport.width}_${Date.now()}`, { repository, principals: principals as never, gitRunner: 'default' });
    const call = async (token: string, path: string, body?: unknown) => {
      const response = await fetch(`${plane.url}/api/${path}`, {
        method: body === undefined ? 'GET' : 'POST',
        headers: { Authorization: `Bearer ${token}`, 'Content-Type': 'application/json', 'Idempotency-Key': `ui-architecture-${viewport.width}-${path}-${Math.random()}` },
        body: body === undefined ? undefined : JSON.stringify(body),
      });
      const text = await response.text();
      expect(response.ok, `${path} answered ${response.status}: ${text}`).toBe(true);
      return JSON.parse(text);
    };
    try {
      // Before any graph exists: no false revision in the header, and a plain empty state.
      await signInWithLink(page, plane.url, 'map');
      await expect(page.locator('[data-map-page]')).toBeVisible({ timeout: VERIFY_TIMEOUT_MS });
      await expect(page.getByText('No map yet')).toBeVisible({ timeout: VERIFY_TIMEOUT_MS });
      await expect(header(page)).toHaveText('');
      await expect(page.locator('[data-map-stage]')).toContainText('The map appears here once the main branch has been read.');
      await expect(page.locator('[data-map-page]')).not.toContainText(/unknown|loop/i);
      await shot('empty');
      await noSideScroll(page, `empty at ${viewport.width}`);

      // The loop posts each mapped revision's graph, as it does after a release.
      const documents: Record<string, ArchitectureDocument> = {};
      let previous: ArchitectureDocument | null = null;
      for (const revision of world.revisions.slice(0, 6).map(entry => entry.sha)) {
        documents[revision] = previous = await extractArchitecture({ repo: world.root, revision, previous });
        await call('test-loop', 'architecture/graphs', { repository, revision, document: previous });
      }

      // Real items on the line: one Ready, one in Build and one in Review.
      const file = async (title: string) => {
        const item = await call('test-human-operator', 'work', { title, type: 'feature', why: 'The line shows on the map.', simplest: 'Count it.', criteria: [{ id: 'AC-1', text: 'Shown', proofs: ['e2e:packing-boxes'] }], plannedFiles: ['src/packing/boxes.ts'] });
        await call('test-human-operator', `work/${item.id}/ready`, {});
        return item as { id: string; key: string };
      };
      const ready = await file('Label boxes by route');
      // Six items wait at Ready, so its list shows five and a count that expands.
      for (const title of ['Label boxes by colour', 'Label boxes by date', 'Label boxes by owner', 'Label boxes by depot', 'Label boxes by shelf']) await file(title);
      const building = await file('Pack boxes by weight');
      const reviewing = await file('Pack boxes by size');
      await call('test-worker', `work/${building.id}/claim`, {});
      const claimed = await call('test-worker', `work/${reviewing.id}/claim`, {});
      await call('test-worker', `work/${reviewing.id}/workspace`, { epoch: claimed.epoch, host: 'machine-a', path: `/tmp/${reviewing.key}`, branch: `mainworks/${reviewing.key.toLowerCase()}-${claimed.epoch}` });
      await call('test-worker', `work/${reviewing.id}/submit`, { epoch: claimed.epoch, head: pending });

      // Workshop: the first revision, a single bench.
      await serve(workshop);
      await expect(header(page)).toHaveText(`map of ${short(workshop)}`, { timeout: VERIFY_TIMEOUT_MS });

      // Seven destinations, Map current; the existing ones still open.
      const links = nav(page).getByRole('link');
      await expect(links).toHaveCount(7);
      expect((await links.allTextContents()).map(text => text.replace(/\s+\d+$/, '').trim())).toEqual([...destinations]);
      await expect(destination(page, 'Map')).toHaveAttribute('aria-current', 'page');
      await shot('workshop');
      await noSideScroll(page, `workshop at ${viewport.width}`);
      for (const name of ['Overview', 'Work', 'Goals', 'Delivery', 'Lead', 'Settings', 'Map']) {
        await destination(page, name).click();
        await expect(destination(page, name)).toHaveAttribute('aria-current', 'page');
      }

      // Districts: zones at campus zoom with their names.
      await serve(districts);
      await expect(header(page)).toHaveText(`map of ${short(districts)}`, { timeout: 20_000 });
      const layout = layoutArchitecture(documents[districts]!, null, { seed: repository });
      const zones = layout.districts.filter(entry => entry.id !== 'external');
      expect(zones.length, 'the districts revision has several districts').toBeGreaterThan(1);
      for (const zone of zones) await expect(page.locator(`[data-district="${zone.id}"] .map-zone-label`)).toHaveText(zone.label);
      await expect(page.locator('[data-map-canvas]')).toHaveAttribute('data-zoom', 'campus');

      // Zoom into src: each building at its size class.
      await page.locator('[data-district="src"]').click();
      await expect(page.locator('[data-map-canvas]')).toHaveAttribute('data-zoom', 'district');
      const inSrc = layout.placements.filter(entry => entry.district === 'src');
      await expect(page.locator('[data-map-canvas] [data-building]')).toHaveCount(inSrc.length);
      for (const entry of inSrc) await expect(page.locator(`[data-map-canvas] [data-building="${entry.id}"]`)).toHaveAttribute('data-size-class', entry.size_class);
      // Links between a district's buildings are its roads.
      const srcIds = new Set(inSrc.map(entry => entry.id));
      await expect(page.locator('[data-map-canvas] [data-road]')).toHaveCount(documents[districts]!.edges.filter(entry => srcIds.has(entry.from) && srcIds.has(entry.to)).length);

      // The packing building's panel: responsibility, size basis, sources opening at the revision, edges with evidence.
      const packing = documents[districts]!.components.find(entry => entry.name === 'src/packing')!;
      const quality = documents[districts]!.components.find(entry => entry.name === 'src/quality')!;
      await page.locator(`[data-map-canvas] [data-building="${packing.id}"]`).click();
      const panel = page.locator('[data-map-panel="building"]');
      await expect(panel.locator('[data-building-name]')).toHaveText('src/packing');
      await expect(panel.locator('[data-responsibility]')).toHaveText(packing.responsibility.text);
      await expect(panel.locator('[data-size-class]')).toHaveText(layout.panels.find(entry => entry.id === packing.id)!.size_summary);
      await expect(panel.locator('[data-source-path]')).toHaveText(packing.modules);
      await panel.locator('[data-source-path="src/packing/index.ts"]').click();
      await expect(panel.locator('[data-source-text]')).toContainText(`src/packing/index.ts at ${short(districts)}`);
      await expect(panel.locator('[data-source-text]')).toContainText("import { inspect } from '../quality/index.js';");
      const edge = panel.locator(`[data-edge="${packing.id}->${quality.id}"]`);
      await expect(edge.locator('[data-evidence]')).toHaveText('src/packing/index.ts:1');
      if (viewport.width === 1280) {
        const canvas = (await page.locator('[data-map-canvas]').boundingBox())!;
        const side = (await panel.boundingBox())!;
        expect(canvas.y + canvas.height, 'the canvas is above the fold').toBeLessThanOrEqual(viewport.height);
        expect(side.y + 120, 'the building panel starts above the fold').toBeLessThanOrEqual(viewport.height);
      }
      await shot('districts');
      await noSideScroll(page, `districts at ${viewport.width}`);

      // Trace: clicking the edge selects the other building (the second click of two).
      await edge.locator('[data-trace-edge]').click();
      await expect(panel.locator('[data-building-name]')).toHaveText('src/quality');
      await expect(page.locator(`[data-map-canvas] [data-building="${quality.id}"]`)).toHaveClass(/selected/);

      // Back on packing; the shrink releases: quality is gone, packing stays, zoom and selection kept.
      await page.locator(`[data-map-canvas] [data-building="${packing.id}"]`).click();
      await serve(shrink);
      await expect(header(page)).toHaveText(`map of ${short(shrink)}`, { timeout: 20_000 });
      await expect(page.locator(`[data-map-canvas] [data-building="${quality.id}"]`)).toHaveCount(0);
      await expect(panel.locator('[data-building-name]')).toHaveText('src/packing');
      await shot('shrink');
      await noSideScroll(page, `shrink at ${viewport.width}`);

      // A release without a graph: the header names it pending; the map, zoom and selection stay.
      await serve(pending);
      await expect(header(page)).toHaveText(`map of ${short(shrink)} · update pending for ${short(pending)}`, { timeout: 20_000 });
      await expect(page.locator('[data-map-canvas]')).toHaveAttribute('data-zoom', 'district');
      await expect(panel.locator('[data-building-name]')).toHaveText('src/packing');

      // Rolled back to districts: the older graph returns (quality is back), zoom and selection kept.
      await serve(districts);
      await expect(header(page)).toHaveText(`map of ${short(districts)} · rolled back from ${short(pending)}`, { timeout: 20_000 });
      await expect(page.locator(`[data-map-canvas] [data-building="${quality.id}"]`)).toHaveCount(1);
      await expect(page.locator('[data-map-canvas]')).toHaveAttribute('data-zoom', 'district');
      await expect(panel.locator('[data-building-name]')).toHaveText('src/packing');

      // The factory building: station counts from the Work snapshot, and its items listed.
      await page.getByRole('button', { name: 'Campus' }).click();
      const factory = page.locator('[data-factory="true"]');
      await factory.click();
      const line = page.locator('[data-map-panel="factory"]');
      // Over five rows: five shown and a count that expands to all six.
      const readyItems = line.locator('[data-station="Ready"] li');
      await expect(readyItems).toHaveCount(5);
      await line.locator('[data-station="Ready"]').getByRole('button', { name: 'Show 1 more' }).click();
      await expect(readyItems).toHaveCount(6);
      for (const [station, count, item] of [['Ready', 6, ready], ['Build', 1, building], ['Review', 1, reviewing], ['Merge', 0], ['Gate', 0], ['Live', 0]] as const) {
        await expect(factory.locator(`[data-station-count="${station}"]`)).toHaveText(`${station} ${count}`);
        await expect(line.locator(`[data-station="${station}"] > [data-count]`)).toHaveText(String(count));
        if (item) await expect(line.locator(`[data-station="${station}"]`)).toContainText(item.key);
      }

      // A Work item's Map row opens the map at the item's building.
      await line.getByRole('button', { name: new RegExp(ready.key) }).click();
      await page.locator('[data-open-map]').click();
      await expect(page.locator('[data-map-canvas]')).toHaveAttribute('data-zoom', 'district', { timeout: VERIFY_TIMEOUT_MS });
      await expect(panel.locator('[data-building-name]')).toHaveText('src/packing');

      // A viewer reaches Map as they reach Delivery.
      await page.evaluate(() => { sessionStorage.clear(); localStorage.clear(); });
      await signIn(page, '#map', 'test-viewer');
      await expect(header(page)).toHaveText(`map of ${short(districts)} · rolled back from ${short(pending)}`, { timeout: VERIFY_TIMEOUT_MS });
      await expect(destination(page, 'Delivery')).toBeVisible();
      await expect(destination(page, 'Map')).toHaveAttribute('aria-current', 'page');
    } finally {
      restoreEnv();
      await plane.close();
    }
  });
}

test('e2e:ui-architecture — a Map link to a building or district whose id carries : or / opens that id', () => {
  for (const id of ['external:node:fs', 'external:@scope/pkg']) {
    expect(mapFocus(mapHash({ kind: 'campus' }, { kind: 'building', id }))).toEqual({ zoom: { kind: 'campus' }, selection: { kind: 'building', id } });
    expect(mapFocus(mapHash({ kind: 'district', id }, null))).toEqual({ zoom: { kind: 'district', id }, selection: null });
  }
});
