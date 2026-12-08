import { test, expect, type Page } from '@playwright/test';
import { mkdirSync } from 'node:fs';
import { join } from 'node:path';
import { temporaryDirectory } from '../tests/helpers/temp-dirs';
import { apiOk } from '../tests/helpers/api';
import { servedClone } from '../tests/helpers/served-clone';
import { pointRepositoryRoot } from '../tests/helpers/repository-root';
import { loopConfig, loopEffects, loopState } from '../tests/helpers/loop-fixture';
import { servingFixture } from '../tests/helpers/architecture-serve';
import { until } from '../tests/helpers/until';
import { runCycle } from '../src/daemon/cycle';
import type { ArchitectureEffects, GraphPost } from '../src/daemon/architecture-step';
import type { Work } from '../src/model';
import { humanAsk } from '../src/model/human-ask';
import { VERIFY_TIMEOUT_MS } from '../web/pages/login';
import { openLivePlane, signIn, signInWithLink } from './signed-in';
import { expectBaseClearOfBrief, noSideScroll } from './map-scene';
import { encodeLoopCheckoutTrust, loopPresenceHeader, loopStallAlarmHeader } from '../src/model/loop-presence';
import { coordinationViewHeader } from '../src/server/work-view';

// e2e:home-is-map — GY-5120 AC-1. A real control plane maps this repository's own checkout (the loop's
// architecture pass, then the real serve pass). A worker blocks one item (the bottleneck) and parks
// four on decisions only the owner can make (none at first). Signing in by a link that names no page, reopening the
// address, or signing out and back in with a token lands on the Map, with the bottleneck line, its next
// action and the owner's decision on a glass panel over the scene; the decision opens its item, and the
// Overview is one click away with every fact it showed. No sideways scroll at 1280x800 or 390x844;
// screenshots kept for review. A bottleneck with no item (a stall the loop reports) stays at full
// strength and opens the Lead, and leaves once the loop clears the stall.

const repository = 'mainworks/home-is-map';
const adminToken = 'test-human-operator';
const coordinatorToken = `home-is-map-coordinator-${'x'.repeat(32)}`;
const workerToken = `home-is-map-worker-${'x'.repeat(32)}`;
const shots = 'test-results/screenshots/home-is-map';

const brief = (page: Page) => page.locator('[data-map-brief]');

