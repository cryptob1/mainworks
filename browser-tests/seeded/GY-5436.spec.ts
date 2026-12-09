import { test, expect } from '@playwright/test';
import { NOW } from '../ui-board';
import { rowReadsWhole, ownerBar } from '../status-pill';
import { checkBuilderList } from '../builder-ui-preflight';
import { openSignedIn } from '../signed-in';
import { iso } from './seed';

// GY-5436 AC-3: the Caretaker count opens the faults the Caretaker filed in the last 24 h. The seed holds two: one the loop
// filed to Mainworks as its item and out of this project's backlog, one Mainworks refused. Both rows read whole at 1280 and
// 390 px, under the faults still open here.
const filedFaults = [
  { faultKey: 'caretaker-fault:filed', title: 'Claude launcher loops on the folder trust prompt', key: 'GY-5436', href: 'https://mainworks.example.com/#GY-5436', reason: null, at: iso(-45 * 60_000) },
  { faultKey: 'caretaker-fault:refused', title: 'The Lead stops dispatching after a restart', key: null, href: null, reason: '403 Operator permission required', at: iso(-20 * 60_000) },
];
for (const width of [1280, 390]) {
  test(`e2e:pages-seeded-review — GY-5436: the Caretaker count opens the faults filed to Mainworks, one filed and one refused, and both rows read at ${width} px`, async ({ page }) => {
    await page.clock.setFixedTime(new Date(NOW));
    await page.routeWebSocket(/\/api\/terminal/, () => {});
    await page.setViewportSize({ width, height: 900 });
    const bar = ownerBar();
    await openSignedIn(page, { board: true, hash: '#work', status: () => ({ ...bar.status(), caretakerFilings: filedFaults }), onRoute: bar.onRoute });
    await expect(page.getByRole('heading', { name: 'Work', exact: true, level: 1 })).toBeVisible({ timeout: 15_000 });
    const pill = page.locator('header.main-top-bar .caretaker-pill');
    await expect(pill.locator('.caretaker-count')).toContainText('faults', { timeout: 15_000 });
    // The list opens from the header's count.
    await pill.locator('summary.caretaker-count').click();
    const list = page.getByRole('list', { name: 'Faults reported · 24 h', exact: true }), rows = list.getByRole('listitem');
    await expect(rows).toHaveCount(2);
    await checkBuilderList(list, 'li', 2);
    const [filed, refused] = await rows.all();
    await expect(filed).toContainText('Claude launcher loops on the folder trust prompt');
    await expect(filed).toContainText("· filed to Mainworks as GY-5436 · not in this project's backlog");
    await expect(filed.getByRole('link'), 'the filed key opens the item on Mainworks').toHaveAttribute('href', 'https://mainworks.example.com/#GY-5436');
    await expect(refused).toContainText('The Lead stops dispatching after a restart');
    await expect(refused).toContainText('· not filed: 403 Operator permission required');
    await expect(refused.getByRole('link'), 'a refused filing shows no key').toHaveCount(0);
    // Both rows read: in view, on screen, nothing cut off, and the page does not scroll sideways.
    await rowReadsWhole(filed, width);
    await rowReadsWhole(refused, width);
    const panel = (await pill.locator('.caretaker-faults-panel').boundingBox())!;
    expect(panel.x).toBeGreaterThanOrEqual(0);
    expect(panel.x + panel.width).toBeLessThanOrEqual(width);
    expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), `no sideways scroll at ${width} px`).toBe(true);
    // The faults still open here stay their own list under the filed ones, each part under its own plain heading.
    const panelBox = pill.locator('.caretaker-faults-panel');
    await expect(panelBox.getByRole('heading')).toHaveText(['Faults reported · 24 h', 'Open here']);
    await expect(panelBox).not.toContainText('No faults filed');
    await expect(page.getByRole('list', { name: 'Caretaker faults' }).getByRole('link').first()).toBeVisible();
    await pill.locator('summary.caretaker-count').click();
    await expect(list).toBeHidden();
  });
}
