import { test, expect, type Page } from '@playwright/test';
import { mkdirSync, writeFileSync } from 'node:fs';
import { dirname } from 'node:path';
import { checkBuilderList } from './builder-ui-preflight';
import { openLivePlane, signIn, signInWithLink } from './signed-in';
import { serveXterm } from './xterm';
import { deployRecordPath } from '../src/deploy-watch';
import { gitRunnerFor } from '../src/merge-writer/local-observation';
import { boardFromStatus } from '../src/model/board';
import { dashboardCounts } from '../src/model/dashboard-snapshot';
import { gitRepo } from '../tests/helpers/git-repo';
import { pointRepositoryRoot } from '../tests/helpers/repository-root';
import { VERIFY_TIMEOUT_MS } from '../web/pages/login';

// e2e:ui-goals — GY-4956 (Factory UI 4/7): Goals lets the owner delegate an outcome with a success
// criterion and a priority, previews the plan, files it through the work route as the caller, and
// shows each goal's verified-live count and outcome check as two facts with its items.

const principals = [
  { id: 'operator', displayName: 'Avery', role: 'admin', sessionKind: 'human', token: 'test-human-operator' },
  { id: 'viewer', displayName: 'Vic', role: 'reader', sessionKind: 'human', token: 'test-viewer' },
  { id: 'loop', role: 'coordinator', sessionKind: 'ai', token: 'test-loop' },
] as const;

const shots = 'test-results/screenshots/ui-goals';
const header = (page: Page) => page.locator('header.main-top-bar');
const goalsNav = (page: Page) => page.getByRole('navigation', { name: 'Main' }).getByRole('link', { name: /^Goals/ });

async function noSideScroll(page: Page, label: string) {
  expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth), `${label} scrolls sideways`).toBeLessThanOrEqual(0);
}

const outcome = 'Owners find the bottleneck fast';
const criterion = 'The owner names the bottleneck within 30 seconds of opening Overview';

