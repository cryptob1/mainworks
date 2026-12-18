const stageRole={held:'On hold',ready:'Builder',building:'Builder',queued:'Test Runner',verifying:'Test Runner',review:'Code Reviewer',validation:'QA checks',approved:'Merge writer',merged:'Deployer',released:'QA checks',rework:'Builder'}
// The current configuration tells us who will check the next change.
// Earlier Validator events may predate AI review.
function setQA(enabled){
 stageRole.validation=stageRole.released=enabled===true?'QA agent':enabled===false?'Automated checks':'QA checks'
}
const recordedRole=e=>e.actor==='Validator'?(e.qa_verdict?'QA agent':'QA checks'):e.actor
const assignedRole=owner=>owner==='Validator'?stageRole.validation:owner
// Harness and model recorded for one assignment or configured for one role. Missing values read as unknown.
const agentSetup=a=>'Harness '+(a?.harness||'unknown')+' · Model '+(a?.model||'unknown')
function evidenceKey(box,id){
 return (box.tagName==='LI'?'activity-':box.classList.contains('return-reason')?'reason-':'verdict-')+id
}
// Visual review and interactive Browser QA share one renderer.
// Browser QA media keep their archived interactive- names in the API path.
// Prominent results also show thumbnails and a recording player. The player
// loads nothing until it is played.
function qaEvidence(box,e,prominent=false){
 qaResult(box,e.id,'QA agent',e,'',prominent)
 if(e.interactive_qa)qaResult(box,e.id,'Browser QA',e.interactive_qa,'interactive-',prominent)
}
function qaResult(box,id,title,r,prefix,prominent){
 const verdict={pass:'Passed',fail:'Failed',blocked:'Needs more evidence'}[r.qa_verdict]
 if(verdict)box.append(el('b',title+' · '+verdict))
 if(r.qa_reason)box.append(el('p',r.qa_reason))
 const links=el('div',null,'row'),media=[]
 for(const name of new Set(r.qa_files||[])){
  const base=typeof name==='string'&&name.startsWith(prefix)?name.slice(prefix.length):''
  if(!/^(?:[1-8]\.png|run\.webm)$/.test(base))continue
  const a=el('a',base==='run.webm'?'Watch recording ↗':'Screenshot '+base[0]+' ↗')
  a.href='/api/qa/'+id+'/'+name
  a.target='_blank'
  a.rel='noopener noreferrer'
  a.dataset.focusKey=evidenceKey(box,id)+'-'+name
  if(prominent&&base==='run.webm'){
   const video=el('video',null,'shot')
   video.controls=true
   video.preload='none'
   video.src=a.href
   video.setAttribute('aria-label',title+' recording')
   media.push(video)
  }else if(prominent){
   const img=el('img',null,'shot')
   img.loading='lazy'
   img.alt=''
   img.src=a.href
   a.prepend(img)
  }
  links.append(a)
 }
 if(links.childElementCount)box.append(links)
 box.append(...media)
}
const stageLabel=s=>s==='verifying'?'Testing':s.charAt(0).toUpperCase()+s.slice(1)
// Describe the recorded snapshot. The Coordinator alone assigns work.
// An expired lease can be recovered even if the last recorded owner is gone.
// Queued reasons come from the ledger's own dispatch predicates.
function describeDispatch(work,paused,now,queue){
 const byID=new Map(work.map(w=>[w.id,w]))
 const queued=new Map((queue||[]).map(q=>[q.work_id,q]))
 // Match the Coordinator's publication waits (ledger/dispatch.go).
 const limits=w=>['failures','retries','recoveries'].filter(k=>w[k]>=3)
 const release=w=>['approved','merged','released'].includes(w.stage)
 const active=work.find(w=>release(w)&&Date.parse(w.expires)>now)
 const publishing=work.find(w=>['merged','released'].includes(w.stage)&&!limits(w).length)
 for(const w of work){
  w.needs??=[]
  if(w.after&&!w.needs.includes(w.after))w.needs.push(w.after)
  if(w.stage==='live')continue
  if(w.stage==='archived'||w.stage==='held'){
   w.wait=w.stage
   w.note=w.stage==='held'?'Migration hold · Review required before assignment.':'Archived'
   continue
  }
  if(w.stage==='queued'){
   // Without a ledger entry, a paused project still explains the wait.
   const q=queued.get(w.id),why=queueReason(q??(paused?{reason:'paused'}:null),now)
   w.wait=why.kind
   w.note=why.text
   w.blocker=q?.reason==='lane'?q.blocker:0
   continue
  }
  const unmet=w.needs.filter(id=>byID.get(id)?.stage!=='live')
  const reached=limits(w)
  delete w.note
  const blocker=release(w)&&(active||(w.stage==='approved'&&publishing))
  const expired=w.owner&&Date.parse(w.expires)<=now
  if(w.owner&&!expired){
   w.wait='assigned'
   w.note='Recorded owner · '+assignedRole(w.owner)
   continue
  }
  // The first condition groups the row. Keep every reason visible together.
  const reasons=[]
  function wait(kind,text){
   if(!reasons.length)w.wait=kind
   reasons.push(text)
  }
  if(reached.length)wait('parked','Auto-parked · '+reached.map(k=>w[k]+' '+k).join(', ')+'. Review before a manual retry.')
  if(w.waiting)wait('capacity',w.waiting)
  if(expired)wait('expired',assignedRole(w.owner)+' assignment expired.')
  if(unmet.length)wait('dependency','Waiting for live checks on #'+unmet.join(', #')+'.')
  if(Date.parse(w.retry_at)>now)wait('retry','Automatic retry eligible after '+new Date(w.retry_at).toLocaleString()+'.')
  if(blocker)wait('release','Waiting for release #'+blocker.id+(expired?' before recovery.':' before proceeding.'))
  if(paused)wait('paused','New assignments paused for this project.')
  if(expired&&reasons.length===1)reasons.push('Awaiting recovery.')
  if(!reasons.length)w.wait='available'
  if(reasons.length)w.note=reasons.join(' ')
 }
}
// Wording for one ledger queue reason. Unknown reasons fall back to neutral text.
function queueReason(q,now){
 switch(q?.reason){
 case 'lane':return {kind:'candidate',text:'Waiting for #'+q.blocker+' · '+stageLabel(q.blocker_stage||'')+'. Automatic tests must use the latest main, so Mainworks tests one candidate at a time. After #'+q.blocker+' merges or returns for rework, a Test Runner tests this item on the new main.'}
 case 'paused':return {kind:'paused',text:'New assignments are paused for this project. Testing starts after assignments resume.'}
 case 'parked':return {kind:'parked',text:'Auto-parked after repeated failures, retries or recoveries. Automatic testing waits for the Lead or an operator to authorize another attempt.'}
 case 'attention':return {kind:'attention',text:'Needs human attention before testing. Testing can start once a person resolves it.'}
 case 'retry':return {kind:'retry',text:Date.parse(q.retry_at)>now?'Delayed retry. Eligible for testing after '+new Date(q.retry_at).toLocaleString()+'.':'Retry delay ended. Waiting for the Coordinator to pick it up.'}
 case 'dependency':return {kind:'dependency',text:'Waiting for #'+(q.needs||[]).join(', #')+' to pass its live check before testing.'}
 case 'assigned':return {kind:'assigned',text:'A Test Runner holds this assignment.'}
 case 'next':return {kind:'available',text:'Eligible now. The next free Test Runner tests it on the latest main. Compatible queued work can share that run when this project batches tests.'}
 }
 return {kind:'unknown',text:'Queued. Mainworks has not reported a specific reason.'}
}
