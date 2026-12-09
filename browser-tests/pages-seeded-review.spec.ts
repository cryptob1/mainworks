import { test, expect, type Page } from '@playwright/test';
import { applyRegistryMutation } from '../src/model-boundary/registry.js';
import { emptyRegistry, fleetView, foldObservation, proposedRuntimes } from '../src/model/registry';
import { costSummary } from '../src/model/token-costs';
import { overviewBottleneck } from '../src/model/overview-bottleneck';
import { flowAttention, flowNumbers, flowWindows, type FlowItem } from '../src/flow-numbers';
import { LONG_GOAL, NOW, boardApi, boardStatus, boardWork, realDeliveredWork } from './ui-board';
import { boardFromStatus } from '../src/model/board';
import { ownerBar, pillFits, pillWhole } from './status-pill';
import { dashboardWork } from '../src/store/dashboard-snapshot';
import { dashboardCounts } from '../src/model/dashboard-snapshot';
import { releaseView } from '../src/model/release';
import { deliveryStatus } from '../src/model/delivery-status';
import { liveRelease, readMainAndPending } from '../src/deploy-watch';
import { servedReleaseWorld } from '../tests/helpers/served-release';
import { goalName } from '../src/model/project-memory';
import { expectGoalTitlesRead, longGoalBoard } from './goal-titles';
import { FIXTURE_TOKEN, holdStatus, installApiFixture, openSignedIn, signIn } from './signed-in';
import { qaRotation, qaViewports } from '../src/model/qa-walk';
import { expectStripFits } from './overview-strip';
import { serveXterm } from './xterm';
import { knowledgeAt } from '../src/architecture/knowledge';
import { PRIMARY_ROADS } from '../web/pages/map-town';
import { knowledgeOf, tangledRepository } from './map-world';
import { testsLedger } from './tests-ledger';
import { expectDistrictSignsPlaced, expectHolds, expectLabelsPlaced, expectedRoads, mainBuildings, noSideScroll, sceneState, shownRoads, rendererRefusedOnce, gpuProcessCrashes } from './map-scene';
import { seededPlane } from './seeded-plane';

// GY-3714: the pages an owner reads, opened over the seed fixture (browser-tests/ui-board.ts: work in
// every stage, a human-only request, agent sessions) plus a connected agent account, a week of usage
// and a declared application, at 1440 and 390 px. Each page shows its seeded items rather than its
// empty state, never scrolls sideways, and its visible text names no internal word. innerText leaves
// out the body of a closed Details fold, which is where internals belong.
const internal = /\b(?:trial|epoch|lease)s?\b/i;
// GY-5366: a line still verifying, reading, loading or reconnecting, as the live dashboard's QA walk
// (scripts/goal-review-pages.mjs) finds one; a page still showing it after 15 s is stuck.
const loadingLine = /(?:Verifying|Reading|Loading|Reconnecting)[^\n]*…/;
const iso = (offset: number) => new Date(NOW + offset).toISOString();

// GY-5355: the flow Overview's strip reads, from real item histories: five merges in the last 6 hours
// (0.8 an hour), nine in the last day, three of them for the goal "Ship checkout" (3.0 planned/day),
// against 17 goal merges over 7 days (2.4 a day), with goal chains taking 2, 3 and 4 hours.
// GY-5425: two of the day's merges are repairs (reactive), the share the Lead page shows beside goal velocity.
const minute = 60_000;
const merged = (n: number, minutesAgo: number, goal: string | null = null, filedMinutesAgo = minutesAgo + 90, reactive = false): FlowItem =>
  ({ key: `GY-${n}`, title: `Merged change ${n}`, stage: 'done', stageEnteredAt: iso(-minutesAgo * minute), mergedAt: iso(-minutesAgo * minute), createdAt: iso(-filedMinutesAgo * minute),
    goal, chainStartedAt: iso(-filedMinutesAgo * minute), ...(reactive ? { reactive: true } : {}), attempts: [], events: [] });
