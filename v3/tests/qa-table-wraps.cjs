// To run with the system browser: CHROMIUM=/usr/bin/chromium NODE_PATH=/work/node_modules node v3/tests/qa-table-wraps.cjs
// Checks the qa-interactive wrap diagnostics from v3/scripts/qa-table-wraps.cjs on unrelated
// synthetic tables at 390px and 1280px: a failing layout that passes both horizontal width checks
// yet splits ordinary words, and a readable layout that wraps only at spaces. Also checks the
// exclusions (machine IDs, non-Latin text, long tokens, hyphenation, declared tables, hidden
// and clipped sr-only cells, off-screen tables, nested tables, punctuation and repeated words), the bounded work and
// the privacy of the reported shape.
const assert = require('node:assert/strict')
const { chromium } = require('playwright')
const { probe } = require('../scripts/qa-table-wraps.cjs')

// Five-column spending table: fits its container at 390px (no horizontal overflow) but
// word-break: break-all splits Unavailable and the word desk across lines (not Corrected under
// Liberation Sans, and the contact address never counts by design: it has punctuation).
const spending = `<style>body{margin:0;font:14px sans-serif}table{table-layout:fixed;width:100%}
th,td{word-break:break-all;padding:2px;overflow:hidden}</style>
<p>Corrected, Unavailable and a contact must survive narrow columns.</p>
<table><tr><th>Corrected</th><th>Unavailable</th><th>Owner</th><th>Contact</th><th>Amount</th></tr>
<tr><td>2026-02-03</td><td>Service desk</td><td>Ada</td><td>ada@example.com</td><td>12.50</td></tr></table>`

// An unrelated inventory table that wraps headings only at spaces: readable on a phone.
const inventory = `<style>body{margin:0;font:14px sans-serif}table{width:100%}th,td{padding:4px}</style>
<table><tr><th>Storage location</th><th>Reserved quantity</th><th>Last correction</th></tr>
<tr><td>Central warehouse dock four</td><td>240 units</td><td>Second of February</td></tr></table>`

// Exclusions on another unrelated table: a broken machine ID, broken non-Latin text, a broken
// token longer than twelve letters, deliberate hyphenation CSS and a declared table.
const excluded = `<style>body{margin:0;font:14px sans-serif}table{table-layout:fixed;width:100%}
th,td{word-break:break-all;padding:2px}</style>
<table data-qa-allow-breaks><tr><th>Declined</th></tr><tr><td>Declined</td></tr></table>
<table><tr><th>Identifier</th><th>Label</th></tr>
<tr><td>srv-prod-8f31a9c2be</td><td lang="ja">非常に長い日本語の説明文</td></tr>
<tr><td>internationalization</td><td style="hyphens:auto" lang="en">unavailable</td></tr></table>`

// Ordinary words touching punctuation and the same word twice in one node must each be measured.
const punctuation = `<style>body{margin:0;font:14px sans-serif}table{table-layout:fixed;width:40px}
th,td{word-break:break-all;padding:2px}</style>
<table><tr><th>Corrected, London</th></tr><tr><td>Total: Status Status</td></tr></table>`

// A visibility:hidden cell shows nothing broken on screen, so it must never be measured.
const hidden = `<style>body{margin:0;font:14px sans-serif}table{table-layout:fixed;width:60px}
th,td{word-break:break-all;padding:2px}</style>
<table><tr><th>Reserved</th></tr><tr><td style="visibility:hidden">Unavailable</td><td>X</td></tr></table>`

// Nested tables: the declared inner table is skipped entirely and the undeclared one is counted
// exactly once, even though the outer cell spans it.
const nested = `<style>body{margin:0;font:14px sans-serif}table{table-layout:fixed;width:100%}
th,td{word-break:break-all;padding:2px}</style>
<table><tr><th>Outer</th><td>Plain text here
<table data-qa-allow-breaks style="width:60px"><tr><td>Declined</td></tr></table>
<table style="width:60px"><tr><td>Unavailable</td></tr></table>
</td></tr></table>`

// Accessible-but-hidden header cells: padded sr-only patterns and clip-path variants leave no
// readable glyphs, so they must never be reported as broken headings. The last heading stays
// visible and broken and must still count.
const srOnly = `<style>.wp{position:absolute;width:1px;height:1px;overflow:hidden}
.clip-path{position:absolute;width:1px;height:1px;clip-path:inset(50%)}
.sr{position:absolute;width:1px;height:1px;overflow:hidden;clip:rect(0,0,0,0)}
body{margin:0;font:14px sans-serif}table{table-layout:fixed;width:120px}
th,td{word-break:break-all;padding:6px 8px}</style>
<table><tr><th class="wp">Status</th><th class="clip-path">State</th><th class="sr">Marker</th>
<th>Unavailable</th></tr></table>`

