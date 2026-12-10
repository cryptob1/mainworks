// GY-5267: the QA walk's look at one page of the live dashboard, read-only. scripts/goal-review-pages.mjs --explore
// runs it on the install; the shared page guard (browser-tests/seeded/GY-5652.spec.ts) runs the same code over the seed.

export const loadingLine = /(?:Verifying|Reading|Loading|Reconnecting)[^\n]*…/;
/** Waits until the page is past sign-in and has read what it shows (no line still verifying, reading, loading or reconnecting), then lets what it fetched settle. */
export const settle = async (tab, timeout = 20_000, passes = 4) => {
  for (let pass = 0; pass < passes; pass++) {
    await tab.waitForFunction(source => document.body.innerText.trim() && !new RegExp(source).test(document.body.innerText), loadingLine.source, { timeout }).catch(() => {});
    await tab.waitForTimeout(500);
  }
};
/** The loading line still showing once the page had its wait, or null. */
const stuckLine = async tab => loadingLine.exec(await tab.evaluate(() => document.body.innerText))?.[0] ?? null;
/** The first error line the page's alerts and status lines show, or null. */
const errorLine = async tab => /(?:Could not|Unable to|failed to)[^\n]*/i.exec(await tab.evaluate(() => [...document.querySelectorAll('[role="alert"], [role="status"]')].map(node => node.textContent).join('\n')))?.[0] ?? null;

/** Read-only: every request but a GET or HEAD is refused in the browser and listed in `refused`. */
export const readOnly = (target, refused) => target.route('**/*', route => {
  const request = route.request();
  if (request.method() === 'GET' || request.method() === 'HEAD') return route.fallback();
  refused.push(`${request.method()} ${new URL(request.url()).pathname}`);
  return route.abort('blockedbyclient');
});

/** Adds a defect unless one of its page and symptom is already listed. */
export const addDefect = (defects, route, symptom, detail, screenshot) => { if (!defects.some(seen => seen.route === route && seen.symptom === symptom)) defects.push({ route, symptom, detail, screenshot }); };

/** The walk on one page: what the page shows once loaded, then each disclosure and toggle opened in turn, each loading line waited out. */
export async function explorePage(tab, { url, page, width, name, defects, refused }) {
  if (await tab.locator('input[type="password"]').count()) addDefect(defects, page, 'auth_splash', `The ${page} page shows the sign-in screen at ${width} px to a signed-in owner`, name);
  const first = await stuckLine(tab);
  if (first) addDefect(defects, page, 'stuck_loading', `The ${page} page still shows "${first}" after loading at ${width} px`, name);
  const loaded = await errorLine(tab), writes = refused.length;
  const toggles = await tab.locator('details:not([open]) > summary, [aria-expanded="false"], [aria-pressed="false"]').elementHandles();
  for (const toggle of toggles.slice(0, 12)) {
    const label = (await toggle.innerText().catch(() => '')).trim().replace(/\s+/g, ' ').slice(0, 80);
    if (!label || !await toggle.isVisible().catch(() => false)) continue;
    await toggle.click({ timeout: 5_000 }).catch(() => {});
    // A toggle that left the page ends its exploration; the page is opened again for its screenshot.
    if (!tab.url().endsWith(`#${page}`)) { await tab.goto(`${url}/#${page}`); await settle(tab, 5_000, 1); break; }
    if (defects.some(seen => seen.route === page && seen.symptom === 'stuck_loading')) continue;
    await settle(tab, 4_000, 1);
    const stuck = await stuckLine(tab);
    if (stuck) addDefect(defects, page, 'stuck_loading', `Opening "${label}" on the ${page} page leaves "${stuck}" showing at ${width} px`, name);
  }
  // GY-5652: a toggle that saves (the Map's look) meets the walk's own refusal, and the page rightly says the save failed;
  // that line is the walk's doing, so once a write was refused only what the page showed as loaded counts.
  const error = refused.length > writes ? loaded : await errorLine(tab);
  if (error) addDefect(defects, page, 'error_text', `The ${page} page shows "${error.slice(0, 200)}" at ${width} px`, name);
}
