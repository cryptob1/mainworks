// Checks the loading-hold part of the scenario configuration. Run: node v3/tests/qa-holds-wrapper.cjs
// No browser is started: this covers validation, serialization and selection of holds in operator scenario files.
const assert = require('node:assert/strict')
const fs = require('node:fs')
const path = require('node:path')
const { checkScenarios, checkHolds, selectScenario, loadScenarios, fixtureFor } = require('../scripts/qa-interactive-wrapper.cjs')

const base = { version: 1, fixtures: ['sample'], scenarios: { start: { fixture: 'sample', path: '/' } }, features: [], work: {} }
const holds = { script: ['/app.js'], api: ['/api/items'], widths: [390, 1440], visible: '#loading', hidden: '#data' }

// A scenario without holds stays unchanged: scenarios without holds remain compatible.
assert.equal(checkScenarios(base).scenarios.start.holds, undefined)

// Valid holds are parsed and bound to their scenario only.
const withHolds = checkScenarios({ ...base, scenarios: { start: { fixture: 'sample', path: '/', holds } } })
assert.deepEqual(withHolds.scenarios.start.holds, holds)
assert.equal(withHolds.scenarios.start.path, '/')

// Script and API are selected separately. A single group stays a single group on its way to the driver: the
// omitted group is never sent as an empty list, which the driver would otherwise have to guess about.
const scriptOnly = { script: ['/app.js'], widths: [390], visible: '#l', hidden: '#d' }
const apiOnly = { api: ['/api/items'], widths: [1440], visible: '#l', hidden: '#d' }
for (const single of [scriptOnly, apiOnly]) {
  assert.deepEqual(checkHolds(single), single)
  assert.deepEqual(JSON.parse(JSON.stringify(checkHolds(single))), single)
}

// Holds travel with the chosen scenario, whether it comes from a feature prefix, a work link or the default.
const map = checkScenarios({
  ...base,
  scenarios: {
    start: { fixture: 'sample', path: '/', holds },
    plain: { fixture: 'sample', path: '/plain' }
  },
  features: [{ id: 'widgets', paths: ['web/widgets/'], scenario: 'start' }],
  work: { 7: 'plain' },
  default: 'plain'
})
assert.deepEqual(selectScenario(map, { MW_UX_PATHS: 'web/widgets/list.js' }).holds, holds)
assert.equal(selectScenario(map, { MW_ID: '7', MW_UX_PATHS: 'web/widgets/list.js' }).holds, undefined)
assert.equal(selectScenario(map, { MW_ID: '7' }).name, 'plain')

// Every malformed shape is an invalid file, reported before any preview or browser starts.
const bad = [
  ['http://evil.example/app.js'], ['/api/../secrets'], ['api/items'], [''], ['/a?x'], ['/a#y'], ['//x'], ['/a\\b'], [],
  42, 'x', { a: 1 }
]
for (const key of ['script', 'api']) {
  for (const value of bad) {
    assert.throws(() => checkHolds({ ...holds, [key]: value }), Error, `${key}: ${JSON.stringify(value)}`)
  }
}
for (const widths of [[], [390, 390], [800], ['390'], [390, 1440, 390], 'x', 390]) {
  assert.throws(() => checkHolds({ ...holds, widths }), Error, `widths: ${JSON.stringify(widths)}`)
}
for (const key of ['visible', 'hidden']) {
  for (const value of ['', 42, 'x'.repeat(301), null]) {
    assert.throws(() => checkHolds({ ...holds, [key]: value }), Error, `${key}: ${JSON.stringify(value)}`)
  }
}
for (const value of [null, 42, 'x', [], { widths: [390], visible: '#a', hidden: '#b' }]) {
  assert.throws(() => checkHolds(value), Error, JSON.stringify(value))
}
assert.throws(() => checkHolds({ widths: [390], visible: '#a', hidden: '#b' }), /select script or api/)
assert.throws(() => checkScenarios({ ...base, scenarios: { start: { fixture: 'sample', path: '/', holds: { ...holds, script: ['nope'] } } } }),
  /script must list same-origin/)

// The second application example, a clinic booking app, loads with the real wrapper rules, holds the booking
// script and API at 390 and 1440, leaves the schedule scenario without holds and keeps its fixture synthetic.
const examples = path.join(__dirname, '../scripts/qa-scenarios')
const { map: clinic, root } = loadScenarios(path.join(examples, 'clinic.json'), path.join(examples, 'fixtures'), [])
const booking = selectScenario(clinic, { MW_ID: '9', MW_UX_PATHS: 'web/bookings/list.tsx' })
assert.equal(booking.name, 'booking')
assert.deepEqual(booking.holds, { script: ['/assets/bookings.js'], api: ['/api/bookings'], widths: [390, 1440], visible: '#skeleton', hidden: '#bookings' })
assert.equal(fixtureFor(clinic, booking, root), path.join(root, 'clinic-sample'))
assert.equal(selectScenario(clinic, { MW_ID: '9', MW_UX_PATHS: 'web/schedule/grid.tsx' }).holds, undefined)
const sample = fs.readFileSync(path.join(examples, 'fixtures', 'clinic-sample', 'fixture.json'), 'utf8')
assert.doesNotMatch(sample, /token|secret|passw|api[_-]?key|bearer|@/i)

console.log('Loading hold configuration passed: valid holds bind to scenarios, single groups stay single, invalid holds are rejected, the clinic example loads, no work or project branches')