const mergedItems: FlowItem[] = [
  // The last 6 hours: five merges, two for the goal, one a repair.
  merged(1, 30, 'Ship checkout', 30 + 180), merged(2, 100), merged(3, 150, 'Ship checkout', 150 + 120), merged(4, 200, null, 290, true), merged(5, 300),
  // The rest of the last day: four more, one for the goal, one a repair.
  merged(6, 8 * 60, 'Ship checkout', 8 * 60 + 240), merged(7, 10 * 60), merged(8, 15 * 60), merged(9, 20 * 60, null, 1290, true),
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
// GY-5421: the Lead's own history — an older decision under the plan review — and the operator's newest
// line, long enough to wrap past a phone's feed, so the latest update is never a slice of the chat.
const operatorLine = 'Before the checkout goal moves again, check the payment provider webhook signing keys, re-run the release check, and tell me which stalled items need code changes and which need configurations';
const leadTyped = { typed: [{ who: 'operator', at: iso(-2 * 60_000), text: operatorLine }] };
const itemId = (title: string) => (boardWork() as { id: string; title: string }[]).find(item => item.title === title)!.id;
const olderDecision = { seq: '41', work_id: itemId('Move sessions to Postgres'), actor: 'lead', kind: 'hold', created_at: iso(-90 * 60_000), details: { reason: 'needs a second Postgres instance' } };
const newerDecision = { seq: '42', work_id: itemId('Cut the documentation to a short set'), actor: 'lead', kind: 'priority', created_at: iso(-60_000), details: { priority: 0, oldPriority: 2, reason: 'the goal waits on it' } };
const seededPlanReview = {
  at: iso(-45 * 60_000),
  cause: `Goal "Ship checkout" has 2 open item(s) and none could move since ${iso(-90 * 60_000)}: each is held, blocked or waits on an unfinished item. Review the plan: unblock, split, reorder or drop items so the goal moves.`,
};

// GY-5388: a release check bisecting e2e:smoke for 47 minutes, as /api/status serves it; the Overview banner names that, not bare 'Release delayed'.
const releaseCheck = { since: iso(-47 * 60_000), startedAt: iso(-47 * 60_000), waitedMs: 0, step: "bisecting e2e:smoke over the batch's prefixes", failing: ['e2e:smoke'] };
const releaseDelay = { releaseCheck, bottleneck: overviewBottleneck({ releaseCheck }, [], NOW) };

// GY-5455: a goal whose every change is served — each verified in production by an environment release, which stands
// where no served commit is known — and which no review has looked at yet. Its row and its page never say it waits for
// the deploy: a review of it starts within the hour.
const servedGoal = 'Orders arrive calm';
const servedChanges = [310, 311].map(n => {
  const template = realDeliveredWork()[0];
  return { ...template, id: `00000000-0000-4000-9000-${String(n).padStart(12, '0')}`, key: `GY-${n}`, title: `Served change ${n - 309}`, goal: servedGoal,
    releaseDeliveries: [{ environment: 'production', policyRevision: 1, releaseId: 'r1', releaseRevision: 1, generation: 1, verifiedAt: iso(-30 * minute), interval: { from: iso(-120 * minute), to: iso(0) } }] };
});
/** The seeded board with the goal's served changes, as `GET /api/work-snapshot` answers it. */
const seededSnapshot = () => ({ ...boardApi('work-snapshot'), work: [...boardWork(), ...servedChanges] });

// What each page shows from the seed; Setup and Help hold no list, so only their empty state is checked.
const pages: [string, RegExp | null][] = [
  ['home', /Approve a spending cap/], ['work', /Cut the documentation to a short set/], ['item', /Cut the documentation to a short set/], ['lead', /Move sessions to Postgres/],
  ['goals', /Orders arrive calm/],
  ['agents', /claude-a/], ['workers', /Export monthly reports as CSV/], ['costs', /\$\d/], ['setup', null], ['access', /Require browser token/], ['environments', /web · static site in dist/], ['guide', null],
];

async function open(page: Page, id: string) {
  if (id === 'item') {
    await page.evaluate(() => { location.hash = 'work'; });
    await page.getByRole('link', { name: /Cut the documentation to a short set/ }).first().click();
  } else await page.evaluate(hash => { location.hash = hash; }, id);
  const fact = id === 'home' ? page.getByRole('region', { name: 'Changes by state' }) : page.locator('main .page-fact').first();
  await expect(fact, `${id} shows its primary fact`).toBeVisible({ timeout: 15_000 });
  await expect(fact, `${id} finishes reading`).not.toHaveText(/…$/, { timeout: 15_000 });
  await expect(page.getByRole('main'), `${id} leaves no loading line`).not.toHaveText(loadingLine, { timeout: 15_000 });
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

for (const viewport of [{ width: 1440, height: 900 }, { width: 1280, height: 800 }, { width: 1024, height: 800 }, { width: 390, height: 844 }]) {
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
    const bar = ownerBar(seededSnapshot);
    const ledger: unknown[] = [olderDecision];
    await openSignedIn(page, { board: true, status: () => ({ ...bar.status(), project: { delivery }, setup: { lastReview: seededPlanReview }, ...releaseDelay }),
      // GY-5455: an opened goal's own read (view=closed) answers the seeded goal's changes too.
      onRoute: (route, path, url, fallback) => path === 'events' && url.searchParams.has('kind') ? route.fulfill({ json: ledger })
        : path === 'work-snapshot' && url.searchParams.has('view') ? route.fulfill({ json: seededSnapshot() }) : bar.onRoute(route, path, url, fallback),
      routes: { flow, 'agent-registry': fleetView(registry, NOW), costs, 'browser-access': { requireBrowserToken: false, envLocked: false, invitedTailnetUsers: ['alex@example.com'] }, architecture: map.architecture, 'architecture/overlays': map.overlays, 'typed-input': leadTyped } });
    // GY-5444: the dashboard's own top bar, not a heading named Work, which the sign-in screen's 'Keep the work moving forward.' matched.
    await expect(page.locator('header.main-top-bar')).toBeVisible({ timeout: 15_000 });
    const found: string[] = [];
    const targetPages = viewport.width === 1024 ? pages.filter(([id]) => id === 'home') : pages;
    for (const [id, seeded] of targetPages) {
      await open(page, id);
      if (seeded) await expect(page.getByRole('main'), `${id} shows its seeded items`).toContainText(seeded);
      if (id === 'goals') {
        // GY-5455: the goal whose every change is served never says it waits for the deploy, in its row or on its page: a review starts within the hour.
        const servedRow = page.locator(`.goal-row[data-goal="${servedGoal}"]`);
        await expect(servedRow, `${id}: the served goal's row names the review it is owed`).toContainText('Milestone review starts within the hour ›');
        expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth), `${id}: the Milestones list never scrolls sideways`).toBeLessThanOrEqual(0);
        await servedRow.click();
        const review = page.getByRole('region', { name: 'Milestone review' });
        await expect(review.locator('[data-fact="goal-review"]'), `${id}: the served goal's page says a review starts within the hour`).toHaveText('Milestone review starts within the hour');
        await expect(page.locator('main'), `${id}: a served goal never waits for the deploy`).not.toContainText('waits for the deploy');
      }
      // GY-5369: at 1280 px and GY-5376: at 390 px the owner's real-sized figures reach the pill mid-view and it reads whole.
      if (viewport.width === 1280 || viewport.width === 390) await pillWhole(page, id, viewport.width);
      await expect(page.locator('main .empty'), `${id} is not in its empty state`).toHaveCount(0);
      if (id === 'home') {
        await expect(page.locator('[data-velocity]'), `home finishes reading milestone merges at ${viewport.width} px`).not.toContainText('Reading milestone merges…', { timeout: 15_000 });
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
      if (id === 'access') {
        const panel = page.locator('[data-browser-access]');
        await expect(panel, `access shows tokenless Settings control at ${viewport.width} px`).toBeVisible({ timeout: 15_000 });
        const toggle = panel.locator('.browser-access-toggle');
        const checkbox = panel.getByLabel('Require browser token');
        await expect(checkbox).not.toBeChecked();
        await expect(panel).toContainText('alex@example.com');
        const box = (await panel.boundingBox())!;
        expect(box.x, `browser-access starts on screen at ${viewport.width} px`).toBeGreaterThanOrEqual(0);
        expect(box.x + box.width, `browser-access ends on screen at ${viewport.width} px`).toBeLessThanOrEqual(viewport.width + 0.5);
        const toggleBox = (await toggle.boundingBox())!;
        const checkboxBox = (await checkbox.boundingBox())!;
        expect(checkboxBox.width, `checkbox is intrinsic width at ${viewport.width} px`).toBeLessThanOrEqual(28);
        const labelRect = await toggle.evaluate(el => {
          const walker = document.createTreeWalker(el, NodeFilter.SHOW_TEXT);
          const range = document.createRange();
          let node: Node | null;
          while ((node = walker.nextNode())) {
            if (node.textContent?.trim()) { range.selectNodeContents(node); break; }
          }
          const rect = range.getBoundingClientRect();
          return { x: rect.x, y: rect.y, width: rect.width, height: rect.height };
        });
        expect(labelRect.x - (checkboxBox.x + checkboxBox.width), `label sits right beside checkbox at ${viewport.width} px`).toBeGreaterThanOrEqual(0);
        expect(labelRect.x - (checkboxBox.x + checkboxBox.width), `label is not pushed away from checkbox at ${viewport.width} px`).toBeLessThanOrEqual(20);
        expect(Math.abs((labelRect.y + labelRect.height / 2) - (checkboxBox.y + checkboxBox.height / 2)), `checkbox and label align vertically at ${viewport.width} px`).toBeLessThanOrEqual(8);
        expect(toggleBox.height, `toggle label stays on one line at ${viewport.width} px`).toBeLessThanOrEqual(36);
      }
      if (id === 'lead') {
        // GY-5425: the goal-velocity line, under the status line: three goal merges a day, chains taking 3 h, beside the share of the day's nine merges that are repairs.
        const velocity = page.locator('[data-goal-velocity]');
        await expect(velocity, `lead shows goal velocity at ${viewport.width} px`).toBeVisible({ timeout: 15_000 });
        await expect(velocity, `lead's goal velocity reads the seed at ${viewport.width} px`).toHaveText('Goal work: 3 merges/day · 3 h chain lead time · 22% reactive fixes');
        const velocityBox = (await velocity.boundingBox())!;
        expect(velocityBox.x, `goal velocity starts on screen at ${viewport.width} px`).toBeGreaterThanOrEqual(0);
        expect(velocityBox.x + velocityBox.width, `goal velocity ends on screen at ${viewport.width} px`).toBeLessThanOrEqual(viewport.width);
        expect(velocityBox.y, `goal velocity sits above the composer at ${viewport.width} px`).toBeLessThan((await page.locator('#lead-message').boundingBox())!.y);
        await expect(page.locator('.lead-status'), `the Lead's session line keeps its own line at ${viewport.width} px`).not.toContainText('Goal work');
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
        // GY-5421: the plan review is newer than the Lead's last decision, so it is the latest update, above the composer, whole.
        const latest = page.locator('[data-latest-update]');
        await expect(latest, `lead shows one latest update at ${viewport.width} px`).toHaveCount(1);
        await expect(latest).toHaveAttribute('data-plan-review');
        await expect(latest).not.toContainText('configurations');
        expect(box.y + box.height, `plan review does not overlap composer at ${viewport.width} px`).toBeLessThanOrEqual(composer.y + 1);
        // The operator's newest line opens at its first words, never at a mid-word tail like 'ations'.
        const feedBox = (await page.locator('.lead-feed').boundingBox())!;
        const newest = page.locator('.lead-feed > .lead-entry').last();
        await expect(newest).toContainText(operatorLine);
        expect((await newest.boundingBox())!.y, `the newest message starts inside the feed at ${viewport.width} px`).toBeGreaterThanOrEqual(feedBox.y - 1);
        const cause = review.locator('.lead-plan-review-cause');
        await expect(cause, `plan review details start collapsed at ${viewport.width} px`).toBeHidden();
        await summary.click();
        await expect(cause, `plan review details expand on click at ${viewport.width} px`).toBeVisible();
        await expect(cause).toContainText('unblock, split, reorder or drop items');
        expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth), `lead expanded plan review never scrolls sideways at ${viewport.width} px`).toBeLessThanOrEqual(0);
        await summary.click();
        await expect(cause).toBeHidden();
        // A newer decision arrives mid-view: the latest update becomes that decision in full, and the plan review steps below the composer.
        if (viewport.width === 390 || viewport.width === 1440) {
          ledger.push(newerDecision);
          await expect(latest, `lead's latest update follows a live decision at ${viewport.width} px`).toContainText('Priority for “Cut the documentation to a short set” moved to P0', { timeout: 20_000 });
          await expect(latest).toHaveCount(1);
          await expect(latest).not.toHaveAttribute('data-plan-review');
          // Shown once: the decision under Latest update leaves the feed, keeping its buttons where it stands.
          await expect(page.getByText('Priority for “Cut the documentation to a short set” moved to P0', { exact: true })).toHaveCount(1);
          await expect(latest.getByRole('button', { name: 'Undo' })).toBeVisible();
          const line = (await latest.boundingBox())!;
          expect(line.x + line.width, `latest decision ends on screen at ${viewport.width} px`).toBeLessThanOrEqual(viewport.width);
          expect(line.y + line.height, `latest decision sits above the composer at ${viewport.width} px`).toBeLessThanOrEqual(composer.y + 1);
          expect((await summary.boundingBox())!.y, `plan review moves below the composer at ${viewport.width} px`).toBeGreaterThanOrEqual(composer.y + composer.height - 1);
        }
      }
      const read = await page.evaluate(() => ({ sideways: document.documentElement.scrollWidth - document.documentElement.clientWidth, text: document.body.innerText }));
      expect(read.sideways, `${id} never scrolls sideways at ${viewport.width} px`).toBeLessThanOrEqual(0);
      if (id === 'home') {
        expect(read.text, `home never shows Age unknown at ${viewport.width} px`).not.toContain('Age unknown');
        expect(read.text, `home never shows stuck Reading milestone merges at ${viewport.width} px`).not.toContain('Reading milestone merges…');
      }
      for (const line of read.text.split('\n')) if (internal.test(line)) found.push(`${id}: ${line.trim()}`);
    }
    expect(found, `internal words outside Details at ${viewport.width} px`).toEqual([]);

    // GY-5356 AC-2: the Milestones nav tab and page render cleanly at 1440px and 390px.
    if (viewport.width !== 1024) {
      const milestonesTab = page.getByRole('navigation', { name: 'Main' }).getByRole('link', { name: 'Milestones', exact: true });
      await expect(milestonesTab, `Milestones nav tab shows at ${viewport.width} px`).toBeVisible();
      await milestonesTab.click();
      await expect(page.getByRole('heading', { name: 'Milestones', level: 1 }), `Milestones heading shows at ${viewport.width} px`).toBeVisible({ timeout: 15_000 });
      await expect(page.locator('main .page-fact').first()).not.toHaveText(/…$/, { timeout: 15_000 });
      const milestonesRead = await page.evaluate(() => ({ sideways: document.documentElement.scrollWidth - document.documentElement.clientWidth, text: document.body.innerText }));
      expect(milestonesRead.sideways, `milestones never scrolls sideways at ${viewport.width} px`).toBeLessThanOrEqual(0);
      for (const line of milestonesRead.text.split('\n')) if (internal.test(line)) found.push(`milestones: ${line.trim()}`);
      expect(found, `milestones internal words outside Details at ${viewport.width} px`).toEqual([]);
    }

    // GY-5330 AC-2: the seeded Map at 1440 names every district and its largest buildings, and draws a bounded set of roads, not every linked pair.
    // GY-5332 AC-2: at 390 every district's sign shows, no two share a pixel of the page and each lies whole inside the viewport.
    if (viewport.width !== 1440 && viewport.width !== 390) return;
    // Proof seam (GY-5405): under PAGES_SEEDED_REVIEW_GPU_CRASHES the browser's GPU process crashes three times before the Map opens.
    if (process.env.PAGES_SEEDED_REVIEW_GPU_CRASHES && viewport.width === 1440) {
      await gpuProcessCrashes(page);
      console.log("pages-seeded-review: the browser's GPU process crashed three times");
    }
    await page.evaluate(() => { location.hash = 'map'; });
    await expect(page.locator('[data-map-canvas][data-camera]')).toHaveAttribute('data-camera', /^-?[\d.]+,-?[\d.]+$/, { timeout: 15_000 });
    await expect.poll(async () => (await sceneState(page)).buildings.length, { timeout: 15_000 }).toBe(map.knowledge.components.length);
    const districts = new Set(map.knowledge.components.map(component => component.district));
    if (viewport.width === 390) {
      await expectHolds(async () => {
        expect(new Set((await expectDistrictSignsPlaced(page, 'the seeded Map at 390')).map(tag => tag.id)), 'every district is named at 390').toEqual(districts);
      }, 'the seeded Map at 390 names every district with its sign apart, inside the viewport');
      await noSideScroll(page, 'the seeded Map at 390');
      return;
    }
    const tags = await expectLabelsPlaced(page, 'the seeded Map at 1440');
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