const shell = `<!doctype html><html><body>%CONTENT%</body></html>`

// Hidden panels: tables with visibility:hidden or opacity:0 ahead of the spending table show
// nothing on screen, so neither the spending table nor the budget may report them.
const hiddenPanels = `<style>body{margin:0;font:14px sans-serif}table{table-layout:fixed;width:100%}
th,td{word-break:break-all;padding:2px}</style>
` + Array.from({ length: 12 }, (_, i) =>
  i % 2 ? `<div style="opacity:0"><table><tr><th>Parked ${i}</th></tr></table></div>`
        : `<div style="visibility:hidden"><table><tr><th>Parked ${i}</th></tr></table></div>`).join('') + spending

// Invisible or deliberately hyphenated inline text inside a visible cell is not readable
// breakage: a hidden span, a clipped sr-only span and an inline hyphens:auto span never count.
const inline = `<style>.sr{position:absolute;width:1px;height:1px;overflow:hidden;clip:rect(0,0,0,0)}
body{margin:0;font:14px sans-serif}table{table-layout:fixed;width:60px}
th,td{word-break:break-all;padding:2px}</style>
<table><tr><th>Av <span class="sr">Unavailable</span> On</th></tr>
<tr><td>Av <span style="visibility:hidden">Unavailable</span> On</td></tr>
<tr><td>Av <span style="hyphens:auto" lang="en">unavailable</span> On</td></tr></table>`

// A soft hyphen is deliberate hyphenation: Cor&shy;rected must never count as a broken word.
const softHyphen = `<style>body{margin:0;font:14px sans-serif}table{table-layout:fixed;width:60px}
th,td{word-break:break-all;padding:2px}</style>
<table><tr><td>Cor&shy;rected now</td></tr></table>`

