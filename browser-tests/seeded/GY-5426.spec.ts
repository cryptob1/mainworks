import { test, expect } from '@playwright/test';
import { NOW } from '../ui-board';
import { ownerBar } from '../status-pill';
import { openSignedIn } from '../signed-in';
import { flow, open, pages } from './seed';

// GY-5426: the owner's headline status is goal velocity, never the raw merge count. On every page the owner walks over the
// realistic seed, the top bar's status pill leads with the seed's flow — three goal merges a day, two of the day's nine merges
// repairs — and the raw count sits in the pill's fold, which closes on a tap on the page (GY-5468), so no page's headline
// hides the truth behind '137 merged' and no open fold hangs over a page.
for (const viewport of [{ width: 1440, height: 900 }, { width: 1280, height: 800 }, { width: 390, height: 844 }]) {
  test(`e2e:pages-seeded-review — GY-5426: the header pill leads with goal velocity on every page at ${viewport.width} px`, async ({ page }) => {
    test.setTimeout(180_000);
    await page.clock.setFixedTime(new Date(NOW));
    await page.routeWebSocket(/\/api\/terminal/, () => {});
    await page.setViewportSize(viewport);
    const bar = ownerBar();
    await openSignedIn(page, { board: true, status: bar.status, onRoute: bar.onRoute, routes: { flow } });
    await expect(page.locator('header.main-top-bar')).toBeVisible({ timeout: 15_000 });
    const pill = page.locator('header.main-top-bar .caretaker-pill'), pace = pill.locator('.goal-pace-line');
    for (const [id] of pages) {
      await open(page, id);
      await expect(pace, `${id}: the header pill names goal velocity at ${viewport.width} px`).toHaveText('3 goal merges/day · 22% reactive', { timeout: 15_000 });
      await expect(pace, `${id}: the header pill leads with no raw merge count at ${viewport.width} px`).not.toContainText('merged');
      // The fold closes on a tap on the page, as the fault list does, so nothing hangs over the page. Overview's pill has no fold: its own strip carries those figures.
      const fold = pill.locator('details.goal-pace');
      if (!await fold.count()) continue;
      await fold.locator('summary').click();
      await expect(fold.locator('.goal-pace-panel'), `${id}: the fold opens at ${viewport.width} px`).toBeVisible();
      await page.getByRole('main').getByRole('heading', { level: 1 }).first().dispatchEvent('pointerdown');
      await expect(fold, `${id}: a tap on the page closes the fold at ${viewport.width} px`).not.toHaveAttribute('open', '');
    }
  });
}
