import { test, expect, type Page } from '@playwright/test';
import { fork } from 'node:child_process';
import { once } from 'node:events';
import { mkdir, symlink, writeFile } from 'node:fs/promises';
import { delimiter, join, resolve } from 'node:path';
import { freePort } from '../src/cli/test-isolation';
import { deployRecordPath } from '../src/deploy-watch';
import { PRODUCT_NAME } from '../src/model/product';
import { signInDatabase } from '../tests/helpers/sign-in-database';
import { temporaryDirectory } from '../tests/helpers/temp-dirs';
import { serveXterm } from './xterm';

const stub = resolve('fixtures/herdr-terminal-stub');
const settled = { timeout: 15_000 };
const follows = { timeout: 30_000 };
const first = '1a2b3c4d5e6f7a8b9c0d1e2f3a4b5c6d7e8f9a0b';
const second = 'f0e1d2c3b4a5968778695a4b3c2d1e0f9a8b7c6d';

/**
 * A deploy of SHA at AT: the deploy record names it serving, then the real control plane restarts on port serving the built
 * dashboard at build commit SHA, with the stub herdr for the Lead terminal.
 */
async function deploy(database: string, site: string, sha: string, at: Date, port: number) {
  await mkdir(join(site, '.mainworks'), { recursive: true });
  await writeFile(deployRecordPath(site), JSON.stringify({ tip: sha, failed: null, reason: null, at: at.toISOString(), repository: 'owner/project' }));
  const child = fork(resolve('tests/helpers/terminal-server.ts'), [database, site, String(port)], { execArgv: ['--import', 'tsx'], stdio: ['ignore', 'inherit', 'inherit', 'ipc'],
    env: { ...process.env, MAINWORKS_BUILD_SHA: sha, MAINWORKS_REPOSITORY_ROOT: site, PATH: `${stub}${delimiter}${process.env.PATH}`, HERDR_STUB_LOG: join(site, 'herdr.log'), MAINWORKS_HERDR_CONFIG_HOME: '', MAINWORKS_HERDR_SESSION: '' } });
  const [{ url }] = await once(child, 'message') as [{ url: string }];
  return { url, close: async () => { const ended = once(child, 'exit'); child.send('stop'); await ended; } };
}

/** The label reads at 12 px or more, not in the faintest text colour, and hovering it gives the full commit and the exact deploy time. */
async function checkReadable(page: Page, sha: string, at: Date) {
  const label = page.locator('.version-label');
  const look = await label.evaluate(node => {
    const probe = document.body.appendChild(Object.assign(document.createElement('span'), { style: 'color:var(--text-3)' }));
    const faintest = getComputedStyle(probe).color; probe.remove();
    return { size: parseFloat(getComputedStyle(node).fontSize), color: getComputedStyle(node).color, faintest };
  });
  expect(look.size).toBeGreaterThanOrEqual(12);
  expect(look.color).not.toBe(look.faintest);
  await label.hover();
  const exact = await page.evaluate(time => new Date(time).toLocaleString(), at.toISOString());
  const title = await label.getAttribute('title');
  expect(title).toContain(sha);
  expect(title).toContain(exact);
}

