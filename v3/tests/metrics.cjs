// Run with Playwright installed and MW_URL pointed at a read-only pilot.
// Serves fixed synthetic history to Performance and checks window boundaries,
// unfinished work, rates, timing, help tooltips, both themes and a narrow screen.
const {chromium}=require('playwright')
const assert=require('node:assert/strict')
const H=3600000
function state(){
 const now=Date.now(),at=h=>new Date(now-h*H).toISOString()
 const item=(id,stage,h)=>({id,title:'Item '+id,stage,priority:1,goal:'Metrics',criteria:'Synthetic',needs:[],updated_at:at(h)})
 const e=(work_id,h,action,stage)=>({work_id,at:at(h),action,stage,actor:'Coordinator'})
 const events=[
  e(5,30,'assigned','building'),e(5,29,'passed','merged'),e(5,28,'passed','live'),
  e(3,20,'assigned','building'),e(3,13,'passed','merged'),e(3,1,'passed','live'),
  e(1,14,'assigned','building'),e(1,11.5,'submitted','queued'),e(1,11.25,'started','verifying'),e(1,11,'passed','merged'),e(1,10,'passed','live'),
  e(2,5,'assigned','building'),e(2,4.75,'submitted','queued'),e(2,4.25,'started','verifying'),e(2,4,'passed','merged'),e(2,3.5,'retry','released'),e(2,2,'passed','live'),
  e(4,2.5,'assigned','building'),e(4,2,'failed','verifying')
 ].sort((a,b)=>Date.parse(a.at)-Date.parse(b.at))
 return {work:[item(1,'live',10),item(2,'live',2),item(3,'live',1),item(4,'building',2),item(5,'live',28),item(6,'queued',.5)],events,paused:false}
}
const common={'score-unfinished':'2 · Any window','score-cost':'Not tracked','score-defects':'Not tracked'}
const expected={
 '12h':{'metric-merges':'0.17/h | 2 merges · 12h','metric-live':'0.25/h | 3 live items · 12h','metric-main':'2h 0m | Median · P90 3h 0m · 2 items','metric-claim-live':'4h 0m | Median · P90 19h 0m · 3 items','score-first-pass':'67% · 2 / 3 live items','score-retries':'1 · 12h','score-queue':'22m 30s · P90 30m 0s · 2 waits','score-cohort':'2 items · 1 live · 1 unfinished'},
 '24h':{'metric-merges':'0.13/h | 3 merges · 24h','metric-live':'0.13/h | 3 live items · 24h','metric-main':'3h 0m | Median · P90 7h 0m · 3 items','metric-claim-live':'4h 0m | Median · P90 19h 0m · 3 items','score-first-pass':'67% · 2 / 3 live items','score-retries':'1 · 24h','score-queue':'22m 30s · P90 30m 0s · 2 waits','score-cohort':'4 items · 3 live · 1 unfinished'},
 '3h':{'metric-merges':'0.00/h | 0 merges · 3h','metric-live':'0.67/h | 2 live items · 3h','metric-main':'— | Median · P90 — · 0 items','metric-claim-live':'11h 0m | Median · P90 19h 0m · 2 items','score-first-pass':'50% · 1 / 2 live items','score-retries':'0 · 3h','score-queue':'— · P90 — · 0 waits','score-cohort':'1 item · 0 live · 1 unfinished'}
}
const read=()=>Object.fromEntries([
 ...[...document.querySelectorAll('#report .metrics>article')].map(n=>[n.id,n.querySelector('b').textContent+' | '+n.querySelector('.meta').textContent]),
 ...[...document.querySelectorAll('#report .scores>div')].map(n=>[n.id,n.querySelector('dd').textContent])
])
;(async()=>{
 const browser=await chromium.launch({executablePath:process.env.CHROMIUM})
 try{
  for(const width of [1280,360]){
   const context=await browser.newContext({viewport:{width,height:800},hasTouch:width<500})
   const page=await context.newPage(),errors=[]
   page.on('pageerror',e=>errors.push(e.message))
   page.setDefaultTimeout(5000)
   await page.route('**/api/state',r=>r.fulfill({json:state()}))
   await page.goto(new URL('/performance',process.env.MW_URL).href)
   await page.locator('#metric-merges').waitFor()
   for(const [key,want] of Object.entries(expected)){
    await page.getByRole('button',{name:key,exact:true}).click()
    const got=await page.evaluate(read)
    for(const [id,value] of Object.entries({...common,...want}))assert.equal(got[id],value,key+' '+id+' at '+width)
   }
   assert.equal(await page.locator('#report table').count(),0,'no duplicate latency table')
   assert.equal(await page.locator('#report .chart').count(),1,'delivery trend kept')
   assert.equal(await page.locator('#report a[href="/?work=4#detail"]').count(),1,'failed work linked')
   assert.equal(await page.locator('#report a[href="/factory"]').count(),1,'diagnostics link')
   assert.equal(await page.locator('#report .metrics>article,#report .scores>div').count(),11)
   assert.equal(await page.locator('#report .metrics>article mw-help,#report .scores>div mw-help').count(),11,'one help per metric')
   const button=page.getByRole('button',{name:'About claim → live'}),tip=page.locator('#metric-claim-live [role=tooltip]')
   await (width<500?button.tap():button.click())
   await tip.waitFor()
   assert.match(await tip.textContent(),/first assignment.*P90/s)
   const box=await tip.boundingBox()
   assert(box.x>=0&&box.x+box.width<=width,'tooltip inside viewport at '+width)
   await page.keyboard.press('Escape')
   await tip.waitFor({state:'hidden'})
   const focused=page.locator('#score-unfinished [role=tooltip]')
   await page.getByRole('button',{name:'About unfinished now'}).focus()
   await focused.waitFor()
   assert.match(await focused.textContent(),/window/)
   await page.keyboard.press('Escape')
   const [first,second]=await Promise.all(['#metric-merges','#metric-live'].map(s=>page.locator(s).boundingBox()))
   assert.equal(first.y<second.y,width<500,'cards stack only on narrow screens')
   for(const theme of ['dark','light']){
    if(theme==='light')await page.getByRole('button',{name:'Light theme'}).click()
    assert.equal(await page.evaluate(()=>document.documentElement.dataset.theme),theme)
    assert(await page.evaluate(()=>document.documentElement.scrollWidth<=innerWidth),theme+' overflow at '+width)
   }
   assert.deepEqual(errors,[])
   await context.close()
   console.log('Performance metrics passed at',width)
  }
 }finally{await browser.close()}
// The browser harness runs this file, so it also exercises the interactive QA driver and then its wrapper.
})().then(()=>require('./qa-interactive.cjs')).then(()=>require('./qa-interactive-wrapper.cjs'))
