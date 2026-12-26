// Run with Playwright installed, MW_URL pointed at a read-only pilot and CHROMIUM set
// to a Chromium executable, e.g. the system one. Covers the Lead setup line in
// configured, missing and mixed states at phone and desktop widths in both themes.
// Fixtures replace only this page's API calls.
const {chromium}=require('playwright')
const assert=require('node:assert/strict')
const url=p=>new URL('/'+p,process.env.MW_URL).href
// Contrast of the first visible match against its nearest opaque background.
function contrasts(selectors){
 const rgb=s=>s.match(/[\d.]+/g).map(Number)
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
;(async()=>{
 const browser=await chromium.launch({executablePath:process.env.CHROMIUM})
 try{
  for(const width of [1440,390]){
   const context=await browser.newContext({viewport:{width,height:900},hasTouch:width<500})
   const page=await context.newPage()
   const errors=[]
   page.on('pageerror',e=>errors.push(e.message))
   page.setDefaultTimeout(5000)
   await page.route('**/api/state?overview',r=>r.fulfill({json:{work:[],events:[],paused:false}}))
   for(const [setup,label] of [
    [{lead_planner:true,lead_follow_up:true},'configured'],
    [{lead_planner:false,lead_follow_up:false},'missing'],
    [{lead_planner:true,lead_follow_up:false},'mixed'],
   ]){
    await page.route('**/api/settings',r=>r.fulfill({json:setup}))
    for(const theme of ['dark','light']){
     // Set the theme deterministically for this iteration: load once, store it,
     // reload so it applies before first paint.
     await page.goto(url('lead'))
     await page.evaluate(t=>{try{localStorage.setItem('mainworks.theme',t)}catch{}},theme)
     await page.reload()
     assert.equal(await page.evaluate(()=>document.documentElement.dataset.theme),theme,'theme applied for '+theme+' '+width)
     const where=label+' '+theme+' '+width
     const box=page.locator('#lead-setup')
     await box.waitFor()
     const text=(await box.innerText()).toLowerCase()
     const on=v=>v?'configured':'not configured'
     assert(text.includes('on-demand goals · planner '+on(setup.lead_planner)),where+' planner state')
     assert(text.includes('stalled work · follow-up '+on(setup.lead_follow_up)),where+' follow-up state')
     assert(text.includes('configured does not mean a planner is running or healthy'),where+' explanation')
     assert(text.includes('builder and reviewer pools do not attach a planner'),where+' pools note')
     for(const banned of ['/','mw_planner=','mw goal','http://'])assert(!text.includes(banned),where+' leaks '+JSON.stringify(banned))
     const details=box.locator('details')
     if(setup.lead_planner&&setup.lead_follow_up)assert.equal(await details.count(),0,where+' no hints when configured')
     else{
      await details.waitFor()
      assert.equal(await box.locator('details[open]').count(),0,where+' hints start closed')
      const hints=await details.evaluate(n=>n.textContent)
      assert(hints.includes('Setup hints'),where+' summary')
      if(!setup.lead_planner)assert(hints.includes('absolute trusted executable'),where+' planner hint')
      if(!setup.lead_follow_up)assert(hints.includes('LeadFollowUp'),where+' follow-up hint')
      for(const banned of ['/','mw_planner=','mw goal','http://'])assert(!hints.includes(banned),where+' hint leaks '+JSON.stringify(banned))
     }
     assert(await page.evaluate(()=>document.documentElement.scrollWidth<=innerWidth),where+' fits')
     for(const [selector,ratio] of await page.evaluate(contrasts,['#lead-setup .setup-state','#lead-setup summary','#lead-setup small']))
      assert(ratio>=4.5,where+' '+selector+' contrast '+ratio.toFixed(2))
    }
    assert.equal(errors.length,0,label+' '+width+' page errors: '+errors.join('; '))
    await page.unroute('**/api/settings')
   }
   await page.route('**/api/settings',r=>r.fulfill({status:500}))
   await page.goto(url('lead'))
   await page.waitForTimeout(300)
   assert(await page.locator('#lead-setup').isHidden(),'hidden on error at '+width)
   await context.close()
   console.log('Lead setup line passed both states, missing hints and both themes at',width)
  }
 }finally{await browser.close()}
})().catch(e=>{console.error(e);process.exit(1)})
