// Shared top bar: a mini Factory Delivery pipeline for the current project.
// Stage order, grouping and counts follow Factory Delivery (delivery() in
// factory.html). Running needs an assignment with an unexpired lease.
// Blocked and parked items are held and never count as running or waiting.
// Pages that refresh project state share each reading through shareState,
// so the strip adds no request beside them. It reads the same compact state
// itself on pages without a state refresh and when a page has sent nothing
// for a while, such as Factory Machines or a replay. Nothing here writes.
;(()=>{
 if(window.mwPipeline)return
 const stages=[['ready','Ready','RDY'],['building','Building','BLD'],['testing','Testing','TST'],['review','Review','REV'],['validation','Validation','VAL'],['approved','Approved','APR'],['merged','Merged','MRG'],['released','Released','REL']]
 const roles={ready:'Builder',building:'Builder',testing:'Test Runner',review:'Code Reviewer',approved:'Merge writer',merged:'Deployer'}
 // Readings older than a minute are stale. Pages refresh every 10 seconds.
 const STALE=60000,QUIET=15000
 // Styles travel with the script, like Daily 10, so every page gets them.
 const css=[
  'header>.mw-pipe{order:9;flex:1 1 100%;margin-top:-6px}',
  '.mw-pipe{position:relative;display:flex;align-items:center;flex-wrap:wrap;gap:4px 10px;min-width:0;font:12px/1.4 var(--mono)}',
  '.mw-pipe-link{display:inline-flex;align-items:center;flex-wrap:wrap;gap:4px 6px;min-width:0;max-width:100%;padding:3px 6px;margin-left:-6px;border-radius:6px;color:var(--muted)}',
  '.mw-pipe-link:hover{text-decoration:none;background:#193732}',
  '.mw-pipe-name{letter-spacing:1px;text-transform:uppercase;margin-right:2px}',
  '.mw-pipe-cells{display:inline-flex;flex-wrap:wrap;align-items:center;gap:3px;min-width:0}',
  '.mw-pipe-cell{display:inline-flex;align-items:baseline;gap:4px;padding:1px 6px;border:1px solid var(--line);border-radius:5px;color:var(--ink);white-space:nowrap}',
  '.mw-pipe-cell abbr{text-decoration:none;letter-spacing:.5px;color:var(--muted)}',
  '.mw-pipe-cell b{font-weight:600}',
  '.mw-pipe-cell:is([data-state=idle],[data-state=unknown]){border-color:transparent;color:var(--muted)}',
  '.mw-pipe-cell[data-state=running]{color:var(--a);border-color:var(--a)}',
  '.mw-pipe-cell[data-state=running]:is([data-pipe-stage=merged],[data-pipe-stage=released]){color:#88caff;border-color:#88caff}',
  '.mw-pipe-cell[data-state=held]{border-color:var(--b)}',
  '.mw-pipe-mark{font-style:normal;color:var(--muted)}',
  '.mw-pipe-mark:is([data-kind=blocked],[data-kind=parked]){color:var(--b)}',
  '.mw-pipe-note{color:var(--muted)}',
  '.mw-pipe-note:empty{display:none}',
  '.mw-pipe:is([data-freshness=stale],[data-freshness=unavailable]) :is(.mw-pipe-note,.mw-pipe-fresh){color:var(--b)}',
  '.mw-pipe-toggle{display:inline-flex;align-items:center;gap:6px;max-width:100%;min-height:28px;padding:2px 10px;border:1px solid #53727a;border-radius:14px;background:transparent;color:var(--a);font:12px/1.3 var(--mono);letter-spacing:0;text-transform:none;text-align:left;cursor:pointer}',
  '.mw-pipe-toggle:hover{background:#193732}',
  '.mw-pipe-summary{display:none}',
  ':is(.mw-pipe-link,.mw-pipe-toggle,.mw-pipe-open):focus-visible{outline:2px solid var(--a);outline-offset:2px}',
  '.mw-pipe-panel{position:absolute;top:calc(100% + 6px);left:0;z-index:90;width:min(420px,calc(100vw - 24px));max-height:70vh;overflow:auto;padding:12px 14px;border:1px solid #527579;border-radius:9px;background:#152630;color:var(--ink);box-shadow:0 8px 24px #0007;font:13px/1.45 system-ui,sans-serif;letter-spacing:0;text-transform:none;text-align:left}',
  '.mw-pipe-panel[hidden]{display:none}',
  '.mw-pipe-panel h2{margin:0 0 6px;font-size:15px;font-weight:600;letter-spacing:0;color:var(--ink)}',
  '.mw-pipe-list{list-style:none;margin:0;padding:0}',
  '.mw-pipe-list li,.mw-pipe-list li:last-child{display:grid;grid-template-columns:minmax(0,1fr) minmax(0,1fr);gap:0 10px;align-items:baseline;padding:5px 0;border:0;border-bottom:1px solid var(--line)}',
  '.mw-pipe-owner{color:var(--muted);text-align:right}',
  '.mw-pipe-counts{grid-column:1/-1;font:12px/1.4 var(--mono)}',
  '.mw-pipe-list li:is([data-state=idle],[data-state=unknown]) .mw-pipe-counts{color:var(--muted)}',
  '.mw-pipe-list li[data-state=held] .mw-pipe-counts{color:var(--b)}',
  '.mw-pipe-list li[data-state=running] b{color:var(--a)}',
  '.mw-pipe-extra,.mw-pipe-hint,.mw-pipe-fresh{margin-top:8px;color:var(--muted);font-size:12px}',
  '.mw-pipe-open{display:inline-block;margin-top:8px;font-weight:600}',
  '@media(pointer:coarse){.mw-pipe-toggle{min-height:40px}}',
  '@media(max-width:760px){.mw-pipe-link{display:none}.mw-pipe-summary{display:inline}.mw-pipe[data-freshness=unavailable] .mw-pipe-note{display:none}}',
  '[data-theme=light] :is(.mw-pipe-link:hover,.mw-pipe-toggle:hover){background:#d7eee6}',
  '[data-theme=light] .mw-pipe-cell[data-state=running]:is([data-pipe-stage=merged],[data-pipe-stage=released]){color:#1d63a8;border-color:#1d63a8}',
  '[data-theme=light] .mw-pipe-toggle{background:transparent;color:var(--a);border-color:#8ba0a8}',
  '[data-theme=light] .mw-pipe-panel{background:#fff;border-color:#8ba3ac;box-shadow:0 8px 24px #12303c33}'
 ].join('')
 let last=null,at=0,failed=false,heard=0,root,link,cells,note,toggle,summary,panel,list,extra,hint,fresh
 // Factory Delivery shows the ledger's queued and verifying states on one
 // Testing dial, so Testing includes changes waiting to start.
 const dial=s=>s==='queued'||s==='verifying'?'testing':s
 // The ledger's park rule (Work.Parked in ledger/dispatch.go, parkingLimits
 // in dispatch.js): a counter at 3 stops automatic dispatch until the Lead or
 // an operator authorizes another attempt. Ledger queue reasons win.
 const parkedRule=w=>['failures','retries','recoveries','conflicts'].some(k=>w[k]>=3)
 function hold(w,q){
  if(w.attention||q?.reason==='attention')return 'blocked'
  if(q?.reason==='parked'||parkedRule(w))return 'parked'
  return ''
 }
 function el(tag,text,cls){
  const n=document.createElement(tag)
  if(cls)n.className=cls
  if(text!=null)n.textContent=text
  return n
 }
 function owner(s){
  if(s!=='validation'&&s!=='released')return roles[s]
  const qa=last?.qa_enabled
  return qa===true?'QA agent':qa===false?'Automated checks':'QA checks'
 }
 function count(data,now){
  const by={},queue=new Map((data.queue||[]).map(q=>[q.work_id,q]))
  for(const [s] of stages)by[s]={running:0,waiting:0,blocked:0,parked:0}
  let live=0,rework=0
  for(const w of data.work||[]){
   const s=dial(w.stage)
   if(s==='live'){live++;continue}
   if(s==='rework'){rework++;continue}
   if(!by[s])continue
   // Ready work waits for a Builder, so it never counts as running.
   const assigned=!!w.owner&&!!w.expires&&Date.parse(w.expires)>now
   by[s][s!=='ready'&&assigned?'running':hold(w,queue.get(w.id))||'waiting']++
  }
  const total={running:0,waiting:0,blocked:0,parked:0}
  for(const k of Object.values(by))for(const key in total)total[key]+=k[key]
  return {by,total,live,rework}
 }
 const state=k=>k.running?'running':k.blocked||k.parked?'held':k.waiting?'waiting':'idle'
 const counts=k=>[k.running+' running',k.waiting+' waiting',k.blocked&&k.blocked+' blocked',k.parked&&k.parked+' parked'].filter(Boolean).join(' \u00b7 ')
 const sentence=t=>t.running+' running, '+t.waiting+' waiting, '+t.blocked+' blocked, '+t.parked+' parked'
 const brief=t=>[t.running+' running',t.blocked+t.parked&&(t.blocked+t.parked)+' held',t.waiting&&t.waiting+' waiting'].filter(Boolean).join(' \u00b7 ')
 const clock=t=>new Date(t).toLocaleTimeString(undefined,{hour:'numeric',minute:'2-digit'})
 function build(header){
  root=el('div',null,'mw-pipe')
  root.id='mw-pipe'
  link=el('a',null,'mw-pipe-link')
  link.href='/factory'
  cells=el('span',null,'mw-pipe-cells')
  cells.setAttribute('aria-hidden','true')
  link.append(el('span','Pipeline','mw-pipe-name'),cells)
  note=el('span',null,'mw-pipe-note')
  toggle=el('button',null,'mw-pipe-toggle')
  toggle.type='button'
  toggle.id='mw-pipe-toggle'
  toggle.title='Stage names, owners and counts'
  toggle.setAttribute('aria-expanded','false')
  toggle.setAttribute('aria-controls','mw-pipe-panel')
  summary=el('span',null,'mw-pipe-summary')
  const caret=el('span','\u25be','mw-pipe-caret')
  caret.setAttribute('aria-hidden','true')
  toggle.append(summary,caret)
  toggle.onclick=()=>open(panel.hidden)
  panel=el('section',null,'mw-pipe-panel')
  panel.id='mw-pipe-panel'
  panel.hidden=true
  panel.setAttribute('aria-label','Delivery pipeline breakdown')
  list=el('ul',null,'mw-pipe-list')
  extra=el('div',null,'mw-pipe-extra')
  hint=el('div','Testing includes changes waiting to start, as in Factory Delivery. Blocked items need a person. Parked items need a retry decision.','mw-pipe-hint')
  fresh=el('div',null,'mw-pipe-fresh')
  const factory=el('a','Open Factory Delivery \u2192','mw-pipe-open')
  factory.href='/factory'
  panel.append(el('h2','Delivery pipeline \u00b7 This project'),list,extra,hint,fresh,factory)
  root.append(link,note,toggle,panel)
  root.addEventListener('keydown',e=>{if(e.key==='Escape'&&!panel.hidden){open(false);toggle.focus()}})
  document.addEventListener('click',e=>{if(!panel.hidden&&!root.contains(e.target))open(false)})
  header.append(root)
 }
 function open(show){
  panel.hidden=!show
  toggle.setAttribute('aria-expanded',String(show))
 }
 function render(){
  if(!root)return
  const now=Date.now(),known=!!last,stale=known&&(failed||now-at>STALE)
  const c=known?count(last,now):null
  root.dataset.freshness=!known?(failed?'unavailable':'loading'):stale?'stale':'fresh'
  cells.replaceChildren(...stages.map(([s,name,short])=>{
   const k=c?.by[s],cell=el('span',null,'mw-pipe-cell')
   cell.dataset.pipeStage=s
   cell.dataset.state=k?state(k):'unknown'
   cell.title=name+' \u00b7 '+owner(s)+' \u00b7 '+(k?counts(k):'No reading')
   cell.append(el('abbr',short),el('b',k?String(k.running):'\u2014'))
   if(k)for(const [n,mark,kind] of [[k.waiting,'\u25e6','waiting'],[k.blocked,'!','blocked'],[k.parked,'\u2016','parked']])if(n){
    const m=el('i',mark+n,'mw-pipe-mark')
    m.dataset.kind=kind
    cell.append(m)
   }
   return cell
  }))
  const words=!known?(failed?'Delivery state unavailable':'Reading delivery state'):'Delivery pipeline: '+sentence(c.total)
  link.setAttribute('aria-label','Open Factory Delivery \u00b7 '+words)
  toggle.setAttribute('aria-label','Pipeline breakdown \u00b7 '+words)
  summary.textContent=!known?(failed?'Pipeline unavailable':'Pipeline \u00b7 Reading\u2026'):'Pipeline \u00b7 '+brief(c.total)
  note.textContent=!known?(failed?'Unavailable':'Reading\u2026'):stale?'Stale \u00b7 as of '+clock(at):''
  list.replaceChildren(...stages.map(([s,name])=>{
   const k=c?.by[s],item=el('li')
   item.dataset.state=k?state(k):'unknown'
   item.append(el('b',name),el('span',owner(s),'mw-pipe-owner'),el('span',k?counts(k):'No reading','mw-pipe-counts'))
   return item
  }))
  extra.textContent=c?'Live '+c.live+' \u00b7 Rework '+c.rework:''
  fresh.textContent=!known?(failed?'Delivery state unavailable. Retrying automatically.':'Reading delivery state\u2026'):(stale?'Stale \u00b7 last update ':'Updated \u00b7 ')+clock(at)
 }
 function apply(d){
  if(!d)return
  heard=Date.now()
  if(d.failed)failed=true
  else{last=d.data||{};at=d.at||Date.now();failed=false}
  render()
 }
 let reading=false
 async function read(){
  if(reading||document.hidden)return
  reading=true
  try{
   const r=await fetch('/api/state?overview',{cache:'no-store',signal:AbortSignal.timeout(8000)})
   if(!r.ok)throw Error('unavailable')
   apply({data:await r.json(),at:Date.now()})
  }catch{apply({failed:true})}
  finally{reading=false}
 }
 function mount(){
  const header=document.querySelector('body>header')
  if(!header||root)return
  const style=el('style',css)
  style.id='mw-pipe-style'
  document.head.append(style)
  build(header)
  apply(window.mwLastState)
  render()
  // Only the age changes here. This timer never fetches.
  setInterval(render,15000)
  // A page with its own refresh feeds the strip. Read only while it is quiet.
  const feed=!!window.mwStateFeed
  setInterval(()=>{if(!feed||Date.now()-heard>QUIET)read()},10000)
  if(feed)return
  read()
  document.addEventListener('visibilitychange',read)
 }
 window.mwPipeline={apply,render}
 addEventListener('mw:state',e=>apply(e.detail))
 if(document.readyState==='loading')document.addEventListener('DOMContentLoaded',mount)
 else mount()
})()
