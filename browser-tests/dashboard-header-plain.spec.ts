import { test, expect, type BrowserContext, type Page } from '@playwright/test';
import { execFileSync } from 'node:child_process';
import { writeFile } from 'node:fs/promises';
import { join } from 'node:path';
import { temporaryDirectory } from '../tests/helpers/temp-dirs';
import { pointRepositoryRoot } from '../tests/helpers/repository-root';
import { gitRunnerFor } from '../src/merge-writer/local-observation';
import { bootstrapGate, gateRecordPath, writeGateRecord } from '../src/batch-gate';
import { openLivePlane } from './signed-in';
import { openSetting } from './settings-row';
import { pillFits } from './status-pill';

// e2e:dashboard-header-plain — GY-3483: the header shows only what is happening now. Over a real
// control plane managing a repository with no deploy and a batch gate running on main, the strip
// reads agents working, checks running (the gate counts) and merged today; no release line, no
// zero week line; the sidebar foot reads Live and the signed-in name and role, never an id or an
// update time; and Delivery is a Settings tab — at 1280 and 390 px. GY-5437: at 390 px, with 12 and then 128
// real dashboard faults reported, the pill reads 'Caretaker: N faults · 0 min ago' whole on one line.

const git = (cwd: string, ...args: string[]) => execFileSync('git', args, { cwd, encoding: 'utf8', stdio: ['ignore', 'pipe', 'pipe'], env: { ...process.env, GIT_AUTHOR_NAME: 't', GIT_AUTHOR_EMAIL: 't@t', GIT_COMMITTER_NAME: 't', GIT_COMMITTER_EMAIL: 't@t' } }).trim();
const principalId = 'owner-principal-7';

/** A managed repository with no deploy, whose batch gate is running on main's commit. */
async function repository() {
  const root = await temporaryDirectory('header-plain');
  git(root, 'init', '-q', '-b', 'main');
  await writeFile(join(root, 'README.md'), 'shop\n');
  git(root, 'add', '.');
  git(root, 'commit', '-q', '-m', 'start');
  const commit = git(root, 'rev-parse', 'HEAD');
  await writeGateRecord(gateRecordPath(root), { ...bootstrapGate('fixture/shop', commit), inFlight: { tip: commit, startedAt: new Date().toISOString(), step: 'trial' } });
  return root;
}

async function plane(context: BrowserContext, root: string) {
  const restoreRoot = pointRepositoryRoot(root);
  const { url, close } = await openLivePlane(context, `header_plain_${Date.now()}`, {
    gitRunner: gitRunnerFor(root),
    principals: [{ id: principalId, displayName: 'Avery', role: 'admin', sessionKind: 'human', token: 'test-human-owner' }],
  });
  return { url, close: async () => { await close(); restoreRoot(); } };
}

/** Opens a sidebar entry, through the menu on a phone. */
async function go(page: Page, label: string) {
  await page.getByRole('navigation', { name: 'Main' }).getByRole('link', { name: new RegExp(`^${label}(\\s+\\d+)?$`) }).click();
}

/** The header's whole text. */
const chrome = (page: Page) => page.evaluate(() => ['header.main-top-bar', '.top-bar'].map(selector => document.querySelector(selector)?.textContent ?? '').join(' '));

for (const width of [1280, 390]) {
  test(`e2e:dashboard-header-plain — the header shows agents, checks running and merged today, no idle release or week line, a plain sidebar foot, and Delivery under Settings at ${width}px`, async ({ page, context }) => {
    test.setTimeout(90_000);
    await page.setViewportSize({ width, height: 900 });
    const root = await repository();
    const { url, close } = await plane(context, root);
    try {
      const signIn = await fetch(`${url}/api/sign-in-links`, { method: 'POST', headers: { Authorization: 'Bearer test-human-owner' } });
      expect(signIn.status).toBe(200);
      await page.goto(`/#sign-in=${(await signIn.json() as { code: string }).code}&work`);
      await expect(page.getByRole('heading', { name: 'Work', exact: true, level: 1 })).toBeVisible({ timeout: 15_000 });

      // The strip: no agent session is live, the batch gate on main is one check running, nothing merged today.
      const strip = page.locator('.top-bar .activity-strip');
      await expect(strip).toHaveAttribute('data-in-trial', '1', { timeout: 15_000 });
      await expect(strip).toHaveAttribute('data-on-shift', '0');
      await expect(strip).toHaveAttribute('data-shipped-tonight', '0');
      // GY-3987: on Work the Shipped today chip carries today's merges, so the strip leaves them out there.
      await expect(strip).toHaveText(/0 agents · 1 check$/);
      await expect(page.locator('[data-filter="shipped-today"]')).toHaveText('Shipped today 0');
      // No deploy: no release line. No reverts or gates removed: no week line.
      await expect(page.locator('.top-bar .release-line')).toHaveCount(0);
      await expect(page.locator('.top-bar .week-line')).toHaveCount(0);
      // The signed-in name and role sit in the top bar.
      await expect(page.locator('.top-bar .signed-in')).toHaveText('Avery · Owner');

      for (const [label, heading] of [['Work', 'Work'], ['Lead', 'Lead'], ['Settings', 'Settings']] as const) {
        await go(page, label);
        await expect(page.getByRole('heading', { name: heading, exact: true, level: 1 })).toBeVisible();
        const text = await chrome(page);
        for (const absent of ['No deploy configured', 'Reverts this week', 'Gates removed this week', 'local-viewer', 'updated', principalId])
          expect(text, `${label} at ${width}px shows ${absent}`).not.toContain(absent);
        await expect(page.locator('.top-bar .activity-strip')).toContainText('1 check');
        if (label !== 'Work') await expect(page.locator('.top-bar .activity-strip')).toContainText('0 merged');
      }

      // GY-5437: the dashboard reports real faults to the control plane — 12, then 128, one per page — and a phone's pill
      // still reads 'Caretaker: N faults · 0 min ago' whole on one line.
      if (width === 390) {
        let reported = 0;
        for (const total of [12, 128]) {
          for (; reported < total; reported++) {
            const fault = await fetch(`${url}/api/caretaker/faults`, { method: 'POST', headers: { Authorization: 'Bearer test-human-owner', 'Content-Type': 'application/json' },
              body: JSON.stringify({ route: `page-${reported + 1}`, kind: 'error', detail: 'A script error escaped the page.', version: null }) });
            expect(fault.status).toBe(200);
          }
          await page.reload();
          await go(page, 'Work');
          const count = page.locator('header.main-top-bar .caretaker-count');
          await expect(count).toHaveText(`Caretaker: ${total} faults · 0 min ago`, { timeout: 15_000 });
          await pillFits(page, `work with ${total} faults`, 390);
        }
      }

      // Environments is a Settings tab, and says there is no deploy.
      await openSetting(page, 'environments');
      await expect(page.getByRole('heading', { name: 'Environments', exact: true, level: 1 })).toBeVisible();
      await expect(page.locator('[data-deploy="none"]')).toContainText('No deploy configured');
      expect(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth)).toBe(true);
    } finally { await page.close(); await close(); }
  });
}
