// MW_URL points to a running V3 pilot. Fixtures replace only this page's API calls.
const { chromium } = require('playwright')
const assert = require('node:assert/strict')
;(async () => {
  const browser = await chromium.launch({executablePath: process.env.CHROMIUM})
  try {
    const page = await browser.newPage()
    page.setDefaultTimeout(5000)
    const work = ['ready','building','queued','queued','verifying','review','validation','approved','merged','released','rework','live','live','archived','held']
      .map(stage => ({stage, updated_at:'2026-12-14T10:00:00Z'}))
    let release
    const delay = new Promise(resolve => { release=resolve })
    await page.route('**/api/fleet', async route => {
      await delay
      await route.fulfill({json:[{Host:'test',Offline:true}]})
    })
    await page.route('**/api/state?overview', route => route.fulfill({json:{work,paused:true}}))
    await page.goto(new URL('/factory', process.env.MW_URL).href,{waitUntil:'domcontentloaded'})
    await page.locator('.station').first().waitFor()
    assert.deepEqual(await page.locator('.station text').allTextContents(),['1','1','3','1','1','1','1','1'])
    assert.equal(await page.locator('#live').textContent(),'2')
    assert.match(await page.locator('#rework').textContent(),/Rework 1/)
    assert.match(await page.locator('#job').textContent(),/Assignments paused.*12 unfinished.*1 held.*Oldest waiting test updated/)
    assert.equal(await page.locator('#flow .station').nth(2).locator('svg').getAttribute('aria-label'),'Testing, 3 of 12 unfinished · 0 running · 3 waiting')
    assert.match(await page.locator('#queue-why').textContent(),/2 paused until assignments resume/)
    // Each nonempty dial splits its count: active assignments run, expired or unowned items wait.
    const future=new Date(Date.now()+600000).toISOString(),expiredLease=new Date(Date.now()-600000).toISOString()
    await page.route('**/api/state?overview',route=>route.fulfill({json:{work:[
     {stage:'ready'},{stage:'queued'},
     {stage:'building',owner:'Builder',expires:future},
     {stage:'building',owner:'Builder'},
     {stage:'verifying',owner:'Test Runner',expires:future},
     {stage:'review',owner:'Code Reviewer',expires:expiredLease},
     {stage:'review',owner:'Code Reviewer'},
     {stage:'validation'},
     {stage:'approved',owner:'Merge writer',expires:future},
     {stage:'merged',owner:'Deployer',expires:future},
     {stage:'released',owner:'Validator',expires:future}]}}))
    await page.evaluate(()=>refresh())
    assert.deepEqual(await page.locator('.station .split').allTextContents(),
     ['1 waiting','1 running · 1 waiting','1 running · 1 waiting','2 waiting','1 waiting','1 running','1 running','1 running'])
    assert.equal(await page.locator('#flow .station').nth(0).locator('svg').getAttribute('aria-label'),'Ready, 1 of 11 unfinished · 1 waiting')
    assert.equal(await page.locator('#flow .station').nth(1).locator('svg').getAttribute('aria-label'),'Building, 2 of 11 unfinished · 1 running · 1 waiting')
    assert.equal(await page.locator('#flow .station').nth(2).locator('svg').getAttribute('aria-label'),'Testing, 2 of 11 unfinished · 1 running · 1 waiting')
    assert.equal(await page.locator('#flow .station').nth(3).locator('svg').getAttribute('aria-label'),'Review, 2 of 11 unfinished · 0 running · 2 waiting')
    assert.equal(await page.locator('#flow .station').nth(5).locator('svg').getAttribute('aria-label'),'Approved, 1 of 11 unfinished · 1 running · 0 waiting')
    assert.equal(await page.locator('#flow .station').nth(6).locator('svg').getAttribute('aria-label'),'Merged, 1 of 11 unfinished · 1 running · 0 waiting')
    assert.equal(await page.locator('#flow .station').nth(7).locator('svg').getAttribute('aria-label'),'Released, 1 of 11 unfinished · 1 running · 0 waiting')
    // Blocked and parked items are held, never runnable waits. The summary counts
    // holds across every unfinished stage, rework included.
    await page.route('**/api/state?overview',route=>route.fulfill({json:{work:[
     {id:1,stage:'queued',updated_at:'2026-12-14T10:00:00Z'},
     {id:2,stage:'queued',attention:'Preview unavailable',updated_at:'2026-12-01T10:00:00Z'},
     {id:3,stage:'queued',failures:3,updated_at:'2026-12-02T10:00:00Z'},
     {id:4,stage:'validation',attention:'Interactive QA was blocked'},
     {id:5,stage:'validation',retries:3},
     {id:6,stage:'validation',owner:'Validator',expires:future},
     {id:7,stage:'rework',failures:3}],
     queue:[{work_id:1,reason:'next'},{work_id:2,reason:'attention'},{work_id:3,reason:'parked'}]}}))
    await page.evaluate(()=>refresh())
    assert.deepEqual(await page.locator('.station .split').allTextContents(),['1 waiting · 1 blocked · 1 parked','1 running · 1 blocked · 1 parked'])
    assert.equal(await page.locator('#flow .station').nth(2).locator('svg').getAttribute('aria-label'),'Testing, 3 of 7 unfinished · 0 running · 1 waiting · 1 blocked · 1 parked')
    assert.equal(await page.locator('#flow .station').nth(4).locator('svg').getAttribute('aria-label'),'Validation, 3 of 7 unfinished · 1 running · 0 waiting · 1 blocked · 1 parked')
    const summary=await page.locator('#job').textContent()
    const runnable=await page.evaluate(()=>new Date('2026-12-14T10:00:00Z').toLocaleString())
    assert.match(summary,/7 unfinished · 2 blocked for human attention · 3 auto-parked/)
    assert(summary.endsWith('Oldest waiting test updated '+runnable),'the oldest update describes runnable queued work only')
    assert.doesNotMatch(summary,/Invalid Date|[3-7] waiting/)
    assert.equal(await page.locator('#rework').textContent(),'↶ Rework 1 · Builder · 1 parked')
    const holds=await page.locator('#queue-why').textContent()
    assert.match(holds,/Open a blocked item.*retry parked items.*Before testing: 1 ready to start/)
    assert.doesNotMatch(holds,/waiting/)
    // A parked rework item alone still counts in the summary and on its button.
    await page.route('**/api/state?overview',route=>route.fulfill({json:{work:[{id:7,stage:'rework',retries:3}],queue:[]}}))
    await page.evaluate(()=>refresh())
    assert.match(await page.locator('#job').textContent(),/^1 unfinished · 1 auto-parked$/)
    assert.match(await page.locator('#queue-why').textContent(),/retry parked items/)
    assert.equal(await page.locator('#rework').textContent(),'↶ Rework 1 · Builder · 1 parked')
    // In a paused project an attention hold still reads as blocked, never as paused.
    await page.route('**/api/state?overview',route=>route.fulfill({json:{paused:true,work:[{id:9,stage:'queued',attention:'Preview unavailable'}],queue:[{work_id:9,reason:'paused'}]}}))
    await page.evaluate(()=>refresh())
    assert.match(await page.locator('#queue-why').textContent(),/Open a blocked item/)
    assert.doesNotMatch(await page.locator('#queue-why').textContent(),/paused until/)
    assert.deepEqual(await page.locator('.station .split').allTextContents(),['1 blocked'])
    // The split stays inside the viewport at a phone width.
    await page.setViewportSize({width:390,height:850})
    await page.evaluate(()=>refresh())
    await page.locator('.station .split').first().waitFor()
    assert(await page.locator('#flow').evaluate(el=>el.scrollWidth<=el.clientWidth&&document.documentElement.scrollWidth<=390),'no horizontal overflow at 390px')
    await page.setViewportSize({width:1440,height:850})
    await page.click('#pause')
    await page.route('**/api/state?overview', route => route.fulfill({json:{work:[]}}))
    await page.click('#pause')
    await page.getByText('No unfinished work',{exact:true}).waitFor()
    assert.equal(await page.locator('#live').textContent(),'0')
    assert(await page.locator('#queue-why').isHidden())
    const live=await page.locator('[data-stage=live]').getAttribute('aria-label')
    const rework=await page.locator('#rework').textContent()
    assert(await page.locator('#telemetry').isHidden())
    const stages=await page.locator('.station').evaluateAll(ns=>ns.map(n=>[n.querySelector('.key').textContent,n.querySelector('.role').textContent]))
    await page.click('#machines-tab')
    // page.click does not wait for navigation, so first synchronize on the
    // selected tab before checking visibility; this is independent of the
    // delayed /api/fleet response.
    await page.locator('#machines-tab[aria-current=page]').waitFor()
    assert(await page.locator('#delivery').isHidden())
    release()
    await page.locator('#machines article').waitFor()
    // The selected view is right from the first paint: dispatch.js and the
    // fleet sample are held back independently with promises, so the tab can
    // be checked while the document is loading and before data arrives.
    const fleetJson=[{Host:'test',Offline:true}]
    for(const width of [1440,390]){
     await page.setViewportSize({width,height:850})
     await page.click('#delivery-tab')
     await page.locator('.station').first().waitFor()
     let runScript,runFleet
     const scriptGate=new Promise(resolve=>runScript=resolve),fleetGate=new Promise(resolve=>runFleet=resolve)
     const slowScript=async route=>{await scriptGate;await route.fallback()}
     const slowFleet=async route=>{await fleetGate;await route.fulfill({json:fleetJson})}
     await page.route('**/dispatch.js',slowScript)
     await page.route('**/api/fleet',slowFleet)
     await page.click('#machines-tab',{noWaitAfter:true})
     await page.locator('html[data-view=machines]').waitFor()
     assert(await page.locator('#delivery').isHidden(),'delivery hidden while scripts load at '+width)
     assert(await page.locator('#telemetry').isVisible(),'machines shown while scripts load at '+width)
     runScript()
     // The tab itself is marked current before the fleet sample answers.
     await page.locator('#machines-tab[aria-current=page]').waitFor()
     assert(await page.locator('#delivery').isHidden(),'delivery hidden while fleet waits at '+width)
     assert(await page.locator('#telemetry').isVisible())
     runFleet()
     await page.locator('#machines article').waitFor()
     // Back and forward keep the selection across normal loads.
     await page.goBack()
     await page.locator('.station').first().waitFor()
     assert(await page.locator('#delivery').isVisible())
     await page.goForward()
     await page.locator('#machines-tab[aria-current=page]').waitFor()
     assert(await page.locator('#delivery').isHidden())
     await page.unroute('**/dispatch.js',slowScript)
     await page.unroute('**/api/fleet',slowFleet)
    }
    // A direct deep link behaves the same with both loads held at once.
    await page.goto(new URL('/factory',process.env.MW_URL).href)
    await page.locator('.station').first().waitFor()
    {
     let runScript,runFleet
     const scriptGate=new Promise(resolve=>runScript=resolve),fleetGate=new Promise(resolve=>runFleet=resolve)
     const slowScript=async route=>{await scriptGate;await route.fallback()}
     const slowFleet=async route=>{await fleetGate;await route.fulfill({json:fleetJson})}
     await page.route('**/dispatch.js',slowScript)
     await page.route('**/api/fleet',slowFleet)
     await page.goto(new URL('/factory?tab=machines',process.env.MW_URL).href,{waitUntil:'commit'})
     await page.locator('html[data-view=machines]').waitFor()
     assert(await page.locator('#delivery').isHidden(),'deep link never shows Delivery while loading')
     assert(await page.locator('#telemetry').isVisible())
     runScript()
     await page.locator('#machines-tab[aria-current=page]').waitFor()
     assert(await page.locator('#delivery').isHidden(),'deep link never shows Delivery while fleet waits')
     runFleet()
     await page.locator('#machines article').waitFor()
     await page.unroute('**/dispatch.js',slowScript)
     await page.unroute('**/api/fleet',slowFleet)
    }
    for(const width of [1440,1081,820,390,320]){
     await page.setViewportSize({width,height:860})
     assert(await page.evaluate(()=>document.documentElement.scrollWidth<=innerWidth))
    }
    await page.click('#delivery-tab')
    await page.locator('.station').first().waitFor()
    for (const width of [1440,1081,820,390,320]) {
      await page.setViewportSize({width,height:860})
      const directions=await page.locator('.station').evaluateAll(nodes=>nodes.slice(0,-1).map(el=>{
        const arrow=getComputedStyle(el,'::after')
        if(arrow.display==='none'||arrow.content==='none')return 'missing'
        const m=new DOMMatrix(arrow.transform==='none'?'':arrow.transform)
        return m.b===1?'down':m.a===-1?'left':'right'
      }))
      assert.deepEqual(directions,width>1080?Array(7).fill('right'):['right','right','down','left','left','down','right'])
      assert(await page.evaluate(()=>document.documentElement.scrollWidth<=innerWidth &&
        !document.querySelector('#delivery').hidden && document.querySelector('#telemetry').hidden))
    }
    await page.route('**/api/state?overview', route => route.fulfill({json:{work:[{stage:'live'},{stage:'archived'}]}}))
    await page.evaluate(()=>refresh())
    assert.equal(await page.locator('#flow .idle').count(),8)
    assert.equal(await page.locator('#live').textContent(),'1')
    await page.route('**/api/state?overview', route => route.fulfill({json:{work:[{id:5,stage:'verifying'},{id:6,stage:'queued'},{id:7,stage:'queued',needs:[4]},{id:8,stage:'queued'},{id:9,stage:'queued'}],queue:[{work_id:6,reason:'lane',test_lanes:2,lanes_busy:1,blocker:5,blocker_stage:'verifying'},{work_id:7,reason:'dependency',needs:[4]},{work_id:8,reason:'order'},{work_id:9,reason:'slot'}]}}))
    await page.evaluate(()=>refresh())
    const why=page.locator('#queue-why')
    await why.locator('a').waitFor()
    assert.match(await why.textContent(),/1 of 2 test lanes in use.*#5 · Testing.*1 waiting for prerequisites.*1 waiting their turn.*1 waiting for a free test slot/)
    assert.equal(new URL(await why.locator('a').getAttribute('href'),process.env.MW_URL).searchParams.get('work'),'5')
    assert(await page.evaluate(()=>document.documentElement.scrollWidth<=innerWidth))
    await page.route('**/api/state?overview', route => route.fulfill({json:{work:[{id:6,stage:'queued'}]}}))
    await page.evaluate(()=>refresh())
    assert.match(await why.textContent(),/1 with no recorded reason/)
    await page.route('**/api/state?overview', route => route.fulfill({status:503}))
    await page.evaluate(()=>refresh())
    assert.equal(await page.locator('.station').count(),0)
    assert.equal(await page.locator('#live').textContent(),'—')
    assert.match(await page.locator('#job').textContent(),/unavailable/)
    assert(await page.locator('#queue-why').isHidden())
    await page.goto(new URL('/architecture',process.env.MW_URL).href)
    const rows=page.locator('.flow button.step')
    assert.deepEqual(await rows.evaluateAll(ns=>ns.slice(4,12).map(n=>[n.firstChild.textContent,n.querySelector('em').textContent])),stages)
    assert.deepEqual(await page.locator('.flow .timing').allTextContents(),['Before merge','After deployment'])
    await rows.nth(9).click()
    assert.equal(await page.locator('.flow [aria-pressed=true]').count(),1)
    assert.equal(await rows.nth(9).getAttribute('aria-pressed'),'true')
    const outcomes=await rows.evaluateAll(ns=>ns.slice(12).map(n=>[n.firstChild.textContent,n.querySelector('em').textContent]))
    assert.deepEqual(outcomes,[['Live','Live check passed'],['Rework','Builder']])
    assert.equal(live,'Live 0 · '+outcomes[0][1])
    assert.equal(rework,'↶ Rework 0 · '+outcomes[1][1])
    for(const button of await rows.all()){
     await button.click()
     await page.locator('#inspect p').waitFor()
     assert(await page.evaluate(()=>document.documentElement.scrollWidth<=innerWidth))
    }
    const Work=Array.from({length:45},(_,i)=>({Key:'GY-'+(i+1),Title:'Find <item> '+i,Goal:i<4?'Search':'',Stage:i<2?'ready':'done'}))
    let data={Work,TakenAt:'2026-12-13T22:19:36Z'},calls=0
    await page.route('**/api/work-archive',r=>r.fulfill(data?{json:data}:{status:503}))
    await page.route('**/api/state*',r=>r.fulfill({json:{work:[{id:1,title:'Current search GY-1',goal:'Search',stage:'live',updated_at:new Date().toISOString()}],events:[{id:3,work_id:1,stage:'live',action:'passed',at:new Date().toISOString()}]}}))
    page.on('request',r=>{if(r.url().endsWith('/api/work-archive'))calls++})
    for(const width of [320,1440]){
     await page.setViewportSize({width,height:850})
     await page.goto(new URL('/factory?tab=history',process.env.MW_URL).href)
     await page.getByText('1–40 of 45').waitFor()
     assert.equal(await page.locator('.subtabs a').count(),5)
     await page.getByLabel('Rows per page').selectOption('20')
     await page.focus('#next')
     await page.keyboard.press('Enter')
     await page.getByText('21–40 of 45').waitFor()
     await page.keyboard.press('Enter')
     await page.getByText('41–45 of 45').waitFor()
     await page.getByLabel('Rows per page').selectOption('40')
     await page.getByText('1–40 of 45').waitFor()
     await page.focus('#next')
     await page.keyboard.press('Enter')
     await page.getByText('41–45 of 45').waitFor()
     await page.keyboard.press('Tab')
     assert(await page.locator('#tickets button').first().evaluate(n=>n===document.activeElement))
     await page.keyboard.press('Shift+Tab')
     await page.keyboard.press('Enter')
     await page.getByText('1–40 of 45').waitFor()
     await page.keyboard.press('Enter')
     await page.evaluate(()=>{window.saved=archive.splice(-5);inspectWork()})
     await page.getByText('1–40 of 40').waitFor()
     await page.evaluate(()=>{archive.push(...window.saved);inspectWork()})
     await page.getByText('1–40 of 45').waitFor()
     await page.click('#next')
     const workTable=page.getByRole('table',{name:'Work items'})
     assert.equal(await workTable.getByRole('columnheader').count(),4)
     const item=workTable.getByRole('row').filter({hasText:'GY-42'})
     assert.equal(await item.getByRole('cell').count(),4)
     await item.getByRole('button').press('Enter')
     await page.goBack()
     await page.getByText('41–45 of 45').waitFor()
     await page.locator('.ticket[data-id="GY-42"]').waitFor()
     await page.click('#clear')
     await page.getByText('1–40 of 46').waitFor()
     assert.equal(await page.locator('.ticket').first().getAttribute('data-id'),'1')
     const today=await page.evaluate(()=>new Date().toLocaleDateString())
     assert((await page.locator('.ticket').first().innerText()).includes(today))
     await page.fill('#query','GY-1')
     assert.deepEqual(await page.locator('.ticket').evaluateAll(nodes=>nodes.slice(0,2).map(node=>node.dataset.id)),['1','GY-1'])
     await page.fill('#query','')
     await page.selectOption('#goal-filter',{label:'Search'})
     assert.equal(await page.locator('.ticket').count(),5)
     await page.selectOption('#source-filter','old:ready')
     assert.equal(await page.locator('.ticket').count(),2)
     await page.fill('#query','gy-1')
     assert.equal(await page.locator('.ticket').count(),1)
     await page.click('.ticket')
     await page.reload()
     await page.getByRole('heading',{name:'Find <item> 0'}).waitFor()
     await page.waitForFunction(()=>document.getElementById('live').textContent==='1')
     assert.equal(await page.locator('#live').textContent(),'1')
     const before=calls
     await page.evaluate(()=>refresh())
     assert.equal(calls,before)
     assert(await page.locator('#delivery').isVisible())
     assert(await page.locator('#telemetry').isHidden())
     assert(await page.evaluate(()=>document.documentElement.scrollWidth<=innerWidth))
     await page.click('#delivery-tab')
     await page.click('[data-stage="live"]')
     await page.locator('.ticket[data-id="1"]').waitFor()
     assert.equal(await page.locator('.ticket').count(),1)
     await page.click('#clear')
     await page.getByText('1–40 of 46').waitFor()
     await page.click('#play')
     assert.equal(await page.locator('.ticket').count(),1)
     assert(await page.locator('#find-work').isHidden())
    }
    for(const width of [320,1440]){
     await page.setViewportSize({width,height:850})
     for(const [snapshot,message] of [[{Work:null},'No archived work available.'],[null,'Older work unavailable']]){
      data=snapshot
      await page.goto(new URL('/factory?tab=history',process.env.MW_URL).href)
      await page.getByText(message).waitFor()
      await page.getByText('No matching work.').waitFor()
      assert.equal(await page.inputValue('#source-filter'),'archive')
      assert.equal(await page.locator('.ticket').count(),0)
      await page.click('#clear')
      await page.locator('.ticket[data-id="1"]').waitFor()
     }
    }
    data={Work,TakenAt:'2026-12-13T22:19:36Z'}
    const adopted={id:15,title:'Adopted work',stage:'held',legacy:{key:'GY-15',stage:'ready',revision:2},updated_at:new Date().toISOString()}
    await page.route('**/api/state',r=>r.fulfill({json:{work:[adopted],events:[]}}),{times:1})
    await page.goto(new URL('/factory?tab=history&work=15&stage=live&event=3',process.env.MW_URL).href)
    await page.getByText('1–40 of 45').waitFor()
    assert.equal(await page.locator('#delivery-tab').getAttribute('href'),new URL('/factory?work=15&stage=live&event=3#detail',process.env.MW_URL).href)
    await page.selectOption('#source-filter','current')
    await page.locator('.ticket[data-id="15"]').getByText('Held').waitFor()
    await page.fill('#query','GY-15')
    await page.locator('.ticket[data-id="15"]').getByText(/GY-15/).waitFor()
    assert.doesNotMatch(await page.locator('#tickets').innerText(),/object Object/)
    await page.selectOption('#source-filter','archive')
    await page.locator('.ticket[data-id="GY-15"]').getByText('Archived').waitFor()
    await page.click('#machines-tab')
    await page.click('#delivery-tab')
    assert.equal(new URL(page.url()).search,'?work=15&stage=live&event=3')
    await page.click('#work-tab')
    await page.fill('#query','GY-15')
    await page.reload()
    await page.click('#delivery-tab')
    assert.equal(new URL(page.url()).search,'?work=15&stage=live&event=3')
    await page.goto(new URL('/factory?stage=all&event=999999',process.env.MW_URL).href)
    await page.getByText(/Replay event unavailable/).waitFor()
    await page.fill('#query','GY-45')
    await page.locator('.ticket[data-id="GY-45"]').getByText(/Snapshot /).waitFor()
    const retired={...adopted,id:16,stage:'archived',legacy:{key:'GY-45',stage:'done'}}
    data.Work=[...Work.slice(1),Work[0]]
    adopted.legacy.key='GY-1'
    adopted.goal='Billing'
    const importedRoute=r=>r.fulfill({json:{work:[adopted,retired],events:[{id:9,work_id:16,action:'adopted',stage:'archived',at:retired.updated_at}]}})
    await page.route('**/api/state',importedRoute)
    await page.goto(new URL('/factory?tab=work',process.env.MW_URL).href)
    await page.getByText('1–40 of 47').waitFor()
    await page.fill('#query','gy-1')
    assert.deepEqual(await page.locator('.ticket').evaluateAll(ns=>ns.slice(0,2).map(n=>n.dataset.id)),['15','GY-1'])
    await page.fill('#query','')
    await page.selectOption('#goal-filter',{label:'Billing'})
    assert.equal(await page.locator('.ticket').getAttribute('data-id'),'15')
    await page.selectOption('#goal-filter','')
    await page.selectOption('#source-filter','current')
    assert.equal(await page.locator('.ticket').count(),1)
    await page.selectOption('#source-filter','held')
    await page.locator('.ticket[data-id="15"]').click()
    await page.getByText('#15 · Held').waitFor()
    await page.waitForFunction(()=>!pending.has('/api/state'))
    adopted.stage='ready'
    await page.evaluate(()=>refresh())
    await page.getByText('#15 · Ready').waitFor()
    assert.equal(await page.locator('.ticket').count(),0)
    await page.selectOption('#source-filter','old:done')
    await page.fill('#query','GY-45')
    assert.equal(await page.locator('.ticket').count(),2)
    await page.locator('.ticket[data-id="16"]').click()
    await page.getByText('#16 · GY-45 · Archived').waitFor()
    await page.locator('#detail h2').getByText('Adopted work').waitFor()
    assert.equal(new URL(page.url()).searchParams.get('work'),'16')
    await page.locator('.ticket[data-id="GY-45"]').click()
    await page.locator('#detail h2').getByText('Find <item> 44').waitFor()
    await page.goto(new URL('/factory?stage=all',process.env.MW_URL).href)
    await page.getByText('0 recorded events').waitFor()
    assert(await page.locator('#play').isDisabled())
    await page.unroute('**/api/state',importedRoute)
    const mixed=r=>r.fulfill({json:{work:[adopted,retired],events:[{id:10,work_id:15,action:'ready',stage:'ready',at:adopted.updated_at}]}})
    await page.route('**/api/state',mixed)
    for(const key of ['16','GY-45']){
     await page.goto(new URL('/factory?stage=all&source=archive&q=GY-45&goal=none',process.env.MW_URL).href)
     await page.locator('.ticket[data-id="'+key+'"]').click()
     await page.click('#play')
     assert.equal(new URL(page.url()).searchParams.has('work'),false)
     await page.locator('.ticket[data-id="15"]').waitFor()
     await page.click('#follow')
     await page.locator('.ticket[data-id="'+key+'"]').waitFor()
     assert.equal(await page.inputValue('#query'),'GY-45')
     assert.equal(await page.inputValue('#goal-filter'),'none')
     assert.equal(await page.inputValue('#source-filter'),'archive')
    }
    await page.unroute('**/api/state',mixed)
    data.Work=Work
    for(const delayed of ['state','work-archive']){
     let finish
     const delay=new Promise(resolve=>finish=resolve)
     const slow=async route=>{await delay;await route.fallback()}
     await page.route('**/api/'+delayed,slow)
     await page.goto(new URL('/factory?tab=work&work=GY-40',process.env.MW_URL).href)
     await page.locator(delayed==='state'?'.ticket[data-id="GY-40"]':'.ticket[data-id="1"]').waitFor()
     finish()
     await page.getByText('41–46 of 46').waitFor()
     await page.locator('.ticket[data-id="GY-40"][aria-current=true]').waitFor()
     await page.unroute('**/api/'+delayed,slow)
    }
    let finishArchive
    const waiting=new Promise(resolve=>finishArchive=resolve)
    await page.route('**/api/work-archive',async r=>{await waiting;await r.fulfill({json:data})})
    await page.goto(new URL('/factory?tab=work&goal=goal%3ASearch',process.env.MW_URL).href)
    await page.locator('.ticket[data-id="1"]').waitFor()
    await page.fill('#query','Find')
    assert.equal(new URL(page.url()).searchParams.get('goal'),'goal:Search')
    await page.click('#pause')
    assert(await page.evaluate(()=>!pending.has('/api/work-archive')))
    finishArchive()
    await page.getByText('Frozen',{exact:true}).waitFor()
    assert.equal(await page.locator('.ticket').count(),0)
    await page.click('#pause')
    await page.getByText('Work · 4',{exact:true}).waitFor()
    await page.route('**/api/state',r=>r.fulfill({status:503}))
    await page.goto(new URL('/factory?tab=history',process.env.MW_URL).href)
    await page.getByText(/Current work unavailable/).waitFor()
    await page.getByText('1–40 of 45').waitFor()
    await page.fill('#query','GY-45')
    await page.locator('.ticket').getByText(/Snapshot /).click()
    await page.getByText('GY-45 · Archived').waitFor()
    const qaWork={id:21,title:'Browser QA work',stage:'approved',candidate:'abc',updated_at:new Date().toISOString()}
    const qaEvent={id:77,work_id:21,actor:'Validator',action:'passed',stage:'validation',revision:'abc',at:new Date().toISOString(),
      qa_verdict:'pass',qa_reason:'Layout looks right',qa_files:['1.png','run.webm'],
      interactive_qa:{qa_verdict:'pass',qa_reason:'Menu opens',qa_files:['interactive-1.png','interactive-2.png','interactive-run.webm','interactive-run.webm','interactive-9.png','../run.webm',null,'interactive-12.png','interactive-61.png','interactive-09.png']}}
    const qaState=r=>r.fulfill({json:{work:[qaWork],events:[qaEvent]}})
    await page.route('**/api/state',qaState)
    await page.goto(new URL('/factory?work=21#detail',process.env.MW_URL).href)
    const verdictBox=page.locator('#detail .verdict').first()
    await verdictBox.getByText('Browser QA · Passed').waitFor()
    await verdictBox.getByText('QA agent · Passed').waitFor()
    assert.deepEqual(await verdictBox.locator('a').evaluateAll(ns=>ns.map(a=>a.getAttribute('href'))),
      ['/api/qa/77/1.png','/api/qa/77/run.webm','/api/qa/77/interactive-1.png','/api/qa/77/interactive-2.png','/api/qa/77/interactive-run.webm','/api/qa/77/interactive-9.png','/api/qa/77/interactive-12.png'])
    // Journeys beyond eight steps link every archived screenshot up to the 60-step ceiling.
    await verdictBox.getByText('Screenshot 12 \u2197').waitFor()
    assert.equal(await verdictBox.getByText('Watch recording ↗').count(),2)
    assert.equal(await page.locator('#detail li a[href="/api/qa/77/interactive-run.webm"]').count(),1)
    await page.unroute('**/api/state',qaState)
    // Activity shows the harness and model recorded for each Builder and Code Reviewer assignment.
    const agentWork={id:31,title:'Recorded agents',stage:'validation',updated_at:new Date().toISOString()}
    const agentEvents=[
     {id:80,work_id:31,actor:'Builder',action:'assigned',stage:'building',at:'2026-12-14T10:00:00Z',agent:{harness:'claude-code',model:'opus'}},
     {id:81,work_id:31,actor:'Builder',action:'retry',stage:'rework',at:'2026-12-14T10:05:00Z'},
     {id:82,work_id:31,actor:'Builder',action:'recovered',stage:'building',at:'2026-12-14T10:06:00Z'},
     {id:83,work_id:31,actor:'Code Reviewer',action:'assigned',stage:'review',at:'2026-12-14T10:10:00Z',agent:{harness:'codex',model:'gpt-5'}}]
    const agentState=r=>r.fulfill({json:{work:[agentWork],events:agentEvents}})
    await page.route('**/api/state',agentState)
    await page.goto(new URL('/factory?work=31#detail',process.env.MW_URL).href)
    await page.locator('#detail summary',{hasText:'Activity'}).click()
    assert.deepEqual(await page.locator('#detail li .agent-setup').allTextContents(),['Harness codex · Model gpt-5','Harness unknown · Model unknown','Harness claude-code · Model opus'])
    for(const width of [320,1440]){
     await page.setViewportSize({width,height:850})
     assert(await page.evaluate(()=>document.documentElement.scrollWidth<=innerWidth),'activity overflow at '+width)
    }
    await page.unroute('**/api/state',agentState)
    // Activity explains each step in plain words. A served revision check is not a browser walkthrough.
    const pin='4f2c9a1e07b3d5c6e8f9a0b1c2d3e4f5a6b7c8d9'
    const minute=m=>new Date(Date.parse('2026-12-14T10:00:00Z')+m*60000).toISOString()
    const storyWork={id:41,title:'Plain activity',stage:'live',head:pin,candidate:pin,updated_at:minute(28)}
    const storyEvents=[
     {id:90,work_id:41,actor:'Builder',action:'assigned',stage:'building',at:minute(0)},
     {id:91,work_id:41,actor:'Builder',action:'passed',stage:'queued',at:minute(12)},
     {id:92,work_id:41,actor:'Test Runner',action:'assigned',stage:'verifying',at:minute(13)},
     {id:93,work_id:41,actor:'Test Runner',action:'passed',stage:'review',revision:pin,tests:42,at:minute(15.5)},
     {id:94,work_id:41,actor:'Code Reviewer',action:'assigned',stage:'review',at:minute(16)},
     {id:95,work_id:41,actor:'Code Reviewer',action:'passed',stage:'validation',revision:pin,at:minute(20)},
     {id:96,work_id:41,actor:'Validator',action:'assigned',stage:'validation',at:minute(21)},
     {id:97,work_id:41,actor:'Validator',action:'passed',stage:'approved',environment:'candidate',revision:pin,at:minute(22)},
     {id:98,work_id:41,actor:'Merge writer',action:'assigned',stage:'approved',at:minute(23)},
     {id:99,work_id:41,actor:'Merge writer',action:'passed',stage:'merged',revision:pin,at:minute(24)},
     {id:100,work_id:41,actor:'Deployer',action:'passed',stage:'released',revision:pin,at:minute(26)},
     {id:101,work_id:41,actor:'Validator',action:'assigned',stage:'released',at:minute(27)},
     {id:102,work_id:41,actor:'Validator',action:'passed',stage:'live',environment:'live',revision:pin,observed_revision:pin,at:minute(28)}]
    const storyState=r=>r.fulfill({json:{work:[storyWork],events:storyEvents}})
    await page.route('**/api/state',storyState)
    const storyVerdicts=page.locator('#detail .verdict')
    for(const width of [320,1440]){
     await page.setViewportSize({width,height:850})
     await page.goto(new URL('/factory?work=41#detail',process.env.MW_URL).href)
     await storyVerdicts.nth(1).waitFor()
     const candidate=await storyVerdicts.nth(0).innerText(),served=await storyVerdicts.nth(1).innerText()
     assert.match(candidate,/Candidate · Passed.*No screenshot shared for this run\..*No browser walkthrough is recorded/s)
     assert.match(served,/Live · Passed.*Served revision check passed.*4f2c9a1e07.*not a browser walkthrough/s)
     for(const text of [candidate,served])assert.doesNotMatch(text,/captured|used a browser|Browser QA/i)
     assert.equal(await page.locator('#detail :is(img,video)').count(),0)
     await page.locator('#detail summary',{hasText:'Activity'}).click()
     assert.deepEqual(await page.locator('#detail li > b').allTextContents(),['The live check passed','The live check started','Deployed','Merged into main','Merge writer started the merge','Candidate validation passed','Candidate validation started','Code review approved','Code Reviewer started code review','Tests passed · 42 tests','Test Runner started testing','Builder submitted a change','Builder started building'])
     const metas=await page.locator('#detail li > .activity-meta').allTextContents()
     assert.match(metas[0],/took 1m 0s · Revision 4f2c9a1e07 · Now Live$/)
     assert.match(metas[2],/· Next: live check$/)
     assert.doesNotMatch(metas[2],/took/)
     assert.match(metas[9],/took 2m 30s · Revision 4f2c9a1e07 · Next: Code Reviewer$/)
     assert.match(metas[11],/took 12m 0s · Next: Test Runner$/)
     assert.doesNotMatch(metas[12],/took|Next/)
     assert(!(await page.locator('#detail ol').innerText()).includes(pin),'activity shows a short revision')
     const facts=page.locator('#detail details',{hasText:'Revision and assignment details'})
     await facts.locator('summary').click()
     assert((await facts.locator('dd').allTextContents()).includes(pin),'the full revision stays under details')
     assert(await page.evaluate(()=>document.documentElement.scrollWidth<=innerWidth),'story overflow at '+width)
    }
    Object.assign(storyEvents[7],{qa_verdict:'pass',qa_files:['1.png','run.webm']})
    await page.evaluate(()=>refresh())
    await storyVerdicts.first().locator('img.shot').waitFor({state:'attached'})
    assert.equal(await storyVerdicts.first().locator('video').getAttribute('preload'),'none')
    assert.doesNotMatch(await storyVerdicts.first().innerText(),/No screenshot shared/)
    assert.equal(await page.locator('#detail ol :is(img,video)').count(),0)
    assert.equal(await page.locator('#detail ol a[href="/api/qa/97/1.png"]').count(),1)
    for(const bad of ['42 tests; cat /srv/secret',-3,1e9,2.5,null]){
     storyEvents[3].tests=bad
     await page.evaluate(()=>refresh())
     // The headline lives in the collapsible Activity section, so assert the
     // rendered content rather than requiring the section to stay expanded.
     await page.locator('#detail li > b').filter({hasText:/^Tests passed$/}).waitFor({state:'attached'})
     assert.doesNotMatch(await page.locator('#detail ol').innerText(),/secret|1000000000|2\.5|-3/)
    }
    await page.unroute('**/api/state',storyState)
    // A QA verdict withheld by the private projection is described as private,
    // never as a run without a browser walkthrough.
    Object.assign(storyEvents[7],{private_qa:true,qa_verdict:'pass',qa_files:[]})
    const stripped=r=>r.fulfill({json:{work:[storyWork],events:storyEvents.map(e=>{const{n,...rest}=e;return n==='qa_verdict'||n==='qa_files'?rest:e})}})
    await page.route('**/api/state',stripped)
    await page.evaluate(()=>refresh())
    await storyVerdicts.first().getByText('No screenshot shared for this run.').waitFor()
    assert.match(await storyVerdicts.first().innerText(),/QA results were recorded for this run but are private\./)
    assert.doesNotMatch(await storyVerdicts.first().innerText(),/No browser walkthrough is recorded/)
    delete storyEvents[7].private_qa
    delete storyEvents[7].qa_verdict
    delete storyEvents[7].qa_files
    await page.unroute('**/api/state',stripped)
    // The ledger can hold followers before the first host wait sample arrives.
    const admissionState=r=>r.fulfill({json:{work:[
     {id:15,title:'Waiting for capacity',stage:'verifying',owner:'Test Runner',expires:future},
     {id:16,title:'Follower',stage:'queued'}],
     queue:[{work_id:16,reason:'unadmitted',blocker:15,blocker_stage:'verifying'}],events:[]}})
    await page.route('**/api/state',admissionState)
    await page.goto(new URL('/factory?work=16',process.env.MW_URL).href)
    await page.locator('#detail .prompt').getByText(/Waiting for #15 to get a test slot.*build on its candidate once testing starts/).waitFor()
    assert.match(await why.textContent(),/1 waiting for #15 · Testing to get a test slot/)
    assert.doesNotMatch(await why.textContent(),/no recorded reason|previously failed/)
    assert.equal(await why.locator('a').getAttribute('href'),'/factory?work=15#detail')
    await page.locator('#detail a',{hasText:'Open blocking work #15'}).click()
    await page.locator('#detail h2').getByText('Waiting for capacity').waitFor()
    await page.unroute('**/api/state',admissionState)
    await page.route('**/api/state',r=>r.fulfill({json:{work:[{id:5,title:'Blocker',stage:'verifying'},{id:6,title:'Waiting',stage:'queued'}],queue:[{work_id:6,reason:'lane',blocker:5,blocker_stage:'verifying'}],events:[]}}))
    await page.goto(new URL('/factory?work=6',process.env.MW_URL).href)
    await page.locator('#detail .prompt').getByText(/Waiting for #5 · Testing/).waitFor()
    assert.match(await page.locator('#detail .prompt').textContent(),/latest main/)
    await page.locator('#detail a',{hasText:'Open blocking work #5'}).click()
    await page.locator('#detail h2').getByText('Blocker').waitFor()
    assert.match(await why.textContent(),/#5 · Testing/)
    await page.click('#pause')
    await page.getByText('Frozen',{exact:true}).waitFor()
    await page.route('**/api/state',r=>r.fulfill({json:{work:[],queue:[],events:[]}}))
    await page.evaluate(()=>refresh())
    assert(await why.isVisible(),'a frozen display keeps the last queue reason')
    assert.match(await why.textContent(),/#5 · Testing/)
    await page.click('#pause')
    await why.waitFor({state:'hidden'})
    const replayRoute=r=>r.fulfill({json:{work:[{id:5,title:'Blocker',stage:'verifying'},{id:6,title:'Waiting',stage:'queued'}],queue:[{work_id:6,reason:'lane',blocker:5,blocker_stage:'verifying'}],events:[{id:1,work_id:5,stage:'verifying',action:'assigned',at:'2026-12-14T10:00:00Z'},{id:2,work_id:6,stage:'queued',action:'passed',at:'2026-12-14T10:05:00Z'}]}})
    await page.route('**/api/state',replayRoute)
    await page.goto(new URL('/factory?stage=all',process.env.MW_URL).href)
    await why.locator('a').waitFor()
    await page.goto(new URL('/factory?stage=all&event=2',process.env.MW_URL).href)
    await page.locator('#mode').getByText('Replay',{exact:true}).waitFor()
    assert.equal(await page.locator('#flow .station').nth(2).locator('text').textContent(),'2')
    assert(await why.isHidden(),'replay hides the present queue reason')
    // The replay split comes from the recorded events at the cursor, not today's state.
    assert.deepEqual(await page.locator('.station .split').allTextContents(),['1 running · 1 waiting'])
    assert.equal(await page.locator('#flow .station').nth(2).locator('svg').getAttribute('aria-label'),'Testing, 2 of 2 unfinished · 1 running · 1 waiting')
    await page.click('[data-stage=testing]')
    await page.locator('#listTitle').getByText('Testing · 2').waitFor()
    for(const [stage,ids] of [['queued',['6']],['verifying',['5']],['testing',['5','6']]]){
     await page.selectOption('#test-filter',stage)
     assert.equal(new URL(page.url()).searchParams.get('stage'),stage)
     assert.deepEqual(await page.locator('.ticket').evaluateAll(ns=>ns.map(n=>n.dataset.id).sort()),ids)
    }
    // A Coordinator grouped event after a Test Runner assignment (real trace:
    // #90 assigned verifying, #92 assigned verifying, #90 grouped verifying)
    // must not turn running into waiting. The event URL parameter is the event id.
    await page.route('**/api/state',r=>r.fulfill({json:{work:[{id:90,title:'Batch leader',stage:'verifying'},{id:92,title:'Batch member',stage:'verifying'}],queue:[],events:[
     {id:91,work_id:90,actor:'Test Runner',action:'assigned',stage:'verifying',at:'2026-12-14T10:00:00Z'},
     {id:92,work_id:92,actor:'Test Runner',action:'assigned',stage:'verifying',at:'2026-12-14T10:01:00Z'},
     {id:93,work_id:90,actor:'Coordinator',action:'grouped',stage:'verifying',at:'2026-12-14T10:02:00Z'},
     {id:94,work_id:92,actor:'Test Runner',action:'prepared',stage:'verifying',at:'2026-12-14T10:03:00Z'}]}}))
    for(const [event,split] of [['91','1 running'],['92','2 running'],['93','2 running']]){
     await page.goto(new URL('/factory?stage=all&event='+event,process.env.MW_URL).href)
     await page.locator('#mode').getByText('Replay',{exact:true}).waitFor()
     await page.locator('.station .split').first().waitFor()
     assert.deepEqual(await page.locator('.station .split').allTextContents(),[split],'grouped keeps recorded assignments running at event '+event)
    }
    assert.equal(await page.locator('#flow .station').nth(2).locator('svg').getAttribute('aria-label'),'Testing, 2 of 2 unfinished · 2 running · 0 waiting')
    await page.goto(new URL('/factory?event=94',process.env.MW_URL).href)
    await page.locator('#mode').getByText('Replay',{exact:true}).waitFor()
    assert.deepEqual(await page.locator('.station .split').allTextContents(),['2 running'])
    await page.click('#follow')
    await page.locator('.ticket[data-id="92"]').click()
    await page.click('#play')
    assert.equal(new URL(page.url()).searchParams.get('event'),'92')
    await page.waitForURL(u=>u.searchParams.get('event')==='93')
    await page.click('#follow')
    assert.equal(new URL(page.url()).searchParams.has('event'),false)
    // Replay marks a recorded attention hold as blocked until a later event resolves it, at phone and desktop widths.
    await page.route('**/api/state',r=>r.fulfill({json:{work:[{id:70,title:'Held check',stage:'validation'}],queue:[],events:[
     {id:71,work_id:70,actor:'Validator',action:'assigned',stage:'validation',at:'2026-12-14T10:00:00Z'},
     {id:72,work_id:70,actor:'Validator',action:'attention',stage:'validation',at:'2026-12-14T10:05:00Z'},
     {id:73,work_id:70,actor:'Operator',action:'attention-resolved',stage:'validation',at:'2026-12-14T10:10:00Z'}]}}))
    for(const width of [390,1440]){
     await page.setViewportSize({width,height:850})
     for(const [event,split] of [['71','1 running'],['72','1 blocked'],['73','1 waiting']]){
      await page.goto(new URL('/factory?stage=all&event='+event,process.env.MW_URL).href)
      await page.locator('#mode').getByText('Replay',{exact:true}).waitFor()
      await page.locator('.station .split').first().waitFor()
      assert.deepEqual(await page.locator('.station .split').allTextContents(),[split],'replay hold at event '+event)
      assert.equal(/blocked for human attention/.test(await page.locator('#job').textContent()),event==='72')
      assert(await page.evaluate(()=>document.documentElement.scrollWidth<=innerWidth),'replay overflow at '+width)
     }
    }
    await page.goto(new URL('/factory?work=70&stage=all&event=72',process.env.MW_URL).href)
    await page.locator('#detail .badge').getByText('#70 · Validation · Blocked').waitFor()
    assert.match(await page.locator('#detail .prompt').textContent(),/Blocked for human attention/)
    await page.route('**/api/state',r=>r.fulfill({json:{paused:true,work:[{id:6,title:'Paused item',stage:'queued'}],queue:[],events:[]}}))
    await page.goto(new URL('/factory?work=6',process.env.MW_URL).href)
    await page.locator('#detail .prompt').getByText(/paused for this project/).waitFor()
    assert.match(await why.textContent(),/1 paused until assignments resume/)
    assert.doesNotMatch(await page.locator('#detail .prompt').textContent(),/not reported/)
    // A conflict with main gets its own counter. A real failed check does
    // not turn the second conflict into a third. The third parks the item.
    for(const [actor,conflicts] of [['Coordinator',2],['Test Runner',3]]){
     const item={id:8,stage:'rework',title:'Conflicting change',conflicts,failures:1}
     await page.route('**/api/state',r=>r.fulfill({json:{work:[item],events:[{id:90,work_id:8,actor,action:'conflict',stage:'rework',at:minute(10)}]}}))
     await page.goto(new URL('/factory?work=8',process.env.MW_URL).href)
     await page.locator('#detail h2').getByText(item.title).waitFor()
     assert.equal(await page.locator('#rework').textContent(),'↶ Rework 1 · Builder'+(conflicts===3?' · 1 parked':''))
     assert.equal(await page.locator('#job').textContent(),'1 unfinished'+(conflicts===3?' · 1 auto-parked':''))
     assert.match(await page.locator('#detail .return-reason').textContent(),/resolve a conflict with main.*does not count as a failed test/)
     assert.match(await page.locator('#detail ol').textContent(),/Merge conflict · returned to the Builder/)
     assert.match(await page.locator('#detail dl').textContent(),new RegExp('Failures1.*Conflicts'+conflicts))
     if(conflicts===3)assert.match(await page.locator('#detail .prompt').textContent(),/Auto-parked · 3 merge conflicts/)
    }
    // A present validation hold reads as blocked in the inspector, never as a runnable wait.
    await page.route('**/api/state',r=>r.fulfill({json:{work:[{id:8,title:'Held validation',stage:'validation',attention:'Interactive QA was unavailable',qa_hold:{state:'waiting',detail:'the browser check could not run',evidence:'No QA media was archived for this attempt.'}}],queue:[],events:[]}}))
    await page.goto(new URL('/factory?work=8',process.env.MW_URL).href)
    await page.locator('#detail .badge').getByText('#8 · Validation · Blocked').waitFor()
    assert.equal(await page.locator('#detail .prompt').textContent(),'Blocked for browser QA. Automatic work stops until the hold below is resolved.')
    assert.doesNotMatch(await page.locator('#detail .prompt').textContent(),/Waiting for pre-merge/)
    assert.match(await why.textContent(),/Open a blocked item/)
    await page.locator('.ticket[data-id="8"]').getByText('Validation · Blocked').waitFor()
    // An all-busy host is a capacity wait, shown apart from execution and never as running work.
    const openActivity=async()=>{
     const section=page.locator('#detail details').filter({has:page.locator('summary',{hasText:/^Activity/})})
     if(!(await section.evaluate(d=>d.open)))await section.locator('summary').click()
     assert(await section.evaluate(d=>d.open),'Activity is open')
    }
    const slotWork={id:61,title:'Busy hosts',stage:'verifying',owner:'Test Runner',expires:new Date(Date.now()+600000).toISOString()}
    const slotEvents=[{id:61,work_id:61,actor:'Test Runner',action:'assigned',stage:'verifying',at:minute(0)}]
    const slotState=r=>r.fulfill({json:{work:[slotWork],events:slotEvents}})
    await page.route('**/api/state',slotState)
    for(const width of [390,1440]){
     await page.setViewportSize({width,height:850})
     slotWork.test_wait_ms=Date.now()-12000
     slotEvents.length=1
     // A distinct URL per width forces a fresh load. Repeating the same URL with a fragment never reloads the page.
     await page.goto(new URL('/factory?work=61&width='+width+'#detail',process.env.MW_URL).href)
     await page.locator('#queue-why').filter({hasText:/All eligible Test Runner slots busy.*waiting \d+s/}).waitFor()
     assert.equal(await page.locator('.station .split').textContent(),'1 waiting')
     assert.match(await page.locator('#detail .prompt').textContent(),/slots busy/)
     const split=page.locator('#detail .test-split')
     assert(await split.isVisible(),'testing timing split visible at '+width)
     assert.match(await split.textContent(),/Test Runner timing.*Slot wait · \d+s so far.*Execution · not started.*Reason · All eligible Test Runner slots are busy/)
     delete slotWork.test_wait_ms
     slotEvents.push({id:62,work_id:61,actor:'Test Runner',action:'passed',stage:'review',at:minute(3),test_timing:{wait_ms:12000,execution_ms:68000}})
     await page.waitForFunction(()=>!pending.has('/api/state'))
     await page.evaluate(()=>refresh())
     assert.match(await split.textContent(),/Slot wait · 12s.*Execution · 1m 8s.*slots were busy before launch/)
     await openActivity()
     const timing=page.locator('#detail .test-timing').first()
     assert.match(await timing.textContent(),/slot wait 12s · execution 1m 8s/)
     assert.doesNotMatch(await page.locator('#detail li').first().textContent(),/took 3m/)
     Object.assign(slotEvents[1],{action:'slot',stage:'queued',test_timing:{wait_ms:12000}})
     await page.waitForFunction(()=>!pending.has('/api/state'))
     await page.evaluate(()=>refresh())
     assert.match(await timing.textContent(),/slot wait 12s · no test launched/)
     assert.match(await split.textContent(),/Slot wait · 12s.*Execution · not started/)
     Object.assign(slotEvents[1],{action:'retry',test_timing:undefined})
     await page.waitForFunction(()=>!pending.has('/api/state'))
     await page.evaluate(()=>refresh())
     assert.equal(await timing.textContent(),'Slot capacity unknown')
     assert.match(await split.textContent(),/Slot wait · unknown.*Slot capacity unknown/)
     assert.doesNotMatch(await page.locator('#detail ol').textContent(),/slots were busy/)
     assert(await page.evaluate(()=>document.documentElement.scrollWidth<=innerWidth),'slot timing overflow at '+width)
    }
    await page.unroute('**/api/state',slotState)
    // Short activity renders inline at phone and desktop widths; the timing header stays in view and real scrolling reaches the last entry.
    const histWork={id:62,title:'Short history',stage:'verifying',owner:'Test Runner',expires:new Date(Date.now()+600000).toISOString()}
    const histEvents=[
     {id:301,work_id:62,actor:'Builder',action:'assigned',stage:'building',at:minute(0)},
     {id:302,work_id:62,actor:'Builder',action:'passed',stage:'queued',at:minute(5)},
     {id:303,work_id:62,actor:'Test Runner',action:'assigned',stage:'verifying',at:minute(6)},
     {id:304,work_id:62,actor:'Test Runner',action:'retry',stage:'queued',at:minute(7)},
     {id:305,work_id:62,actor:'Test Runner',action:'assigned',stage:'verifying',at:minute(8)},
     {id:306,work_id:62,actor:'Test Runner',action:'slot',stage:'queued',at:minute(9),test_timing:{wait_ms:42000}}]
    const histState=r=>r.fulfill({json:{work:[histWork],events:histEvents}})
    await page.route('**/api/state',histState)
    const histList=page.locator('#detail ol'),histItems=histList.locator(':scope > li')
    for(const width of [390,1280]){
     await page.setViewportSize({width,height:844})
     await page.goto(new URL('/factory?work=62&width='+width+'#detail',process.env.MW_URL).href)
     const head=page.locator('#detail .test-split h3')
     await head.waitFor()
     await head.evaluate(n=>n.parentNode.scrollIntoView({block:'start'}))
     assert(await head.evaluate(n=>{const r=n.getBoundingClientRect();return r.top>=0&&r.bottom<=innerHeight}),'timing header visible at '+width)
     await openActivity()
     assert.match(await page.locator('#detail details summary').filter({hasText:/^Activity/}).textContent(),/^Activity · 6$/)
     assert.equal(await histItems.count(),6)
     assert(await histList.evaluate(n=>getComputedStyle(n).overflowY==='visible'&&n.scrollHeight<=n.clientHeight+1),'short activity renders inline at '+width)
     assert.equal(await page.locator('#detail .activity-note').count(),0)
     const last=histItems.last(),seen=()=>last.evaluate(n=>n.getBoundingClientRect().bottom<=innerHeight),box=await page.locator('#detail').boundingBox()
     await page.mouse.move(box.x+box.width/2,Math.min(Math.max(box.y+40,40),800))
     for(let i=0;i<30&&!(await seen());i++){await page.mouse.wheel(0,200);await page.waitForTimeout(60)}
     assert(await last.evaluate(n=>{const r=n.getBoundingClientRect();return r.height>0&&r.top>=0&&r.bottom<=innerHeight}),'scrolling reaches the last activity entry at '+width)
     assert(await page.evaluate(()=>document.documentElement.scrollWidth<=innerWidth),'activity overflow at '+width)
    }
    // A long history keeps its own scroller and says so.
    for(let i=0;i<6;i++)histEvents.push({id:310+i,work_id:62,actor:'Test Runner',action:i%2?'slot':'assigned',stage:i%2?'queued':'verifying',at:minute(10+i)})
    await page.waitForFunction(()=>!pending.has('/api/state'))
    await page.evaluate(()=>refresh())
    await page.locator('#detail .activity-note').waitFor()
    assert.match(await page.locator('#detail .activity-note').textContent(),/all 12 entries/)
    assert.equal(await histItems.count(),12)
    assert(await histList.evaluate(n=>getComputedStyle(n).overflowY==='auto'),'long activity keeps its scroller')
    await page.unroute('**/api/state',histState)
    // #6023: a QA hold stays current only until a later event ends it. A resolved
    // hold is history under the earlier attempt — never a pass, never a current
    // request — and a retry after the resolution is distinct from the resolved
    // wait, at phone and desktop widths. Each navigation uses a distinct query
    // so every goto is a full document load.
    const holdAt=m=>'2026-12-14T11:'+String(m).padStart(2,'0')+':00Z'
    const qa=(id,action,m,extra)=>({id,work_id:60,actor:'Validator',action,stage:'validation',at:holdAt(m),...extra})
    const holdEvents=[qa(301,'assigned',0),qa(302,'attention',5,{environment:'candidate',revision:'c1'}),
     {id:303,work_id:60,actor:'Operator',action:'attention-resolved',stage:'validation',at:holdAt(10)},
     qa(304,'assigned',15),qa(305,'attention',20,{environment:'candidate',revision:'c1'})]
    const lease={owner:'Validator',expires:new Date(Date.now()+3600000).toISOString()}
    // A public note can add a summary to the hold event (Activity.Attach). Once the hold ended it never reads as current.
    const stale='Interactive QA needs human attention. Nothing was approved.'
    const summarized=[holdEvents[0],{...holdEvents[1],summary:stale},...holdEvents.slice(2)]
    // A current browser QA hold carries the safe public qa_hold view, as the state API publishes it.
    const qaHold={state:'waiting',detail:'the browser check could not run',evidence:'No QA media was archived for this attempt.'}
    const holdCases=[
     ['held',{attention:'Interactive QA was blocked',qa_hold:qaHold},holdEvents.slice(0,2),s=>{
      assert.match(s,/Candidate · Needs human attention/)
      assert.match(s,/Interactive QA needs human attention\. Nothing was approved\./)}],
     ['resolved',{},holdEvents.slice(0,3),s=>{
      assert.match(s,/Candidate · Hold resolved · waiting for the next assignment/)
      assert.match(s,/Candidate · Earlier attempt · Held for human attention, resolved · not a pass/)
      assert.doesNotMatch(s,/Check started/)}],
     ['reassigned',lease,holdEvents.slice(0,4),s=>{
      assert.match(s,/retry after a resolved hold/)
      assert.match(s,/Candidate · Earlier attempt · Held for human attention, resolved/)
      assert.doesNotMatch(s,/waiting for the next assignment/)}],
     ['summary resolved',{},summarized.slice(0,3),s=>{
      assert.match(s,/Candidate · Hold resolved · waiting for the next assignment/)
      assert.match(s,/Candidate · Earlier attempt · Held for human attention, resolved · not a pass/)
      assert.match(s,/earlier hold for human attention is no longer current\. Nothing was approved\./)}],
     ['summary reassigned',lease,summarized.slice(0,4),s=>{
      assert.match(s,/retry after a resolved hold/)
      assert.match(s,/earlier hold for human attention is no longer current/)
      assert.doesNotMatch(s,/waiting for the next assignment/)}],
     ['held again',{attention:'Interactive QA was blocked again',qa_hold:qaHold},summarized,s=>{
      assert.match(s,/Needs attention · operator acts next/)
      assert.match(s,/Interactive QA was blocked again/)
      assert.match(s,/Candidate · Needs human attention/)
      assert.doesNotMatch(s,/Earlier attempt|Hold resolved/)}],
     ['other revision',{...lease,candidate:'c2'},[holdEvents[0],{...holdEvents[1],revision:'old1'},holdEvents[2],holdEvents[3]],s=>{
      assert.match(s,/Candidate · Earlier attempt · Held for human attention, resolved/)
      assert.doesNotMatch(s,/Earlier revision only/)}],
     ['passed then live',{stage:'live'},[...holdEvents.slice(0,4),qa(306,'passed',25,{stage:'approved',environment:'candidate',revision:'c1'}),qa(307,'passed',40,{stage:'live',environment:'live',revision:'c1',observed_revision:'c1'})],s=>{
      assert.match(s,/Candidate · Passed/)
      assert.match(s,/Live · Passed/)
      assert.doesNotMatch(s,/waiting for the next assignment|Earlier attempt/)}],
     // A non-Validator (merged-stage) hold after a candidate pass must not
     // rewrite that recorded pass into a hold history, and its resolution must
     // not read as a current request for a person.
     ['candidate pass then hold',{},[qa(401,'passed',0,{stage:'approved',environment:'candidate',revision:'c1'}),
      {id:402,work_id:60,actor:'Merge writer',action:'attention',stage:'merged',at:holdAt(5)},
      {id:403,work_id:60,actor:'Operator',action:'attention-resolved',stage:'merged',at:holdAt(10)}],s=>{
      assert.match(s,/Candidate · Passed/)
      assert.doesNotMatch(s,/Candidate · Earlier attempt|Hold resolved|waiting for the next assignment/)}],
     // The Lead repair path resolves a hold through 'hold-recheck'
     // (recoverAttention), not 'attention-resolved'. It must read exactly like
     // any other resolution: history under the earlier attempt, never a
     // current request for a person.
     ['lead recheck',{attention:''},[holdEvents[0],holdEvents[1],{id:308,work_id:60,actor:'Lead',action:'hold-recheck',stage:'validation',at:holdAt(10)}],s=>{
      assert.match(s,/Candidate · Hold resolved · waiting for the next assignment/)
      assert.match(s,/Candidate · Earlier attempt · Held for human attention, resolved · not a pass/)
      assert.doesNotMatch(s,/Needs human attention/)}],
     // A displaced lane requeues after the Lead recheck; the item then waits
     // for its next assignment behind newer work.
     ['lead recheck requeued',{attention:''},[holdEvents[0],holdEvents[1],{id:308,work_id:60,actor:'Lead',action:'hold-recheck',stage:'validation',at:holdAt(10)},
      {id:309,work_id:60,actor:'Coordinator',action:'requeued',stage:'validation',at:holdAt(12)}],s=>{
      assert.match(s,/Candidate · Hold resolved · waiting for the next assignment/)
      assert.match(s,/Candidate · Earlier attempt · Held for human attention, resolved · not a pass/)
      assert.match(s,/Lead rechecked the held attention after a repair/)
      assert.doesNotMatch(s,/Needs human attention/)}],
     ['lead recheck assigned',lease,[holdEvents[0],holdEvents[1],{id:308,work_id:60,actor:'Lead',action:'hold-recheck',stage:'validation',at:holdAt(10)},qa(310,'assigned',15)],s=>{
      assert.match(s,/retry after a resolved hold/)
      assert.match(s,/Candidate · Earlier attempt · Held for human attention, resolved/)
      assert.doesNotMatch(s,/waiting for the next assignment|Needs human attention/)}],
     // A Coordinator 'requeued' (a displaced lane), 'base-moved' or 'isolate'
     // does not end a hold: the ledger keeps attention and hold_* set, so the
     // item still waits for ResolveAttention and must keep asking for a person.
     ['held requeued',{attention:'Interactive QA was blocked',qa_hold:qaHold},[holdEvents[0],holdEvents[1],{id:311,work_id:60,actor:'Coordinator',action:'requeued',stage:'validation',at:holdAt(8)}],s=>{
      assert.match(s,/Candidate · Needs human attention/)
      assert.match(s,/Interactive QA was blocked/)
      assert.match(s,/Interactive QA needs human attention\. Nothing was approved\./)
      assert.doesNotMatch(s,/no longer current|Earlier attempt|Hold resolved/)}]]
    // The regression evidence must show every #6023 case. A missing or skipped case fails the run
    // instead of silently shortening the report, and the summary line below names the counts.
    const requiredHoldCases=['held','resolved','reassigned','summary resolved','summary reassigned','held again','other revision','passed then live',
     'candidate pass then hold','lead recheck','lead recheck requeued','lead recheck assigned','held requeued']
    assert.deepEqual(requiredHoldCases.filter(n=>!holdCases.some(([name])=>name===n)),[],'every #6023 hold case is defined')
    assert.equal(new Set(holdCases.map(([name])=>name)).size,holdCases.length,'hold case names are unique')
    const holdWidths=[390,1280],replayPerWidth=2*4+3+2
    let holdRuns=0,replayRuns=0
    for(const width of [390,1280]){
     await page.setViewportSize({width,height:850})
     for(const [name,extra,history,check] of holdCases){
      await page.route('**/api/state',r=>r.fulfill({json:{work:[{id:60,title:'Held QA',stage:'validation',candidate:'c1',updated_at:holdAt(20),...extra}],queue:[],events:history}}))
      await page.goto(new URL('/factory?work=60&case='+encodeURIComponent(name)+'&w='+width+'#detail',process.env.MW_URL).href)
      await page.locator('#detail h3',{hasText:'Validation results'}).waitFor()
      // Activity is part of the visible inspector: open it so every earlier reason is read too.
      await openActivity()
      const shown=await page.locator('#detail').innerText()
      // The inspector as a whole reads as needing a person only for a current hold.
      assert.equal(/needs human attention/i.test(shown),name.startsWith('held'),name+' at '+width+': '+shown)
      if(!['passed then live','candidate pass then hold'].includes(name))assert.doesNotMatch(shown,/· Passed/,'a hold never reads as a pass')
      check(shown)
      assert.equal(/earlier hold for human attention is no longer current/.test(await page.locator('#detail ol').innerText()),!['held','held requeued'].includes(name),name+' activity labels an ended hold as history at '+width)
      assert(await page.evaluate(()=>document.documentElement.scrollWidth<=innerWidth),'hold overflow at '+width)
      holdRuns++
      console.log('ok '+name+' '+width+'px')
     }
     // Replay reads the hold as current exactly at its event boundary, with or without a public summary.
     for(const [variant,events] of [['',holdEvents],[' summary',summarized]]){
     await page.route('**/api/state',r=>r.fulfill({json:{work:[{id:60,title:'Held QA',stage:'validation',candidate:'c1'}],queue:[],events}}))
     for(const [event,held] of [['302',true],['303',false],['304',false],['305',true]]){
      await page.goto(new URL('/factory?work=60&stage=all&event='+event+'&w='+width+(variant?'&v=summary':''),process.env.MW_URL).href)
      await page.locator('#mode').getByText('Replay',{exact:true}).waitFor()
      await page.locator('#detail h2').getByText('Held QA').waitFor()
      assert.equal(/Blocked/.test(await page.locator('#detail .badge').textContent()),held,'replay hold badge at event '+event)
      assert.equal(/Interactive QA needs human attention/.test(await page.locator('#detail').textContent()),held,'replay active hold text at event '+event)
      assert(await page.evaluate(()=>document.documentElement.scrollWidth<=innerWidth),'replay overflow at '+width)
      replayRuns++
      console.log('ok replay '+event+' '+width+'px'+variant)
     }
     }
     // Replay ends the hold exactly at the hold-recheck boundary, like any other resolution.
     {
      const recheckEvents=[holdEvents[0],holdEvents[1],{id:308,work_id:60,actor:'Lead',action:'hold-recheck',stage:'validation',at:holdAt(10)},qa(310,'assigned',15)]
      await page.route('**/api/state',r=>r.fulfill({json:{work:[{id:60,title:'Held QA',stage:'validation',candidate:'c1'}],queue:[],events:recheckEvents}}))
      for(const [event,held] of [['302',true],['308',false],['310',false]]){
       await page.goto(new URL('/factory?work=60&stage=all&event='+event+'&w='+width+'&v=recheck',process.env.MW_URL).href)
       await page.locator('#mode').getByText('Replay',{exact:true}).waitFor()
       await page.locator('#detail h2').getByText('Held QA').waitFor()
       assert.equal(/Blocked/.test(await page.locator('#detail .badge').textContent()),held,'replay recheck badge at event '+event)
       assert.equal(/Interactive QA needs human attention/.test(await page.locator('#detail').textContent()),held,'replay recheck active hold text at event '+event)
       assert(await page.evaluate(()=>document.documentElement.scrollWidth<=innerWidth),'replay recheck overflow at '+width)
       replayRuns++
       console.log('ok replay recheck '+event+' '+width+'px')
      }
     }
     // A requeue after an unresolved hold keeps the hold blocked in replay too;
     // only a resolution (here none) would end it.
     {
      const requeueEvents=[holdEvents[0],holdEvents[1],{id:311,work_id:60,actor:'Coordinator',action:'requeued',stage:'validation',at:holdAt(8)}]
      await page.route('**/api/state',r=>r.fulfill({json:{work:[{id:60,title:'Held QA',stage:'queued',candidate:'c1'}],queue:[],events:requeueEvents}}))
      for(const [event,held] of [['302',true],['311',true]]){
       await page.goto(new URL('/factory?work=60&stage=all&event='+event+'&w='+width+'&v=requeued',process.env.MW_URL).href)
       await page.locator('#mode').getByText('Replay',{exact:true}).waitFor()
       await page.locator('#detail h2').getByText('Held QA').waitFor()
       assert.equal(/Blocked/.test(await page.locator('#detail .badge').textContent()),held,'replay requeue badge at event '+event)
       if(event==='311')assert.match(await page.locator('#detail').innerText(),/Blocked for human attention at this point in the replay/,'replay requeue keeps the hold')
       assert.doesNotMatch(await page.locator('#detail').innerText(),/no longer current/,'replay requeue never reads as resolved')
       assert(await page.evaluate(()=>document.documentElement.scrollWidth<=innerWidth),'replay requeue overflow at '+width)
       replayRuns++
       console.log('ok replay requeue '+event+' '+width+'px')
      }
     }
    }
    // Explicit evidence: all hold cases and all replay boundaries ran at phone and desktop widths.
    assert.equal(holdRuns,holdCases.length*holdWidths.length,'every hold case ran at every width')
    assert.equal(replayRuns,replayPerWidth*holdWidths.length,'every replay boundary ran at every width')
    console.log('ok #6023 hold regression · '+holdRuns+' hold cases ('+holdCases.length+' × '+holdWidths.join(' and ')+'px) · '+replayRuns+' replay boundaries · cases: '+holdCases.map(([name])=>name).join(', '))
    // Agents tab: the header link opens it. Rows show exhausted, busy and stale health in words.
    const at=minutes=>new Date(Date.now()+minutes*60000).toISOString()
    const roster={checked_at:at(0),registry:true,health_readable:true,agents:[
     {alias:'blue',roles:['Builder'],status:'Exhausted',reason:'Credit used up. Waiting for a fresh observation.',slots:1,occupied:0,active:[],valid_until:at(60),setup:[{role:'Builder',harness:'',model:''}]},
     {alias:'green',roles:['Builder','Code Reviewer'],status:'Busy',reason:'Every slot in use by this project',slots:1,occupied:1,active:[7],valid_until:at(60),setup:[{role:'Builder',harness:'claude-code',model:'opus'},{role:'Code Reviewer',harness:'codex',model:'gpt-5'}]},
     {alias:'gold',roles:['Code Reviewer'],status:'Unknown',reason:'Health record expired',occupied:0,active:[],valid_until:at(-10)},
     {alias:'Agent 4',roles:['Builder'],status:'Unknown',reason:'No health record',occupied:0,active:[]}]}
    let agentCalls=0
    await page.route('**/api/agents',r=>{agentCalls++;return r.fulfill({json:roster})})
    for(const width of [1440,390,320]){
     await page.setViewportSize({width,height:850})
     await page.goto(new URL('/factory',process.env.MW_URL).href)
     await page.locator('header').getByRole('link',{name:'Agents',exact:true}).click()
     await page.waitForURL(u=>u.searchParams.get('tab')==='agents')
     const rows=page.locator('#limit-sessions li')
     await rows.nth(3).waitFor()
     assert.equal(await page.locator('#agents-tab').getAttribute('aria-current'),'page')
     assert.equal(await page.locator('header .agents-link').getAttribute('aria-current'),'page')
     assert.deepEqual(await page.locator('.subtabs a').allTextContents(),['Delivery','Work','Machines','Agents','Settings'])
     assert(await page.locator('#delivery').isHidden()&&await page.locator('#telemetry').isHidden())
     assert.equal(await rows.nth(0).getAttribute('data-status'),'exhausted')
     assert.equal(await rows.nth(0).locator('.limit-status').textContent(),'Exhausted')
     assert.equal(await page.locator('#agents [role=table]').count(),1)
     assert.equal(await page.locator('#settings [role=table]').count(),0)
     for(const row of await rows.all())await row.locator('.expand-agent').press('Enter')
     assert.match(await rows.nth(0).textContent(),/blue.*Builder.*0 of 1 sessions in use.*Exhausted.*Credit used up.*No current work.*Health valid for/)
     assert.equal(await rows.nth(1).getByRole('link',{name:'#7'}).getAttribute('href'),'/factory?work=7#detail')
     await rows.nth(1).getByRole('link',{name:'#7'}).focus()
     await page.evaluate(()=>refresh())
     assert(await rows.nth(1).getByRole('link',{name:'#7'}).evaluate(n=>n===document.activeElement))
     assert.match(await rows.nth(1).textContent(),/Busy.*Builder · Code Reviewer.*1 of 1 sessions in use/)
     assert.deepEqual(await rows.nth(1).locator('.agent-setup').allTextContents(),['Builder · Harness claude-code · Model opus','Code Reviewer · Harness codex · Model gpt-5'])
     assert.deepEqual(await rows.nth(0).locator('.agent-setup').allTextContents(),['Builder · Harness unknown · Model unknown'])
     assert.match(await rows.nth(2).textContent(),/gold.*Unknown.*capacity unknown.*Stale.*Health expired \d+ min ago/)
     assert.equal(await rows.nth(2).locator('.session-count span').last().textContent(),'0 / ?')
     assert.match(await rows.nth(3).textContent(),/Agent 4.*Unknown.*capacity unknown.*Missing.*No health observation/)
     assert.equal(await page.locator('#agent-summary').textContent(),'4 configured · 1 Exhausted · 1 Busy · 2 Unknown')
     await page.locator('#agent-pools summary').click()
     assert.equal(await page.locator('#pool-builders').textContent(),'3 aliases configured')
     assert.equal(await page.locator('#pool-reviewers').textContent(),'2 aliases configured')
     assert.equal(await page.locator('#pool-registry').textContent(),'Configured')
     assert.equal(await page.locator('#agents').locator('input,select,textarea,form').count(),0)
     const lines=await rows.nth(0).locator('.limit-row').evaluate(r=>getComputedStyle(r).gridTemplateRows.split(' ').length)
     if(width===1440)assert.equal(lines,1,'one line per agent on desktop')
     else assert.equal(lines,2,'stacked on phone at '+width)
     assert(await page.evaluate(()=>document.documentElement.scrollWidth<=innerWidth),'agents overflow at '+width)
    }
    await page.click('#pause')
    await page.getByText('Frozen',{exact:true}).waitFor()
    const frozen=agentCalls
    await page.evaluate(()=>refresh())
    assert.equal(agentCalls,frozen,'a frozen display must not read agents')
    await page.click('#pause')
    for(let i=0;i<50&&agentCalls===frozen;i++)await page.waitForTimeout(100)
    assert(agentCalls>frozen,'resuming reads agents again')
    await page.waitForFunction(()=>!pending.has('/api/agents'))
    await page.unroute('**/api/agents')
    await page.route('**/api/agents',r=>r.fulfill({status:503}))
    await page.evaluate(()=>refresh())
    await page.getByText(/Agent status unavailable\. Showing the reading from/).waitFor()
    assert.equal(await page.locator('#agents .limit-row').count(),4)
    // Settings: Pools and setup links to it. Each alias counts once and unknown capacity is never guessed.
    await page.unroute('**/api/agents')
    await page.route('**/api/agents',r=>r.fulfill({json:roster}))
    const limits={release_strategy:'adaptive',max_batch_size:4,assignment_seconds:900,lease_seconds:930,machines:false,single_merge_writer:true,independent_review:true,lead_planner:true,lead_follow_up:true,test_slots:2,test_lanes:3,interactive_qa:true,interactive_steps:20,interactive_minutes:15}
    await page.route('**/api/settings',r=>r.fulfill({json:limits}))
    for(const width of [1440,390,320]){
     await page.setViewportSize({width,height:850})
     await page.goto(new URL('/factory?tab=agents',process.env.MW_URL).href)
     await page.locator('#agent-pools summary').click()
     await page.click('#agents-settings-link')
     await page.waitForURL(u=>u.searchParams.get('tab')==='settings')
     const meter=page.getByRole('meter',{name:'Sessions in use'})
     await meter.waitFor()
     assert.equal(await meter.getAttribute('aria-valuenow'),'1')
     assert.equal(await meter.getAttribute('aria-valuemax'),'2')
     assert.equal(await meter.locator('div').evaluate(n=>n.style.width),'50%')
     assert.equal(await page.locator('#settings .limit-row,#settings [role=switch]').count(),0)
     assert.equal(await page.locator('#settings-tab').getAttribute('aria-current'),'page')
     assert.equal(await page.locator('#agents-tab').getAttribute('aria-current'),null)
     assert(await page.locator('#agents').isHidden()&&await page.locator('#delivery').isHidden()&&await page.locator('#telemetry').isHidden())
     assert.equal(await page.locator('#limit-accounts').textContent(),'4 unique aliases · 1 in both pools, counted once')
     assert.equal(await page.locator('#limit-builders').textContent(),'0 / 3')
     assert.equal(await page.locator('#limit-reviewers').textContent(),'0 / 2')
     assert.equal(await page.locator('#builder-bars i').count(),3)
     assert.equal(await page.locator('#reviewer-bars i').count(),2)
     assert.equal(await page.locator('#limit-total').textContent(),'1 / 2')
     assert.match(await page.locator('#capacity-note').textContent(),/2 aliases with unknown capacity excluded/)
     assert.equal(await page.locator('#settings details').count(),1)
     assert(await page.getByRole('link',{name:'Manage agents'}).isVisible())
     for(const id of ['limit-batch','limit-lanes','limit-writer','limit-testslots','limit-planner','actual-steps','actual-minutes'])assert(await page.locator('#'+id).isVisible())
     await page.locator('#limit-strategy').getByText(/^Adaptive/).waitFor()
     assert.equal(await page.locator('#limit-batch').textContent(),'Up to 4')
     assert.equal(await page.locator('#limit-batch-unit').textContent(),'items per batch')
     assert.equal(await page.locator('#limit-batch-max').textContent(),'')
     assert.equal(await page.locator('#delivery-limits :is(.segments,i,[role=meter])').count(),0,'limits have no occupancy bars')
     assert.match(await page.locator('#delivery-limits .route').innerText(),/Batch size.*Max parallel tests.*Merge writer/s)
     assert.doesNotMatch(await page.locator('#delivery-limits').innerText(),/\d+ \/ \d+/)
     for(const size of [1,2]){
      await page.unroute('**/api/settings')
      await page.route('**/api/settings',r=>r.fulfill({json:{...limits,effective_batch_size:size,batch_reason:'Repeated shared candidates split; sharing fewer items'}}))
      await page.waitForFunction(()=>!pending.has('/api/settings'))
      await page.evaluate(()=>refresh())
      assert.equal(await page.locator('#limit-batch').textContent(),'Up to '+size)
      assert.equal(await page.locator('#limit-batch-unit').textContent(),size===1?'item per batch':'items per batch')
      assert.equal(await page.locator('#limit-batch-max').textContent(),'Configured max 4')
      assert.equal(await page.locator('#delivery-limits :is(.segments,i,[role=meter])').count(),0)
      assert.match(await page.locator('#batch-note').textContent(),/Adapting.*Repeated shared candidates split; sharing fewer items/)
      if(size===1)assert.match(await page.locator('#batch-note').textContent(),/Testing alone/)
     }
     await page.unroute('**/api/settings')
     await page.route('**/api/settings',r=>r.fulfill({json:limits}))
     await page.waitForFunction(()=>!pending.has('/api/settings'))
     await page.evaluate(()=>refresh())
     assert.equal(await page.locator('#limit-batch').textContent(),'Up to 4')
     assert.equal(await page.locator('#limit-batch-max').textContent(),'')
     assert.equal(await page.locator('#batch-note').textContent(),'')
     assert.equal(await page.locator('#limit-lanes').textContent(),'3')
     assert.equal(await page.locator('#limit-runner').textContent(),'Coordinator')
     assert.match(await page.locator('#settings').innerText(),/Test Runner and Validator.*never receive test evidence credentials/)
     assert.equal(await page.locator('#limit-timeout').textContent(),'15 min')
     assert.equal(await page.locator('#limit-lease').textContent(),'15 min 30 s')
     assert.equal(await page.locator('#limit-writer').textContent(),'1')
     assert.match(await page.locator('#limit-reviewer').textContent(),/Independent/)
     for(const id of ['limit-planner','limit-followup'])assert.equal(await page.locator('#'+id).textContent(),'✓ Configured')
     assert.equal(await page.locator('#limit-machines').textContent(),'Not configured')
     assert.equal(await page.locator('#limit-visual').textContent(),'Off')
     assert.equal(await page.locator('#limit-doctor').textContent(),'Not configured')
     assert.match(await page.locator('#doctor-note').textContent(),/Set Doctor to the reference adapter wrapper.*docs\/doctor\.md/)
     assert.equal(await page.locator('#actual-steps').textContent(),'20')
     assert.equal(await page.locator('#actual-minutes').textContent(),'15')
     await page.locator('#qa-planner summary').press('Enter')
     // The limit planner is a preview only: no form, no submit, nothing saved. It starts at the
     // actual values, reflects edits in the exact project-file snippet, rejects invalid input and
     // resets to the actual values.
     assert.equal(await page.locator('#settings').locator('form').count(),0)
     const steps=page.locator('#qa-steps'),minutes=page.locator('#qa-minutes'),snippet=page.locator('#qa-snippet'),note=page.locator('#qa-note')
     assert.equal(await steps.inputValue(),'20')
     assert.equal(await minutes.inputValue(),'15')
     assert.match(await snippet.textContent(),/"InteractiveSteps": 20/)
     assert.match(await snippet.textContent(),/"InteractiveMinutes": 15/)
     await steps.fill('30')
     assert.match(await snippet.textContent(),/"InteractiveSteps": 30/)
     assert.match(await note.textContent(),/Preview only \u00b7 nothing is saved.*Coordinator/)
     await steps.fill('0')
     assert.match(await note.textContent(),/whole number from 1 to 60/)
     assert.match(await snippet.textContent(),/"InteractiveSteps": 20/,'invalid input keeps the actual values in the snippet')
     await page.locator('#qa-reset').click()
     assert.equal(await steps.inputValue(),'20')
     assert.match(await snippet.textContent(),/"InteractiveSteps": 20/)
     assert.match(await note.textContent(),/actual values/)
     // Two configured slots: the page juxtaposes the real per-host capacity
     // with the Coordinator limit and explains busy-host waits.
     assert.equal(await page.locator('#limit-testslots').textContent(),'2')
     assert.equal(await page.locator('#limit-testlimit').textContent(),'2')
     assert.match(await page.locator('#limit-testwaits').textContent(),/next host.*one minute without charging.*schedule a retry/)
     for(const theme of ['light','dark']){
      await page.evaluate(t=>document.documentElement.dataset.theme=t,theme)
      assert(await page.locator('#settings .panel').evaluateAll(ns=>ns.every(n=>n.scrollWidth<=n.clientWidth+1)&&document.documentElement.scrollWidth<=innerWidth),theme+' overflow '+width)
      assert(await meter.evaluate(n=>getComputedStyle(n).backgroundColor!==getComputedStyle(n.firstChild).backgroundColor))
     }
     // The worker text matches dispatch.go: ten workers by default, one per lane above ten.
     await page.getByRole('button',{name:'About test workers'}).press('Enter')
     const settingsText=await page.locator('#worker-limits').textContent()
     assert.match(settingsText,/mw loop.*starts with ten workers by default.*one per lane when you configure more than ten lanes/)
     assert.doesNotMatch(settingsText,/four workers|more than four lanes/)
     assert.equal(await page.locator('#settings').locator('form').count(),0)
     // The only inputs are the limit planner's bounded number fields; nothing submits.
     assert.equal(await page.locator('#settings').locator('input').count(),2)
     assert(await page.evaluate(()=>document.documentElement.scrollWidth<=innerWidth),'settings overflow at '+width)
    }
    // An opted-in project shows its effective Doctor setup and the latest outcome as fixed words, never a path, alias or diagnosis.
    for(const [doctor,note] of [
     [{doctor:true,doctor_agents:2,doctor_registry:true,doctor_outcome:'resumed',doctor_at:'2026-12-20T10:00:00Z'},/^Factory Doctor · Runs on 2 approved Code Reviewer aliases with registry health, limits and sessions · 60 s per call · Last outcome: Resumed after ledger-verified remediation · /],
     [{doctor:true,doctor_outcome:'agent-unavailable',doctor_at:'2026-12-20T10:00:00Z'},/^Factory Doctor · Runs under the Coordinator’s single identity · 60 s per call · Last outcome: No approved agent available · the adapter was not started · /],
     [{doctor:true,doctor_outcome:'/srv/private exited 3',doctor_at:'2026-12-20T10:00:00Z'},/Last outcome: none recorded$/]]){
     await page.unroute('**/api/settings')
     await page.route('**/api/settings',r=>r.fulfill({json:{...limits,...doctor}}))
     await page.waitForFunction(()=>!pending.has('/api/settings'))
     await page.evaluate(()=>refresh())
     await page.waitForFunction(()=>document.getElementById('limit-doctor').textContent==='✓ Configured')
     assert.match(await page.locator('#doctor-note').textContent(),note)
     assert(await page.evaluate(()=>document.documentElement.scrollWidth<=innerWidth),'doctor overflow')
    }
    await page.unroute('**/api/settings')
    await page.route('**/api/settings',r=>r.fulfill({json:limits}))
    await page.waitForFunction(()=>!pending.has('/api/settings'))
    await page.evaluate(()=>refresh())
    await page.waitForFunction(()=>document.getElementById('limit-doctor').textContent==='Not configured')
    // A fresh Available Builder counts as available now in its pool, never in the reviewer pool.
    const enrolled={...roster,agents:[...roster.agents,{alias:'red',roles:['Builder'],status:'Available',reason:'Accepts work',slots:1,occupied:0,active:[],valid_until:at(60),setup:[{role:'Builder',harness:'codex',model:'gpt-5'}]}]}
    await page.unroute('**/api/agents')
    await page.route('**/api/agents',r=>r.fulfill({json:enrolled}))
    await page.waitForFunction(()=>!pending.has('/api/agents'))
    await page.evaluate(()=>refresh())
    assert.equal(await page.locator('#limit-builders').textContent(),'1 / 4')
    assert.equal(await page.locator('#limit-reviewers').textContent(),'0 / 2')
    assert.equal(await page.locator('#builder-bars .filled').count(),1)
    assert.equal(await page.locator('#reviewer-bars .filled').count(),0)
    assert.equal(await page.locator('#limit-total').textContent(),'1 / 3')
    for(const [agents,total] of [[[],'No pools'],[[{...roster.agents[2],occupied:1}],'Capacity unknown'],[[{...roster.agents[0],occupied:-1}],'Usage unknown']]){
     await page.unroute('**/api/agents')
     await page.route('**/api/agents',r=>r.fulfill({json:{...roster,agents}}))
     await page.evaluate(()=>refresh())
     assert.equal(await page.locator('#limit-total').textContent(),total)
     assert.equal(await page.locator('#session-chart [role=meter]').count(),0)
     if(total==='Capacity unknown')assert.match(await page.locator('#capacity-note').innerText(),/1 more in use/)
    }
    await page.unroute('**/api/agents')
    await page.route('**/api/agents',r=>r.fulfill({status:503}))
    await page.evaluate(()=>refresh())
    assert.equal(await page.locator('#limit-builders').textContent(),'Unavailable')
    assert.equal(await page.locator('#settings #reviewer-bars i').count(),0)
    assert(await page.getByRole('link',{name:'Manage agents'}).isVisible())
    assert.equal(await page.locator('#limit-strategy').textContent(),'Adaptive')
    await page.locator('#qa-minutes').fill('31')
    assert.match(await page.locator('#qa-note').textContent(),/minutes from 1 to 30/)
    assert.match(await page.locator('#qa-snippet').textContent(),/"InteractiveMinutes": 15/)
    await page.unroute('**/api/agents')
    await page.route('**/api/agents',r=>r.fulfill({json:roster}))
    // Missing lane count uses the runtime default. An explicit one stays serial.
    await page.unroute('**/api/settings')
    await page.route('**/api/settings',r=>r.fulfill({json:{...limits,test_lanes:undefined,lead_planner:false,lead_follow_up:false,lead_qa_investigation:false,interactive_qa:false}}))
    await page.waitForFunction(()=>!pending.has('/api/settings'))
    await page.evaluate(()=>refresh())
    assert.equal(await page.locator('#limit-lanes').textContent(),'2')
    assert.equal(await page.locator('#delivery-limits :is(.segments,i,[role=meter])').count(),0)
    assert.match(await page.locator('#limit-browser-qa').textContent(),/^Not configured/)
    assert.equal(await page.locator('#limit-leadqa').textContent(),'Manual')
    assert(await page.locator('#limit-qa-edit').isHidden())
    await page.unroute('**/api/settings')
    await page.route('**/api/settings',r=>r.fulfill({json:{...limits,test_lanes:1,lead_planner:false,lead_follow_up:false}}))
    await page.waitForFunction(()=>!pending.has('/api/settings'))
    await page.evaluate(()=>refresh())
    assert.equal(await page.locator('#limit-lanes').textContent(),'1')
    assert.equal(await page.locator('#limit-testlimit').textContent(),'1')
    await page.waitForFunction(()=>!pending.has('/api/settings'))
    await page.evaluate(()=>refresh())
    await page.locator('#limit-planner').getByText(/^Not configured/).waitFor()
    assert.equal(await page.locator('#limit-followup').textContent(),'Not configured')
    assert.equal(await page.locator('#limit-leadqa').textContent(),'Unknown')
    await page.unroute('**/api/settings')
    // An invalid MW_TEST_SLOTS is a configuration fault shown as such, never
    // silently clamped to the default or described as not configured.
    await page.route('**/api/settings',r=>r.fulfill({json:{...limits,test_slots:0}}))
    await page.waitForFunction(()=>!pending.has('/api/settings'))
    await page.evaluate(()=>refresh())
    assert.equal(await page.locator('#limit-testslots').textContent(),'Invalid')
    assert.equal(await page.locator('#limit-testlimit').textContent(),'Blocked')
    assert.match(await page.locator('#limit-testwaits').innerText(),/No tests can start.*MW_TEST_SLOTS.*1 to 16.*restart mw loop.*No default/)
    await page.unroute('**/api/settings')
    await page.route('**/api/settings',r=>r.fulfill({json:{...limits,test_slots:1.5,test_lanes:-2,effective_batch_size:8,interactive_steps:61,lead_qa_investigation:true,machines:true,visual_qa:true}}))
    await page.evaluate(()=>refresh())
    assert.equal(await page.locator('#limit-testslots').textContent(),'Invalid')
    assert.equal(await page.locator('#limit-lanes').textContent(),'Unknown')
    assert.equal(await page.locator('#limit-batch').textContent(),'Unknown')
    assert.equal(await page.locator('#limit-batch-unit').textContent(),'')
    assert.equal(await page.locator('#limit-batch-max').textContent(),'Configured max 4')
    assert.equal(await page.locator('#delivery-limits i').count(),0)
    assert.equal(await page.locator('#limit-browser-qa').textContent(),'Check limits')
    assert(await page.locator('#limit-qa-edit').isHidden())
    assert.equal(await page.locator('#limit-leadqa').textContent(),'✓ Automatic')
    assert.equal(await page.locator('#limit-machines').textContent(),'✓ Configured')
    assert.equal(await page.locator('#limit-visual').textContent(),'✓ On')
    assert(await page.evaluate(()=>document.documentElement.scrollWidth<=innerWidth))
    await page.unroute('**/api/settings')
    await page.route('**/api/settings',r=>r.fulfill({status:503}))
    await page.waitForFunction(()=>!pending.has('/api/settings'))
    await page.evaluate(()=>refresh())
    await page.locator('#limit-strategy').getByText('Unavailable').waitFor()
    assert.equal(await page.locator('#limit-planner').textContent(),'Unavailable')
    assert.equal(await page.locator('#limit-followup').textContent(),'Unavailable')
    assert.equal(await page.locator('#limit-lanes').textContent(),'Unavailable')
    assert.equal(await page.locator('#limit-testslots').textContent(),'Unavailable')
    assert.equal(await page.locator('#limit-testlimit').textContent(),'Unavailable')
    assert.equal(await page.locator('#limit-browser-qa').textContent(),'Unavailable')
    assert.equal(await page.locator('#limit-visual').textContent(),'Unavailable')
    assert.equal(await page.locator('#limit-runner').textContent(),'Unavailable')
    assert.equal(await page.locator('#limit-doctor').textContent(),'Unavailable')
    assert.match(await page.locator('#limit-testwaits').textContent(),/Test Runner slot settings are unavailable/)
    assert(await page.locator('#limit-qa-edit').isHidden())
    assert.equal(await page.locator('#actual-steps').textContent(),'Unavailable')
    // Build and Review switches: only the operator view offers them, each change
    // is confirmed by the Coordinator's readback, and Test and QA never belong to
    // a coding account.
    await page.unroute('**/api/agents')
    let buildOn=true,editable=true,posted=null
    const caps=()=>[
     {role:'Build',key:'build',configured:true,on:buildOn,effective:buildOn,editable,reason:buildOn?'Takes new building work':'Turned off in Factory Settings',action:editable?'':'Read only here. Use the operator dashboard to change it'},
     {role:'Review',key:'review',configured:true,on:true,effective:true,editable:false,reason:'Takes new review work',action:editable?'Keep an independent Code Reviewer on for every Builder':'Read only here. Use the operator dashboard to change it'},
     {role:'Test',key:'',configured:false,on:false,effective:false,editable:false,reason:'Tests run on the trusted Test Runner, never on a coding account',action:'Coding accounts never receive test evidence credentials'},
     {role:'QA',key:'',configured:false,on:false,effective:false,editable:false,reason:'Validation and QA run on the trusted Validator, never on a coding account',action:'Coding accounts never receive test evidence credentials'}]
    const roleRows=()=>[
     {...roster.agents[1],agent:2,capabilities:caps()},
     ...['blue','gold','violet','orange','silver','teal'].map((alias,i)=>({
      alias,agent:i+3,roles:i===0?['Builder','Code Reviewer']:['Builder'],status:['Exhausted','Unknown','Unavailable','Available','Available','Busy'][i],
      reason:i===1?'Health record expired':'Account check',occupied:i===5?10:2,slots:i===1?undefined:10,active:[],
      capabilities:[
       {...caps()[0],editable:i===0&&editable,on:true,effective:i>=3,reason:i===3?'Takes new building work. No launcher is recorded for this role':'Account check'},
       i===0
        ?{...caps()[1],editable,effective:false,reason:'Credit exhausted',action:''}
        :{...caps()[1],configured:false,on:false,effective:false,reason:'Not in ReviewAccounts in the project file',action:''},
       ...caps().slice(2)]
     }))]
    await page.route('**/api/agents',r=>r.fulfill({json:{...roster,editable,role_revision:buildOn?4:5,agents:roleRows()}}))
    await page.route('**/api/agents/roles',async r=>{
     posted=r.request().postDataJSON()
     buildOn=posted.enabled
     await r.fulfill({json:{ok:true,enabled:posted.enabled,revision:5}})
    })
    const roleWidths=[1440,390,375,366,365,360,320]
    for(const width of roleWidths){
     await page.setViewportSize({width,height:850})
     buildOn=true,editable=true
     await page.goto(new URL('/factory?tab=settings',process.env.MW_URL).href)
     await page.locator('#settings-summary').getByText(/Operator/).waitFor()
     assert.equal(await page.getByRole('switch').count(),0)
     assert.equal(await page.locator('#settings [role=table]').count(),0)
     assert(await page.evaluate(()=>document.documentElement.scrollWidth<=innerWidth))
     await page.getByRole('link',{name:'Manage agents'}).press('Enter')
     await page.waitForURL(u=>u.searchParams.get('tab')==='agents')
     const toggle=page.getByRole('switch',{name:'Build for green'})
     await toggle.waitFor()
     assert.equal(await page.getByRole('switch').count(),3,'only enabled, unlocked switches')
     assert.equal(await toggle.getAttribute('aria-checked'),'true')
     const item=page.locator('#limit-sessions li').first()
     assert.equal(await item.getByRole('switch').count(),1)
     const table=page.getByRole('table',{name:'Agent roles and sessions'})
     const agents=table.locator('.limit-row')
     assert.equal(await agents.count(),7)
     assert.deepEqual((await table.getByRole('columnheader').allTextContents()).slice(0,5),['Agent','Status','Sessions','Build','Review'])
     assert(await page.locator('#edit-access').isHidden())
     assert.equal(await table.locator('.agent-facts:visible').count(),0)
     assert.doesNotMatch(await table.innerText(),/Current work|Test Runner|Validator|Read only|launcher/)
     assert.match(await page.locator('#trusted-roles').innerText(),/Test Runner.*QA.*Validator.*never on a coding account.*never receive test evidence credentials/)
     assert.equal(await agents.nth(1).locator('.session-count span').last().textContent(),'2 / 10')
     assert.match(await agents.nth(1).locator('.cap').first().innerText(),/On · wait/)
     assert.equal(await agents.nth(2).getByRole('img',{name:'Unassigned'}).count(),1)
     for(const role of ['Build','Review']){
      const waiting=agents.nth(1).getByRole('switch',{name:role+' for blue'})
      assert.equal(await waiting.innerText(),'On · wait')
      assert.equal(await waiting.getAttribute('aria-checked'),'true')
      assert.equal(await waiting.getAttribute('aria-description'),'Temporarily unavailable')
     }
     async function checkRows(mode){
      const phone=width<=760,where=mode+' at '+width+'px'
      assert.equal(await agents.count(),7,where)
      assert.deepEqual(await agents.nth(1).locator('.cap > :last-child').allTextContents(),['On · wait','On · wait'],where)
      assert(await table.evaluate(t=>document.documentElement.scrollWidth<=innerWidth&&t.closest('.panel').scrollWidth<=t.closest('.panel').clientWidth&&[...t.querySelectorAll('.limit-row, .limit-row > *, button')].every(n=>n.scrollWidth<=n.clientWidth+1&&n.scrollHeight<=n.clientHeight+1&&n.getBoundingClientRect().left>=0&&n.getBoundingClientRect().right<=innerWidth)),'no clipping '+where)
      const geometry=await agents.evaluateAll(rows=>rows.map(row=>({
       height:row.offsetHeight,columns:[...row.children].map(c=>c.offsetLeft),
       lines:getComputedStyle(row).gridTemplateRows.split(' ').length,
       inline:[...row.querySelectorAll('.session-count,.cap')].every(cell=>{
        const label=cell.firstElementChild.getBoundingClientRect(),value=cell.lastElementChild.getBoundingClientRect()
        return label.width>0&&label.right<=value.left&&Math.abs((label.top+label.bottom-value.top-value.bottom)/2)<1&&value.right<=cell.getBoundingClientRect().right+1
       }),
       singleLine:[...row.querySelectorAll('.cap > :last-child,.session-count > :last-child')].every(value=>{
        const range=document.createRange()
        range.selectNodeContents(value)
        const rects=[...range.getClientRects()],box=value.getBoundingClientRect()
        return rects.length>0&&rects.every(r=>Math.abs(r.top-rects[0].top)<1&&r.left>=box.left-1&&r.right<=box.right+1&&r.top>=box.top-1&&r.bottom<=box.bottom+1)
       })
      })))
      for(const g of geometry){
       assert(g.height<=(phone?84:50),'compact rows '+where)
       assert.deepEqual(g.columns,geometry[0].columns,'aligned columns '+where)
       assert.equal(g.lines,phone?2:1,'grid rows '+where)
       assert.equal(g.height,geometry[0].height,'uniform row height '+where)
       assert(g.singleLine,'unwrapped values and switches '+where)
       if(phone)assert(g.inline,'inline labels and values '+where)
      }
      assert.equal(await agents.first().locator('.mobile-label').first().isVisible(),phone)
      return geometry[0].height
     }
     const operatorHeight=await checkRows('operator')
     const expand=table.getByRole('button',{name:'Details for green'})
     await expand.press('Enter')
     assert.match(await item.innerText(),/Current work #7/)
     assert.match(await item.innerText(),/Review · On.*Keep an independent Code Reviewer on/)
     const launcher=table.getByRole('button',{name:'Details for orange'})
     await launcher.press('Space')
     await page.evaluate(()=>refresh())
     assert(await launcher.evaluate(n=>n===document.activeElement))
     assert.equal(await table.locator('.agent-facts:visible').count(),2)
     assert.match(await table.innerText(),/No launcher is recorded for this role/)
     await launcher.press('Enter')
     await toggle.press('Space')
     await page.locator('#roles-note').getByText(/^Saved · Build is off for green/).waitFor()
     assert.deepEqual(posted,{agent:2,alias:'green',role:'build',enabled:false,revision:4})
     await page.waitForFunction(()=>document.querySelector('[role=switch]')?.getAttribute('aria-checked')==='false')
     assert(await toggle.evaluate(n=>n===document.activeElement))
     assert.equal(await expand.getAttribute('aria-expanded'),'true')
     assert.match(await item.textContent(),/Build · Off.*Takes no new work.*Turned off in Factory Settings/)
     assert(await page.evaluate(()=>document.documentElement.scrollWidth<=innerWidth),'switches overflow at '+width)
     // The shared view shows the same rows without any switch.
     editable=false
     await page.waitForFunction(()=>!pending.has('/api/agents'))
     await page.evaluate(()=>refresh())
     await page.waitForFunction(()=>!document.querySelector('[role=switch]'))
     assert.match(await item.innerText(),/Build · Off.*Takes no new work/)
     assert.doesNotMatch(await table.textContent(),/Read only here|Test Runner|Validator/)
     assert.equal(await page.locator('#edit-access summary:visible').count(),1)
     assert.match(await page.locator('#edit-access summary').innerText(),/Read only.*edit Build and Review/)
     await page.locator('#edit-access summary').press('Enter')
     assert.match(await page.locator('#edit-access').innerText(),/mw operator.*Coordinator.*temporary login.*Factory → Settings/)
     await expand.press('Space')
     assert.equal(await expand.getAttribute('aria-expanded'),'false')
     assert(await item.locator('.agent-facts').isHidden())
     await page.evaluate(()=>document.documentElement.dataset.theme='light')
     assert.equal(await checkRows('shared'),operatorHeight,'same compact height in both modes at '+width)
     assert.equal(await table.getByRole('switch').count(),0)
    }
    // A stale change is refused and the row keeps the confirmed state.
    await page.unroute('**/api/agents/roles')
    await page.route('**/api/agents/roles',r=>r.fulfill({status:409,json:{error:'Settings changed since this page read them. Reload and try again.'}}))
    buildOn=true,editable=true
    await page.waitForFunction(()=>!pending.has('/api/agents'))
    await page.evaluate(()=>refresh())
    await page.getByRole('switch',{name:'Build for green'}).click()
    await page.locator('#roles-note').getByText('Settings changed since this page read them. Reload and try again.').waitFor()
    assert.equal(await page.getByRole('switch',{name:'Build for green'}).getAttribute('aria-checked'),'true')
    // Live activity: one tile per active assignment above the roster, two jobs on one alias
    // included. System checks stand apart, expired leases never show and only fixed public
    // wording appears. The Herdr mount sits between Live activity and the roster and stays hidden or empty when unconfigured.
    await page.unroute('**/api/agents')
    await page.unroute('**/api/state')
    const startedAt=at(-5),soon=at(10)
    const liveAgents={checked_at:at(0),registry:true,health_readable:true,editable:false,role_revision:1,agents:[
     {alias:'green',roles:['Builder','Code Reviewer'],status:'Busy',reason:'Every slot in use by this project',slots:2,occupied:2,active:[7,8],valid_until:at(60),setup:[]},
     {alias:'blue',roles:['Builder'],status:'Available',reason:'Healthy with a free slot',slots:1,occupied:0,active:[11],valid_until:at(60),setup:[]},
     {alias:'gold',roles:['Code Reviewer'],status:'Unknown',reason:'Health record expired',occupied:0,active:[],valid_until:at(-10),setup:[]}]}
    const liveData={queue:[],work:[
     {id:7,title:'Live tiles',stage:'building',owner:'Builder',expires:soon,updated_at:startedAt},
     {id:8,title:'Second job',stage:'review',owner:'Code Reviewer',expires:soon,updated_at:startedAt},
     {id:9,title:'Tests now',stage:'verifying',owner:'Test Runner',expires:soon,updated_at:startedAt},
     {id:10,title:'QA now',stage:'validation',owner:'Validator',expires:soon,updated_at:startedAt},
     {id:11,title:'Expired lease',stage:'building',owner:'Builder',expires:at(-10),updated_at:startedAt}],events:[
     {id:201,work_id:7,actor:'Builder',action:'assigned',stage:'building',at:startedAt,detail:'RAW LOG /srv/secret'},
     {id:202,work_id:8,actor:'Code Reviewer',action:'assigned',stage:'review',at:startedAt},
     {id:203,work_id:9,actor:'Test Runner',action:'assigned',stage:'verifying',at:startedAt},
     {id:204,work_id:10,actor:'Validator',action:'assigned',stage:'validation',at:startedAt}]}
    let stateCalls=0,stateGate=null
    await page.route('**/api/agents',r=>r.fulfill({json:liveAgents}))
    await page.route('**/api/state',async r=>{stateCalls++;if(stateGate)await stateGate;await r.fulfill({json:liveData})})
    const tiles=page.locator('#live-tiles .live-tile')
    const liveNames=names=>page.waitForFunction(n=>[...document.querySelectorAll('#live-tiles .live-name')].map(x=>x.textContent).join('|')===n,names.join('|'))
    const liveRefresh=async()=>{await page.waitForFunction(()=>!pending.has('/api/agents')&&!pending.has('/api/state'));await page.evaluate(()=>refresh())}
    for(const width of [1440,390,320]){
     await page.setViewportSize({width,height:850})
     await page.goto(new URL('/factory?tab=agents',process.env.MW_URL).href)
     await liveNames(['green','green','Test Runner','QA · Validator'])
     assert.deepEqual(await tiles.evaluateAll(ns=>ns.map(n=>n.dataset.kind)),['agent','agent','check','check'])
     const first=await tiles.nth(0).innerText(),second=await tiles.nth(1).innerText()
     for(const text of ['Building','#7 · Live tiles','Builder started building'])assert(first.includes(text),text)
     assert.match(first,/Running 5m/)
     assert.match(second,/Review[\s\S]*#8 · Second job/)
     assert.match(await tiles.nth(2).innerText(),/System check[\s\S]*#9 · Tests now[\s\S]*Test Runner started testing/i)
     assert.match(await tiles.nth(3).innerText(),/System check[\s\S]*#10 · QA now[\s\S]*Candidate validation started/i)
     assert.equal(await tiles.nth(0).locator('a').getAttribute('href'),'/factory?work=7#detail')
     assert.doesNotMatch(await page.locator('#live-activity').innerText(),/RAW LOG|secret|Expired lease|#11/)
     assert.equal(await page.locator('#live-summary').textContent(),'4 active · 2 agents · 2 system checks')
     assert.match(await page.locator('#live-capacity').textContent(),/1 free of 3 known sessions.*not active work/)
     assert.equal(await page.locator('#live-activity').locator('input,select,textarea,form,[role=switch]').count(),0)
     assert(await page.evaluate(()=>{
      const agents=$('agents'),herdr=$('herdr-live'),table=agents.querySelector('[role=table]')
      if(!agents||!herdr||!table)return false
      const before=(a,b)=>!!(a.compareDocumentPosition(b)&Node.DOCUMENT_POSITION_FOLLOWING)
      const hidden=el=>el.hidden||getComputedStyle(el).display==='none'||getComputedStyle(el).visibility==='hidden'||(el.childNodes.length>0&&[...el.childNodes].every(quietNode))
      const quietNode=n=>n.nodeType===Node.ELEMENT_NODE?hidden(n):n.nodeType!==Node.TEXT_NODE||!n.textContent.trim()
      const quiet=hidden(herdr)||[...herdr.childNodes].every(quietNode)
      return agents.contains(herdr)&&quiet&&before($('live-activity'),herdr)&&before(herdr,table)
     }),'Herdr mount sits between Live activity and the roster and stays hidden or empty when unconfigured')
     const boxes=await tiles.evaluateAll(ns=>ns.map(n=>{const r=n.getBoundingClientRect();return {top:Math.round(r.top),left:r.left,right:r.right}}))
     if(width===1440)assert.equal(boxes[0].top,boxes[1].top,'tiles share a row on desktop')
     else assert(boxes.every((b,i)=>!i||b.top>boxes[i-1].top),'one tile per row at '+width)
     for(const theme of ['light','dark']){
      await page.evaluate(t=>document.documentElement.dataset.theme=t,theme)
      assert(await page.evaluate(()=>document.documentElement.scrollWidth<=innerWidth&&[...document.querySelectorAll('#live-tiles li')].every(n=>n.getBoundingClientRect().right<=innerWidth)),'live overflow '+theme+' '+width)
     }
    }
    for(const width of [320,1440]){
     await page.setViewportSize({width,height:850})
     const opener=tiles.nth(1).getByRole('button',{name:'Expand green · #8'})
     await opener.focus()
     await page.keyboard.press('Enter')
     const view=page.getByRole('dialog',{name:'green · #8'})
     await view.waitFor()
     const text=await view.innerText()
     assert.match(text,/Second job[\s\S]*Agent assignment[\s\S]*Review[\s\S]*Code Reviewer started code review/)
     assert.doesNotMatch(text,/RAW LOG|secret/)
     assert.equal(await view.locator('input,select,textarea,form').count(),0)
     assert(await page.evaluate(()=>document.documentElement.scrollWidth<=innerWidth),'expanded view overflow at '+width)
     await liveRefresh()
     assert(await page.locator('#live-close').evaluate(n=>n===document.activeElement),'refresh keeps focus in the expanded view')
     await view.getByRole('button',{name:'Close'}).press('Enter')
     await view.waitFor({state:'hidden'})
     await page.waitForFunction(()=>document.activeElement?.getAttribute('aria-label')==='Expand green · #8')
    }
    await tiles.nth(2).locator('a').focus()
    await liveRefresh()
    assert(await tiles.nth(2).locator('a').evaluate(n=>n===document.activeElement),'refresh keeps focus on a tile link')
    // A transition: the Builder hands #7 to the Test Runner while its tile is expanded.
    await tiles.nth(0).getByRole('button',{name:'Expand green · #7'}).click()
    await page.getByRole('dialog',{name:'green · #7'}).waitFor()
    liveAgents.agents[0].active=[8]
    liveData.work[0]={...liveData.work[0],stage:'verifying',owner:'Test Runner',expires:at(10)}
    liveData.events.push({id:205,work_id:7,actor:'Builder',action:'passed',stage:'queued',at:at(-1)},{id:206,work_id:7,actor:'Test Runner',action:'assigned',stage:'verifying',at:at(0)})
    await liveRefresh()
    await page.getByRole('dialog',{name:'Assignment ended'}).waitFor()
    await page.keyboard.press('Escape')
    await page.getByRole('dialog').waitFor({state:'hidden'})
    await page.waitForFunction(()=>document.activeElement?.id==='live-activity')
    await liveNames(['green','Test Runner','Test Runner','QA · Validator'])
    assert.match(await tiles.nth(1).innerText(),/#7 · Live tiles[\s\S]*Running \d+s[\s\S]*Test Runner started testing[\s\S]*Builder submitted a change/)
    let openState
    stateGate=new Promise(resolve=>openState=resolve)
    await page.waitForFunction(()=>!pending.has('/api/agents')&&!pending.has('/api/state'))
    const reads=stateCalls
    await page.evaluate(()=>{refresh();refresh();refresh()})
    for(let i=0;i<50&&stateCalls===reads;i++)await page.waitForTimeout(50)
    await page.waitForTimeout(300)
    assert.equal(stateCalls,reads+1,'live activity reads never overlap')
    openState()
    stateGate=null
    await page.waitForFunction(()=>!pending.has('/api/state'))
    // Idle and unknown read plainly. Capacity is never counted as active work.
    for(const a of liveAgents.agents){a.active=[];a.occupied=0}
    for(const w of liveData.work){delete w.owner;delete w.expires}
    await liveRefresh()
    await page.locator('#live-tiles').getByText(/Agents and system checks are idle/).waitFor()
    assert.equal(await tiles.count(),0)
    assert.equal(await page.locator('#live-summary').textContent(),'Idle')
    for(const a of liveAgents.agents){a.status='Unknown';delete a.slots}
    await liveRefresh()
    await page.locator('#live-tiles').getByText(/idle cannot be confirmed/).waitFor()
    assert.equal(await page.locator('#live-summary').textContent(),'Activity unknown')
    assert.match(await page.locator('#live-capacity').textContent(),/^Capacity unknown.*not active work/)
    for(const width of [320,390]){
     await page.setViewportSize({width,height:850})
     assert(await page.evaluate(()=>document.documentElement.scrollWidth<=innerWidth),'idle overflow at '+width)
    }
    console.log('Factory passed stage counts, delayed telemetry, pause, rework, completed work, errors, activity summaries, evidence wording, agents and shared/operator settings at widths '+roleWidths.join(', '))
  } finally { await browser.close() }
})()