test('e2e:ui-goals — AC-1/2/3: delegate a goal with its plan, read its two facts, and every control by role', async ({ page, context }) => {
  test.setTimeout(240_000);
  await page.setViewportSize({ width: 1280, height: 800 });
  const { url, store, close } = await openLivePlane(context, `ui_goals_${Date.now()}`, { principals: principals as never });
  await serveXterm(context);
  const call = (token: string, path: string, body?: unknown) => fetch(`${url}/api/${path}`, {
    method: body === undefined ? 'GET' : 'POST',
    headers: { Authorization: `Bearer ${token}`, 'Content-Type': 'application/json', 'Idempotency-Key': `ui-goals-${path}-${Math.random()}` },
    body: body === undefined ? undefined : JSON.stringify(body),
  });
  const filed = async () => ((await (await call('test-human-operator', 'work')).json()) as { id: string; key: string; title: string; goal?: string; priority: number }[]).filter(item => item.title === outcome);
  try {
    // ── Operator ──
    await signInWithLink(page, url, 'goals');
    await expect(header(page)).toBeVisible({ timeout: VERIFY_TIMEOUT_MS });
    await expect(page.locator('main.main')).toContainText('No open goals.');

    // The empty state's Delegate goal opens the Delegate goal form, not the old work form.
    await page.locator('main.main').getByRole('button', { name: 'Delegate goal' }).click();
    const dialog = page.getByRole('dialog', { name: 'Delegate goal' });
    await expect(dialog).toBeVisible();
    await dialog.getByLabel('Outcome').fill('A first wording');
    await dialog.getByLabel('Success criterion').fill(criterion);
    await dialog.getByLabel('Priority').selectOption({ label: 'P1 · High' });
    await dialog.getByRole('button', { name: 'Preview plan' }).click();
    // The plan shows before anything is filed; Edit goes back with every field kept.
    const plan = dialog.getByRole('region', { name: 'Plan' });
    await expect(plan).toContainText('A first wording');
    await expect(plan).toContainText(criterion);
    await expect(plan).toContainText('P1 · High');
    await expect(plan.getByRole('listitem')).toHaveText(['The Lead writes the checks', 'A builder builds it', 'An independent review', 'Merge', 'Verified live']);
    expect(await filed()).toHaveLength(0);
    await plan.getByRole('button', { name: 'Edit' }).click();
    await expect(dialog.getByLabel('Success criterion')).toHaveValue(criterion);
    await expect(dialog.getByLabel('Priority')).toHaveValue('1');
    await dialog.getByLabel('Outcome').fill(outcome);
    await dialog.getByRole('button', { name: 'Preview plan' }).click();

    // A refused create says so in one line, keeps the plan open and files nothing.
    await page.route('**/api/work', route => route.request().method() === 'POST' ? route.fulfill({ status: 409, json: { error: 'The control plane refused the goal' } }) : route.fallback());
    await plan.getByRole('button', { name: 'Delegate', exact: true }).click();
    await expect(dialog.getByRole('alert')).toHaveText('The control plane refused the goal');
    await expect(dialog).toBeVisible();
    expect(await filed()).toHaveLength(0);
    await page.unroute('**/api/work');
    // Edit clears the stale alert; Preview again starts clean before Delegate.
    await plan.getByRole('button', { name: 'Edit' }).click();
    await expect(dialog.getByRole('alert')).toHaveCount(0);
    await dialog.getByRole('button', { name: 'Preview plan' }).click();
    await expect(dialog.getByRole('alert')).toHaveCount(0);

    // Confirm files it through the work route under the operator's own session.
    await plan.getByRole('button', { name: 'Delegate', exact: true }).click();
    await expect(dialog).toHaveCount(0, { timeout: 15_000 });
    await expect.poll(async () => (await filed()).length, { timeout: 15_000 }).toBe(1);
    const [item] = await filed();
    expect(item!.goal).toBe(outcome);
    expect(item!.priority).toBe(1);
    const document = await (await call('test-human-operator', `work/${item!.key}`)).json() as { why: string; policyRevision: number };
    expect(document.why).toBe(criterion);
    const { rows } = await store.pool.query('SELECT actor FROM events WHERE work_id = $1 ORDER BY seq LIMIT 1', [item!.id]);
    expect(rows[0]?.actor, 'the goal is filed as the signed-in operator').toBe('operator');

    // The goal lists with its verified-live count, and opens to its two separate facts and its items.
    const row = page.locator(`.goal-row[data-goal="${outcome}"]`);
    await expect(row).toContainText('0/1 verified live', { timeout: 15_000 });
    await row.click();
    await expect(page.locator('main.main h1')).toHaveText(outcome);
    const facts = page.getByRole('region', { name: 'Goal', exact: true });
    await expect(facts).toContainText(criterion);
    await expect(facts.locator('[data-fact="verified"]')).toHaveText('0 of 1 changes');
    await expect(facts.locator('[data-fact="outcome"]')).toHaveText('Not measured');
    const itemRow = page.getByRole('region', { name: 'Goal items' }).locator(`[data-item="${item!.key}"]`);
    await expect(itemRow).toContainText(/Not started · \d/);

    // Once an item states the success criterion as a checked criterion, the outcome check reads it: pending.
    const revised = await call('test-human-operator', `work/${item!.id}/requirements`, { criteria: [{ id: 'AC-1', text: criterion, proofs: ['e2e:ui-goals'] }], expectedPolicyRevision: document.policyRevision, dependencies: [], exclusiveResources: [], reason: 'Lead writes the checks' });
    expect(revised.status, await revised.clone().text()).toBe(200);
    await expect(facts.locator('[data-fact="outcome"]')).toHaveText('Pending', { timeout: 20_000 });
    await expect(facts.locator('[data-fact="verified"]')).toHaveText('0 of 1 changes');

    // Each item opens its own page; Open in Work shows the goal's items in Work.
    await itemRow.click();
    await expect(page.locator('main.main')).toContainText('← Back', { timeout: 15_000 });
    await page.locator('main.main').getByRole('button', { name: /Back/ }).first().click();
    await goalsNav(page).click();
    await page.locator(`.goal-row[data-goal="${outcome}"]`).click();
    await page.getByRole('button', { name: 'Open in Work ›' }).click();
    await expect(page.getByRole('navigation', { name: 'Main' }).getByRole('link', { name: /^Work/ })).toHaveAttribute('aria-current', 'page');
    await expect(page.locator('main.main')).toContainText(outcome);

    // The header's Delegate goal opens the same form; the old work form stays in the palette and on Work.
    await header(page).getByRole('button', { name: 'Delegate goal' }).click();
    await expect(page.getByRole('dialog', { name: 'Delegate goal' })).toBeVisible();
    await page.getByRole('dialog', { name: 'Delegate goal' }).getByRole('button', { name: 'Close form' }).click();
    await page.keyboard.press('Control+k');
    await page.getByRole('dialog', { name: 'Command palette' }).getByLabel('Search commands').fill('File a goal');
    await expect(page.getByRole('option', { name: /File a goal/ })).toBeVisible();
    await page.keyboard.press('Enter');
    await expect(page.getByRole('dialog', { name: 'New work item' })).toBeVisible();
    await page.getByRole('dialog', { name: 'New work item' }).getByRole('button', { name: 'Close form' }).click();
    await expect(page.locator('main.main').getByRole('button', { name: '＋ New work item' })).toBeVisible();

    await page.getByLabel('Account menu').click();
    await page.getByRole('button', { name: 'Sign out' }).click();
    await expect(header(page)).toHaveCount(0, { timeout: 15_000 });

    // ── Viewer ──
    await signIn(page, '#goals', 'test-viewer');
    await expect(header(page)).toBeVisible({ timeout: VERIFY_TIMEOUT_MS });
    await expect(header(page).getByRole('button', { name: 'Delegate goal' })).toBeDisabled();
    await expect(header(page).getByRole('button', { name: 'Delegate goal' })).toHaveAttribute('title', 'Only the owner can delegate a goal');
    await page.locator(`.goal-row[data-goal="${outcome}"]`).click();
    await expect(facts).toContainText(criterion);
    await expect(facts.locator('[data-fact="outcome"]')).toHaveText('Pending');
    await page.getByRole('region', { name: 'Goal items' }).locator(`[data-item="${item!.key}"]`).click();
    await expect(page.locator('main.main')).toContainText('← Back', { timeout: 15_000 });
    await goalsNav(page).click();
    await page.locator(`.goal-row[data-goal="${outcome}"]`).click();
    await page.getByRole('button', { name: 'Open in Work ›' }).click();
    await expect(page.locator('main.main')).toContainText(outcome);
    // Work keeps New work item visible and disabled for a viewer (same role check as Delegate goal).
    await expect(page.locator('main.main').getByRole('button', { name: '＋ New work item' })).toBeDisabled();
    await expect(page.locator('main.main').getByRole('button', { name: '＋ New work item' })).toHaveAttribute('title', 'Only the owner can create work');
    await page.keyboard.press('Control+k');
    await page.getByRole('dialog', { name: 'Command palette' }).getByLabel('Search commands').fill('goal');
    await expect(page.getByRole('option', { name: /File a goal/ })).toHaveCount(0);
    await page.keyboard.press('Escape');
    // The API refuses the viewer's create as before.
    expect((await call('test-viewer', 'work', { title: 'Viewer goal', goal: 'Viewer goal', why: 'x', simplest: 'y', criteria: [], dependencies: [], policy: { review: true, checks: ['test'] } })).status).toBe(403);
    expect(await filed()).toHaveLength(1);
  } finally {
    await page.close();
    await close();
  }
});

