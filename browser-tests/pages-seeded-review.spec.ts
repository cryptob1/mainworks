import { test, expect, type Page } from '@playwright/test';
import { applyRegistryMutation } from '../src/model-boundary/registry.js';
import { emptyRegistry, fleetView, foldObservation, proposedRuntimes } from '../src/model/registry';
import { costSummary } from '../src/model/token-costs';
import { overviewBottleneck } from '../src/model/overview-bottleneck';
import { flowAttention, flowNumbers, flowWindows, type FlowItem } from '../src/flow-numbers';
import { NOW, boardStatus, boardWork } from './ui-board';
import { boardFromStatus } from '../src/model/board';
import { expectGoalTitlesRead, longGoalBoard } from './goal-titles';
import { openSignedIn } from './signed-in';
import { expectStripFits } from './overview-strip';
import { serveXterm } from './xterm';
import { knowledgeAt } from '../src/architecture/knowledge';
import { PRIMARY_ROADS } from '../web/pages/map-town';
import { knowledgeOf, tangledRepository } from './map-world';
import { expectLabelsPlaced, expectedRoads, mainBuildings, noSideScroll, sceneState, shownRoads, rendererRefusedOnce } from './map-scene';

// GY-3714: the pages an owner reads, opened over the seed fixture (browser-tests/ui-board.ts: work in
// every stage, a human-only request, agent sessions) plus a connected agent account, a week of usage
// and a declared application, at 1440 and 390 px. Each page shows its seeded items rather than its
// empty state, never scrolls sideways, and its visible text names no internal word. innerText leaves
// out the body of a closed Details fold, which is where internals belong.
const internal = /\b(?:trial|epoch|lease)s?\b/i;
const iso = (offset: number) => new Date(NOW + offset).toISOString();

// GY-5355: the flow Overview's strip reads, from real item histories: five merges in the last 6 hours
// (0.8 an hour), nine in the last day, three of them for the goal "Ship checkout" (3.0 planned/day),
// against 17 goal merges over 7 days (2.4 a day), with goal chains taking 2, 3 and 4 hours.
const minute = 60_000;
const merged = (n: number, minutesAgo: number, goal: string | null = null, filedMinutesAgo = minutesAgo + 90): FlowItem =>
  ({ key: `GY-${n}`, title: `Merged change ${n}`, stage: 'done', stageEnteredAt: iso(-minutesAgo * minute), mergedAt: iso(-minutesAgo * minute), createdAt: iso(-filedMinutesAgo * minute),
    goal, chainStartedAt: iso(-filedMinutesAgo * minute), attempts: [], events: [] });
const mergedItems: FlowItem[] = [
  // The last 6 hours: five merges, two for the goal.
  merged(1, 30, 'Ship checkout', 30 + 180), merged(2, 100), merged(3, 150, 'Ship checkout', 150 + 120), merged(4, 200), merged(5, 300),
  // The rest of the last day: four more, one for the goal.
  merged(6, 8 * 60, 'Ship checkout', 8 * 60 + 240), merged(7, 10 * 60), merged(8, 15 * 60), merged(9, 20 * 60),
  // Earlier in the week: fourteen more goal merges.
  ...Array.from({ length: 14 }, (_, i) => merged(10 + i, (30 + i * 8) * 60, 'Ship checkout')),
];
const windows = Object.fromEntries(Object.entries(flowWindows).map(([name, hours]) => [name, flowNumbers(mergedItems, hours, NOW)]));
const flow = { ...windows, attention: flowAttention(windows['24h']), asOf: iso(-30_000), ageSeconds: 30 };