// GY-5444: the QA walk opens each page afresh, signed in with a stored session, right after a deploy, while the control plane
// is still starting and answers /api/work-snapshot 503 (src/server/main.ts). A signed-in owner sees the dashboard, never the
// sign-in screen; once startup completes the page fills in.
for (const viewport of qaViewports) {
  test(`e2e:pages-seeded-review — a signed-in owner opening each page while the control plane starts sees the dashboard, not the sign-in screen, at ${viewport.width} px`, async ({ page }) => {
    test.setTimeout(180_000);
    await page.clock.setFixedTime(new Date(NOW));
    await page.routeWebSocket(/\/api\/terminal/, () => {});
    await serveXterm(page);
    await page.setViewportSize(viewport);
    let starting = true;
    await installApiFixture(page, { board: true, status: { project: { delivery } }, routes: { 'agent-registry': fleetView(registry, NOW), costs }, onRoute: (route, path, _url, fallback) =>
      path === 'work-snapshot' && starting ? route.fulfill({ status: 503, json: { error: 'Startup initialization has not completed; retry shortly', retryable: true, starting: true } }) : fallback() });
    await page.addInitScript(token => localStorage.setItem('graphyard-token', token), FIXTURE_TOKEN);
    for (const id of qaRotation) {
      starting = true;
      await page.goto(`/#${id}`);
      await expect(page.locator('header.main-top-bar'), `${id} opens the dashboard while the control plane starts at ${viewport.width} px`).toBeVisible({ timeout: 15_000 });
      await expect(page.locator('input[type="password"]'), `${id} shows no sign-in screen at ${viewport.width} px`).toHaveCount(0);
      await expect(page.getByText('Verifying connection'), `${id} leaves the splash at ${viewport.width} px`).toHaveCount(0);
      await expect(page.locator('main .empty'), `${id} claims no empty state before it has read its work at ${viewport.width} px`).toHaveCount(0);
      starting = false;
      if (id === 'releases') await expect(page.getByRole('group', { name: 'Merged on main' }).or(page.getByLabel('Merged on main')), `releases fills in once startup completes at ${viewport.width} px`).toBeVisible({ timeout: 15_000 });
      else await expect(page.getByRole('main'), `${id} leaves no loading line once startup completes at ${viewport.width} px`).not.toHaveText(loadingLine, { timeout: 15_000 });
    }
  });
}

