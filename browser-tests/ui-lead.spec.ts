import { test, expect, type Browser, type Locator, type Page } from '@playwright/test';
import { fork } from 'node:child_process';
import { once } from 'node:events';
import { mkdirSync } from 'node:fs';
import { readFile, rm, symlink } from 'node:fs/promises';
import { randomUUID } from 'node:crypto';
import { delimiter, join, resolve } from 'node:path';
import { temporaryDirectory } from '../tests/helpers/temp-dirs';
import { signInDatabase } from '../tests/helpers/sign-in-database';
import { openLivePlane, signInWithLink } from './signed-in';
import { boardFromStatus } from '../src/model/board';
import { dashboardCounts } from '../src/model/dashboard-snapshot';
import { serveXterm } from './xterm';

// e2e:ui-lead — GY-4958 (Factory UI 6/7): the Lead page is four tabs — Conversation, Live session,
// History and Product — with decisions, the latest update and the composer first, and held and
// not-moving work one collapsed line each (docs/design/factory-ui/index.html, parity-lead.png).

const settled = { timeout: 15_000 };
const shots = 'test-results/screenshots/ui-lead';
const spendAsk = 'Approve 2 more agent seats so more builders can work — same plan, 2 more seats.';
const watchNote = 'You are watching: people who can steer the Lead may message and act.';

async function aboveFold(locator: Locator, height: number, label: string) {
  await expect(locator, label).toBeVisible(settled);
  const box = (await locator.boundingBox())!;
  expect(box.y, `${label} starts on screen`).toBeGreaterThanOrEqual(0);
  expect(box.y + box.height, `${label} above the fold`).toBeLessThanOrEqual(height);
}
const sideways = (page: Page) => page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth);

/** A page signed in as one fixed token, as a saved session reads. */
async function openAs(browser: Browser, url: string, token: string, hash: string, viewport: { width: number; height: number }) {
  const context = await browser.newContext({ viewport });
  await serveXterm(context);
  const page = await context.newPage();
  await page.addInitScript(value => sessionStorage.setItem('mainworks-token', value), token);
  await page.goto(`${url}/${hash}`);
  return page;
}

