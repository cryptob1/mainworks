// Shared with v3/scripts/qa-interactive.cjs and the browser fixtures in v3/tests.
// probe runs inside the page: it measures rendered geometry of visible table headings and
// cells and reports only bounded counts. It never returns text, markup or coordinates of
// specific cells, so nothing new about the page content reaches the model brief.
// An ordinary word is 2 to 12 Latin letters: wrapping at spaces, long machine IDs with
// digits, hyphens or other punctuation, tokens over 12 letters and non-Latin text never
// count. Intentional CSS hyphenation and tables marked data-qa-allow-breaks are skipped.
// A broken ordinary word is evidence for the model to weigh, never an automatic failure.
function probe() {
  // Declared inside: Playwright serializes this function into the page without module scope.
  const LIMITS = { tables: 12, cells: 200, words: 400 }
  // Ordinary words only, measured as rendered geometry, never exported as text.
  const WORD = /^[A-Za-z]{2,12}$/
  const seen = { width: innerWidth, height: innerHeight, tables: 0, headings: 0, cells: 0, words: 0, breaks: 0, headingBreaks: 0, cellBreaks: 0 }
  const lines = rects => {
    const tops = []
    for (const rect of rects) {
      if (!rect.width || !rect.height) continue
      if (!tops.some(top => Math.abs(top - rect.top) < 2)) tops.push(rect.top)
    }
    return tops.length
  }
  const broken = el => {
    const range = document.createRange()
    // Skip text inside nested tables: the inner table is measured on its own.
    const own = el.closest('table')
    // A word only counts when its whole inline ancestry is rendered and readable:
    // hidden or fully transparent spans, clipped sr-only text and deliberate
    // hyphenation on the way down all mean nothing readable is actually broken.
    // Padding can make a sr-only box larger than 2px, so degenerate box size alone
    // is not enough: clip rects, clip paths and clipped-away glyphs are checked too.
    const side = (part, base) => {
      const m = /^(-?[\d.]+)(px|%)$/.exec(part)
      return m ? (m[2] === '%' ? parseFloat(m[1]) / 100 * base : parseFloat(m[1])) : 0
    }
    const obscured = node => {
      for (let a = node.parentElement; a && a !== el.parentElement; a = a.parentElement) {
        const s = getComputedStyle(a)
        if (s.visibility !== 'visible' || Number(s.opacity) === 0 || s.hyphens === 'auto') return true
        // Legacy sr-only clipping: a clip rect of (near) zero area hides everything.
        if (s.clip && s.clip !== 'auto') {
          const m = s.clip.match(/rect\(([^)]+)\)/)
          if (m) {
            const v = m[1].split(/\s*,\s*|\s+/).map(x => parseFloat(x))
            if (v.length === 4 && v.every(x => Number.isFinite(x)) &&
              (v[1] - v[3] < 2 || v[2] - v[0] < 2)) return true
          }
        }
        // clip-path:inset(...) that leaves less than a 2px visible region hides everything.
        if (s.clipPath && s.clipPath !== 'none') {
          const m = s.clipPath.match(/^inset\(([^)]+)\)/)
          if (m) {
            const parts = m[1].trim().split(/\s+/)
            const b = a.getBoundingClientRect()
            const t = side(parts[0], b.height)
            const r = side(parts[1] !== undefined ? parts[1] : parts[0], b.width)
            const bo = side(parts[2] !== undefined ? parts[2] : parts[0], b.height)
            const l = side(parts[3] !== undefined ? parts[3] : (parts[1] !== undefined ? parts[1] : parts[0]), b.width)
            if (b.width - r - l < 2 || b.height - t - bo < 2) return true
          }
        }
        const style = s.overflow + ' ' + s.overflowX + ' ' + s.overflowY
        if (/hidden|clip/.test(style)) {
          const b = a.getBoundingClientRect()
          if (b.width < 2 || b.height < 2) return true // Clipped to nothing: never readable.
        }
      }
      return false
    }
    // Inside a larger clipping ancestor, glyphs outside its box are clipped away
    // (a padded sr-only cell clips its text to a 1px strip). Checked per word on
    // the word's own rendered rects, with a 1px tolerance for rounding.
    const clippedAway = (node, rects) => {
      for (let a = node.parentElement; a && a !== el.parentElement; a = a.parentElement) {
        const s = getComputedStyle(a)
        if (!/hidden|clip/.test(s.overflow + ' ' + s.overflowX + ' ' + s.overflowY)) continue
        const b = a.getBoundingClientRect()
        for (const r of rects)
          if (r.width && r.height && (r.right > b.right + 1 || r.left < b.left - 1 ||
            r.bottom > b.bottom + 1 || r.top < b.top - 1)) return true
      }
      return false
    }
    const walker = document.createTreeWalker(el, NodeFilter.SHOW_TEXT, {
      acceptNode: node =>
        node.parentElement.closest('table') === own && !obscured(node) ? 1 : 2 })
    for (let text; (text = walker.nextNode());) {
      // Exec advances past every occurrence, so repeated words are each measured.
      // Punctuation attached to a word ("Corrected,") is stripped before the test;
      // tokens with digits or punctuation inside (machine IDs) still never qualify.
      const TOKEN = /[^\s\u00ad]+/g
      for (let token; (token = TOKEN.exec(text.data));) {
        // Deliberate soft-hyphenation: exclude every fragment of a soft-hyphenated word.
        // A rendered U+00AD also shifts line assignment of the following glyph onto the
        // hyphen's own line, so fragment ranges misreport the break.
        if (text.data[token.index - 1] === '\u00ad' ||
          text.data[token.index + token[0].length] === '\u00ad') continue
        const lead = token[0].length - token[0].replace(/^[^A-Za-z]+/, '').length
        const word = token[0].replace(/^[^A-Za-z]+/, '').replace(/[^A-Za-z]+$/, '')
        if (!WORD.test(word)) continue
        if (seen.words >= LIMITS.words) return
        const at = token.index + lead
        range.setStart(text, at)
        range.setEnd(text, at + word.length)
        const rects = range.getClientRects()
        if (clippedAway(text, rects)) continue // Nothing of this word is actually readable.
        seen.words++
        if (lines(rects) > 1) {
          seen.breaks++
          if (el.tagName === 'TH') seen.headingBreaks++
          else seen.cellBreaks++
        }
      }
    }
  }
  // Only what is actually rendered counts: bare checkVisibility() ignores visibility and
  // opacity CSS, so hidden tables would consume the budget without being measured.
  const VISIBLE = el => el.checkVisibility({ checkVisibilityCSS: true, checkOpacity: true })
  for (const table of document.querySelectorAll('table')) {
    if (seen.tables === LIMITS.tables) break
    if (!VISIBLE(table) || table.closest('[data-qa-allow-breaks]')) continue
    // Off-screen tables never consume the budget: check the viewport geometry first.
    const span = table.getBoundingClientRect()
    if (span.bottom < 0 || span.top >= innerHeight || span.right < 0 || span.left >= innerWidth) continue
    seen.tables++
    for (const cell of table.querySelectorAll('th,td')) {
      if (seen.cells >= LIMITS.cells || seen.words >= LIMITS.words) return seen
      if (cell.closest('table') !== table) continue // Nested tables are measured on their own.
      const box = cell.getBoundingClientRect()
      if (!VISIBLE(cell) || !box.width || !box.height ||
        box.bottom < 0 || box.top >= innerHeight || box.right < 0 || box.left >= innerWidth) continue
      if (getComputedStyle(cell).hyphens === 'auto') continue // Deliberate hyphenation is intentional.
      seen.cells++
      if (cell.tagName === 'TH') seen.headings++
      broken(cell)
    }
  }
  return seen
}

module.exports = { probe }