// GY-5376 AC-1: a stalled day — 120 faults, the last health pass 1200 min ago and 120 checks, more than the phone's row holds —
// still reads the whole fault status at 390 px; the activity figures alone trim, once the live poll has grown them too.
// GY-5437 AC-2: with this three-digit count the pill still reads 'Caretaker:' (pillFits) on one line.
test('e2e:pages-seeded-review — a busier day keeps the whole fault status at 390 px, the activity figures trimming first', async ({ page }) => {
  await page.clock.setFixedTime(new Date(NOW));
  await page.routeWebSocket(/\/api\/terminal/, () => {});
  await page.setViewportSize({ width: 390, height: 844 });
  const bar = ownerBar(), seeded = bar.status().caretaker.faults.slice(0, 3);
  await openSignedIn(page, { board: true, hash: '#lead', onRoute: bar.onRoute, status: () => ({ ...bar.status(), checksRunning: 120,
    caretaker: { checkedAt: iso(-1200 * minute), faults: [...seeded, ...Array.from({ length: 117 }, (_, n) => ({ view: 'lead', summary: `Job ${n + 1} starved for an hour.` }))] } }) });
  await expect(page.locator('#lead-message')).toBeVisible({ timeout: 15_000 });
  const pill = page.locator('header.main-top-bar .caretaker-pill');
  await expect(pill.locator('.caretaker-count')).toContainText('120 faults · 1200 min ago');
  await expect(pill.locator('.activity-strip'), 'the live figures reach the pill').toHaveAttribute('data-shipped-tonight', '137', { timeout: 15_000 });
  await pillFits(page, 'lead', 390, false);
  // The day is busier than the row holds, so the strip did give way; the count, which shrinks no share, did not.
  const strip = await pill.locator('.activity-strip').evaluate(node => ({ scroll: node.scrollWidth, client: node.clientWidth }));
  expect(strip.scroll, 'the activity figures trim on a busier day').toBeGreaterThan(strip.client);
});

