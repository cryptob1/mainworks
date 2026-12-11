import { test, expect } from '@playwright/test';
import { fleetView } from '../../src/model/registry';
import { qaViewports } from '../../src/model/qa-walk';
import { NOW } from '../ui-board';
import { ownerBar } from '../status-pill';
import { FIXTURE_TOKEN, installApiFixture } from '../signed-in';
import { explorePage, readOnly, settle, type QaWalkDefect } from '../../scripts/qa-explore.mjs';
import { costs, flow, registry } from './seed';

// GY-5737: the QA walk (scripts/goal-review-pages.mjs --explore) opens each of a page's disclosures in turn and leaves
// them open, and its judge reads the screenshot after. On the live Settings page at 390 px the top bar's account menu
// stayed open over the Accounts, Delivery and More tabs. Here the walk's own code explores the seeded Settings page as it
// explored the install (the served commit's version line in the menu, no app link), and nothing it left open may be
// drawn over a control or a line of text; nor may the account menu, opened on its own, cover any.

const commit = '355416b0c0ffee355416b0c0ffee355416b0c0';

/**
 * Evaluated in the page, at the top of the page where the walk's screenshot starts: each control and line of text on
 * screen that is drawn under something else. A box is read at its centre and a quarter in from each of its four edges; at
 * any of them the topmost element must be the box's own content, its own container, its label, or a bar that stays put
 * while the page scrolls.
 */
const coveredOnScreen = () => {
  window.scrollTo(0, 0);
  const describe = (node: Element) => `${node.tagName.toLowerCase()}${typeof node.className === 'string' && node.className.trim() ? `.${node.className.trim().split(/\s+/).slice(0, 2).join('.')}` : ''}("${(node.textContent ?? '').trim().replace(/\s+/g, ' ').slice(0, 40)}")`;
  const painted = (node: Element) => {
    const closed = node.closest('details:not([open])');
    if (closed && !closed.querySelector(':scope > summary')?.contains(node)) return false;
    return node.checkVisibility({ opacityProperty: true, visibilityProperty: true, contentVisibilityAuto: true });
  };
  // The boxes that cut what a node paints, each an ancestor that hides overflow: text past a cut is not on screen.
  const cuts = (node: Element) => {
    const boxes: { left: number; top: number; right: number; bottom: number }[] = [];
    for (let at = node.parentElement; at && at !== document.body; at = at.parentElement) {
      const style = getComputedStyle(at);
      if (style.overflowX === 'visible' && style.overflowY === 'visible') continue;
      const box = at.getBoundingClientRect();
      boxes.push({ left: box.left + at.clientLeft, top: box.top + at.clientTop, right: box.left + at.clientLeft + at.clientWidth, bottom: box.top + at.clientTop + at.clientHeight });
    }
    return boxes;
  };
  const shown = (box: { left: number; top: number; right: number; bottom: number }, nodes: Element[]) =>
    nodes.reduce((inside, cut) => ({ left: Math.max(inside.left, cut.left), top: Math.max(inside.top, cut.top), right: Math.min(inside.right, cut.right), bottom: Math.min(inside.bottom, cut.bottom) }), box);
  const staysPut = (node: Element) => {
    for (let at = node; at && at !== document.body; at = at.parentElement) {
      const position = getComputedStyle(at).position;
      if (position === 'fixed' || position === 'sticky') return true;
    }
    return false;
  };
  const over = (node: Element, x: number, y: number): Element | null => {
    if (x < 0 || y < 0 || x >= innerWidth || y >= innerHeight) return null;
    const hit = document.elementFromPoint(x, y);
    if (!hit || hit.contains(node) || node.contains(hit) || (hit instanceof HTMLLabelElement && hit.control === node) || staysPut(hit)) return null;
    return hit;
  };
  const covered: string[] = [], seen = new Set<Element>();
  const read = (node: Element, text: string, box: { left: number; top: number; right: number; bottom: number }) => {
    if (seen.has(node) || box.right - box.left < 2 || box.bottom - box.top < 2) return;
    const mid = (box.left + box.right) / 2, middle = (box.top + box.bottom) / 2, across = (box.right - box.left) / 4, down = (box.bottom - box.top) / 4;
    const hit = [[mid, middle], [box.left + across, middle], [box.right - across, middle], [mid, box.top + down], [mid, box.bottom - down]]
      .map(([x, y]) => over(node, x, y)).find(Boolean);
    if (hit) { seen.add(node); covered.push(`${describe(node)}${text ? ` "${text}"` : ''} is drawn under ${describe(hit)}`); }
  };
  for (const node of document.querySelectorAll('a[href], button, input:not([type="hidden"]), select, textarea, summary, [role="button"], [role="tab"], [role="link"]')) {
    if (!painted(node)) continue;
    const box = node.getBoundingClientRect();
    if (box.width < 2 || box.height < 2) continue;
    read(node, '', shown({ left: box.left, top: box.top, right: box.right, bottom: box.bottom }, cuts(node)));
  }
  const walker = document.createTreeWalker(document.body, NodeFilter.SHOW_TEXT);
  for (let node = walker.nextNode(); node; node = walker.nextNode()) {
    const text = (node.textContent ?? '').trim(), node_ = node.parentElement;
    if (!text || !node_ || /^(SCRIPT|STYLE|NOSCRIPT)$/.test(node_.tagName) || !painted(node_)) continue;
    const range = document.createRange();
    range.selectNodeContents(node);
    for (const line of range.getClientRects()) {
      if (line.width < 2 || line.height < 2) continue;
      read(node_, text.slice(0, 40), shown({ left: line.left, top: line.top, right: line.right, bottom: line.bottom }, cuts(node_)));
    }
  }
  return covered;
};