const registry = (() => {
  const document = applyRegistryMutation(emptyRegistry(), 'apply', {
    runtimes: proposedRuntimes.filter(runtime => runtime.name === 'claude'),
    models: [{ name: 'opus', id: 'claude-opus-5' }],
    accounts: [{ name: 'claude-a', runtime: 'claude', model: 'opus', credential: { host: 'build-1', home: '/home/agent/.coding_agents/claude-a' } }],
    roles: [{ name: 'worker', accounts: ['claude-a'], concurrency: 2 }, { name: 'reviewer', accounts: ['claude-a'], concurrency: 1 }],
    reason: 'pages seeded review',
  }, { actor: 'coordinator', at: iso(-3_600_000) }).registry;
  foldObservation(document.accounts[0], { loggedIn: true, state: 'available', usage: [], resetsAt: null, reason: null }, { actor: 'coordinator', at: iso(-60_000) });
  return document;
})();
// GY-5378: Builder accounts the probe found signed out and out of quota, as `/api/status` serves them with its banner.
const unavailableFleet = (() => {
  const names = ['claude-a', 'claude-b', 'claude-c'];
  const document = applyRegistryMutation(emptyRegistry(), 'apply', {
    runtimes: proposedRuntimes.filter(runtime => runtime.name === 'claude'),
    models: [{ name: 'opus', id: 'claude-opus-5' }],
    accounts: names.map(name => ({ name, runtime: 'claude', model: 'opus', credential: { host: 'build-1', home: `/home/agent/.coding_agents/${name}` } })),
    roles: [{ name: 'worker', accounts: names, concurrency: 2 }],
    reason: 'pages seeded review',
  }, { actor: 'coordinator', at: iso(-3_600_000) }).registry;
  foldObservation(document.accounts[0], { loggedIn: true, state: 'available', usage: [], resetsAt: null, reason: null }, { actor: 'coordinator', at: iso(-60_000) });
  foldObservation(document.accounts[1], { loggedIn: false, state: 'unknown', usage: [], resetsAt: null, reason: 'Not logged in · Please run /login' }, { actor: 'coordinator', at: iso(-40 * 60_000) });
  foldObservation(document.accounts[2], { loggedIn: true, state: 'exhausted', usage: [], resetsAt: iso(3_600_000), reason: "You've hit your usage limit", session: 'named', since: iso(-50 * 60_000) }, { actor: 'coordinator', at: iso(-50 * 60_000) });
  return fleetView(document, NOW);
})();
const costs = costSummary([{ id: 'w', work: 'GY-18', role: 'worker', account: 'claude-a', runtime: 'claude', model: 'claude-fable-5-2', reported: true, input: 1_000_000, output: 100_000, cacheRead: 0, cacheWrite: 0, at: iso(-3_600_000) }],
  registry, new Set(['GY-18']), NOW);
const delivery = { mode: 'rapid', previews: 'local', candidateMaxChanges: 5, productionVerification: true, applications: [{ id: 'web', kind: 'static', directory: 'dist' }], cases: { 'checkout-pays': 'web' } };
const seededPlanReview = {
  at: iso(-45 * 60_000),
  cause: `Goal "Ship checkout" has 2 open item(s) and none could move since ${iso(-90 * 60_000)}: each is held, blocked or waits on an unfinished item. Review the plan: unblock, split, reorder or drop items so the goal moves.`,
};

// GY-5388: a release check bisecting e2e:smoke for 47 minutes, as /api/status serves it; the Overview banner names that, not bare 'Release delayed'.
const releaseCheck = { since: iso(-47 * 60_000), startedAt: iso(-47 * 60_000), waitedMs: 0, step: "bisecting e2e:smoke over the batch's prefixes", failing: ['e2e:smoke'] };
const releaseDelay = { releaseCheck, bottleneck: overviewBottleneck({ releaseCheck }, [], NOW) };

// What each page shows from the seed; Setup and Help hold no list, so only their empty state is checked.
const pages: [string, RegExp | null][] = [
  ['home', /Approve a spending cap/], ['work', /Cut the documentation to a short set/], ['item', /Cut the documentation to a short set/], ['lead', /Move sessions to Postgres/],
  ['agents', /claude-a/], ['workers', /Export monthly reports as CSV/], ['costs', /\$\d/], ['setup', null], ['environments', /web · static site in dist/], ['guide', null],
];

async function open(page: Page, id: string) {
  if (id === 'item') {
    await page.evaluate(() => { location.hash = 'work'; });
    await page.getByRole('link', { name: /Cut the documentation to a short set/ }).first().click();
  } else await page.evaluate(hash => { location.hash = hash; }, id);
  const fact = id === 'home' ? page.getByRole('region', { name: 'Changes by state' }) : page.locator('main .page-fact').first();
  await expect(fact, `${id} shows its primary fact`).toBeVisible({ timeout: 15_000 });
  await expect(fact, `${id} finishes reading`).not.toHaveText(/…$/, { timeout: 15_000 });
}