// GY-5348: every work snapshot the owner's pages read stays within a per-item budget, and the first
// load of Overview and Goals carries no done item. The seed's board plus 600 deliveries under a goal
// with open items, served as the control plane serves them: the default read is the open items in
// their board fields (dashboardWork) with counts over every item; view=closed is the done items,
// narrowed by after= and goal= as the server narrows them.
const perItemBytes = 8_192, envelopeBytes = 16_384;
test('e2e:pages-seeded-review — GY-5348: Overview, Goals, Work, Lead and Map read work snapshots within a per-item budget, and Overview and Goals read no done item', async ({ page }) => {
  test.setTimeout(180_000);
  await page.clock.setFixedTime(new Date(NOW));
  await page.routeWebSocket(/\/api\/terminal/, () => {});
  await serveXterm(page);
  await page.setViewportSize({ width: 1440, height: 900 });
  const template = realDeliveredWork()[0];
  const board = boardWork().map((w, n) => w.stage === 'done' ? w : { ...w, goal: n % 2 ? 'Ship checkout' : 'Calm orders' });
  const crowd = Array.from({ length: 600 }, (_, n) => ({ ...template, id: `00000000-0000-4000-9000-${String(n).padStart(12, '0')}`, key: `GY-${2000 + n}`, title: `Delivered change ${n}`, goal: n % 2 ? 'Ship checkout' : 'Calm orders' }));
  const all = [...board, ...crowd];
  const counts = dashboardCounts(all, NOW, new Date(NOW).setHours(0, 0, 0, 0));
  let current = 'work';
  const reads: { page: string; query: string; bytes: number; items: number; done: number }[] = [];
  page.on('response', async response => {
    const url = new URL(response.url());
    if (url.pathname !== '/api/work-snapshot') return;
    const text = await response.text().catch(() => ''), body = JSON.parse(text || '{}') as { work?: { stage: string }[] };
    reads.push({ page: current, query: url.search, bytes: Buffer.byteLength(text), items: body.work?.length ?? 0, done: body.work?.filter(w => w.stage === 'done').length ?? 0 });
  });
  await installApiFixture(page, { board: true, status: { project: { delivery } }, routes: { 'agent-registry': fleetView(registry, NOW), costs }, onRoute: (route, path, url, fallback) => {
    if (path !== 'work-snapshot') return fallback();
    const view = url.searchParams.get('view'), after = url.searchParams.get('after'), goal = url.searchParams.get('goal');
    const work = view === 'closed'
      ? all.filter(w => w.stage === 'done' && (!after || Date.parse(w.delivery?.mergedAt ?? w.updatedAt) >= Date.parse(after)) && (!goal || (!!w.goal && goalName(w.goal) === goal)))
      : all.filter(w => w.stage !== 'done').map(w => dashboardWork(w));
    return route.fulfill({ json: { work, counts, now: new Date(NOW).toISOString(), cursor: new Date(NOW).toISOString(), jobs: [], view: view ?? 'dashboard' } });
  } });
  const landmarks: Record<string, () => ReturnType<Page['locator']>> = {
    home: () => page.getByRole('region', { name: 'Changes by state' }),
    goals: () => page.locator('.goal-row[data-goal="Ship checkout"]'),
    work: () => page.getByRole('heading', { name: 'Work', level: 1 }),
    lead: () => page.locator('#lead-message'),
    // This fixture serves no map, so the Map's fact line is empty once its reply lands: the heading is what stays.
    map: () => page.getByRole('heading', { name: 'Map', level: 1 }),
  };
  // Each page's first load: the dashboard opened at its address, signed in afresh.
  for (const [id, landmark] of Object.entries(landmarks)) {
    current = id;
    if (page.url().startsWith('http')) { await page.evaluate(() => { sessionStorage.clear(); localStorage.clear(); }); await page.goto('about:blank'); }
    await signIn(page, `#${id}`);
    await expect(landmark(), `${id} shows`).toBeVisible({ timeout: 15_000 });
    // The page's own reads, answered, before the next page opens.
    await page.waitForLoadState('networkidle');
  }
  expect(new Set(reads.map(read => read.page)), 'every page read the snapshot on its first load').toEqual(new Set(Object.keys(landmarks)));
  for (const read of reads) {
    const budget = envelopeBytes + perItemBytes * read.items;
    expect(read.bytes, `${read.page} ${read.query || 'snapshot'}: ${read.bytes} bytes for ${read.items} items, over ${perItemBytes} bytes an item`).toBeLessThanOrEqual(budget);
    if (read.page === 'home' || read.page === 'goals') expect(read.done, `${read.page} ${read.query || 'snapshot'} carried done items on its first load`).toBe(0);
  }
  expect(reads.filter(read => read.page === 'lead' && read.done > 0).length, 'Lead still reads its history').toBeGreaterThan(0);
});

