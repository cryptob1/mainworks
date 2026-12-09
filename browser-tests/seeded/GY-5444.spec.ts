import { test, expect } from '@playwright/test';
import { fleetView } from '../../src/model/registry';
import { qaRotation, qaViewports } from '../../src/model/qa-walk';
import { NOW } from '../ui-board';
import { FIXTURE_TOKEN, installApiFixture } from '../signed-in';
import { serveXterm } from '../xterm';
import { costs, delivery, loadingLine, registry } from './seed';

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