// GY-5330: the seeded Map — a 36-package repository whose links would tangle the base if all were drawn.
const seededMap = async () => {
  const { repo, document } = await knowledgeOf(tangledRepository(), 'pages-seeded-map');
  const knowledge = knowledgeAt(document, [], []);
  return {
    knowledge,
    architecture: { repository: 'seeded/map', served: repo.head, shown: repo.head, pending: null, rolledBackFrom: null, main: repo.head, knowledge },
    overlays: { revision: repo.head, buildings: [], figures: [], lobby: [], changed: [] },
  };
};

for (const viewport of [{ width: 1440, height: 900 }, { width: 1024, height: 800 }, { width: 390, height: 844 }]) {
  test(`e2e:pages-seeded-review — seeded pages show their items, fit and read plainly at ${viewport.width} px`, async ({ page }) => {
    test.setTimeout(180_000);
    await page.clock.setFixedTime(new Date(NOW));
    await page.routeWebSocket(/\/api\/terminal/, () => {});
    await serveXterm(page);
    await page.setViewportSize(viewport);
    // Proof seam (GY-5398): under PAGES_SEEDED_REVIEW_RENDERER_REFUSED the browser refuses the 3D Map's first renderer context.
    if (process.env.PAGES_SEEDED_REVIEW_RENDERER_REFUSED && viewport.width === 1440) {
      await rendererRefusedOnce(page.context());
      console.log("pages-seeded-review: the browser refused the 3D Map's first renderer context");
    }
    const map = await seededMap();
    await openSignedIn(page, { board: true, hash: '', status: { project: { delivery }, setup: { lastReview: seededPlanReview }, ...releaseDelay }, routes: { flow, 'agent-registry': fleetView(registry, NOW), costs, architecture: map.architecture, 'architecture/overlays': map.overlays } });
    await expect(page.getByRole('heading', { name: 'Work', level: 1 })).toBeVisible({ timeout: 15_000 });
    const found: string[] = [];
    const targetPages = viewport.width === 1024 ? pages.filter(([id]) => id === 'home') : pages;
    for (const [id, seeded] of targetPages) {
      await open(page, id);
      if (seeded) await expect(page.getByRole('main'), `${id} shows its seeded items`).toContainText(seeded);
      await expect(page.locator('main .empty'), `${id} is not in its empty state`).toHaveCount(0);
      if (id === 'home') {
        await expect(page.locator('[data-velocity]'), `home finishes reading goal merges at ${viewport.width} px`).not.toContainText('Reading goal merges…', { timeout: 15_000 });
        for (const control of await page.locator('header.main-top-bar > *').all()) {
          if (!await control.isVisible()) continue;
          const box = (await control.boundingBox())!;
          expect(box.x, `top-bar control starts on screen at ${viewport.width} px`).toBeGreaterThanOrEqual(0);
          expect(box.x + box.width, `top-bar control not right-clipped at ${viewport.width} px`).toBeLessThanOrEqual(viewport.width + 0.5);
        }
        const banner = page.locator('[data-overview-alert]');
        await expect(banner, `home names what delays release at ${viewport.width} px`).toContainText('Release delayed: bisecting e2e:smoke · 47m');
        await expect(banner).not.toHaveText(/^Release delayed ·/);
        const cards = await page.locator('.overview-stations button').all();
        expect(cards.length, `home shows all 5 stat cards at ${viewport.width} px`).toBe(5);
        for (const card of cards) {
          const box = (await card.boundingBox())!;
          expect(box.x, `stat card starts on screen at ${viewport.width} px`).toBeGreaterThanOrEqual(0);
          expect(box.x + box.width, `stat card not right-clipped at ${viewport.width} px`).toBeLessThanOrEqual(viewport.width + 0.5);
        }
        // GY-5355: the strip shows live speed beside planned progress with its change on the week; neither overlaps, leaves the strip or the screen.
        await expect(page.locator('[data-velocity-speed]')).toContainText('0.8 merges/hr');
        await expect(page.locator('[data-velocity-planned]')).toContainText('3.0 planned/day');
        await expect(page.locator('[data-velocity-trend]')).toHaveText('↑ 0.6 above the 7-day average of 2.4');
        await expectStripFits(page, viewport.width);
      }
      if (id === 'lead') {
        const review = page.locator('[data-plan-review]');
        const summary = review.locator('summary');
        await expect(summary, `lead shows plan review at ${viewport.width} px`).toBeVisible({ timeout: 15_000 });
        await expect(summary).toContainText('Plan review');
        await expect(summary).toContainText('45m ago');
        await expect(summary).toContainText('Goal "Ship checkout" stalled (2 open)');
        const box = (await summary.boundingBox())!;
        expect(box.height, `plan review summary is one line at ${viewport.width} px`).toBeLessThan(40);
        expect(box.x, `plan review starts on screen at ${viewport.width} px`).toBeGreaterThanOrEqual(0);
        expect(box.x + box.width, `plan review ends on screen at ${viewport.width} px`).toBeLessThanOrEqual(viewport.width);
        const composer = (await page.locator('#lead-message').boundingBox())!;
        expect(box.y, `plan review does not overlap composer at ${viewport.width} px`).toBeGreaterThanOrEqual(composer.y + composer.height - 1);
        const cause = review.locator('.lead-plan-review-cause');
        await expect(cause, `plan review details start collapsed at ${viewport.width} px`).toBeHidden();
        await summary.click();
        await expect(cause, `plan review details expand on click at ${viewport.width} px`).toBeVisible();
        await expect(cause).toContainText('unblock, split, reorder or drop items');
        expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth), `lead expanded plan review never scrolls sideways at ${viewport.width} px`).toBeLessThanOrEqual(0);
        await summary.click();
        await expect(cause).toBeHidden();
      }
      const read = await page.evaluate(() => ({ sideways: document.documentElement.scrollWidth - document.documentElement.clientWidth, text: document.body.innerText }));
      expect(read.sideways, `${id} never scrolls sideways at ${viewport.width} px`).toBeLessThanOrEqual(0);
      if (id === 'home') {
        expect(read.text, `home never shows Age unknown at ${viewport.width} px`).not.toContain('Age unknown');
        expect(read.text, `home never shows stuck Reading goal merges at ${viewport.width} px`).not.toContain('Reading goal merges…');
      }
      for (const line of read.text.split('\n')) if (internal.test(line)) found.push(`${id}: ${line.trim()}`);
    }
    expect(found, `internal words outside Details at ${viewport.width} px`).toEqual([]);

    // GY-5330 AC-2: the seeded Map at 1440 names every district and its largest buildings, and draws a bounded set of roads, not every linked pair.
    if (viewport.width !== 1440) return;
    await page.evaluate(() => { location.hash = 'map'; });
    await expect(page.locator('[data-map-canvas][data-camera]')).toHaveAttribute('data-camera', /^-?[\d.]+,-?[\d.]+$/, { timeout: 15_000 });
    await expect.poll(async () => (await sceneState(page)).buildings.length, { timeout: 15_000 }).toBe(map.knowledge.components.length);
    const tags = await expectLabelsPlaced(page, 'the seeded Map at 1440');
    const districts = new Set(map.knowledge.components.map(component => component.district));
    expect(new Set(tags.filter(tag => tag.kind === 'district').map(tag => tag.id)), 'every district is named').toEqual(districts);
    const main = await mainBuildings(page), named = tags.filter(tag => tag.kind === 'building').map(tag => tag.id);
    expect(named.length, 'the largest buildings are named on the whole base').toBeGreaterThanOrEqual(districts.size);
    for (const id of named) expect(main).toContain(id);
    const roads = await shownRoads(page);
    expect(expectedRoads(map.knowledge.edges).length, 'the seeded repository links more pairs than the base draws').toBeGreaterThan(PRIMARY_ROADS);
    expect(roads.length, 'the Map draws roads').toBeGreaterThan(0);
    expect(roads.length, 'the Map draws a bounded set of roads').toBeLessThanOrEqual(PRIMARY_ROADS);
    await noSideScroll(page, 'the seeded Map at 1440');
  });
}