// GY-5428: a goal's Verified live and Delivery's 'awaiting release' count from one commit. Over a real history with
// two merges past the served commit, each page's number is the server's own derivation from it (liveRelease,
// readMainAndPending, deliveryStatus and dashboardCounts over the same status), and the two agree.
test('e2e:pages-seeded-review — GY-5428: with two of a goal\'s three merges past the served commit, the Goal page and Delivery agree on how many changes wait for release', async ({ page }) => {
  test.setTimeout(120_000);
  await page.clock.setFixedTime(new Date(NOW));
  await page.routeWebSocket(/\/api\/terminal/, () => {});
  await page.setViewportSize({ width: 1280, height: 800 });
  const world = await servedReleaseWorld('pages-seeded-release');
  try {
    const goal = 'Statuses tell the truth';
    const template = realDeliveredWork()[0];
    const merged = (n: number, title: string, mergeSha: string, hoursAgo: number) => ({ ...template, id: `00000000-0000-4000-9000-${String(n).padStart(12, '0')}`, key: `GY-${n}`, title, goal,
      stageEnteredAt: iso(-hoursAgo * 60 * minute), updatedAt: iso(-hoursAgo * 60 * minute), delivery: { ...template.delivery, mergeSha, mergedAt: iso(-hoursAgo * 60 * minute) } });
    const done = [merged(300, 'Change one, live', world.first, 5), merged(301, 'Change two, merged after the release', world.second, 2), merged(302, 'Change three, merged after the release', world.third, 1)];
    // What /api/status derives from that history: the merges the served commit does not hold, and the commits past it.
    const read = async (args: readonly string[]) => world.repo.git(...args);
    const live = await liveRelease(world.repo.root, world.served, world.third, done, read);
    const { pending } = await readMainAndPending(world.repo.root, 'main', world.served, read);
    const status = { live: { ...live!, weeklyWaiting: pending }, deliveryStatus: deliveryStatus({ main: world.third, pending }, { commit: world.served, at: iso(-20 * minute), stale: false }, null) };
    const all = [...boardWork(), ...done];
    const counts = dashboardCounts(all, NOW, new Date(NOW).setHours(0, 0, 0, 0), releaseView(status));
    await openSignedIn(page, { board: true, hash: '#goals', status, onRoute: (route, path, url, fallback) => {
      if (path !== 'work-snapshot') return fallback();
      // As the server answers them: the open items with counts over every item, and a goal's own done items for view=closed.
      const goalRead = url.searchParams.get('goal');
      const work = url.searchParams.has('view') ? all.filter(item => item.stage === 'done' && (!goalRead || (!!item.goal && goalName(item.goal) === goalRead))) : all.filter(item => item.stage !== 'done').map(dashboardWork);
      return route.fulfill({ json: { work, counts, jobs: [], now: iso(0) } });
    } });
    await page.locator(`.goal-row[data-goal="${goal}"]`).click();
    const facts = page.getByRole('region', { name: 'Milestone', exact: true });
    await expect(facts.locator('[data-fact="verified"]'), 'the Milestone page counts the one merge the served commit holds').toHaveText('1 of 3 changes', { timeout: 15_000 });
    await expect(facts.locator('[data-fact="outcome"]'), 'the Outcome check is not Met while two merges wait').toHaveText('1 of 3 live');
    await expect(page.getByRole('region', { name: 'Milestone items' }).locator(`[data-item="GY-300"]`)).toContainText(/Live · \d/);
    await expect(page.getByRole('region', { name: 'Milestone items' }).locator(`[data-item="GY-302"]`)).toContainText(/Merged, not live yet · \d/);
    const counted = /(\d+) of (\d+) changes/.exec((await facts.locator('[data-fact="verified"]').textContent()) ?? '')!;
    await page.evaluate(() => { location.hash = 'releases'; });
    const onMain = page.getByLabel('Merged on main', { exact: true });
    await expect(onMain, 'Delivery counts the commits past the served commit').toContainText(`${world.third.slice(0, 8)} ${pending} awaiting release`, { timeout: 15_000 });
    await expect(page.getByLabel('Observed serving', { exact: true })).toContainText(world.served.slice(0, 8));
    // The two pages agree: what the goal has beyond its verified live count is what Delivery says awaits release.
    const [verified, changes] = [Number(counted[1]), Number(counted[2])];
    expect([verified, changes, pending], 'verified live, changes, awaiting release').toEqual([1, 3, 2]);
    expect(changes - verified, `${changes} changes, ${verified} verified live: the rest wait for release`).toBe(pending);
  } finally { await world.close(); }
});

// GY-5366: the Tests page over a live-sized ledger (browser-tests/tests-ledger-main.ts: 600 cases, 20 runs
// each with their step output) served by a real control plane finishes reading within the QA walk's 15 s
// at 1440 and 390 px in one read of at most 32 KB a case, and a run's step output still shows when its
// evidence is opened.
test.describe('e2e:pages-seeded-review — the Tests page over a live-sized ledger', () => {
  test.describe.configure({ mode: 'serial' });
  let ledger: Awaited<ReturnType<typeof testsLedger>>;
  test.beforeAll(async () => { test.setTimeout(300_000); ledger = await testsLedger(); });
  test.afterAll(async () => { await ledger?.close(); });
  for (const width of [1440, 390]) {
    test(`e2e:pages-seeded-review — the Tests page finishes reading a live-sized ledger at ${width} px`, async ({ page }) => {
      test.setTimeout(120_000);
      await page.setViewportSize({ width, height: 900 });
      const reads: number[] = [];
      page.on('requestfinished', request => { if (new URL(request.url()).pathname === '/api/tests') void request.sizes().then(sizes => reads.push(sizes.responseBodySize)); });
      await openSignedIn(page, { board: true, hash: '#tests', onRoute: (route, path, url, fallback) => path.startsWith('tests') ? ledger.serve(route, path, url.search) : fallback() });
      const runs = page.locator('summary').filter({ hasText: 'Latest test runs' });
      await expect(runs, `the Tests page shows at ${width} px`).toBeVisible({ timeout: 15_000 });
      await expect(page.getByRole('main'), `the Tests page leaves no loading line at ${width} px`).not.toHaveText(loadingLine, { timeout: 15_000 });
      await expect(runs).toContainText('600 proofs');
      // What a run prints stays out of the page's one read: each case's summary keeps within 32 KB, however long its steps' output.
      expect(reads.length, 'the Tests page read /api/tests').toBeGreaterThan(0);
      for (const bytes of reads) expect(bytes, `/api/tests: ${bytes} bytes for 600 cases`).toBeLessThanOrEqual(600 * 32_000);
      if (width !== 1440) { expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth)).toBeLessThanOrEqual(0); return; }
      await runs.click();
      await page.getByRole('button', { name: 'By item and criterion' }).click();
      const row = page.locator('tr[data-case="ledger-case-000"]');
      await row.locator('summary', { hasText: 'History' }).click();
      const evidence = row.locator('ul.run-history > li').first().locator('details.run-evidence');
      await expect(evidence.locator('summary')).toContainText('Evidence & Screenshots · 1 step');
      await evidence.locator('summary').click();
      await expect(evidence, 'opening a run shows its step output').toContainText('[chromium] › browser-tests/ledger-case-000.spec.ts:41:3');
    });
  }
});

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

