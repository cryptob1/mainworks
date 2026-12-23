// Started by TestFreshAndUpgradedInstallations in cmd/mw against real mw serve
// processes. MW_INSTALLATIONS lists each dashboard, its delivered work, the
// flows its Quality view must group with passing proof receipts, the coverage
// totals it must show and text it must never show.
const {chromium}=require('playwright')
const assert=require('node:assert/strict')
const sites=JSON.parse(process.env.MW_INSTALLATIONS)
;(async()=>{
 const browser=await chromium.launch({executablePath:process.env.CHROMIUM})
 try{
  for(const site of sites)for(const width of [375,1280]){
   const p=await browser.newPage({viewport:{width,height:900}})
   const errors=[]
   p.on('pageerror',e=>errors.push(e.message))
   p.setDefaultTimeout(10000)
   const go=path=>p.goto(new URL(path,site.url).href)
   const hidden=async()=>{
    const html=await p.content()
    for(const text of site.hidden)assert(!html.includes(text),site.name+' shows '+text+' at '+width)
   }
   // Quality groups this project's current flows by feature with passing
   // validator receipts, independent of imported cases.
   await go('/product/quality')
   const coverage=p.locator('#flow-coverage')
   await coverage.getByText(new RegExp('^'+site.flows.length+' flows? defined')).waitFor()
   for(const line of site.counts)await coverage.getByText(line,{exact:true}).waitFor()
   await coverage.getByText('Flows by feature').click()
   for(const f of site.flows){
    const row=coverage.locator('.entry').filter({hasText:f.feature+' · '+f.flow})
    await row.waitFor()
    assert(!await row.getByText('Missing proof').count(),site.name+' misses a proof receipt for '+f.flow)
    for(const env of ['Candidate','Live'])await row.getByText(new RegExp('^'+env+' · '+f.state)).waitFor()
   }
   for(const text of site.foreign)assert.equal(await p.getByText(text).count(),0,site.name+' shows '+text)
   await p.locator('#quality-views').getByText('Test cases').click()
   if(site.cases?.length)for(const title of site.cases)await p.locator('#archive').getByText(title,{exact:true}).waitFor()
   else await p.getByText('No imported cases.').waitFor()
   assert(await coverage.isVisible())
   await hidden()
   // Features show the same flows and, for the upgraded project, the explicit imported record.
   await go('/product')
   await p.locator('#feature-0').getByText(site.flows[0].flow).first().waitFor()
   if(site.imported)await p.locator('#feature-0').getByText('1 / 1 imported records matched').waitFor()
   await hidden()
   // The delivered work item opens in Factory.
   await go('/?work='+site.work+'#detail')
   await p.locator('#detail h2').getByText(site.title).waitFor()
   await hidden()
   // The guide explains the roles that act on each revision.
   await go('/help')
   for(const role of ['Builder','Code Reviewer','QA agent','Coordinator'])await p.locator('.eras').getByText(role).first().waitFor()
   assert((await p.content()).includes('interactive browser QA'))
   await go('/map')
   await p.getByText('20 matches of 20').waitFor()
   await go('/architecture')
   await p.locator('.flow button').filter({hasText:'Review'}).first().click()
   await p.locator('#inspect').getByText('Review · Code Reviewer').waitFor()
   await p.locator('.flow button').filter({hasText:'Validation'}).first().click()
   await p.locator('#inspect').getByText(/interactive browser QA/).waitFor()
   await hidden()
   assert.deepEqual(errors,[])
   await p.close()
   console.log('Installation',site.name,'passed at',width)
  }
 }finally{await browser.close()}
})().catch(e=>{console.error(e);process.exitCode=1})