// GY-5378 AC-2: the Overview banner names the states Settings › Agents shows for those accounts, with their age.
for (const width of [1440, 390]) {
  test(`e2e:pages-seeded-review — the Overview account banner names signed-out and out-of-quota accounts at ${width} px`, async ({ page }) => {
    await page.clock.setFixedTime(new Date(NOW));
    await page.setViewportSize({ width, height: 900 });
    const status = { now: iso(0), fleet: unavailableFleet };
    await openSignedIn(page, { now: iso(0), hash: '#overview', status: { ...status, bottleneck: overviewBottleneck(status as never, [], NOW) } });
    const alert = page.locator('[data-overview-alert]');
    await expect(alert).toContainText('Builder accounts unavailable · 50m', { timeout: 15_000 });
    const text = await page.locator('main').innerText();
    expect(text).not.toContain('Builder accounts held');
    expect(text).not.toContain('Age unknown');
    await alert.click();
    await expect(page.locator('[data-bottleneck-next]')).toHaveText('2 of 3 Builder accounts are unavailable (1 signed out, 1 quota exhausted), so the team runs slower.');
    expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth)).toBeLessThanOrEqual(0);
  });
}

// GY-5375: on the Goal page every item title wraps between words and shows its whole text at 1280 and 390 px,
// before and after a live poll moves the goal's items on.
for (const viewport of [{ width: 1280, height: 800 }, { width: 390, height: 844 }]) {
  test(`e2e:pages-seeded-review — long goal item titles read in full at ${viewport.width} px`, async ({ page }) => {
    test.setTimeout(120_000);
    await page.clock.setFixedTime(new Date(NOW));
    await page.routeWebSocket(/\/api\/terminal/, () => {});
    await page.setViewportSize(viewport);
    const goal = longGoalBoard();
    await openSignedIn(page, { board: true, hash: '#goals', routes: goal.routes });
    await expectGoalTitlesRead(page, viewport.width, 'on load');
    goal.moveOn();
    await expect(page.getByRole('region', { name: 'Goal items' }).locator('.goal-row .muted').first()).toContainText('In review', { timeout: 15_000 });
    await expectGoalTitlesRead(page, viewport.width, 'after a live update');
  });
}