// GY-5423: a slow /api/status does not hold the first load on 'Verifying connection…'. Over the seed and its
// long-titled goal, with every status read held back, the dashboard opens on its snapshot — Goals lists the goal
// under a top bar that does not yet know the repository, and every seeded page stands without its status — and
// the header fills in when the status answers.
test('e2e:pages-seeded-review — GY-5423: a slow /api/status does not keep the first load on Verifying connection…', async ({ page }) => {
  await page.clock.setFixedTime(new Date(NOW));
  await page.routeWebSocket(/\/api\/terminal/, () => {});
  await serveXterm(page);
  const goal = longGoalBoard();
  await installApiFixture(page, { board: true, routes: goal.routes });
  const status = await holdStatus(page);
  const faults: string[] = [];
  page.on('pageerror', error => faults.push(error.message));
  await signIn(page, '#goals');
  const fact = page.locator('main .page-fact').first();
  // The status has not answered: the sign-in page is gone and Goals lists its goal on the snapshot alone, under a
  // top bar that does not yet know the repository.
  await expect(page.locator(`.goal-row[data-goal="${LONG_GOAL}"]`)).toBeVisible({ timeout: 15_000 });
  await expect(fact).toHaveText('1 open · 0 delivered');
  await expect(page.getByText('Verifying connection…')).toHaveCount(0);
  await expect(page.locator('.repo-pill')).toHaveCount(0);
  expect(status.held, 'the status read is still held').toBeGreaterThan(0);
  // Every seeded page stands without its status: opened by its address, each shows its heading and none faults on the
  // status's absence. Overview, Work and Goals read true without it; every other page, and an opened item, states facts only
  // the status knows (who is signed in, what is live, which settings apply), so it reads 'Loading…' under its heading
  // and never the refusal, 'You are watching', 'Not verified' or a settings count the status has not said.
  const held = [...pages.map(([id]) => id), 'needs-you', 'releases', 'settings'];
  for (const id of held) {
    await page.evaluate(hash => { location.hash = hash; }, id === 'item' ? 'GY-21' : id);
    await expect(page.locator('main.main h1').first(), `${id} shows its heading while the status is held`).toBeVisible({ timeout: 15_000 });
    if (!['home', 'work', 'goals'].includes(id)) {
      await expect(fact, `${id} says it is loading while the status is held`).toHaveText('Loading…');
      await expect(page.getByRole('main'), `${id} states nothing the status has not said`).not.toContainText(/sign in as|You are watching|Not verified|reverts|answer/i);
    }
    await expect(page.locator('.caretaker-pill'), `${id}'s top bar shows no all-clear while the status is held`).toContainText('Caretaker: checking…');
    await expect(page.locator('.caretaker-pill')).not.toContainText('✓');
    expect(faults, `${id} raised no fault while the status was held`).toEqual([]);
  }
  // The loading pages fit the phone and the laptop with no horizontal scroll.
  for (const width of [390, 1280]) {
    await page.setViewportSize({ width, height: 844 });
    await expect(fact).toHaveText('Loading…');
    expect(await page.evaluate(() => document.documentElement.scrollWidth <= document.documentElement.clientWidth), `no horizontal scroll at ${width} px`).toBe(true);
  }
  await expect(page.locator('.repo-pill')).toHaveCount(0);
  // The status answers: the header fills in, and the page that was loading shows its facts.
  status.release();
  await expect(page.locator('.repo-pill')).toContainText('fixture/shop', { timeout: 15_000 });
  await expect(page.locator('.caretaker-pill')).not.toContainText('checking…');
  await expect(fact, 'Settings shows its facts once the status answers').not.toHaveText('Loading…', { timeout: 15_000 });
  for (const id of ['lead', 'needs-you', 'releases', 'item']) {
    await page.evaluate(hash => { location.hash = hash; }, id === 'item' ? 'GY-21' : id);
    await expect(page.locator('main.main h1').first(), `${id} shows its heading once the status answers`).toBeVisible({ timeout: 15_000 });
    await expect(page.locator('main .page-fact', { hasText: 'Loading…' }), `${id} shows its facts once the status answers`).toHaveCount(0, { timeout: 15_000 });
  }
  await open(page, 'goals');
  await expect(page.locator(`.goal-row[data-goal="${LONG_GOAL}"]`)).toBeVisible();
  await expect(fact).toHaveText('1 open · 0 delivered');
  expect(faults).toEqual([]);
});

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
    await expect(page.getByRole('region', { name: 'Milestone items' }).locator('.goal-row .muted').first()).toContainText('In review', { timeout: 15_000 });
    await expectGoalTitlesRead(page, viewport.width, 'after a live update');
  });
}

