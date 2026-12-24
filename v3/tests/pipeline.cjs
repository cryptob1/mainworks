// Run with Playwright installed and MW_URL pointed at a read-only pilot.
// The mini delivery pipeline in the shared top bar: stage counts and holds,
// changing and zero activity, stale and unavailable readings, navigation
// across pages, light and dark themes and no clipping at 390 and 1280px.
// Fixtures replace only /api/state, so the strip must use each page's own
// refresh. tests/theme.cjs runs this with its own browser.
const {chromium}=require('playwright')
const assert=require('node:assert/strict')
const url=path=>new URL('/'+path,process.env.MW_URL).href
const item=(id,stage,extra={})=>({id,stage,title:'Item '+id,priority:1,updated_at:new Date().toISOString(),...extra})
function busy(){
 const lease=new Date(Date.now()+600000).toISOString()
 return {paused:false,events:[],work:[
  item(1,'ready'),
  item(2,'building',{owner:'Builder',expires:lease}),
  item(3,'queued'),
  item(4,'queued',{failures:3}),
  item(5,'review',{attention:'Needs a decision'}),
  item(6,'approved',{owner:'Merge writer',expires:lease}),
  item(7,'merged'),
  item(8,'released',{owner:'Validator',expires:lease}),
  item(9,'live'),
  item(10,'rework')],
  queue:[{work_id:3,reason:'next'},{work_id:4,reason:'parked'}]}
}
// Testing holds one waiting and one parked change, so it runs nothing.
const busyCells=[['ready','waiting','0','\u25e61'],['building','running','1',''],['testing','held','0','\u25e61 \u20161'],['review','held','0','!1'],
 ['validation','idle','0',''],['approved','running','1',''],['merged','waiting','0','\u25e61'],['released','running','1','']]
const busyRows=[['Ready','Builder','0 running \u00b7 1 waiting'],['Building','Builder','1 running \u00b7 0 waiting'],['Testing','Test Runner','0 running \u00b7 1 waiting \u00b7 1 parked'],
 ['Review','Code Reviewer','0 running \u00b7 0 waiting \u00b7 1 blocked'],['Validation','QA checks','0 running \u00b7 0 waiting'],['Approved','Merge writer','1 running \u00b7 0 waiting'],
 ['Merged','Deployer','0 running \u00b7 1 waiting'],['Released','QA checks','1 running \u00b7 0 waiting']]
