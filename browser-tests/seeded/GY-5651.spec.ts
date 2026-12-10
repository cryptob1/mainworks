import { test, expect, type Page } from '@playwright/test';
import { randomUUID } from 'node:crypto';
import { signInDatabase } from '../../tests/helpers/sign-in-database';
import { signInProcess } from '../../tests/helpers/sign-in-process';
import { serveXterm } from '../xterm';
import { shownLoadingLine } from '../../scripts/page-loading-line.mjs';

// GY-5651: the QA walk (scripts/goal-review-pages.mjs --explore) opens each disclosure in turn, the top bar's Caretaker
// list among them, and files a page that then shows a loading line. The live list reported the line a browser had been
// stuck on — 'Dashboard stuck on “Loading tests…” for over 10 s · Tests' — and on Map, Tests and Lead alike the walk read
// that reported line as the page's own and filed all three. A real browser against a real control plane, as on the install:
// the Tests page's read never answers past the page's own 10 s, so the page itself reports the line and the list carries
// it. Then on each of the three pages, at 390 and 1280 px, opening the list as the walk does leaves no loading line by
// the walk's own reading — which still finds the line of a page that is on one, the list open beside it.
const operator = { Authorization: 'Bearer test-human-operator', 'Content-Type': 'application/json' };
const reportedLine = 'Dashboard stuck on “Loading tests…” for over 10 s', reportedRow = `${reportedLine} · Tests`;
/** The walk's reading of the page as it stands: the loading line it is on, or null. */
const loadingLineNow = (page: Page) => page.evaluate(shownLoadingLine, false);

test('e2e:pages-seeded-review — GY-5651: opening the Caretaker list over the stuck load a browser reported leaves Map, Tests and Lead off a loading line', async ({ page }) => {
  test.setTimeout(150_000);
  const database = await signInDatabase();
  const http = await signInProcess(database.url);
  let held = false;
  try {
    await page.routeWebSocket(/\/api\/terminal/, () => {});
    await page.route('**/*', async route => {
      const { pathname, search } = new URL(route.request().url());
      // While `held`, the Tests page's read never answers, as a slow read on a loaded install leaves the page on its line.
      if (held && pathname === '/api/tests') return;
      const response = await route.fetch(pathname.startsWith('/api/') ? { url: http.url + pathname + search } : {}).catch(() => null);
      if (!response) return route.abort('connectionrefused').catch(() => {});
      await route.fulfill({ response }).catch(() => {});
    });
    // Registered after the catch-all, so the Lead terminal's library is answered before it.
    await serveXterm(page);
    const json = async (path: string, init?: RequestInit) => (await fetch(http.url + '/api/' + path, { ...init, headers: { ...operator, 'Idempotency-Key': randomUUID(), ...init?.headers } })).json() as Promise<any>;
    const faults = async () => (await json('status')).dashboardFaults ?? [];

    // The Tests page stays on its line, and after 10 s the page reports it: the control plane keeps the fault, in the words its list shows.
    held = true;
    const { code } = await json('sign-in-links', { method: 'POST' }) as { code: string };
    await page.goto('/#sign-in=' + code + '&tests');
    await expect(page.getByRole('status').filter({ hasText: 'Loading tests…' })).toBeVisible({ timeout: 15_000 });
    await expect.poll(faults, { timeout: 20_000, intervals: [250] }).toEqual([expect.objectContaining({ faultKey: 'tests:stuck_loading', route: 'tests', kind: 'stuck_loading', detail: 'Loading tests…', summary: reportedLine })]);
    held = false;

    // The walk opens each page and its Caretaker list: the list carries the reported line, and no page reads as on a loading line.
    const pill = page.locator('header.main-top-bar .caretaker-pill'), fold = pill.locator('details.caretaker-faults');
    for (const width of [390, 1280]) {
      await page.setViewportSize({ width, height: 844 });
      for (const id of ['map', 'tests', 'lead']) {
        await page.goto(`/#${id}`);
        await expect(page.locator('header.main-top-bar')).toBeVisible({ timeout: 15_000 });
        await expect(pill.locator('summary.caretaker-count'), `${id}: the header counts the reported fault at ${width} px`).toContainText('Caretaker: 1 fault', { timeout: 15_000 });
        await page.waitForFunction(shownLoadingLine, true, { timeout: 15_000, polling: 250 });
        if (await fold.getAttribute('open') === null) await fold.locator('summary').click();
        await expect(fold.locator('.caretaker-faults-panel')).toContainText(reportedRow);
        expect(await loadingLineNow(page), `${id}: the walk reads no loading line over the open list at ${width} px`).toBeNull();
      }
    }

    // The same reading still finds a page that is on a loading line, the reported one open above it.
    held = true;
    await page.goto('/#tests');
    await expect(page.getByRole('status').filter({ hasText: 'Loading tests…' })).toBeVisible({ timeout: 15_000 });
    if (await fold.getAttribute('open') === null) await fold.locator('summary').click();
    await expect(fold.locator('.caretaker-faults-panel')).toContainText(reportedRow);
    expect(await loadingLineNow(page), 'the walk reads the line the Tests page is on').toBe('Loading tests…');
  } finally {
    held = false;
    await http.close(); await database.close();
  }
});