// AC-2/AC-3: every route and control the old Lead and Product pages served, as operator and as viewer,
// on the real control plane with the stub herdr Lead pane (tests/helpers/lead-conversation-server.ts).
test('e2e:ui-lead — AC-2/3: steering, live session, history, product brief, goal order and every old control, as operator and viewer', async ({ browser }) => {
  test.setTimeout(420_000);
  const database = await signInDatabase();
  const site = await temporaryDirectory('ui-lead');
  await symlink(process.env.MAINWORKS_BROWSER_DIST!, join(site, 'dist'));
  const child = fork(resolve('tests/helpers/lead-conversation-server.ts'), [database.url, site], { execArgv: ['--import', 'tsx'], stdio: ['ignore', 'inherit', 'inherit', 'ipc'],
    env: { ...process.env, PATH: `${resolve('fixtures/herdr-terminal-stub')}${delimiter}${process.env.PATH}`, HERDR_STUB_LOG: join(site, 'herdr.log'), HERDR_STUB_STATE: join(site, 'master.daemon.json'), MAINWORKS_HERDR_CONFIG_HOME: '', MAINWORKS_HERDR_SESSION: '' } });
  const [{ url, items }] = await once(child, 'message') as [{ url: string; items: { watch: string; fix: string; fixKey: string } }];
  const post = (bearer: string, path: string, body: unknown) => fetch(`${url}/api/${path}`, { method: 'POST', headers: { Authorization: `Bearer ${bearer}`, 'Content-Type': 'application/json', 'Idempotency-Key': randomUUID() }, body: JSON.stringify(body) });
  const read = async (path: string) => (await fetch(`${url}/api/${path}`, { headers: { Authorization: 'Bearer test-human-operator' } })).json() as Promise<any>;
  const pages: Page[] = [];
  try {
    for (const viewport of [{ width: 1280, height: 800 }, { width: 390, height: 844 }]) {
      // Old routes: #master, #lead/live, #master/history and #product open their tab on the Lead.
      for (const [hash, tab] of [['#master', 'Conversation'], ['#lead/live', 'Live session'], ['#master/history', 'History'], ['#product', 'Product'], ['#lead/product', 'Product']] as const) {
        const page = await openAs(browser, url, 'test-human-operator', hash, viewport); pages.push(page);
        await expect(page.getByRole('heading', { name: 'Lead', exact: true, level: 1 })).toBeVisible(settled);
        await expect(page.getByRole('tablist', { name: 'Lead views' }).getByRole('tab', { name: tab })).toHaveAttribute('aria-selected', 'true', settled);
        await expect(page.locator('[data-nav="lead"]')).toHaveAttribute('aria-current', 'page');
        await page.context().close();
      }
    }

    // ── Operator ──
    const page = await openAs(browser, url, 'test-human-operator', '#lead', { width: 1280, height: 800 }); pages.push(page);
    const tablist = page.getByRole('tablist', { name: 'Lead views' });
    const conversation = page.getByRole('region', { name: 'Conversation with the Lead' });
    await expect(conversation).toBeVisible(settled);
    await expect(tablist.getByRole('tab')).toHaveText(['Conversation', 'Live session', 'History', 'Product', 'Messages'], settled);
    await expect(page.locator('.lead-status')).toContainText('Lead is working', settled);
    // Decisions: one collapsed line with its count; open, the request's own choices answer in place.
    const decisions = conversation.locator('[data-decisions]');
    await expect(decisions.locator('summary')).toHaveText('Decisions (1)', settled);
    await decisions.locator('summary').click();
    await expect(decisions).toContainText(spendAsk);
    await expect(decisions.getByRole('button', { name: 'Approve 2 more seats' })).toBeEnabled();
    // Latest update: the Lead's newest reply, above the composer.
    await expect(conversation.getByRole('heading', { name: 'Latest update' })).toBeVisible();
    await expect(conversation.locator('.lead-feed .lead-card.decision').filter({ hasText: 'Messaged the builder of' })).toBeVisible();
    await expect(page.getByRole('button', { name: 'Attach an image' })).toBeEnabled();

    // ── Viewer, before the operator acts ──
    const viewer = await openAs(browser, url, 'test-watch', '#lead', { width: 1280, height: 800 }); pages.push(viewer);
    const viewerConversation = viewer.getByRole('region', { name: 'Conversation with the Lead' });
    await expect(viewerConversation).toBeVisible(settled);
    await expect(viewer.locator('#lead-message')).toHaveCount(0);
    await expect(viewerConversation).toContainText(watchNote);
    await viewerConversation.locator('[data-decisions] summary').click();
    await expect(viewerConversation.locator('[data-decisions]').getByRole('button', { name: 'Approve 2 more seats' })).toBeDisabled();
    const viewerPriority = viewerConversation.locator('.lead-card.decision').filter({ hasText: 'moved to P0' });
    for (const name of ['Ask why', 'Do it differently', 'Undo']) await expect(viewerPriority.getByRole('button', { name })).toBeDisabled();
    await expect(viewerConversation.locator('.lead-card.incident').getByRole('button', { name: 'Open the Task' })).toBeEnabled();
    for (const name of ['Live session', 'History', 'Messages', 'Product']) {
      await viewer.getByRole('tablist', { name: 'Lead views' }).getByRole('tab', { name }).click();
      await expect(viewer.getByRole('tabpanel')).toBeVisible();
    }
    await expect(viewer.locator('[data-goal-order]')).toContainText('Fix the flaky release check', settled);
    // The API refuses the viewer's operator actions as before.
    expect((await post('test-watch', `work/${items.fix}/priority`, { priority: 2, reason: 'viewer undo' })).status).toBe(403);
    const before = await read(`work/${items.watch}`);
    expect((await post('test-watch', `work/${items.watch}/answer`, { request: before.humanRequest.id, outcome: 'provided', answer: 'Approve 2 more seats' })).status).toBe(403);
    await viewer.context().close();

    // Operator: the choice answers in place, a decision's Undo reverses it, Ask why prefills the composer.
    await decisions.getByRole('button', { name: 'Approve 2 more seats' }).click();
    await expect(conversation.locator('[data-decisions]')).toHaveCount(0, settled);
    expect((await read(`work/${items.watch}`)).humanRequests.at(-1).answer.choice.id).toBe('approve-2');
    const priority = conversation.locator('.lead-card.decision').filter({ hasText: 'moved to P0' });
    await priority.getByRole('button', { name: 'Undo' }).click();
    await expect.poll(async () => (await read(`work/${items.fix}`)).priority, { timeout: 20_000 }).toBe(2);
    await conversation.locator('.lead-card.decision').filter({ hasText: 'The worker role paused' }).getByRole('button', { name: 'Undo' }).click();
    await expect.poll(async () => (await read('agent-registry/history?limit=5') as { kind: string; change?: { role?: { concurrency: number } } }[]).find(row => row.kind === 'role.set')?.change?.role?.concurrency, { timeout: 20_000 }).toBe(2);
    const message = conversation.locator('.lead-card.decision').filter({ hasText: 'Messaged the builder of' });
    await message.getByRole('button', { name: 'Do it differently' }).click();
    await expect(page.locator('#lead-message')).toHaveValue(/^Do it differently: Messaged/);
    await message.getByRole('button', { name: 'Ask why' }).click();
    await expect(page.locator('#lead-message')).toHaveValue(/^Why: Messaged/);
    // Steering: Send types into the Lead pane and the line is recorded.
    const line = 'Ship the release fix before new pages.';
    await page.locator('#lead-message').fill(line);
    await page.getByRole('button', { name: 'Send', exact: true }).click();
    await expect.poll(async () => (await read('typed-input')).typed.some((entry: { who: string; text: string }) => entry.who === 'operator' && entry.text === line), { timeout: 20_000 }).toBe(true);
    // A pasted screenshot is attached to the Lead.
    await page.locator('#lead-message').evaluate(input => {
      const data = new DataTransfer();
      data.items.add(new File([new Uint8Array([137, 80, 78, 71, 13, 10, 26, 10])], 'shot.png', { type: 'image/png' }));
      input.dispatchEvent(new ClipboardEvent('paste', { clipboardData: data, bubbles: true, cancelable: true }));
    });
    await expect(page.locator('.lead-box-note')).toHaveText('Image sent to the Lead.', settled);
    const paneInput = async () => (await readFile(join(site, 'herdr.log'), 'utf8').catch(() => '')).split('\n').filter(Boolean).map(entry => JSON.parse(entry)).filter(entry => entry.command?.type === 'terminal.input').map(entry => entry.command.text as string).join('');
    await expect.poll(paneInput, settled).toContain(line);
    // A filed task and an incident open their Task.
    await conversation.locator('.lead-card.task').filter({ hasText: 'Fix the flaky release check' }).locator('.lead-what').getByRole('button').click();
    await expect(page.getByRole('heading', { name: /Fix the flaky release check/ })).toBeVisible(settled);
    await page.getByRole('button', { name: '← Back' }).click();
    await expect(conversation).toBeVisible(settled);

    // Live session: the terminal, typing allowed for the operator.
    await tablist.getByRole('tab', { name: 'Live session' }).click();
    await expect(page.locator('.xterm-rows')).toContainText('screen of w1:master', settled);
    // History: recovery events, one short line each with an age; what was typed behind a disclosure.
    await tablist.getByRole('tab', { name: 'History' }).click();
    const history = page.getByRole('region', { name: 'History' });
    await expect(history.getByRole('heading', { name: /Recovery events/ })).toBeVisible(settled);
    const rows = history.locator('.lead-rows li');
    expect(await rows.count()).toBeGreaterThan(3);
    for (const text of await rows.allInnerTexts()) expect(text, 'a history row ends in an age').toMatch(/(\d+[smhd]|just now)( ago)?$/);
    await history.getByText(/^Typed into the Lead \(\d+\)$/).click();
    await expect(history.locator('.typed-input')).toContainText(line, settled);
    // Product: goal order and the product brief.
    await tablist.getByRole('tab', { name: 'Product' }).click();
    await expect(page.locator('[data-goal-order]')).toContainText('Watch a worker', settled);
    await expect(page.getByRole('region', { name: 'Product' })).toContainText(/product brief/i, settled);
    await page.locator('[data-goal-order]').getByRole('button', { name: 'Watch a worker' }).click();
    await expect(page.getByRole('heading', { name: /Watch a worker/ })).toBeVisible(settled);
    await page.getByRole('button', { name: '← Back' }).click();
    // Messages with other installs stay a tab.
    await tablist.getByRole('tab', { name: 'Messages' }).click();
    await expect(page.getByRole('article', { name: 'Thread with install-a' })).toContainText('Cross-install note', settled);
  } finally {
    for (const open of pages) await open.context().close().catch(() => {});
    const ended = once(child, 'exit'); child.send('stop'); await ended;
    await database.close(); await rm(site, { recursive: true, force: true });
  }
});