// ── AC-4/AC-5: a crowded project with failed and stale states ──
const minute = 60_000, hour = 60 * minute;
const NOW = Date.parse('2026-12-05T10:00:00Z');
const at = (offset: number) => new Date(NOW + offset).toISOString();
const sha = (seed: string) => seed.repeat(40).slice(0, 40);
const item = (n: number, title: string, fields: Record<string, unknown> = {}) => ({
  id: `00000000-0000-4000-8000-${String(n).padStart(12, '0')}`, key: `GY-${n}`, title, description: title, type: 'feature', priority: 2, dependencies: [],
  criteria: [{ id: 'AC-1', text: 'Works', proofs: ['unit:works'] }], policy: { checks: ['test'], review: true }, policyRevision: 1, revision: 1, ready: true, epoch: 1,
  lease: null, gates: [], violations: [], workspaces: [], evidence: [], scenarioRequirements: [], sessions: [], candidate: null, submission: null, observation: null,
  blocker: null, reworkRequested: false, createdAt: at(-30 * hour), updatedAt: at(-5 * minute), stage: 'build', stageEnteredAt: at(-20 * minute), ...fields,
});
const trialsTarget = 'A merge trial finishes within 20 minutes';

function crowdedProject() {
  const goalItem = item(99, 'Faster trials', { goal: 'Faster trials', createdAt: at(-40 * hour), stage: 'ready', stageEnteredAt: at(-40 * hour), why: trialsTarget });
  const stuck = Array.from({ length: 25 }, (_, n) => item(100 + n, `Not moving ${n + 1}`, { goal: n % 2 ? 'Faster trials' : 'Factory clarity', stage: n % 3 ? 'test' : 'build', stageEnteredAt: at(-(n + 2) * hour), blocker: 'Trial host unreachable', blockedAt: at(-(n + 2) * hour) }));
  const held = Array.from({ length: 5 }, (_, n) => item(200 + n, `Held ${n + 1}`, { stage: 'ready', stageEnteredAt: at(-3 * hour), hold: true, holdReason: 'Waiting for goal order' }));
  // Extra open goals so the Goals list is longer than five rows and must collapse.
  const extraGoals = Array.from({ length: 5 }, (_, n) => item(400 + n, `Extra goal ${n + 1}`, {
    goal: `Extra goal ${n + 1}`, stage: 'ready', stageEnteredAt: at(-(n + 1) * hour), createdAt: at(-(n + 1) * hour),
  }));
  // Failed: the item that checks the goal's target failed its trusted check on its current head.
  const failed = item(300, 'Shorten the browser check', {
    goal: 'Faster trials', stage: 'test', stageEnteredAt: at(-18 * hour), candidate: { sha: sha('f'), createdAt: at(-18 * hour) },
    criteria: [{ id: 'AC-1', text: trialsTarget, proofs: ['e2e:trial-time'] }],
    evidence: [{ id: 'ev-1', proof: 'e2e:trial-time', result: 'fail', sha: sha('f'), trusted: true, policyRevision: 1, at: at(-17 * hour), producer: 'trial', executed: 1, skipped: 0 }],
    gates: [{ name: 'test', passed: false, reasons: ['Merge trial failed: local browser check'] }],
  });
  const stale = item(301, 'Clarify queued and running states', {
    goal: 'Factory clarity', stage: 'build', stageEnteredAt: at(-26 * hour), lease: { owner: 'worker-b', epoch: 1, expiresAt: at(-24 * hour) },
    sessions: [{ id: 's-301', owner: 'worker-b', state: 'running', lastActivityAt: at(-25 * hour) }],
  });
  // 4,000 delivered; every fourth verified live in production, so merged and verified live differ.
  const delivered = Array.from({ length: 4000 }, (_, n) => item(1000 + n, `Shipped ${n + 1}`, {
    goal: 'Factory clarity', stage: 'done', stageEnteredAt: at(-n * minute), delivery: { mergedAt: at(-n * minute), mergeSha: sha(String(n % 10)), authorizationRevision: 1 },
    ...(n % 4 ? {} : { releaseDeliveries: [{ environment: 'production', policyRevision: 1, releaseId: 'r1', releaseRevision: 1, generation: 1, verifiedAt: at(-n * minute + 5 * minute), interval: { from: at(-n * minute), to: at(0) } }] }),
  }));
  // GY-5104: a goal whose items are all live, reviewed on the live install with one shortfall filed under it,
  // and one whose review found none, so it is delivered.
  const shot = 'goal-review-map-1280.png';
  const mapGoal = item(500, 'Readable map', { goal: 'Readable map', stage: 'done', why: 'The owner reads the whole Map at a glance', delivery: { mergedAt: at(-2 * hour), mergeSha: sha('5'), authorizationRevision: 1 },
    goalReview: { goal: 'Readable map', state: 'shortfalls', at: at(-hour), items: ['GY-500', 'GY-501'], screenshots: [shot, 'goal-review-map-390.png'], shortfalls: [{ text: 'The Map is an unreadable 270 px column at 1280 px.', screenshot: shot, key: 'GY-502' }] } });
  const mapItem = item(501, 'Map columns fit 390 px', { goal: 'Readable map', stage: 'done', delivery: { mergedAt: at(-90 * minute), mergeSha: sha('6'), authorizationRevision: 1 } });
  const mapShortfall = item(502, 'Goal review: The Map is an unreadable 270 px column at 1280 px.', { goal: 'Readable map', stage: 'ready' });
  const shipped = item(503, 'Clear deploys', { goal: 'Clear deploys', stage: 'done', delivery: { mergedAt: at(-3 * hour), mergeSha: sha('7'), authorizationRevision: 1 },
    goalReview: { goal: 'Clear deploys', state: 'delivered', at: at(-hour), items: ['GY-503'], screenshots: [], shortfalls: [] } });
  // One whose items are all live but which no goal review has looked at yet: it waits, in the row.
  const waiting = item(504, 'Speedy setup', { goal: 'Speedy setup', stage: 'done', delivery: { mergedAt: at(-2 * hour), mergeSha: sha('8'), authorizationRevision: 1 } });
  return { open: [goalItem, ...stuck, ...held, ...extraGoals, failed, stale, mapShortfall], delivered: [...delivered, mapGoal, mapItem, shipped, waiting] };
}
const png = Buffer.from('iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg==', 'base64');