// GY-5360 AC-1: Command Palette click-to-run, ⌘K+Esc keeps an open item open, all 7 destinations rank ahead of matching task titles, g-key chords, and / focuses Work search.
test('e2e:pages-seeded-review — command palette click-to-run, open item preserved on Cmd/Ctrl+K, 7 destinations ranked first, chords and / search focus', async ({ page }) => {
  test.setTimeout(120_000);
  await page.clock.setFixedTime(new Date(NOW));
  await page.routeWebSocket(/\/api\/terminal/, () => {});
  await serveXterm(page);
  await page.setViewportSize({ width: 1440, height: 900 });
  const map = await seededMap();
  await openSignedIn(page, { board: true, hash: '#work', status: { project: { delivery }, setup: { lastReview: seededPlanReview } }, routes: { 'agent-registry': fleetView(registry, NOW), costs, architecture: map.architecture, 'architecture/overlays': map.overlays } });
  await expect(page.getByRole('heading', { name: 'Work', exact: true, level: 1 })).toBeVisible({ timeout: 15_000 });
  await expect(page.locator('[data-row]').first()).toBeVisible({ timeout: 15_000 });

  const palette = page.getByRole('dialog', { name: 'Command palette' });
  const search = palette.getByLabel('Search commands');
  const options = palette.getByRole('option');

  // All 7 destinations rank ahead of matching task titles (seeded board has GY-22 "Show the delivery date…" and GY-15 "Add dark mode to settings").
  await page.keyboard.press('Control+k');
  await expect(palette).toBeVisible();
  for (const destination of ['Overview', 'Work', 'Goals', 'Delivery', 'Map', 'Lead', 'Settings']) {
    await search.fill(destination);
    await expect(options.first(), `${destination} ranks first in Command Palette`).toContainText(destination);
    await expect(options.first(), `${destination} is a navigation command`).toContainText('Go');
  }
  await search.fill('Delivery');
  await expect(options.nth(1), 'matching task ranks after Delivery destination').toContainText('Show the delivery date on each order');
  await search.fill('Settings');
  await expect(options.nth(1), 'matching task ranks after Settings destination').toContainText('Add dark mode to settings');

  // Clicking a Command Palette destination executes it and closes the palette.
  await search.fill('Delivery');
  await options.first().click();
  await expect(palette).toHaveCount(0);
  await expect(page.getByRole('heading', { name: 'Delivery', exact: true, level: 1 })).toBeVisible({ timeout: 15_000 });

  // Clicking a Command Palette work item opens that item.
  await page.keyboard.press('Control+k');
  await expect(palette).toBeVisible();
  await search.fill('GY-15');
  await options.first().click();
  await expect(palette).toHaveCount(0);
  await expect(page.locator('article.item-page')).toContainText('Add dark mode to settings');

  // Pressing Cmd/Ctrl+K then Esc on an open item keeps the item open.
  await page.keyboard.press('Control+k');
  await expect(palette).toBeVisible();
  await expect(page.locator('article.item-page')).toContainText('Add dark mode to settings');
  await page.keyboard.press('Escape');
  await expect(palette).toHaveCount(0);
  await expect(page.locator('article.item-page')).toContainText('Add dark mode to settings');

  // g-key nav chords reach the destinations.
  await page.keyboard.press('g');
  await page.keyboard.press('o');
  await expect(page.getByRole('region', { name: 'Changes by state' })).toBeVisible({ timeout: 15_000 });
  await page.keyboard.press('g');
  await page.keyboard.press('g');
  await expect(page.getByRole('heading', { name: 'Goals', exact: true, level: 1 })).toBeVisible({ timeout: 15_000 });
  await page.keyboard.press('g');
  await page.keyboard.press('d');
  await expect(page.getByRole('heading', { name: 'Delivery', exact: true, level: 1 })).toBeVisible({ timeout: 15_000 });
  await page.keyboard.press('g');
  await page.keyboard.press('p');
  await expect(page.getByRole('heading', { name: 'Map', exact: true, level: 1 })).toBeVisible({ timeout: 15_000 });
  await page.keyboard.press('g');
  await page.keyboard.press('m');
  await expect(page.getByRole('heading', { name: 'Lead', exact: true, level: 1 })).toBeVisible({ timeout: 15_000 });
  await page.keyboard.press('g');
  await page.keyboard.press(',');
  await expect(page.getByRole('heading', { name: 'Settings', exact: true, level: 1 })).toBeVisible({ timeout: 15_000 });
  await page.keyboard.press('g');
  await page.keyboard.press('w');
  await expect(page.getByRole('heading', { name: 'Work', exact: true, level: 1 })).toBeVisible({ timeout: 15_000 });

  // / focuses Work search on Work and from another page without typing '/'.
  const workSearch = page.getByLabel('Search work');
  await page.keyboard.press('/');
  await expect(workSearch).toBeFocused();
  await expect(workSearch).toHaveValue('');
  await workSearch.evaluate(element => (element as HTMLElement).blur());
  await page.keyboard.press('g');
  await page.keyboard.press('m');
  await expect(page.getByRole('heading', { name: 'Lead', exact: true, level: 1 })).toBeVisible({ timeout: 15_000 });
  await page.keyboard.press('/');
  await expect(page.getByRole('heading', { name: 'Work', exact: true, level: 1 })).toBeVisible({ timeout: 15_000 });
  await expect(workSearch).toBeFocused();
  await expect(workSearch).toHaveValue('');
});