/** The label's box: in the viewport's bottom-left corner — on a phone just above the bottom navigation — clear of every visible control and of the Lead's terminal. */
async function checkCorner(page: Page) {
  const label = page.locator('.version-label');
  await expect(label).toBeVisible();
  const placement = await label.evaluate(node => {
    const box = node.getBoundingClientRect();
    const hits = (other: DOMRect) => other.width > 0 && other.height > 0 && other.left < box.right && other.right > box.left && other.top < box.bottom && other.bottom > box.top;
    const controls = [...document.querySelectorAll('button, a[href], input, textarea, select, [role=button], [tabindex]:not([tabindex="-1"]), .live-terminal, .terminal-host')]
      .filter(other => other !== node && hits(other.getBoundingClientRect()))
      .map(other => other.outerHTML.slice(0, 120));
    const nav = document.querySelector('.shell-body>.main-nav')!.getBoundingClientRect();
    return { left: box.left, right: box.right, width: box.width, bottom: window.innerHeight - box.bottom, aboveNav: nav.top - box.bottom, controls };
  });
  expect(placement.left).toBeLessThanOrEqual(1);
  expect(placement.right).toBeLessThanOrEqual(page.viewportSize()!.width);
  expect(placement.controls).toEqual([]);
  // On a laptop it wraps inside the sidebar's width; on a phone it is one line across the gutter above the bar.
  if (page.viewportSize()!.width > 575) { expect(Math.abs(placement.bottom)).toBeLessThanOrEqual(1); expect(placement.width).toBeLessThan(page.viewportSize()!.width / 2); }
  else { expect(placement.aboveNav).toBeGreaterThanOrEqual(0); expect(placement.aboveNav).toBeLessThanOrEqual(8); }
}

for (const viewport of [{ width: 1280, height: 800 }, { width: 380, height: 844 }]) {
  test(`e2e:dashboard-version-label — the label names the served commit and when it was updated, readable bottom-left at ${viewport.width} px, and lights up on a new deploy`, async ({ browser }) => {
    test.setTimeout(120_000);
    const database = await signInDatabase();
    const site = await temporaryDirectory('version-label');
    await symlink(process.env.MAINWORKS_BROWSER_DIST!, join(site, 'dist'));
    // Both planes listen on one port, as one URL does across a deploy; the page talks to whichever is serving it.
    const port = await freePort();
    const deployedAt = new Date(Date.now() - 5 * 60_000);
    let http = await deploy(database.url, site, first, deployedAt, port);
    const page = await browser.newPage({ viewport }); await serveXterm(page);
    try {
      const served = async () => (await (await fetch(`${http.url}/api/status`, { headers: { Authorization: 'Bearer test-human-operator' } })).json() as { build: { commit: string } }).build.commit;
      expect(await served()).toBe(first);
      const { code } = await (await fetch(`${http.url}/api/sign-in-links`, { method: 'POST', headers: { Authorization: 'Bearer test-human-operator' } })).json() as { code: string };
      await page.goto(`${http.url}/#sign-in=${code}&work`);
      await expect(page.getByRole('heading', { name: 'Work', exact: true, level: 1 })).toBeVisible(settled);
      const label = page.locator('.version-label');
      await expect(label).toHaveText(new RegExp(`^${PRODUCT_NAME} ${first.slice(0, 7)} · Updated [56]m ago$`), settled);
      await checkReadable(page, first, deployedAt);
      await checkCorner(page);
      const calm = await label.evaluate(node => getComputedStyle(node).color);

      // The Lead page's live session.
      await page.locator('[data-nav="lead"]').click();
      await page.getByRole('tab', { name: 'Live session' }).click();
      await expect(page.locator('.xterm-rows')).toContainText('screen of w1:master', settled);
      await expect(label).toHaveText(new RegExp(`${first.slice(0, 7)} · Updated [56]m ago$`));
      await checkCorner(page);

      // A deploy: the plane restarts at a new commit on the same port; the label follows on the page's own poll, with no reload, and stands out.
      await http.close();
      const redeployedAt = new Date();
      http = await deploy(database.url, site, second, redeployedAt, port);
      expect(await served()).toBe(second);
      await expect(label).toHaveText(`${PRODUCT_NAME} ${second.slice(0, 7)} · Updated just now`, follows);
      await expect(label).toHaveClass(/\bfresh\b/);
      expect(await label.evaluate(node => getComputedStyle(node).color)).not.toBe(calm);
      await checkReadable(page, second, redeployedAt);
      await checkCorner(page);
      expect(await page.evaluate(() => performance.getEntriesByType('navigation').length)).toBe(1);
    } finally { await page.close(); await http.close(); await database.close(); }
  });
}