test('e2e:pages-seeded-review — GY-5737: at 390 px the QA walk leaves the Settings page with nothing drawn over a control or text, and the open account menu covers none', async ({ page }) => {
  test.setTimeout(90_000);
  await page.clock.setFixedTime(new Date(NOW));
  const { width, height } = qaViewports[0];
  await page.setViewportSize({ width, height });
  const bar = ownerBar(), status = bar.status();
  // As on the install the walk read: the menu carries the served commit's version line, and main declares no app to open.
  delete status.app;
  await installApiFixture(page, { board: true, status: () => ({ ...status, build: { commit }, serving: { commit, deployedAt: new Date(NOW - 4 * 60_000).toISOString() } }), onRoute: bar.onRoute,
    routes: { flow, 'agent-registry': fleetView(registry, NOW), costs } });
  const refused: string[] = [], defects: QaWalkDefect[] = [];
  await readOnly(page, refused);
  await page.addInitScript(token => localStorage.setItem('mainworks-token', token), FIXTURE_TOKEN);
  await page.goto('/#settings');
  await expect(page.getByRole('heading', { name: 'Settings', level: 1 }), 'the Settings page shows at 390 px').toBeVisible({ timeout: 15_000 });
  await settle(page, 15_000, 1);
  // Opened on the fresh page: on a phone the menu covers no tab and no line of the page.
  const menu = page.locator('details.account-menu');
  await menu.locator('summary').click();
  await expect(menu.locator('.version-label'), 'the menu carries the served commit, as on the install').toContainText('355416b');
  expect(await page.evaluate(coveredOnScreen), 'the open account menu covers no control or text of the Settings page').toEqual([]);
  expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth), 'the open menu never scrolls the page sideways').toBeLessThanOrEqual(0);
  await menu.locator('summary').click();
  // The walk opens the account menu again among the page's disclosures, and leaves it open.
  await explorePage(page, { url: '', page: 'settings', width, name: `goal-review-settings-${width}.png`, defects, refused });
  await expect(menu, 'the walk opened the account menu').toHaveAttribute('open', '');
  expect(await page.evaluate(coveredOnScreen), 'after the QA walk, nothing is drawn over a control or text of the Settings page').toEqual([]);
});
