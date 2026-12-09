import { test, expect } from '@playwright/test';
import { NOW } from '../ui-board';
import { ownerBar } from '../status-pill';
import { openSignedIn } from '../signed-in';
import { flow, open, pages } from './seed';

// GY-5426: the owner's headline status is goal velocity, never the raw merge count. On every page the owner walks over the
// realistic seed, the top bar's status pill leads with the seed's flow — three goal merges a day, two of the day's nine merges
// repairs — and the raw count stays in the pill's closed fold, so no page's headline hides the truth behind '137 merged'.
for (const viewport of [{ width: 1440, height: 900 }, { width: 1280, height: 800 }, { width: 390, height: 844 }]) {
  test(`e2e:pages-seeded-review — GY-5426: the header pill leads with goal velocity on every page at ${viewport.width} px`, async ({ page }) => {
    test.setTimeout(180_000);
    await page.clock.setFixedTime(new Date(NOW));
    await page.routeWebSocket(/\/api\/terminal/, () => {});
    await page.setViewportSize(viewport);
    const bar = ownerBar();
    await openSignedIn(page, { board: true, status: bar.status, onRoute: bar.onRoute, routes: { flow } });
    await expect(page.locator('header.main-top-bar')).toBeVisible({ timeout: 15_000 });
    const pace = page.locator('header.main-top-bar .caretaker-pill .goal-pace-line');
    for (const [id] of pages) {
      await open(page, id);
      await expect(pace, `${id}: the header pill names goal velocity at ${viewport.width} px`).toHaveText('3 goal merges/day · 22% reactive', { timeout: 15_000 });
      await expect(pace, `${id}: the header pill leads with no raw merge count at ${viewport.width} px`).not.toContainText('merged');
    }
  });
}