test('e2e:home-is-map — signing in lands on the Map with the bottleneck and the owner\'s decisions over it, and the Overview one click away', async ({ page, context }) => {
  test.setTimeout(480_000);
  mkdirSync(shots, { recursive: true });
  const scratch = await temporaryDirectory('home-is-map');
  const { clone, served } = await servedClone(process.cwd(), scratch);

  const plane = await openLivePlane(context, `home_is_map_${Date.now()}`, { repository, gitRunner: 'default', principals: [
    { id: 'operator', role: 'admin', sessionKind: 'human', token: adminToken },
    { id: 'loop', role: 'coordinator', sessionKind: 'ai', token: coordinatorToken },
    { id: 'builder-1', role: 'worker', token: workerToken },
  ] });
  const call = <T>(token: string, path: string, body?: unknown) => apiOk(plane.url, token, path, { method: body === undefined ? 'GET' : 'POST', body }) as Promise<T>;
  let restoreRoot = () => {};
  try {
    // Before anything is mapped or needs the owner: sign-in lands on the Map, which says so, with nothing to decide.
    await page.setViewportSize({ width: 1280, height: 800 });
    await signInWithLink(page, plane.url, '');
    await expect(page.getByRole('heading', { name: 'Map', exact: true, level: 1 })).toBeVisible({ timeout: VERIFY_TIMEOUT_MS });
    await expect(page.getByText('No map yet')).toBeVisible({ timeout: VERIFY_TIMEOUT_MS });
    await expect(brief(page)).toContainText('Nothing needs you.');
    await expect(brief(page).locator('[data-map-bottleneck], [data-map-decision]')).toHaveCount(0);
    await noSideScroll(page, 'the empty Map');

    // A worker blocks one item and parks four on the owner's decisions, through the API, under this checkout's own policy.
    const criteria = [{ id: 'AC-1', text: 'Works', proofs: ['e2e:home-is-map'] }];
    const claimed = async (title: string) => {
      const filed = await call<Work>(adminToken, 'work', { type: 'chore', title, why: 'The export fails', simplest: 'Fix the export', criteria, policy: { checks: ['test'], review: true } });
      const ready = await call<Work>(adminToken, `work/${filed.id}/ready`, { expectedRevision: filed.revision, reason: 'Ready to build' });
      return call<Work>(workerToken, `work/${ready.id}/claim`, {});
    };
    const stuck = await claimed('Export the monthly report');
    await call(workerToken, `work/${stuck.id}/blocked`, { epoch: stuck.epoch, reason: 'The export helper throws on empty months' });
    const decisions: string[] = [];
    for (const n of [1, 2, 3, 4]) {
      const asking = await claimed(`Live-install proofs ${n}`);
      const parked = await call<Work>(workerToken, `work/${asking.id}/park`, { epoch: asking.epoch, kind: 'money-or-accounts', needed: `Provider account ${n} for the live-install proofs`, reason: 'The proof needs a paid account', recommendation: 'Approve', why: 'Nothing else unblocks the item.' });
      decisions.push(humanAsk(parked.humanRequest!));
    }

    restoreRoot = pointRepositoryRoot(clone);
    // The loop maps this checkout's HEAD and the serve pass serves it.
    const posts: GraphPost[] = [];
    const effects: ArchitectureEffects = {
      repo: clone, ref: served, repository, cacheDir: join(scratch, 'architecture'),
      postGraph: async body => { posts.push(body); await apiOk(plane.url, coordinatorToken, 'architecture/graphs', { body }); },
      postOverlays: async () => {},
    };
    const config = loopConfig();
    await runCycle(config, loopState(config), loopEffects({ snapshot: async () => ({ work: [], now: new Date().toISOString() }), architecture: effects }), Date.now);
    await until(() => posts.some(post => 'document' in post), 'the loop pass posts the knowledge base', 240_000);
    await servingFixture(clone)(served);

    const status = await call<{ bottleneck: { title: string; next: string } }>(adminToken, 'status');
    expect(status.bottleneck.title).toBe('Work blocked');

    for (const [width, height] of [[1280, 800], [390, 844]] as const) {
      await page.setViewportSize({ width, height });
      // A sign-in link that names no page, opened afresh, lands on the Map.
      await page.goto('about:blank');
      await signInWithLink(page, plane.url, '');
      await expect(page.getByRole('heading', { name: 'Map', exact: true, level: 1 })).toBeVisible({ timeout: VERIFY_TIMEOUT_MS });
      await expect(page.locator('[data-map-canvas]')).toBeVisible({ timeout: VERIFY_TIMEOUT_MS });
      await expect(brief(page).locator('[data-map-bottleneck]')).toContainText('Work blocked', { timeout: VERIFY_TIMEOUT_MS });
      await expect(brief(page)).toContainText(status.bottleneck.next);
      // The three longest waiting, and the way to all four.
      await expect(brief(page).locator('[data-map-decision] > span:first-child')).toHaveText(decisions.slice(0, 3));
      await expect(brief(page).getByRole('button', { name: 'Open all decisions (4)', exact: true })).toBeVisible();
      const [stage, panel] = await Promise.all([page.locator('[data-map-scene]').boundingBox(), brief(page).boundingBox()]);
      if (width >= 900) {
        // Over the scene: the panel lies inside it, as glass.
        expect(panel!.x).toBeGreaterThanOrEqual(stage!.x);
        expect(panel!.y).toBeGreaterThanOrEqual(stage!.y);
        expect(panel!.x + panel!.width).toBeLessThanOrEqual(stage!.x + stage!.width);
        expect(panel!.y + panel!.height).toBeLessThanOrEqual(stage!.y + stage!.height);
        expect(await brief(page).evaluate(node => getComputedStyle(node).backdropFilter)).toContain('blur');
        // GY-5331: the card stands over clear margin: no building, station or label of the base is under it, and the yard's
        // 'Waiting · N' and the factory's board show whole, in front of the base.
        await expect(page.locator('[data-map-canvas] [data-tag="yard"]')).toHaveText(/^Waiting · \d+$/, { timeout: VERIFY_TIMEOUT_MS });
        await expect(page.locator('[data-map-canvas][data-camera]')).toHaveAttribute('data-camera', /^-?[\d.]+,-?[\d.]+$/, { timeout: VERIFY_TIMEOUT_MS });
        await expect(async () => { await expectBaseClearOfBrief(page, `the Map at ${width}`); }).toPass({ timeout: 10_000 });
      } else {
        // On a phone the panel stacks under the view.
        expect(panel!.y).toBeGreaterThanOrEqual(stage!.y + stage!.height);
      }
      await noSideScroll(page, `the Map at ${width}`);
      await page.screenshot({ path: `${shots}/map-${width}.png`, fullPage: true });

      // A decision opens its item; Open all decisions opens every one.
      await brief(page).locator('[data-map-decision]').first().click();
      await expect(page.getByRole('heading', { name: 'Live-install proofs 1', exact: true, level: 1 })).toBeVisible({ timeout: VERIFY_TIMEOUT_MS });
      await page.getByRole('button', { name: '← Back' }).first().click();
      await brief(page).getByRole('button', { name: 'Open all decisions (4)', exact: true }).click();
      for (const decision of decisions) await expect(page.getByText(decision, { exact: true }).first()).toBeVisible();
      await page.getByRole('navigation', { name: 'Main' }).getByRole('link', { name: 'Map', exact: true }).click();

      // The Overview, with every fact it shows, is one click away.
      await brief(page).getByRole('link', { name: /Overview/ }).click();
      await expect(page.getByRole('heading', { name: 'Overview', exact: true, level: 1 })).toBeVisible();
      await expect(page.locator('[data-overview-alert]')).toContainText('Work blocked');
      await expect(page.getByRole('region', { name: 'Changes by state' })).toBeVisible();
      await expect(page.getByRole('region', { name: 'Human decisions' })).toContainText(decisions[0]!);
      await expect(page.getByRole('region', { name: 'Active goals' })).toBeVisible();
      await noSideScroll(page, `the Overview at ${width}`);
      await page.screenshot({ path: `${shots}/overview-${width}.png`, fullPage: true });
    }

    // Reopening the dashboard's address lands on the Map; signing out there and back in with a token lands on it again.
    await page.goto('/');
    await expect(page.getByRole('heading', { name: 'Map', exact: true, level: 1 })).toBeVisible({ timeout: VERIFY_TIMEOUT_MS });
    await page.getByLabel('Account menu').click();
    await page.getByRole('button', { name: 'Sign out', exact: true }).click();
    await signIn(page, null, adminToken);
    await expect(page.getByRole('heading', { name: 'Map', exact: true, level: 1 })).toBeVisible({ timeout: VERIFY_TIMEOUT_MS });
    await expect(brief(page).locator('[data-map-bottleneck]')).toContainText('Work blocked', { timeout: VERIFY_TIMEOUT_MS });

    // A bottleneck with no item: the owner holds the blocked item and the loop reports a stall. The line
    // stays at full strength and opens the Lead, who recovers it.
    const current = await call<Work>(adminToken, `work/${stuck.id}`);
    await call(adminToken, `work/${stuck.id}/hold`, { reason: 'Waits for the export rewrite', expectedRevision: current.revision });
    // The loop's own coordination read, as `master run` polls it: the stall it raised, or none.
    const loopRead = async (alarm: string | null) => {
      const read = await fetch(`${plane.url}/api/work-snapshot`, { headers: { Authorization: `Bearer ${coordinatorToken}`, [coordinationViewHeader]: 'coordination', [loopPresenceHeader]: '900', [loopStallAlarmHeader]: alarm ? encodeLoopCheckoutTrust(alarm) : 'off' } });
      expect(read.status).toBe(200);
      return (await call<{ bottleneck: { title: string; item: unknown } | null }>(adminToken, 'status')).bottleneck;
    };
    const stall = 'No merge in 2 hours with 5 items ready';
    expect(await loopRead(stall)).toMatchObject({ title: 'Work stalled', item: null });
    for (const [width, height] of [[1280, 800], [390, 844]] as const) {
      await page.setViewportSize({ width, height });
      await page.goto('/');
      await expect(page.locator('[data-map-canvas]')).toBeVisible({ timeout: VERIFY_TIMEOUT_MS });
      const line = brief(page).locator('[data-map-bottleneck]');
      await expect(line).toContainText('Work stalled', { timeout: VERIFY_TIMEOUT_MS });
      await expect(brief(page)).toContainText(stall);
      await expect(line).toBeEnabled();
      expect(await line.evaluate(node => getComputedStyle(node).opacity)).toBe('1');
      await noSideScroll(page, `the Map with a stall at ${width}`);
      await page.screenshot({ path: `${shots}/map-stalled-${width}.png`, fullPage: true });
      await line.click();
      await expect(page.getByRole('heading', { name: 'Lead', exact: true, level: 1 })).toBeVisible({ timeout: VERIFY_TIMEOUT_MS });
    }

    // The loop's next read clears the stall, and the line leaves the panel.
    expect(await loopRead(null)).toBeNull();
    await page.goto('/');
    await expect(page.locator('[data-map-canvas]')).toBeVisible({ timeout: VERIFY_TIMEOUT_MS });
    await expect(brief(page).locator('[data-map-bottleneck]')).toHaveCount(0, { timeout: VERIFY_TIMEOUT_MS });
    await expect(brief(page).locator('[data-map-decision]')).toHaveCount(3);
  } finally {
    await plane.close();
    restoreRoot();
  }
});
