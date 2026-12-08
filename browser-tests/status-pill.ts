import { expect, type Page, type Route } from '@playwright/test';
import { dashboardCounts } from '../src/model/dashboard-snapshot';
import { NOW, boardApi } from './ui-board';

// GY-5369: the top bar as the owner's install fills it — a full repository name with its live commit, Open app, and a
// status pill with real-sized figures (137 merged today, 12 checks running, three caretaker faults checked 12 min ago)
// that arrive by the live poll after the first read showed smaller ones — reads whole at 1280 px.
const iso = (offset: number) => new Date(NOW + offset).toISOString();

/** Seeds the owner's top bar over `snapshot` (the seeded board by default); spread `status()` into the fixture's status and pass `onRoute` to it. */
export function ownerBar(snapshot: () => { work: any[] } = () => boardApi('work-snapshot') as { work: any[] }) {
  let reads = 0;
  const live = () => reads > 1;
  return {
    status: () => ({
      repository: 'northwind-retail/storefront', production: { observedAt: iso(-60_000), serving: '3f9c2a1be07d4c55a1f0e2b6c9d84a7e5b1c3d20' },
      app: { url: 'https://shop.example.com', machine: 'web-1', commit: '3f9c2a1be07d4c55a1f0e2b6c9d84a7e5b1c3d20', deployedAt: iso(-20 * 60_000) },
      // The live poll also takes the Caretaker from three faults to twelve, so the pill grows a digit mid-view.
      caretaker: { checkedAt: iso(-12 * 60_000), faults: [
        { view: 'setup', summary: 'The remote refused the fetch of main: Repository not found.' },
        { view: 'setup', summary: 'Cycle step dispatch failed the same way ten cycles running.' },
        { view: 'agents', summary: 'The worker pool cannot grow: every account is held.' },
      ].concat(live() ? Array.from({ length: 9 }, (_, n) => ({ view: 'lead', summary: `Job ${n + 1} starved for an hour.` })) : []) },
      checksRunning: live() ? 12 : 1,
    }),
    onRoute: (route: Route, path: string, url: URL, fallback: () => Promise<void>) => {
      if (path !== 'work-snapshot' || url.searchParams.has('view')) return fallback();
      reads++;
      const json = snapshot();
      return route.fulfill({ json: { ...json, counts: { ...dashboardCounts(json.work, NOW, new Date(NOW).setHours(0, 0, 0, 0)), mergedToday: live() ? 137 : 9 } } });
    },
  };
}

/** Fails when the status pill truncates its text, wraps, or overlaps or pushes off screen another top-bar control. */
export async function pillWhole(page: Page, id: string) {
  const bar = page.locator('header.main-top-bar'), pill = bar.locator('.caretaker-pill');
  // Work leaves today's merges to its Shipped today chip (GY-3987), and Home shows no activity strip.
  if (id !== 'home') await expect(pill.locator('.activity-strip'), `${id}: the live figures reach the pill`).toHaveAttribute('data-shipped-tonight', '137', { timeout: 15_000 });
  if (id !== 'home' && id !== 'work') await expect(pill.locator('.activity-strip')).toContainText('12 checks · 137 merged');
  // The pill itself is listed explicitly alongside its strip and count, so its own scrollWidth is always checked.
  await expect(pill.locator('.caretaker-count'), `${id}: the live fault count reaches the pill`).toContainText('12 faults');
  // scrollWidth rounds to whole pixels, so a text a fraction of a pixel wider than its box also counts: Chromium ellipsizes it.
  for (const part of [pill, ...await pill.locator('.activity-strip, .caretaker-count').all()]) {
    const fit = await part.evaluate(node => {
      const range = document.createRange();
      range.selectNodeContents(node);
      const box = node.getBoundingClientRect(), style = getComputedStyle(node);
      const inner = box.width - parseFloat(style.paddingLeft) - parseFloat(style.paddingRight) - parseFloat(style.borderLeftWidth) - parseFloat(style.borderRightWidth);
      return { name: node.className, scroll: node.scrollWidth, client: node.clientWidth, text: range.getBoundingClientRect().width, inner };
    });
    expect(fit.scroll, `${id}: the status pill's ${fit.name} shows its whole text at 1280 px`).toBeLessThanOrEqual(fit.client);
    // The pill's own range spans its closed fault list; its strip and count hold all its text.
    if (part !== pill) expect(fit.text, `${id}: the status pill's ${fit.name} text fits its box to the subpixel at 1280 px`).toBeLessThanOrEqual(fit.inner + 0.01);
  }
  const box = (await pill.boundingBox())!;
  expect(box.height, `${id}: the status pill is one row at 1280 px`).toBeLessThan(40);
  for (const control of await bar.locator(':scope > *:not(.caretaker-pill)').all()) {
    if (!await control.isVisible()) continue;
    const other = (await control.boundingBox())!;
    const apart = other.x >= box.x + box.width || other.x + other.width <= box.x;
    expect(apart, `${id}: the status pill overlaps ${await control.evaluate(node => node.className)} at 1280 px`).toBe(true);
    expect(other.x + other.width, `${id}: ${await control.evaluate(node => node.className)} stays on screen at 1280 px`).toBeLessThanOrEqual(1280);
  }
}