for (const viewport of [{ width: 1280, height: 800 }, { width: 390, height: 844 }]) {
  test(`e2e:ui-goals — AC-2/4/5: crowded goals with failed and stale states at ${viewport.width}x${viewport.height}`, async ({ page, context }) => {
    test.setTimeout(180_000);
    const { open, delivered } = crowdedProject();
    const counts = dashboardCounts([...open, ...delivered] as never[], NOW, new Date(NOW).setHours(0, 0, 0, 0));
    expect(counts.goals['Factory clarity']).toEqual({ total: 4014, shipped: 4000, verifiedLive: 1000 });
    await page.setViewportSize(viewport);
    const { url, close } = await openLivePlane(context, `ui_goals_crowd_${viewport.width}_${Date.now()}`, { principals: principals as never });
    await serveXterm(context);
    await page.routeWebSocket(/\/api\/terminal/, () => {});
    await page.route('**/api/**', async route => {
      const request = new URL(route.request().url()), path = request.pathname.replace(/^\/api\//, '');
      if (path === 'work-snapshot') {
        const closed = request.searchParams.get('view') === 'closed';
        return route.fulfill({ json: { work: closed ? delivered : open, counts, now: at(0), jobs: [] } });
      }
      if (path === 'board') return route.fulfill({ json: boardFromStatus(open as never[], NOW, null) });
      if (path === 'work/GY-99') return route.fulfill({ json: open[0] });
      if (path.includes('/product-review/screenshots/')) return route.fulfill({ contentType: 'image/png', body: png });
      if (path === 'work/GY-500') return route.fulfill({ json: delivered.find(w => w.key === 'GY-500') });
      if (path === 'status' && route.request().method() === 'GET') {
        const real = await (await route.fetch({ url: `${url}/api/status` })).json();
        return route.fulfill({ json: { ...real, now: at(0), production: { observedAt: at(-6 * hour), serving: sha('c'), error: 'Production watch has not answered for 6 h', incidents: [] } } });
      }
      return route.fallback();
    });
    try {
      await signInWithLink(page, url, 'goals');
      await expect(header(page)).toBeVisible({ timeout: VERIFY_TIMEOUT_MS });
      mkdirSync(shots, { recursive: true });
      const main = page.locator('main.main');
      const check = async (label: string) => {
        const heading = main.locator('h1').first();
        await expect(heading).toBeVisible({ timeout: 15_000 });
        const box = (await heading.boundingBox())!;
        expect(box.y + box.height, `${label} heading above the fold`).toBeLessThanOrEqual(viewport.height);
        expect(await page.locator('[role="alert"]:visible').count(), `${label} shows at most one alert`).toBeLessThanOrEqual(1);
        await noSideScroll(page, `${label} at ${viewport.width}px`);
      };
      // The list: five short rows by default, then a count that expands; never a sentence.
      const goalsList = page.getByRole('region', { name: 'Open goals' });
      const rows = goalsList.locator('.goal-row');
      await expect(rows).toHaveCount(5, { timeout: 15_000 });
      for (const text of await rows.allTextContents()) expect(text, 'a goal row is a name and a count').toMatch(/^[^.]+\d+\/\d+ verified live ›$/);
      await check('Goals');
      const firstRow = (await rows.first().boundingBox())!;
      expect(firstRow.y + firstRow.height, 'the first goal sits above the fold').toBeLessThanOrEqual(viewport.height);
      await page.screenshot({ path: `${shots}/goals-${viewport.width}.png`, fullPage: true });
      // GY-5104: this crowded fixture holds nine open goals — five rows, then all nine, then five again.
      await checkBuilderList(goalsList, '.goal-row', 9);
      await goalsList.getByRole('button', { name: 'Show 4 more', exact: true }).click();
      await expect(rows).toHaveCount(9);
      // A goal whose items are all live and which no review has looked at yet says it waits for one.
      await expect(rows.filter({ hasText: 'Speedy setup' })).toContainText('Goal review waits for the deploy ›');
      await check('Goals');
      // GY-5104: a goal is delivered only once its goal review found nothing short; it lists apart.
      const deliveredList = page.getByRole('region', { name: 'Delivered goals' });
      await checkBuilderList(deliveredList, '.goal-row', 1);
      await expect(deliveredList.locator('.goal-row[data-goal="Clear deploys"]')).toContainText('verified live ›');
      await expect(rows.filter({ hasText: 'Clear deploys' })).toHaveCount(0);
      await expect(page.locator('.goal-row[data-goal="Factory clarity"]')).toContainText('1000/4014 verified live');
      await expect(page.locator('.goal-row[data-goal="Faster trials"]')).toContainText('0/14 verified live');

      // A goal with 4,000 delivered: verified live and merged are separate numbers; items start at five.
      await page.locator('.goal-row[data-goal="Factory clarity"]').click();
      const facts = page.getByRole('region', { name: 'Goal', exact: true });
      await expect(facts.locator('[data-fact="verified"]')).toHaveText('1000 of 4014 changes');
      await expect(facts.locator('[data-fact="outcome"]')).toHaveText('Not measured');
      const goalItems = page.getByRole('region', { name: 'Goal items' });
      const items = goalItems.locator('.goal-row');
      await expect(items).toHaveCount(5);
      await expect(goalItems.getByRole('button', { name: /^Show \d+ more$/ })).toBeVisible();
      for (const text of await items.allTextContents()) expect(text, 'an item row is a title, a short status and an age').toMatch(/(Not started|Waiting|Building|Testing|In review|Merging|Merged, not live yet|Live|Live and verified|Done) · \d+ ?[a-z]+/);
      await expect(page.locator('.more-details')).not.toHaveAttribute('open', '');
      await check('Factory clarity');
      const box = (await facts.boundingBox())!;
      expect(box.y, 'the goal facts start above the fold').toBeLessThan(viewport.height);
      await page.screenshot({ path: `${shots}/goal-delivered-${viewport.width}.png`, fullPage: true });
      const remaining = Number((await goalItems.getByRole('button', { name: /^Show \d+ more$/ }).textContent())!.match(/\d+/)![0]);
      expect(remaining).toBeGreaterThan(0);
      await goalItems.getByRole('button', { name: `Show ${remaining} more`, exact: true }).click();
      await expect(items).toHaveCount(5 + remaining);

      // GY-5104: the goal review — its shortfall with the item it filed, and the screenshots from the live install.
      await page.getByRole('button', { name: '← All goals' }).click();
      await page.getByRole('region', { name: 'Open goals' }).getByRole('button', { name: 'Show 4 more', exact: true }).click();
      await page.locator('.goal-row[data-goal="Readable map"]').click();
      const review = page.getByRole('region', { name: 'Goal review' });
      await expect(review).toContainText('The Map is an unreadable 270 px column at 1280 px.');
      await expect(review.locator('img[alt="Goal review screenshot goal-review-map-1280.png"]')).toBeVisible();
      await expect(review.locator('img')).toHaveCount(2);
      await check('Readable map');
      await page.screenshot({ path: `${shots}/goal-review-${viewport.width}.png`, fullPage: true });
      await review.locator('[data-item="GY-502"]').click();
      await expect(main).toContainText('Goal review: The Map is an unreadable 270 px column at 1280 px.');

      // The failed state: the item checking the target failed, so the outcome check says so beside 0 verified live.
      await goalsNav(page).click();
      if (await page.getByRole('button', { name: '← All goals' }).isVisible()) await page.getByRole('button', { name: '← All goals' }).click();
      await page.getByRole('region', { name: 'Open goals' }).getByRole('button', { name: 'Show 4 more', exact: true }).click();
      await page.locator('.goal-row[data-goal="Faster trials"]').click();
      await expect(facts).toContainText(trialsTarget);
      await expect(facts.locator('[data-fact="outcome"]')).toHaveText('Failing');
      await expect(facts.locator('[data-fact="verified"]')).toHaveText('0 of 14 changes');
      await check('Faster trials');
      await page.screenshot({ path: `${shots}/goal-failing-${viewport.width}.png`, fullPage: true });
    } finally {
      await page.close();
      await close();
    }
  });
}

test('e2e:ui-goals — GY-5174: a merged item whose merge commit is an ancestor of the serving release shows Live and counts in Verified live', async ({ page, context }) => {
  test.setTimeout(180_000);
  await page.setViewportSize({ width: 1280, height: 800 });
  const repo = await gitRepo({ label: 'ui-goals-live', files: { 'README.md': 'base\n' } });
  const commit = (message: string) => { repo.git('commit', '-q', '--allow-empty', '-m', message); return repo.git('rev-parse', 'HEAD'); };
  const merge1 = commit('Merge GY-1: SRE log and off switch');
  const servingSha = commit('Merge later release containing GY-1');
  const merge2 = commit('Merge GY-2: Follow-up not yet deployed');
  const writeDeploy = (tip: string) => {
    const file = deployRecordPath(repo.root);
    mkdirSync(dirname(file), { recursive: true });
    writeFileSync(file, JSON.stringify({ tip, failed: null, reason: null, at: new Date().toISOString(), repository: 'fixture/shop' }));
  };
  writeDeploy(servingSha);
  const restore = pointRepositoryRoot(repo.root);
  const { url, store, close } = await openLivePlane(context, `ui_goals_live_${Date.now()}`, {
    repository: 'fixture/shop',
    principals: principals as never,
    gitRunner: gitRunnerFor(repo.root),
  });
  await serveXterm(context);
  const call = (token: string, path: string, body?: unknown) => fetch(`${url}/api/${path}`, {
    method: body === undefined ? 'GET' : 'POST',
    headers: { Authorization: `Bearer ${token}`, 'Content-Type': 'application/json', 'Idempotency-Key': `ui-goals-live-${path}-${Math.random()}` },
    body: body === undefined ? undefined : JSON.stringify(body),
  });
  const goal = 'SRE role in every install';
  const createMerged = async (title: string, mergeSha: string, mergedAt: string) => {
    const response = await call('test-human-operator', 'work', {
      title, goal, why: 'The SRE log and off switch run on every install', simplest: 'Log SRE actions behind an off switch',
      criteria: [], dependencies: [], policy: { review: true, checks: ['test'] },
    });
    expect(response.status, await response.clone().text()).toBe(200);
    const created = await response.json() as { id: string; key: string };
    const { rows } = await store.pool.query('SELECT document FROM work_items WHERE id = $1', [created.id]);
    const merged = { ...rows[0].document, stage: 'done', stageEnteredAt: mergedAt, updatedAt: mergedAt, delivery: { mergeSha, mergedAt, authorizationRevision: 1 } };
    await store.pool.query('UPDATE work_items SET document = $2 WHERE id = $1', [created.id, JSON.stringify(merged)]);
    return created;
  };
  try {
    const t1 = new Date(Date.now() - 2 * hour).toISOString();
    const t2 = new Date(Date.now() - 30 * minute).toISOString();
    const item1 = await createMerged('Record each SRE action behind an off switch', merge1, t1);
    const item2 = await createMerged('Follow-up SRE check not yet deployed', merge2, t2);

    await signInWithLink(page, url, 'goals');
    await expect(header(page)).toBeVisible({ timeout: VERIFY_TIMEOUT_MS });
    await page.locator(`.goal-row[data-goal="${goal}"]`).click();
    const facts = page.getByRole('region', { name: 'Goal', exact: true });
    await expect(facts.locator('[data-fact="verified"]')).toHaveText('1 of 2 changes', { timeout: 15_000 });
    const items = page.getByRole('region', { name: 'Goal items' });
    await expect(items.locator(`[data-item="${item1.key}"]`)).toContainText(/Live · \d/);
    await expect(items.locator(`[data-item="${item2.key}"]`)).toContainText(/Merged, not live yet · \d/);

    // Once the serving release advances to include the second merge, both items show Live and count in Verified live.
    writeDeploy(merge2);
    await page.reload();
    await expect(header(page)).toBeVisible({ timeout: VERIFY_TIMEOUT_MS });
    await goalsNav(page).click();
    await page.locator(`.goal-row[data-goal="${goal}"]`).click();
    await expect(facts.locator('[data-fact="verified"]')).toHaveText('2 of 2 changes', { timeout: 15_000 });
    await expect(items.locator(`[data-item="${item1.key}"]`)).toContainText(/Live · \d/);
    await expect(items.locator(`[data-item="${item2.key}"]`)).toContainText(/Live · \d/);
  } finally {
    await page.close();
    await close();
    restore();
  }
});