// ── AC-1/4/5: a crowded project with failed and stale states, and a Lead that is not attached ──
const minute = 60_000, hour = 60 * minute;
const NOW = Date.parse('2026-12-05T10:00:00Z');
const at = (offset: number) => new Date(NOW + offset).toISOString();
const item = (n: number, title: string, fields: Record<string, unknown> = {}) => ({
  id: `00000000-0000-4000-8000-${String(n).padStart(12, '0')}`, key: `GY-${n}`, title, description: title, type: 'feature', priority: 2, dependencies: [],
  criteria: [{ id: 'AC-1', text: 'Works', proofs: ['unit:works'] }], policy: { checks: ['test'], review: true }, policyRevision: 1, revision: 1, ready: true, epoch: 1,
  lease: null, gates: [], violations: [], workspaces: [], evidence: [], scenarioRequirements: [], sessions: [], candidate: null, submission: null, observation: null,
  blocker: null, reworkRequested: false, createdAt: at(-30 * hour), updatedAt: at(-5 * minute), stage: 'build', stageEnteredAt: at(-20 * minute), ...fields,
});
function crowdedProject() {
  const stuck = Array.from({ length: 25 }, (_, n) => item(100 + n, `Not moving ${n + 1} with a long title that would wrap on a phone`, { stage: n % 3 ? 'test' : 'build', stageEnteredAt: at(-(n + 2) * hour), blocker: 'Trial host unreachable', blockedAt: at(-(n + 2) * hour) }));
  const held = Array.from({ length: 5 }, (_, n) => item(200 + n, `Held ${n + 1}`, { stage: 'ready', stageEnteredAt: at(-3 * hour), hold: true, holdReason: 'Waiting for goal order' }));
  const failed = item(300, 'Shorten the browser check', { stage: 'test', stageEnteredAt: at(-18 * hour), gates: [{ name: 'test', passed: false, reasons: ['Merge trial failed: local browser check'] }] });
  const stale = item(301, 'Clarify queued and running states', { stage: 'build', stageEnteredAt: at(-26 * hour), lease: { owner: 'worker-b', epoch: 1, expiresAt: at(-24 * hour) }, sessions: [{ id: 's-301', owner: 'worker-b', state: 'running', lastActivityAt: at(-25 * hour) }] });
  const delivered = Array.from({ length: 4000 }, (_, n) => item(1000 + n, `Shipped ${n + 1}`, { stage: 'done', stageEnteredAt: at(-n * minute), delivery: { mergedAt: at(-n * minute), mergeSha: String(n % 10).repeat(40), authorizationRevision: 1 } }));
  return { open: [...stuck, ...held, failed, stale], delivered };
}