const cells=page=>page.locator('.mw-pipe-cell').evaluateAll(ns=>ns.map(n=>[n.dataset.pipeStage,n.dataset.state,n.querySelector('b').textContent,[...n.querySelectorAll('.mw-pipe-mark')].map(m=>m.textContent).join(' ')]))
const rows=page=>page.locator('.mw-pipe-list li').evaluateAll(ns=>ns.map(n=>[...n.children].map(c=>c.textContent)))
// Contrast of the first visible match against its nearest opaque background.
function contrasts(selectors){
 const rgb=s=>s.match(/[0-9.]+/g).map(Number)
 const lum=c=>c.slice(0,3).map(v=>{v/=255;return v<=.03928?v/12.92:((v+.055)/1.055)**2.4}).reduce((n,v,i)=>n+v*[.2126,.7152,.0722][i],0)
 const back=n=>{
  for(;n;n=n.parentElement){const c=rgb(getComputedStyle(n).backgroundColor);if(c.length<4||c[3]>.5)return c}
  return [255,255,255]
 }
 return selectors.flatMap(s=>{
  const n=[...document.querySelectorAll(s)].find(n=>n.checkVisibility()&&n.textContent.trim())
  if(!n)return []
  const a=lum(rgb(getComputedStyle(n).color)),b=lum(back(n))
  return [[s,(Math.max(a,b)+.05)/(Math.min(a,b)+.05)]]
 })
}
// Every visible part of the strip and its breakdown stays inside the viewport.
async function fits(page,label){
 assert(await page.evaluate(()=>{
  const root=document.getElementById('mw-pipe')
  if(!root||document.documentElement.scrollWidth>innerWidth)return false
  return [root,...root.querySelectorAll('*')].filter(n=>n.checkVisibility()).every(n=>{
   const r=n.getBoundingClientRect()
   return r.left>=-0.5&&r.right<=innerWidth+0.5&&n.scrollWidth<=n.clientWidth+1
  })
 }),'pipeline clipped '+label)
}
// With the breakdown closed, navigation and header actions stay reachable.
async function usable(page,label){
 assert(await page.evaluate(()=>[...document.querySelectorAll('header nav a,header .help-link,header .theme-toggle,header .agents-link')].every(n=>{
  const r=n.getBoundingClientRect(),hit=document.elementFromPoint(r.left+r.width/2,r.top+r.height/2)
  return r.width>0&&(hit===n||n.contains(hit))
 })),'header actions covered '+label)
}
async function themes(page,phone,label){
 const toggle=page.locator('#mw-pipe-toggle'),panel=page.locator('#mw-pipe-panel')
 for(const theme of ['light','dark']){
  const where=label+' '+theme
  await page.evaluate(t=>{document.documentElement.dataset.theme=t},theme)
  const closed=await page.evaluate(contrasts,['.mw-pipe-name','.mw-pipe-cell[data-state=running] b','.mw-pipe-cell[data-state=idle] abbr','.mw-pipe-toggle'])
  assert.deepEqual(closed.map(([s])=>s),phone?['.mw-pipe-toggle']:['.mw-pipe-name','.mw-pipe-cell[data-state=running] b','.mw-pipe-cell[data-state=idle] abbr','.mw-pipe-toggle'],where)
  for(const [s,ratio] of closed)assert(ratio>=4.5,where+' '+s+' contrast '+ratio.toFixed(2))
  if(!phone)assert(await page.evaluate(()=>{const line=s=>getComputedStyle(document.querySelector(s)).borderTopColor;return line('.mw-pipe-cell[data-state=idle]')!==line('.mw-pipe-cell[data-state=running]')}),'idle stages dimmed '+where)
  await toggle.focus()
  await page.keyboard.press('Enter')
  await panel.waitFor()
  const opened=await page.evaluate(contrasts,['.mw-pipe-list b','.mw-pipe-owner','.mw-pipe-counts','.mw-pipe-open'])
  assert.equal(opened.length,4,where)
  for(const [s,ratio] of opened)assert(ratio>=4.5,where+' '+s+' contrast '+ratio.toFixed(2))
  await fits(page,where)
  await page.keyboard.press('Escape')
  await panel.waitFor({state:'hidden'})
 }
}
async function run(browser){
 for(const width of [1280,390]){
  const phone=width<=760,at=' at '+width
  const context=await browser.newContext({viewport:{width,height:900},hasTouch:phone})
  const page=await context.newPage(),errors=[]
  page.on('pageerror',e=>errors.push(e.message))
  page.setDefaultTimeout(5000)
  let reply=busy(),status=200,calls=0
  await page.route('**/api/state*',r=>{calls++;return status===200?r.fulfill({json:reply}):r.fulfill({status})})
  const freshness=value=>page.locator('#mw-pipe[data-freshness='+value+']').waitFor()
  const toggle=page.locator('#mw-pipe-toggle'),panel=page.locator('#mw-pipe-panel')
  // Overview feeds the strip from its own refresh: one state read, no more.
  await page.goto(url('overview'))
  await freshness('fresh')
  assert.equal(await page.locator('header #mw-pipe').count(),1)
  assert.equal(await page.evaluate(()=>window.mwStateFeed),true)
  await page.waitForTimeout(600)
  assert.equal(calls,1,'no extra polling on overview'+at)
  assert.deepEqual(await cells(page),busyCells)
  assert.equal(await page.locator('.mw-pipe-summary').textContent(),'Pipeline \u00b7 3 running \u00b7 2 held \u00b7 3 waiting')
  assert.equal(await page.locator('.mw-pipe-link').getAttribute('aria-label'),'Open Factory Delivery \u00b7 Delivery pipeline: 3 running, 3 waiting, 1 blocked, 1 parked')
  assert.equal(await page.locator('.mw-pipe-cell[data-pipe-stage=testing]').getAttribute('title'),'Testing \u00b7 Test Runner \u00b7 0 running \u00b7 1 waiting \u00b7 1 parked')
  assert.equal(await page.locator('.mw-pipe-link').isVisible(),!phone,'stage cells on wide screens'+at)
  assert.equal(await page.locator('.mw-pipe-summary').isVisible(),phone,'compact summary on phones'+at)
  await usable(page,'overview'+at)
  await fits(page,'overview'+at)
  // Pointer, touch and keyboard open the same breakdown.
  if(phone)await toggle.tap()
  else await toggle.click()
  await panel.waitFor()
  assert.equal(await toggle.getAttribute('aria-expanded'),'true')
  assert.deepEqual(await rows(page),busyRows)
  assert.equal(await page.locator('.mw-pipe-extra').textContent(),'Live 1 \u00b7 Rework 1')
  assert.match(await page.locator('.mw-pipe-hint').textContent(),/^Testing includes changes waiting to start/)
  assert.match(await page.locator('.mw-pipe-fresh').textContent(),/^Updated \u00b7 /)
  await fits(page,'breakdown'+at)
  await toggle.focus()
  await page.keyboard.press('Escape')
  await panel.waitFor({state:'hidden'})
  assert.equal(await toggle.getAttribute('aria-expanded'),'false')
  await toggle.press('Enter')
  await panel.waitFor()
  await page.locator('header .brand svg').click()
  await panel.waitFor({state:'hidden'})
  await themes(page,phone,'overview'+at)
  // Counts change with the page's own refresh.
  const again=async next=>{
   reply=next
   await page.waitForFunction(()=>!reading&&!saving)
   await page.evaluate(()=>refresh())
  }
  const moved=busy()
  Object.assign(moved.work[2],{owner:'Test Runner',expires:new Date(Date.now()+600000).toISOString()})
  await again(moved)
  await page.waitForFunction(()=>document.querySelector('.mw-pipe-cell[data-pipe-stage=testing] b').textContent==='1')
  assert.deepEqual((await cells(page))[2],['testing','running','1','\u20161'])
  assert.equal(await page.locator('.mw-pipe-summary').textContent(),'Pipeline \u00b7 4 running \u00b7 2 held \u00b7 2 waiting')
  // Below the ledger's park rule a retried test is still waiting, never parked.
  await again({paused:false,events:[],queue:[],work:[item(11,'verifying',{failures:2,retries:2,recoveries:2,conflicts:2})]})
  await page.waitForFunction(()=>document.querySelector('.mw-pipe-cell[data-pipe-stage=testing]').dataset.state==='waiting')
  assert.deepEqual((await cells(page))[2],['testing','waiting','0','\u25e61'])
  assert.equal(await page.locator('.mw-pipe-summary').textContent(),'Pipeline \u00b7 0 running \u00b7 1 waiting')
  await again({paused:false,work:[],queue:[],events:[]})
  await page.waitForFunction(()=>document.querySelectorAll('.mw-pipe-cell[data-state=idle]').length===8)
  assert.deepEqual((await cells(page)).map(c=>c[2]),Array(8).fill('0'))
  assert.equal(await page.locator('.mw-pipe-summary').textContent(),'Pipeline \u00b7 0 running')
  await fits(page,'zero activity'+at)
  // A failed refresh keeps the last reading and marks it stale.
  status=503
  await again(reply)
  await freshness('stale')
  assert.match(await page.locator('.mw-pipe-note').textContent(),/^Stale \u00b7 as of /)
  assert.deepEqual((await cells(page)).map(c=>c[2]),Array(8).fill('0'))
  await fits(page,'stale'+at)
  status=200
  await again(busy())
  await freshness('fresh')
  assert.equal(await page.locator('.mw-pipe-note').textContent(),'')
  // A page that never read state says so instead of showing zeros.
  status=503
  await page.goto(url('factory'))
  await freshness('unavailable')
  assert.deepEqual(await cells(page),busyCells.map(([s])=>[s,'unknown','\u2014','']))
  assert.equal(await page.locator('.mw-pipe-summary').textContent(),'Pipeline unavailable')
  await fits(page,'unavailable'+at)
  status=200
  await page.waitForFunction(()=>!pending.has('/api/state?overview'))
  await page.evaluate(()=>refresh())
  await freshness('fresh')
  assert.deepEqual(await cells(page),busyCells)
  calls=0
  await page.goto(url('factory'))
  await freshness('fresh')
  await page.waitForTimeout(600)
  assert.equal(calls,1,'no extra polling on Factory'+at)
  // Same stage order and Testing split as the Factory Delivery dials.
  assert.deepEqual(await page.locator('#flow .station').evaluateAll(ns=>ns.map(n=>n.dataset.stage)),busyCells.map(([s])=>s),'Factory stage order'+at)
  assert.equal(await page.locator('#flow .station[data-stage=testing] .split').textContent(),'1 waiting \u00b7 1 parked','Factory Testing split'+at)
  await usable(page,'factory'+at)
  await fits(page,'factory'+at)
  // One click opens Factory Delivery, and the strip follows across pages.
  await page.goto(url('overview'))
  await freshness('fresh')
  if(phone){
   await toggle.tap()
   await page.locator('.mw-pipe-open').tap()
  }else await page.locator('.mw-pipe-link').click()
  await page.waitForURL(u=>u.pathname==='/factory')
  await page.locator('#delivery-tab[aria-current=page]').waitFor()
  await freshness('fresh')
  assert.deepEqual(await cells(page),busyCells)
  await page.locator('header nav a',{hasText:'Lead'}).click()
  await page.waitForURL(u=>u.pathname==='/lead')
  await freshness('fresh')
  assert.equal(await page.locator('header #mw-pipe').count(),1)
  assert.deepEqual(await cells(page),busyCells)
  await fits(page,'lead'+at)
  // The design guide feeds the strip from its own work-link refresh.
  calls=0
  await page.goto(url('map'))
  await freshness('fresh')
  await page.waitForTimeout(600)
  assert.equal(calls,1,'no extra polling on map'+at)
  assert.deepEqual(await cells(page),busyCells)
  await fits(page,'map'+at)
  // Pages without their own state refresh read the same compact state.
  calls=0
  await page.goto(url('help'))
  await freshness('fresh')
  assert(calls>=1,'help reads state'+at)
  assert.deepEqual(await cells(page),busyCells)
  await fits(page,'help'+at)
  // Every other top bar page shows the same strip with the same counts.
  for(const path of ['performance','releases','product','architecture']){
   await page.goto(url(path))
   await freshness('fresh')
   assert.equal(await page.locator('header #mw-pipe').count(),1,path+at)
   assert.deepEqual(await cells(page),busyCells,path+at)
   await fits(page,path+at)
  }
  assert.deepEqual(errors,[])
  await context.close()
  console.log('Top bar pipeline passed counts, holds, zero, stale, unavailable, navigation and both themes at',width)
 }
}
module.exports={run}
if(require.main===module)(async()=>{
 const browser=await chromium.launch({executablePath:process.env.CHROMIUM||undefined})
 try{await run(browser)}finally{await browser.close()}
})().catch(e=>{console.error(e);process.exitCode=1})
