// Run with Playwright installed and MW_URL pointed at a read-only pilot.
// Covers the light/dark toggle in the shared header across dashboard routes.
const {chromium}=require('playwright')
const assert=require('node:assert/strict')
const routes=['overview','product','factory','lead','performance','help']
const url=path=>new URL('/'+path,process.env.MW_URL).href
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
const checked=['h1','p','header nav a','header nav a[aria-current]','.meta','small','button','.badge','.theme-toggle','mw-help button','mw-help span:not([hidden])','#project-name','.agents-link']
// Agent setup is a read-only dialog with configured pool sizes only.
async function agentSetup(page,label){
 const open=page.getByRole('button',{name:'Agents',exact:true})
 await open.click()
 const setup=page.getByRole('dialog',{name:'Agent setup'})
 await setup.locator('dl').waitFor()
 const text=await setup.innerText()
 for(const want of ['BuilderAccounts','ReviewAccounts','Registry','mw agents','mw attention'])assert(text.includes(want),label+' '+want)
 assert.equal(await setup.locator('input,select,textarea,form,a[href]').count(),0,label+' read only')
 assert.deepEqual(await setup.locator('button').allInnerTexts(),['Close'])
 for(const [selector,ratio] of await page.evaluate(contrasts,['#agent-setup h2','#agent-setup p','#agent-setup dt','#agent-setup dd','#agent-setup code','#agent-setup button']))assert(ratio>=4.5,label+' '+selector+' contrast '+ratio.toFixed(2))
 assert(await setup.evaluate(n=>{const r=n.getBoundingClientRect();return r.left>=0&&r.right<=innerWidth&&n.scrollWidth<=n.clientWidth}),label+' fits')
 await page.keyboard.press('Escape')
 await setup.waitFor({state:'hidden'})
 assert(await open.evaluate(n=>n===document.activeElement),label+' focus returns')
 return text
}
// Status paragraphs (warnings, prompts, notes) keep their own colors in both themes.
function tones(classes){
 const main=document.querySelector('main'),vars={warn:'--b',prompt:'--a',meta:'--muted',quiet:'--muted'}
 const read=(cls,value)=>{const n=document.createElement('p');n.className=cls;n.style.color=value;n.textContent='x';main.append(n);const c=getComputedStyle(n).color;n.remove();return c}
 return classes.map(cls=>[cls,read(cls,''),read('','var('+vars[cls]+')')])
}
;(async()=>{
 const browser=await chromium.launch({executablePath:process.env.CHROMIUM})
 try{
  for(const width of [1440,320]){
   const context=await browser.newContext({viewport:{width,height:900},hasTouch:width<500})
   // Record the theme when <body> first appears, before anything can paint.
   await context.addInitScript(()=>{
    new MutationObserver((_,observer)=>{
     if(!document.body)return
     window.themeAtBody=document.documentElement.dataset.theme||'unset'
     observer.disconnect()
    }).observe(document,{childList:true,subtree:true})
   })
   const page=await context.newPage()
   const errors=[]
   page.on('pageerror',e=>errors.push(e.message))
   page.setDefaultTimeout(5000)
   const toggle=page.getByRole('button',{name:'Light theme'})
   await page.goto(url('overview'))
   await toggle.waitFor()
   assert.equal(await page.evaluate(()=>themeAtBody),'dark')
   assert.equal(await toggle.getAttribute('aria-pressed'),'false')
   assert.equal(await page.evaluate(()=>getComputedStyle(document.body).backgroundColor),'rgb(8, 14, 20)')
   for(const [cls,got,want] of await page.evaluate(tones,['warn','meta']))assert.equal(got,want,'dark '+cls)
   await toggle.click()
   assert.equal(await toggle.getAttribute('aria-pressed'),'true')
   assert.equal(await page.evaluate(()=>getComputedStyle(document.body).backgroundColor),'rgb(242, 245, 246)')
   for(const [cls,got,want] of await page.evaluate(tones,['warn','meta']))assert.equal(got,want,'light '+cls)
   for(const path of routes){
    await page.goto(url(path))
    await toggle.waitFor()
    assert.equal(await page.evaluate(()=>themeAtBody),'light',path)
    assert.equal(await page.locator('header .theme-toggle').count(),1)
    assert.equal(await toggle.getAttribute('aria-pressed'),'true')
    // Every route names the active project beside Mainworks and offers Agents.
    const project=page.locator('header .brand #project-name')
    await project.waitFor()
    assert.match(await project.textContent(),/^[\p{L}\p{N}][\p{L}\p{N} ._-]*$/u,path)
    assert.equal(await page.getByRole('button',{name:'Agents',exact:true}).count(),1,path)
    const help=page.locator('mw-help button:visible').first()
    await help.waitFor()
    await help.focus()
    await help.locator('+ span').waitFor()
    for(const [selector,ratio] of await page.evaluate(contrasts,checked))assert(ratio>=4.5,path+' '+selector+' contrast '+ratio.toFixed(2)+' at '+width)
    await page.keyboard.press('Escape')
    assert(await page.evaluate(()=>document.documentElement.scrollWidth<=innerWidth))
   }
   // A fixed configuration shows counts. A label and pool sizes are all the page receives.
   await page.route('**/api/project',r=>r.fulfill({json:{name:'Invoice Portal',builders:2,reviewers:1,registry:false}}))
   await page.goto(url('lead'))
   await page.locator('#project-name',{hasText:'Invoice Portal'}).waitFor()
   const setup=await agentSetup(page,'light '+width)
   for(const want of ['2 accounts configured','1 account configured','Not configured'])assert(setup.includes(want),want)
   assert(await page.evaluate(()=>document.documentElement.scrollWidth<=innerWidth),'header fits at '+width)
   await page.unroute('**/api/project')
   await page.route('**/api/state?overview',r=>r.fulfill({json:{work:[{stage:'queued',updated_at:new Date().toISOString()},{stage:'rework',updated_at:new Date().toISOString()}],paused:false}}))
   await page.goto(url('factory'))
   await page.locator('.station').first().waitFor()
   // Gauge faces switch away from their dark fills.
   assert.equal(await page.locator('.station svg path').first().evaluate(n=>getComputedStyle(n).fill),'rgb(244, 247, 248)')
   for(const [cls,got,want] of await page.evaluate(tones,['warn','prompt','meta','quiet']))assert.equal(got,want,'light factory '+cls)
   // Warning buttons keep their amber tone over the light button reset.
   await page.locator('#rework.warn').waitFor()
   const [rework,amber]=await page.locator('#rework').evaluate(n=>{const p=document.createElement('span');p.style.color='var(--b)';n.after(p);const c=getComputedStyle(p).color;p.remove();return [getComputedStyle(n).color,c]})
   assert.equal(rework,amber,'light rework button')
   await page.unroute('**/api/state?overview')
   await toggle.click()
   assert.equal(await toggle.getAttribute('aria-pressed'),'false')
   await page.reload()
   await toggle.waitFor()
   assert.equal(await page.evaluate(()=>themeAtBody),'dark')
   assert.equal(await page.evaluate(()=>getComputedStyle(document.body).backgroundColor),'rgb(8, 14, 20)')
   // The Agent setup view stays readable in the dark theme.
   await agentSetup(page,'dark '+width)
   assert.deepEqual(errors,[])
   await context.close()
   // Blocked storage falls back to dark and still switches the open page.
   const blocked=await browser.newContext({viewport:{width,height:900}})
   await blocked.addInitScript(()=>Object.defineProperty(window,'localStorage',{configurable:true,get(){throw new DOMException('Blocked','SecurityError')}}))
   const strict=await blocked.newPage()
   const failures=[]
   strict.on('pageerror',e=>failures.push(e.message))
   await strict.goto(url('factory'))
   const button=strict.getByRole('button',{name:'Light theme'})
   await button.waitFor()
   assert.equal(await strict.evaluate(()=>document.documentElement.dataset.theme),'dark')
   await button.click()
   assert.equal(await strict.evaluate(()=>document.documentElement.dataset.theme),'light')
   assert.equal(await button.getAttribute('aria-pressed'),'true')
   assert.deepEqual(failures,[])
   await blocked.close()
   console.log('Theme toggle passed persistence, first paint, contrast, status colors and blocked storage at',width)
  }
 }finally{await browser.close()}
})()