// Like the sibling fixtures, launch Playwright's Chromium unless CHROMIUM selects the system
// browser; requiring this file without CHROMIUM must not fail (see v3/tests/metrics.cjs).
const run = (async () => {
  const browser = await chromium.launch({ executablePath: process.env.CHROMIUM, chromiumSandbox: false })
  const page390 = await browser.newPage({ viewport: { width: 390, height: 844 } })
  const page1280 = await browser.newPage({ viewport: { width: 1280, height: 900 } })
  const open = async (page, content) => { await page.setContent(shell.replace('%CONTENT%', content)); return page.evaluate(probe) }
  // Both width checks from the UX standard: document width and per-element overflow.
  const fits = page => page.evaluate(() => {
    if (document.documentElement.scrollWidth > innerWidth) return false
    for (const el of document.querySelectorAll('body *'))
      if (el.scrollWidth > el.clientWidth + 1 && getComputedStyle(el).overflowX !== 'auto') return false
    return true
  })
  try {
    // Failing layout: passes both width checks at 390px, yet ordinary words break mid-word.
    const spend390 = await open(page390, spending)
    assert(await fits(page390), 'spending table fits 390px with no overflow')
    assert(spend390.breaks > 0, 'spending table reports broken words at 390px')
    assert(spend390.headingBreaks > 0, 'the Unavailable heading is flagged')
    assert(spend390.cellBreaks > 0, 'the broken desk cell is flagged')
    assert(spend390.tables === 1 && spend390.headings === 5, 'bounded table and heading counts')
    // The same table is readable on a desktop viewport.
    const spend1280 = await open(page1280, spending)
    assert.equal(spend1280.breaks, 0, 'spending table is clean at 1280px')
    assert.equal(spend1280.headingBreaks + spend1280.cellBreaks, 0)
    assert(spend1280.words > 0, 'ordinary words were measured at 1280px')
    // Readable layout: headings wrap at spaces on the phone, nothing counts as a break.
    const inv390 = await open(page390, inventory)
    assert(inv390.headings > 0, 'inventory headings were measured at 390px')
    assert.equal(inv390.breaks, 0, 'wrapping at spaces is preserved at 390px')
    const inv1280 = await open(page1280, inventory)
    assert.equal(inv1280.breaks, 0, 'inventory is clean at 1280px')
    // Exclusions stay silent even though every token is broken across lines.
    const exc = await open(page390, excluded)
    assert.equal(exc.breaks, 0, 'machine IDs, non-Latin text, long tokens, hyphenation and declared tables are skipped')
    assert.equal(exc.headings, 2, 'only the undeclared headings are measured')
    // Punctuation-attached and repeated ordinary words are each measured once.
    const punct = await open(page390, punctuation)
    assert(punct.breaks >= 4, 'Corrected, London, Total and both Status occurrences are flagged')
    // Hidden cells never count: nothing broken appears on screen.
    const hid = await open(page390, hidden)
    assert.equal(hid.cellBreaks, 0, 'the visibility:hidden cell is not measured')
    assert.equal(hid.headingBreaks, 1, 'the visible broken heading still counts')
    assert.equal(hid.cells, 2, 'the hidden cell does not enter the cell count')
    // Nested tables: declared inner table skipped, undeclared inner counted exactly once.
    const nest = await open(page390, nested)
    assert.equal(nest.tables, 2, 'the outer and undeclared inner tables are counted')
    assert.equal(nest.breaks, 1, 'the nested broken word counts exactly once')
    assert.equal(nest.cellBreaks, 1, 'the nested break is a cell break')
    assert.equal(nest.headingBreaks, 0, 'the declared inner table is skipped')
    // Hidden tables (visibility or opacity) never consume the table budget: twelve parked
    // panels ahead of the spending table leave only the visible table measured.
    const parked = await open(page390, hiddenPanels)
    assert.equal(parked.tables, 1, 'hidden tables are not counted or budgeted')
    assert(parked.breaks > 0, 'the visible broken table behind hidden panels is measured')
    // Invisible or deliberately hyphenated inline text inside a visible cell never counts.
    const inl = await open(page390, inline)
    assert.equal(inl.breaks, 0, 'hidden, clipped sr-only and inline hyphenated text are skipped')
    assert(inl.words > 0, 'visible words in the same cells are still measured')
    // A soft hyphen is deliberate hyphenation: the whole token is excluded.
    const soft = await open(page390, softHyphen)
    assert.equal(soft.breaks, 0, 'soft-hyphenated Corrected is not reported broken')
    // Padded sr-only, clip-path and legacy clip header cells have no readable glyphs:
    // only the one visible broken heading is measured and counted.
    const sr = await open(page390, srOnly)
    assert.equal(sr.headings, 4, 'all four heading cells are visible cells')
    assert.equal(sr.words, 1, 'only the visible heading text is measured')
    assert.equal(sr.headingBreaks, 1, 'the visible broken heading still counts')
    assert.deepEqual([sr.breaks, sr.cellBreaks], [1, 0], 'no invisible heading text is reported broken')
    // Off-screen tables never consume the twelve-table budget: the spending table sits below
    // twelve 100px pad tables and the page is scrolled to the bottom.
    await page390.setContent(shell.replace('%CONTENT%',
      Array.from({ length: 12 }, (_, i) =>
        `<table style="height:100px;width:100%"><tr><td>Pad ${i}</td></tr></table>`).join('') + spending))
    await page390.evaluate(() => scrollTo(0, document.body.scrollHeight))
    const off = await page390.evaluate(probe)
    assert(off.tables < 12, 'off-screen pad tables do not consume the budget')
    assert(off.headings === 5 && off.breaks > 0, 'the spending table below the fold is still measured')
    // Bounded work: enough visible tables, cells and words to reach every documented limit.
    // Thirteen 117px tables sit three per row inside the 390px viewport, each with seventeen
    // two-word cells: twelve tables, two hundred cells and four hundred words all stop.
    const flood = '<style>body{margin:0;font:8px sans-serif;line-height:8px}table{display:inline-table;table-layout:fixed;width:117px;vertical-align:top}' +
      'th,td{word-break:break-all;padding:0}</style>' +
      Array.from({ length: 13 }, () => '<table><tr><th>Av On</th></tr><tr>' +
      Array.from({ length: 16 }, () => '<td>Av On</td>').join('') + '</tr></table>').join('')
    const started = Date.now()
    const big = await open(page390, flood)
    assert(Date.now() - started < 5000, 'the probe stays fast on a large page')
    assert.equal(big.tables, 12, 'the table budget is reached and stops')
    assert.equal(big.cells, 200, 'the cell budget is reached and stops')
    assert.equal(big.words, 400, 'the word budget is reached and stops')
    assert(big.breaks > 0 && big.breaks <= big.words, 'breaks stay bounded by measured words')
    // Privacy: the reported object carries viewport, safe roles and counts, nothing else.
    for (const seen of [spend390, spend1280, inv390, inv1280, exc, punct, hid, nest, parked, inl, soft, sr, off, big]) {
      assert.deepEqual(Object.keys(seen).sort(),
        ['breaks', 'cellBreaks', 'cells', 'headingBreaks', 'headings', 'height', 'tables', 'width', 'words'])
      for (const value of Object.values(seen)) assert(Number.isInteger(value) && value >= 0, 'counts only, all integers')
    }
    console.log('Wrap diagnostics: failing and readable layouts at 390 and 1280, exclusions, bounds and privacy checked')
  } finally {
    await browser.close()
  }
})()
run.catch(error => { console.error(error); process.exitCode = 1 })
// Exported so a harness that requires this file waits for it (see v3/tests/metrics.cjs).
module.exports = run