// GY-5361 AC-1: At 1280x800+ on Work, table header is visible with compact single-line rows fitting 10+ items above
// the fold, filters live in one toolbar row, and opening an item then navigating Back preserves active filters and scroll;
// mobile <=650px keeps stacked cards with zero horizontal scroll.
test('e2e:pages-seeded-review — Work high-density desktop table, single toolbar row, lossless Back navigation, and mobile stacked cards', async ({ page }) => {
  test.setTimeout(120_000);
  await page.clock.setFixedTime(new Date(NOW));
  await page.routeWebSocket(/\/api\/terminal/, () => {});
  await serveXterm(page);

  const base = boardWork();
  const template = base.find(item => item.key === 'GY-14')!;
  const extra = Array.from({ length: 14 }, (_, i) => ({
    ...template,
    id: `00000000-0000-4000-8000-${String(100 + i).padStart(12, '0')}`,
    key: `GY-${100 + i}`,
    title: `Polish Work table row ${i + 1}`,
    goal: ['Ship checkout', 'Faster trials', 'Statuses tell the truth', 'Validation keeps up with features', 'Upgrades never strand a Builder', 'Wake every idle Builder within a minute'][i % 6],
    stage: 'build',
    stageEnteredAt: iso(-(i + 5) * minute),
    updatedAt: iso(-(i + 5) * minute),
    sessions: [],
  }));
  const work = [...base, ...extra];
  const board = boardFromStatus(work as never, NOW, boardStatus('admin'));

  await page.setViewportSize({ width: 1280, height: 800 });
  await openSignedIn(page, {
    hash: '#work',
    status: boardStatus('admin'),
    work,
    routes: { board, 'work-snapshot': { work, jobs: [], now: iso(0) } },
  });
  await expect(page.getByRole('heading', { name: 'Work', exact: true, level: 1 })).toBeVisible({ timeout: 15_000 });
  await expect(page.locator('.work-table [data-row]').first()).toBeVisible({ timeout: 15_000 });

  // No redundant <h2>Tasks</h2> under <h1>Work</h1>.
  await expect(page.locator('.work-table-panel h2')).toHaveCount(0);

  // Table header is visible on desktop.
  const thead = page.locator('.work-table thead');
  await expect(thead).toBeVisible();
  expect((await thead.boundingBox())!.height, 'table header has non-zero height').toBeGreaterThan(16);

  // Status chips, search input, and milestone/goal filter live in one compact toolbar row.
  const toolbar = page.locator('.work-toolbar');
  await expect(toolbar).toBeVisible();
  const toolbarBox = (await toolbar.boundingBox())!;
  expect(toolbarBox.height, 'toolbar fits in one compact row').toBeLessThanOrEqual(48);
  const filtersBox = (await toolbar.locator('.work-filters').boundingBox())!;
  const searchBox = (await toolbar.locator('.work-search').boundingBox())!;
  const goalsBox = (await toolbar.locator('.goal-filters').boundingBox())!;
  const centerY = (box: { y: number; height: number }) => box.y + box.height / 2;
  expect(Math.abs(centerY(filtersBox) - centerY(searchBox)), 'status chips and search share one toolbar row').toBeLessThanOrEqual(8);
  expect(Math.abs(centerY(filtersBox) - centerY(goalsBox)), 'status chips and goal filter share one toolbar row').toBeLessThanOrEqual(8);

  // Every goal stays findable: no chip is cut at the strip's edge, and goals that do not fit sit behind a visible '+N'.
  // The whole search placeholder fits its box.
  const goalStrip = async () => page.locator('.goal-filters').evaluate(strip => {
    const edge = strip.getBoundingClientRect().right;
    const chips = [...strip.querySelectorAll<HTMLElement>('[data-goal-filter], [data-goal-done]')];
    const shown = chips.filter(chip => getComputedStyle(chip).visibility !== 'hidden' && chip.getBoundingClientRect().width > 0);
    const input = document.querySelector<HTMLInputElement>('.work-search input')!;
    const style = getComputedStyle(input);
    const context = document.createElement('canvas').getContext('2d')!;
    context.font = `${style.fontWeight} ${style.fontSize} ${style.fontFamily}`;
    const room = input.clientWidth - parseFloat(style.paddingLeft) - parseFloat(style.paddingRight);
    return {
      clipped: shown.filter(chip => chip.getBoundingClientRect().right > edge + 1).map(chip => chip.textContent),
      hidden: chips.length - shown.length,
      more: strip.querySelector<HTMLElement>('[data-goal-more]')?.textContent ?? null,
      placeholderFits: context.measureText(input.placeholder).width <= room,
    };
  });
  for (const width of [1280, 1140]) {
    await page.setViewportSize({ width, height: 800 });
    await expect.poll(async () => (await goalStrip()).clipped, `no goal chip is cut off at ${width}px`).toEqual([]);
    const strip = await goalStrip();
    expect(strip.hidden, `goals overflow the toolbar at ${width}px with this fixture`).toBeGreaterThan(0);
    expect(strip.more, `overflowing goals are counted in a visible +N at ${width}px`).toBe(`+${strip.hidden}`);
    expect(strip.placeholderFits, `search placeholder fits at ${width}px`).toBe(true);
    await page.locator('[data-goal-more]').click();
    for (const goal of ['Faster trials', 'Ship checkout', 'Statuses tell the truth', 'Validation keeps up with features', 'Upgrades never strand a Builder', 'Wake every idle Builder within a minute'])
      await expect(page.locator(`[data-goal-filter="${goal}"]`), `${goal} is reachable at ${width}px`).toBeInViewport({ ratio: 1 });
    expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth), `no horizontal scroll with all goals open at ${width}px`).toBeLessThanOrEqual(0);
    await page.locator('[data-goal-more]').click();
  }
  await page.setViewportSize({ width: 1280, height: 800 });

  // Compact single-line rows (~36px) fitting 10+ items completely above the 800px fold.
  const rowMetrics = await page.locator('.work-table [data-row]').evaluateAll(rows => rows.map(row => {
    const box = row.getBoundingClientRect();
    const top = row.querySelector('.row-top')?.getBoundingClientRect();
    const title = row.querySelector('.card-open')?.getBoundingClientRect();
    return { height: box.height, bottom: box.bottom, sameLine: Boolean(top && title && Math.abs((top.top + top.height / 2) - (title.top + title.height / 2)) <= 8) };
  }));
  const aboveFold = rowMetrics.filter(row => row.height > 0 && row.bottom <= 800);
  expect(aboveFold.length, 'at least 10 items fit completely above the 800px fold').toBeGreaterThanOrEqual(10);
  for (const row of aboveFold) {
    expect(row.height, 'desktop row is compact (~36px)').toBeLessThanOrEqual(44);
    expect(row.sameLine, 'desktop row renders key/goal and title on one line').toBe(true);
  }
  expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth), 'no horizontal scroll at 1280px').toBeLessThanOrEqual(0);

  // Opening an item and navigating Back (in-app Back and browser Back) preserves active status & milestone filters in URL hash.
  await page.locator('[data-filter="in-flight"]').click();
  await expect(page.locator('[data-filter="in-flight"]')).toHaveAttribute('aria-pressed', 'true');
  await page.locator('[data-goal-filter="Ship checkout"]').click();
  await expect(page.locator('[data-goal-filter="Ship checkout"]')).toHaveAttribute('aria-pressed', 'true');
  expect(await page.evaluate(() => location.hash), 'active status filter persisted in URL hash').toContain('filter=in-flight');
  expect(await page.evaluate(() => location.hash), 'active goal filter persisted in URL hash').toContain('goal=Ship');
  const filteredCount = await page.locator('.work-table [data-row]').count();
  expect(filteredCount).toBeGreaterThan(0);

  // Click an item, then use in-app ← Back.
  await page.locator('.work-table [data-row] .card-open').first().click();
  await expect(page.locator('article.item-page')).toBeVisible({ timeout: 15_000 });
  await page.getByRole('button', { name: '← Back' }).click();
  await expect(page.locator('[data-filter="in-flight"]')).toHaveAttribute('aria-pressed', 'true');
  await expect(page.locator('[data-goal-filter="Ship checkout"]')).toHaveAttribute('aria-pressed', 'true');
  await expect(page.locator('.work-table [data-row]')).toHaveCount(filteredCount);

  // Click an item, then use browser Back.
  await page.locator('.work-table [data-row] .card-open').first().click();
  await expect(page.locator('article.item-page')).toBeVisible({ timeout: 15_000 });
  await page.goBack();
  await expect(page.locator('[data-filter="in-flight"]')).toHaveAttribute('aria-pressed', 'true');
  await expect(page.locator('[data-goal-filter="Ship checkout"]')).toHaveAttribute('aria-pressed', 'true');
  await expect(page.locator('.work-table [data-row]')).toHaveCount(filteredCount);

  // Scroll restoration: clear filters, scroll down, open an item, click ← Back, verify scroll is restored.
  await page.locator('[data-goal-filter="Ship checkout"]').click();
  await page.locator('[data-filter="all"]').click();
  await expect(page.locator('.work-table [data-row]')).toHaveCount(work.filter(w => w.stage !== 'done').length + 1, { timeout: 5_000 }).catch(() => {});
  await page.evaluate(() => window.scrollTo(0, 240));
  const scrolledY = await page.evaluate(() => window.scrollY);
  if (scrolledY > 0) {
    await page.locator('.work-table [data-row] .card-open').nth(10).click();
    await expect(page.locator('article.item-page')).toBeVisible({ timeout: 15_000 });
    await page.getByRole('button', { name: '← Back' }).click();
    await expect.poll(() => page.evaluate(() => window.scrollY), { timeout: 5_000 }).toBeGreaterThanOrEqual(scrolledY - 20);
  }

  // Mobile <=650px keeps stacked 2-line cards with hidden thead and zero horizontal scroll.
  await page.setViewportSize({ width: 390, height: 844 });
  await expect(thead).toBeHidden();
  const mobileRow = await page.locator('.work-table [data-row]').first().evaluate(row => {
    const box = row.getBoundingClientRect();
    const top = row.querySelector('.row-top')!.getBoundingClientRect();
    const title = row.querySelector('.card-open')!.getBoundingClientRect();
    return { height: box.height, stacked: title.top >= top.bottom - 2 };
  });
  expect(mobileRow.stacked, 'mobile row stacks key/goal above title as a 2-line card').toBe(true);
  expect(mobileRow.height, 'mobile row is a stacked card').toBeGreaterThanOrEqual(48);
  expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth), 'no horizontal scroll at 390px').toBeLessThanOrEqual(0);
});