for (const viewport of [{ width: 1280, height: 800 }, { width: 390, height: 844 }]) {
  test(`e2e:ui-lead — AC-1/4/5: latest update and composer above the fold over 25 not-moving, 5 held and 4,000 delivered at ${viewport.width}x${viewport.height}`, async ({ page, context }) => {
    test.setTimeout(180_000);
    const { open, delivered } = crowdedProject();
    const counts = dashboardCounts([...open, ...delivered] as never[], NOW, new Date(NOW).setHours(0, 0, 0, 0));
    expect(counts.delivered).toBeGreaterThanOrEqual(4000);
    await page.setViewportSize(viewport);
    const { url, engine, close } = await openLivePlane(context, `ui_lead_${viewport.width}_${Date.now()}`);
    // The Lead's latest update is a real decision on the real ledger: a priority change on a real item.
    const operator = { id: 'operator', role: 'admin', sessionKind: 'human' } as const;
    let goal = await engine.execute(operator, 'create', null, { type: 'chore', title: 'Release check repair', priority: 2, criteria: [{ id: 'AC-1', text: 'Proven', proofs: ['e2e:fixture'] }] }, randomUUID());
    goal = await engine.execute(operator, 'priority', goal!.id, { priority: 0, reason: 'The release check blocks every merge.' }, randomUUID());
    await serveXterm(context);
    // No Lead session answers: the page must say the Lead is not attached.
    await page.routeWebSocket(/\/api\/terminal/, () => {});
    const notMoving = open.slice(0, 25).map(row => ({ key: row.key, title: row.title, stage: row.stage, ageMs: NOW - Date.parse(row.stageEnteredAt as string), owner: 'nobody', blocker: row.blocker }));
    const held = open.slice(25, 30).map(row => ({ key: row.key, title: row.title, stage: 'ready', ageMs: 3 * hour, reason: 'Waiting for goal order' }));
    await page.route('**/api/**', async route => {
      const request = new URL(route.request().url()), path = request.pathname.replace(/^\/api\//, '');
      if (path === 'work-snapshot') {
        const real = await (await route.fetch({ url: `${url}/api/work-snapshot` })).json();
        const closed = request.searchParams.get('view') === 'closed';
        return route.fulfill({ json: { work: closed ? delivered.slice(0, 200) : [...open, ...real.work], counts, now: at(0), jobs: [] } });
      }
      if (path === 'board') return route.fulfill({ json: boardFromStatus(open as never[], NOW, null) });
      if (path === 'not-moving') return route.fulfill({ json: { notMoving, held } });
      if (path === 'status' && route.request().method() === 'GET') {
        const real = await (await route.fetch({ url: `${url}/api/status` })).json();
        return route.fulfill({ json: { ...real, now: at(0), production: { observedAt: at(-6 * hour), serving: 'c'.repeat(40), error: 'Production watch has not answered for 6 h', incidents: [] } } });
      }
      return route.fallback();
    });
    try {
      await signInWithLink(page, url, 'lead');
      const conversation = page.getByRole('region', { name: 'Conversation with the Lead' });
      await expect(conversation).toBeVisible(settled);
      const update = conversation.locator('.lead-feed .lead-card.decision').filter({ hasText: '“Release check repair” moved to P0' });
      await aboveFold(conversation.getByRole('heading', { name: 'Latest update' }), viewport.height, 'Latest update heading');
      await aboveFold(update, viewport.height, 'the latest update');
      await aboveFold(page.locator('#lead-message'), viewport.height, 'the composer');
      await aboveFold(page.getByRole('button', { name: 'Send', exact: true }), viewport.height, 'Send');
      // Not moving and held: one collapsed line each with its count; open, each row a short status and an age.
      for (const [selector, label, count] of [['[data-not-moving]', 'Not moving', 25], ['[data-held]', 'Held', 5]] as const) {
        const section = conversation.locator(selector), summary = section.locator('summary');
        await expect(summary).toHaveText(`${label} (${count})`, settled);
        await aboveFold(summary, viewport.height, `${label} line`);
        expect((await summary.boundingBox())!.height, `${label} is one line`).toBeLessThan(40);
        await expect(section.locator('li').first()).toBeHidden();
        await summary.click();
        await expect(section.locator('li')).toHaveCount(count);
        for (const row of (await section.locator('li').all()).slice(0, 3)) {
          const status = await row.locator('.muted').innerText();
          expect(status, `${label} row status`).toMatch(/^[a-z]+(, [a-z ]+)? · \d+[mhd]/);
          expect((await row.boundingBox())!.height, `${label} row is one line`).toBeLessThan(40);
        }
        expect(await sideways(page), `${label} open scrolls sideways`).toBeLessThanOrEqual(0);
        await summary.click();
      }
      // Diagnostics stay behind a disclosure and the item keys stay out of the primary view.
      await expect(conversation).not.toContainText('GY-100');
      // The Lead is not attached: the page says so, and messages wait for it.
      await expect(page.locator('.lead-status')).toContainText('Lead is not attached here', { timeout: 30_000 });
      await expect(conversation).toContainText('Messages you send are queued in this browser and go to the Lead when it attaches.');
      expect(await page.locator('[role="alert"]:visible').count(), 'one alert at most').toBeLessThanOrEqual(1);
      expect(await sideways(page)).toBeLessThanOrEqual(0);
      mkdirSync(shots, { recursive: true });
      await page.screenshot({ path: `${shots}/conversation-${viewport.width}.png`, fullPage: true });
      // No demo or sample control ships.
      await expect(page.getByText(/demo|sample/i)).toHaveCount(0);
      for (const [name, slug] of [['Live session', 'live'], ['History', 'history'], ['Product', 'product']] as const) {
        await page.getByRole('tablist', { name: 'Lead views' }).getByRole('tab', { name }).click();
        await expect(page.getByRole('tab', { name })).toHaveAttribute('aria-selected', 'true');
        expect(await page.locator('[role="alert"]:visible').count(), `${name}: one alert at most`).toBeLessThanOrEqual(1);
        expect(await sideways(page), `${name} scrolls sideways`).toBeLessThanOrEqual(0);
        await page.screenshot({ path: `${shots}/${slug}-${viewport.width}.png`, fullPage: true });
      }
      await expect(page.locator('[data-goal-order]')).toContainText('Release check repair');
    } finally {
      await page.close();
      await close();
    }
  });
}