// GY-5443: the QA walk (scripts/goal-review-pages.mjs: a stored token, then the page's address) saw Goals at 1140 and
// 1280 px still on the sign-in splash after its 15 s wait. On the live install under load each of the owner's first
// reads answered about 8 s late, and the dashboard read its snapshot only after the status read, so the owner waited
// for both. Here each first read answers 8 s late, at every width the walk opens.
for (const { width, height } of qaViewports) {
  test(`e2e:pages-seeded-review — a signed-in owner opening Milestones at ${width} px on a live-paced install is past the sign-in screen within the walk's 15 s`, async ({ page }) => {
    test.setTimeout(60_000);
    await page.setViewportSize({ width, height });
    await installApiFixture(page, { board: true, routes: longGoalBoard().routes, onRoute: async (route, path, url, fallback) => {
      if (path === 'status' || path === 'board' || (path === 'work-snapshot' && !url.search)) await new Promise(resolve => setTimeout(resolve, 8_000));
      return fallback();
    } });
    await page.addInitScript(token => localStorage.setItem('graphyard-token', token), FIXTURE_TOKEN);
    await page.goto('/#goals');
    await expect(page.getByRole('heading', { name: 'Milestones', exact: true, level: 1 }), `Milestones is past the sign-in screen within the walk's 15 s at ${width} px`).toBeVisible({ timeout: 15_000 });
    await open(page, 'goals');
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
  for (const destination of ['Overview', 'Work', 'Milestones', 'Delivery', 'Map', 'Lead', 'Settings']) {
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
  await expect(page.getByRole('heading', { name: 'Milestones', exact: true, level: 1 })).toBeVisible({ timeout: 15_000 });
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

// GY-5421: while the Lead's events load, the latest update says it is loading, never a false 'Nothing yet'; with no
// decision and no plan review it says so in a sentence. A filing that arrives shows once, its title left-aligned under the heading.
test('e2e:pages-seeded-review — GY-5421: the Lead page at 390 px loads, names an absent latest update, then shows a new filing once', async ({ page }) => {
  await page.clock.setFixedTime(new Date(NOW));
  await page.routeWebSocket(/\/api\/terminal/, () => {});
  await serveXterm(page);
  await page.setViewportSize({ width: 390, height: 844 });
  let release!: () => void;
  const held = new Promise<void>(done => { release = done; });
  const ledger: unknown[] = [];
  const title = 'Cut the documentation to a short set';
  await openSignedIn(page, { board: true, hash: '#master', routes: { 'typed-input': leadTyped },
    onRoute: async (route, path, url, fallback) => {
      if (path !== 'events' || !url.searchParams.has('kind')) return fallback();
      await held;
      return route.fulfill({ json: ledger });
    } });
  await expect(page.getByRole('heading', { name: 'Lead', exact: true, level: 1 })).toBeVisible({ timeout: 15_000 });
  await expect(page.locator('.lead-feed > .lead-entry').last()).toContainText(operatorLine, { timeout: 15_000 });
  const latest = page.locator('[data-latest-update]');
  await expect(latest).toHaveText("Loading the Lead's latest update…");
  release();
  await expect(latest).toHaveText("Nothing yet: the Lead's decisions and plan reviews show here.");
  await expect(page.locator('[data-plan-review]')).toHaveCount(0);
  ledger.push({ seq: '43', work_id: itemId(title), actor: 'lead', kind: 'create', created_at: iso(-3 * 60_000), details: {} });
  const filed = latest.getByRole('button', { name: title });
  await expect(filed).toBeVisible({ timeout: 20_000 });
  await expect(page.getByText(title, { exact: true })).toHaveCount(1);
  expect(await filed.evaluate(element => getComputedStyle(element).textAlign)).toBe('left');
  // Older than the operator's long line, the filing is still what the feed opens at, its top on screen.
  await expect(latest).toHaveAttribute('data-kind', 'task');
  const heading = (await page.getByRole('heading', { name: 'Latest update' }).boundingBox())!;
  const feedBox = (await page.locator('.lead-feed').boundingBox())!;
  const card = (await latest.locator('.lead-card').boundingBox())!;
  expect(card.y, 'the filed card opens at the top of the feed').toBeGreaterThanOrEqual(feedBox.y - 1);
  expect(card.y, 'the filed card starts inside the feed').toBeLessThan(feedBox.y + feedBox.height);
  expect(card.x, 'the filed card lines up with the Latest update heading').toBeLessThanOrEqual(heading.x + 1);
  expect(card.x + card.width, 'the filed card ends on screen').toBeLessThanOrEqual(390);
  expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth)).toBeLessThanOrEqual(0);
});

// GY-5331 / GY-5389: on the seeded Map at 1440 no OverviewBrief floats over the scene. When main turns red with a
// reason long enough to wrap the gate alarm over several lines, at 1440 and 1280 the alarm covers no part of the base.
import { expectBaseClearOfBrief } from './map-scene';
test('e2e:pages-seeded-review — GY-5331/GY-5389: the Map renders no OverviewBrief and the gate alarm covers no building, station or label at 1440/1280', async ({ page }) => {
  test.setTimeout(180_000);
  await page.clock.setFixedTime(new Date(NOW));
  await page.routeWebSocket(/\/api\/terminal/, () => {});
  await serveXterm(page);
  await page.setViewportSize({ width: 1440, height: 900 });
  const map = await seededMap();
  let red = false;
  const check = { red: true, reason: 'the release check failed on main: e2e:home-is-map timed out waiting for the canvas, and two unit suites failed after the merge of the last batch' };
  await openSignedIn(page, { board: true, hash: '#map', status: () => ({ project: { delivery }, ...(red ? { deliveryStatus: { check } } : {}) }),
    routes: { flow, 'agent-registry': fleetView(registry, NOW), costs, architecture: map.architecture, 'architecture/overlays': map.overlays } });
  await expect(page.locator('[data-map-canvas][data-camera]')).toHaveAttribute('data-camera', /^-?[\d.]+,-?[\d.]+$/, { timeout: 15_000 });
  await expect.poll(async () => (await sceneState(page)).buildings.length, { timeout: 15_000 }).toBe(map.knowledge.components.length);
  await expect(page.locator('[data-map-brief]')).toHaveCount(0);
  await expectBaseClearOfBrief(page, 'the seeded Map at 1440');
  await noSideScroll(page, 'the seeded Map at 1440');
  red = true;
  await page.reload();
  const alarm = page.locator('[data-map-gate-alarm]');
  await expect(alarm).toBeVisible({ timeout: 15_000 });
  for (const width of [1440, 1280]) {
    await page.setViewportSize({ width, height: width === 1440 ? 900 : 800 });
    await expect(page.locator('[data-map-brief]')).toHaveCount(0);
    expect((await alarm.boundingBox())!.height, 'the long gate alarm wraps over several lines').toBeGreaterThan(40);
    await expect.poll(async () => { try { await expectBaseClearOfBrief(page, `the seeded Map with main red at ${width}`); return 'clear'; } catch (error) { return String(error); } }, { timeout: 10_000 }).toBe('clear');
    await noSideScroll(page, `the seeded Map with main red at ${width}`);
  }
});

// GY-5439: the reads behind "Loading test cases…" and "Loading tests…" — GET /api/scenarios/library and GET /api/tests — waited
// for the coordination lock and opened every work document and every run document on a loaded install, so the QA walk found
// Goals, Releases, Map, Settings, Needs-you and the Tests page on a loading line past its 15 s. On the realistic seed served
// by the real control plane, both pages leave their loading line while another writer holds the coordination lock.
test.describe('e2e:pages-seeded-review — the test-case reads on the realistic seed while the coordination lock is held', () => {
  test.describe.configure({ mode: 'serial' });
  let plane: Awaited<ReturnType<typeof seededPlane>>;
  test.beforeAll(async () => { test.setTimeout(900_000); plane = await seededPlane(); });
  test.afterAll(async () => { await plane?.close(); });
  for (const width of [1280, 390]) {
    test(`e2e:pages-seeded-review — GY-5439: the Test cases page and the Tests page leave their loading line at ${width} px while a coordination write holds the lock`, async ({ page }) => {
      test.setTimeout(120_000);
      await page.setViewportSize({ width, height: 900 });
      await plane.hold();
      try {
        await openSignedIn(page, { board: true, hash: '#scenarios', onRoute: (route, path, url, fallback) => /^(scenarios|tests)/.test(path) ? plane.serve(route, path, url.search) : fallback() });
        const main = page.getByRole('main');
        await expect(main, `the Test cases page leaves no loading line at ${width} px while the coordination lock is held`).not.toHaveText(loadingLine, { timeout: 15_000 });
        await expect(page.locator('main [data-scenario], main .empty').first(), 'the Test cases page shows its cases or its empty state').toBeVisible();
        await page.evaluate(() => { location.hash = 'tests'; });
        await expect(main, `the Tests page leaves no loading line at ${width} px while the coordination lock is held`).not.toHaveText(loadingLine, { timeout: 15_000 });
        await expect(page.getByText('Latest test runs', { exact: true }), 'the Tests page shows its runs').toBeVisible();
        expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth), `${width} px never scrolls sideways`).toBeLessThanOrEqual(0);
      } finally { await plane.release(); }
    });
  }
});
