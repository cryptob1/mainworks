// Started by TestFreshAndUpgradedInstallations in cmd/mw against a real mw
// serve (shared, read-only) and mw operator (private) of one project. MW_GUIDE
// names both addresses, the operator password, the committed guide and the
// proposed text. Prints the work item the operator page reports.
const {chromium}=require('playwright')
const assert=require('node:assert/strict')
const g=JSON.parse(process.env.MW_GUIDE)
;(async()=>{
 const browser=await chromium.launch({executablePath:process.env.CHROMIUM})
 try{
  // The shared dashboard is read-only and withholds the unreviewed guide.
  for(const width of [390,1280]){
   const p=await browser.newPage({viewport:{width,height:860}})
   const errors=[]
   p.on('pageerror',e=>errors.push(e.message))
   p.setDefaultTimeout(10000)
   await p.goto(new URL('/product/guide',g.shared).href)
   const guide=p.locator('#project-guide')
   await guide.getByText(/not shared/).waitFor()
   assert.equal(await guide.getByRole('button').count(),0)
   assert.equal(await guide.getByLabel('Guide draft').count(),0)
   const html=await p.content()
   for(const text of [g.oldMarker,g.newMarker])assert(!html.includes(text),'shared guide shows '+text)
   assert.deepEqual(errors,[])
   await p.close()
   console.log('Shared guide withheld at',width)
  }
  // The private operator previews the committed guide, edits and previews a
  // draft, then submits it as an ordinary work item.
  const context=await browser.newContext({viewport:{width:1280,height:900},extraHTTPHeaders:{Authorization:'Basic '+Buffer.from('operator:'+g.password).toString('base64')}})
  const p=await context.newPage()
  const errors=[],posts=[]
  p.on('pageerror',e=>errors.push(e.message))
  p.on('request',r=>{if(r.method()==='POST'&&new URL(r.url()).pathname==='/api/guide')posts.push(r.postDataJSON())})
  p.setDefaultTimeout(10000)
  await p.goto(new URL('/product/guide',g.operator).href)
  const guide=p.locator('#project-guide')
  const button=name=>guide.getByRole('button',{name,exact:true})
  await guide.locator('pre').getByText(g.oldMarker).waitFor()
  await guide.getByText(g.blob).waitFor()
  await button('Edit guide').click()
  await guide.getByLabel('Guide draft').fill(g.text)
  await button('Preview').click()
  await guide.locator('pre').getByText(g.newMarker).waitFor()
  assert.equal(posts.length,0,'preview sent the draft')
  await button('Submit for review').click()
  const done=guide.getByText(/Submitted as work #\d+/)
  await done.waitFor()
  const id=Number((await done.textContent()).match(/#(\d+)/)[1])
  assert.equal(posts.length,1)
  assert.equal(posts[0].base,g.blob)
  assert.equal(posts[0].rev,g.revision)
  assert.equal(posts[0].text.trim(),g.text.trim())
  // The page returns to the committed guide until the edit is merged.
  await guide.locator('pre').getByText(g.oldMarker).waitFor()
  assert.deepEqual(errors,[])
  await context.close()
  console.log('guide submitted as work #'+id)
 }finally{await browser.close()}
})().catch(e=>{console.error(e);process.exitCode=1})
