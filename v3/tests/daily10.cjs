// Run with Playwright installed and MW_URL pointed at a dashboard listener.
// By default /api/daily10 is mocked with a fixed set. It covers answer, feedback,
// locked first answers, skip, revisit, close, resume and score at desktop and
// phone widths, blocked storage, stale, empty and disabled states and the header
// control on every dashboard page. MW_DAILY10_REAL=1 uses the real cache instead.
const {chromium}=require('playwright')
const assert=require('node:assert/strict')
const url=path=>new URL('/'+path,process.env.MW_URL).href
const real=process.env.MW_DAILY10_REAL==='1'
const today='2026-12-23'
function set(day){return {day,revision:'0123456789abcdef0123456789abcdef01234567',generated_at:new Date().toISOString(),questions:Array.from({length:10},(_,i)=>({id:'q'+i,question:'A user saves note '+(i+1)+' and reloads. What do they see?',options:['The saved note','An empty list','An error page'],answer:0,explanation:'Notes are stored when saved, so they stay after a reload.',sources:[{path:'src/notes.js',line:i+1},...(i===0?[{path:'docs/guide.md',guide:'/product/guide?doc=docs%2Fguide.md'}]:i===1?[{path:'README.md',guide:'https://example.com/guide'}]:[])]}))}}
async function open(browser,width,reply,init){
 // A real operator listener asks for its temporary password; tests pointed at
 // one set MW_USER and MW_PASS.
 const creds=process.env.MW_USER?{httpCredentials:{username:process.env.MW_USER,password:process.env.MW_PASS||''}}:{}
 const context=await browser.newContext({viewport:{width,height:900},hasTouch:width<500,...creds})
 if(init)await context.addInitScript(init)
 if(reply)await context.route('**/api/daily10',r=>r.fulfill({json:reply}))
 const tab=await context.newPage()
 tab.errors=[]
 tab.on('pageerror',e=>tab.errors.push(e.message))
 tab.setDefaultTimeout(5000)
 return tab
}
const option=(tab,text)=>tab.locator('.daily10-options button',{hasText:text})
const fits=tab=>tab.evaluate(()=>document.documentElement.scrollWidth<=innerWidth)
async function mocked(browser,width){
 const fixture=set(today),doc='briefs/Product brief.md'
 fixture.questions[1].sources=[{path:doc,line:3},{path:'src/other.js'},{path:'README.md',guide:'https://example.com/guide'}]
 const tab=await open(browser,width,{enabled:true,today,set:fixture,documents:[doc]}),link=tab.locator('#daily10-link')
 await tab.goto(url('overview'))
 await link.waitFor()
 assert.equal(await link.textContent(),'Daily 10 · 0/10')
 assert(await tab.locator('#daily10').isHidden(),'opened by itself')
 await link.click()
 await tab.getByRole('heading',{name:/Question 1 of 10/}).waitFor()
 await option(tab,'An empty list').click()
 await tab.getByText('Not quite. The answer is A.').waitFor()
 assert((await tab.locator('.daily10-feedback').textContent()).includes('Source: src/notes.js:1, docs/guide.md at revision 0123456'))
 // An approved guide links to Product, Project guide. Nothing else becomes a link.
 assert.equal(await tab.locator('.daily10-feedback a').count(),1)
 assert.equal(await tab.locator('.daily10-feedback a').getAttribute('href'),'/product/guide?doc=docs%2Fguide.md')
 assert.equal(await link.textContent(),'Daily 10 · 1/10')
 // The first answer counts. A second click changes nothing.
 await option(tab,'The saved note').click({force:true})
 await tab.getByText('Not quite. The answer is A.').waitFor()
 assert.equal(await link.textContent(),'Daily 10 · 1/10')
 await tab.getByRole('button',{name:'Next question'}).click()
 await tab.getByRole('heading',{name:/Question 2 of 10/}).waitFor()
 await option(tab,'The saved note').focus()
 await tab.keyboard.press('Enter')
 await tab.getByText('Correct.').waitFor()
 const source=tab.locator('.daily10-feedback a')
 assert.equal(await source.count(),1)
 assert.equal(await source.getAttribute('href'),'/product/guide?doc='+encodeURIComponent(doc))
 await tab.getByRole('button',{name:'Next question'}).click()
 await tab.getByRole('button',{name:'Skip for now'}).click()
 await tab.getByRole('heading',{name:/Question 4 of 10/}).waitFor()
 assert(await fits(tab),'question fits at '+width)
 await tab.keyboard.press('Escape')
 assert(await tab.locator('#daily10').isHidden(),'Escape closes')
 assert.equal(await tab.evaluate(()=>document.activeElement.id),'daily10-link')
 // Answers survive navigation. Resume opens the first open question.
 await tab.goto(url('factory'))
 await link.waitFor()
 assert.equal(await link.textContent(),'Daily 10 · 2/10')
 await link.click()
 await tab.getByRole('heading',{name:/Question 3 of 10/}).waitFor()
 await tab.getByRole('button',{name:'Question 1, missed'}).click()
 await tab.getByText('Not quite. The answer is A.').waitFor()
 await tab.getByRole('button',{name:'Score',exact:true}).click()
 await tab.getByRole('heading',{name:'Score · 1 of 10 correct'}).waitFor()
 assert.match(await tab.locator('.daily10-score').textContent(),/Review your misses.*note 1 and reloads/s)
 assert(await fits(tab),'score fits at '+width)
 await tab.getByRole('button',{name:'Close',exact:true}).click()
 assert.deepEqual(tab.errors,[])
 // The control is in the header of every dashboard page, closed and keeping answers.
 for(const path of ['product','product/quality','lead','performance','releases','factory?tab=settings','help','map','architecture']){
  await tab.goto(url(path))
  await link.waitFor()
  assert.equal(await link.textContent(),'Daily 10 · 2/10',path)
  assert(await tab.locator('#daily10').isHidden(),'opened by itself on '+path)
 }
 await tab.context().close()
 // Blocked storage keeps answers while the page is open.
 const strict=await open(browser,width,{enabled:true,today,set:set(today)},()=>Object.defineProperty(window,'localStorage',{configurable:true,get(){throw new DOMException('Blocked','SecurityError')}}))
 await strict.goto(url('factory'))
 await strict.locator('#daily10-link').click()
 await option(strict,'The saved note').click()
 await strict.getByText('Correct.').waitFor()
 await strict.getByText(/blocks storage/).waitFor()
 assert.equal(await strict.locator('#daily10-link').textContent(),'Daily 10 · 1/10')
 assert.deepEqual(strict.errors,[])
 await strict.context().close()
 for(const [reply,text] of [[{enabled:true,today,stale:true,failed_day:today,set:set('2026-12-22')},/These are from 2026-12-22/],[{enabled:true,today},/not ready yet/],[{enabled:true,today,failed_day:today},/could not be made/]]){
  const other=await open(browser,width,reply)
  await other.goto(url('overview'))
  await other.locator('#daily10-link').click()
  await other.getByText(text).waitFor()
  await other.context().close()
 }
 const off=await open(browser,width,{enabled:false})
 await off.goto(url('overview'))
 await off.waitForTimeout(500)
 assert.equal(await off.locator('#daily10-link').isVisible(),false)
 await off.context().close()
 console.log('Daily 10 passed answer, feedback, resume, score and storage states at',width)
}
async function realCache(browser,width){
 const tab=await open(browser,width,null),link=tab.locator('#daily10-link')
 const d=await (await tab.request.get(url('api/daily10'))).json()
 await tab.goto(url('overview'))
 if(d.enabled!==true){
  await tab.waitForTimeout(500)
  assert.equal(await link.isVisible(),false,'disabled listener shows the control')
  console.log('Daily 10 is disabled on this listener and stays hidden at',width)
  return tab.context().close()
 }
 const total=d.set?.questions?.length||10
 await link.waitFor()
 assert.equal(await link.textContent(),'Daily 10 · 0/'+total)
 await link.click()
 if(!d.set){
  await tab.getByText(/not ready yet|could not be made/).waitFor()
  console.log('Daily 10 has no set yet and says so at',width)
  return tab.context().close()
 }
 if(d.stale)await tab.getByText('These are from '+d.set.day+'.').waitFor()
 await tab.getByRole('heading',{name:/Question 1 of/}).waitFor()
 await tab.locator('.daily10-options button').first().click()
 const feedback=await tab.locator('.daily10-feedback').textContent()
 assert(feedback.startsWith('Correct.')||feedback.startsWith('Not quite.'),feedback)
 assert(feedback.includes(' at revision '+d.set.revision.slice(0,7)),feedback)
 assert.equal(await link.textContent(),'Daily 10 · 1/'+total)
 await tab.keyboard.press('Escape')
 await tab.goto(url('factory'))
 await link.waitFor()
 assert.equal(await link.textContent(),'Daily 10 · 1/'+total)
 await link.click()
 await tab.getByRole('heading',{name:/Question 2 of/}).waitFor()
 await tab.getByRole('button',{name:'Score',exact:true}).click()
 await tab.getByRole('heading',{name:/^Score · [01] of/}).waitFor()
 assert(await fits(tab),'score fits at '+width)
 assert.deepEqual(tab.errors,[])
 await tab.context().close()
 console.log('Daily 10 passed real cache answer, feedback, resume and score at',width)
}
// tests/theme.cjs calls run with its own browser, so the browser suite that
// prints its pass lines also proves Daily 10 at desktop and phone widths.
async function run(browser){
 for(const width of [1440,390])await (real?realCache:mocked)(browser,width)
}
module.exports={run}
if(require.main===module)(async()=>{
 const browser=await chromium.launch({executablePath:process.env.CHROMIUM||undefined})
 try{await run(browser)}finally{await browser.close()}
})().catch(e=>{console.error(e);process.exitCode=1})
