// Daily 10 header control. It opens only when the operator asks and shows one
// question at a time. First answers stay in this browser per dashboard, day
// and revision. Without storage they last until the page closes. The styles
// travel with the script, so a page that inlines it needs no other asset.
;(()=>{
 if(window.mainworksDaily10)return
 window.mainworksDaily10=true
 const css=[
  '.daily10-link{display:inline-flex;align-items:center;min-height:34px;margin:0 6px;padding:0 13px;border-radius:17px;border:1px solid #53727a;background:transparent;color:var(--a);font:600 13px/1 system-ui,sans-serif;letter-spacing:0;text-transform:none;cursor:pointer;white-space:nowrap}',
  '.daily10-link[hidden],.daily10[hidden]{display:none}',
  '.daily10-link:hover,.daily10-link[aria-expanded=true]{background:#193732}',
  ':is(.daily10-link,.daily10 button,.daily10 [tabindex]):focus-visible{outline:2px solid var(--a);outline-offset:2px}',
  '@media(pointer:coarse){.daily10-link{min-height:40px}}',
  '@media(max-width:560px){.daily10-link{padding:0 9px;font-size:12px}}',
  '.daily10{width:min(94%,1430px);margin:14px auto 0;padding:16px 20px;box-sizing:border-box}',
  '.daily10 .daily10-head{display:flex;justify-content:space-between;align-items:center;gap:10px}',
  '.daily10 h2{margin:0;font-size:19px}',
  '.daily10 h3{font-size:17px;font-weight:580;margin:14px 0 10px;overflow-wrap:anywhere}',
  '.daily10 h4{margin:14px 0 6px;font-size:15px}',
  '.daily10 button{font:15px/1.4 system-ui,sans-serif;letter-spacing:0;text-transform:none;color:var(--ink);background:#12242e;border:1px solid var(--line);border-radius:8px;padding:10px 14px;min-height:44px;cursor:pointer;text-align:left;max-width:100%;overflow-wrap:anywhere}',
  '.daily10-nav{display:flex;flex-wrap:wrap;gap:6px;margin:12px 0 0}',
  '.daily10-nav button{min-width:44px;padding:8px;text-align:center}',
  '.daily10-nav [aria-current]{border-color:var(--a);box-shadow:inset 0 0 0 1px var(--a)}',
  '.daily10 [data-state=correct]{border-color:var(--a);color:var(--a)}',
  '.daily10 [data-state=missed]{border-color:var(--b);color:var(--b)}',
  '.daily10-options{display:grid;gap:8px}',
  '.daily10-options [aria-disabled=true]{cursor:default}',
  '.daily10-feedback{margin:14px 0 0;padding:12px 14px;border-left:3px solid var(--a);background:#0e1c24}',
  '.daily10-feedback p{margin:6px 0 0}',
  '.daily10-actions{display:flex;flex-wrap:wrap;gap:8px;margin-top:14px}',
  '.daily10 ul{list-style:none;margin:0;padding:0}',
  '.daily10 li{padding:10px 0;border-bottom:1px solid var(--line)}',
  '.daily10 li p{margin:4px 0 0}',
  '@media(max-width:500px){.daily10{padding:14px}}',
  '[data-theme=light] .daily10-link{background:transparent;color:var(--a);border-color:#8ba0a8}',
  '[data-theme=light] :is(.daily10-link:hover,.daily10-link[aria-expanded=true]){background:#d7eee6}',
  '[data-theme=light] .daily10 button:not([data-state=correct],[data-state=missed]){background:#fff;color:var(--ink);border-color:#93a8b1}',
  '[data-theme=light] .daily10 button:is([data-state=correct],[data-state=missed]){background:#fff}',
  '[data-theme=light] .daily10-feedback{background:#f1f5f6}'
 ].join('\n')
 let data=null,button=null,box=null,index=0,view='question',key='',storage=true
 const memory={}
 function el(tag,text,cls){
  const n=document.createElement(tag)
  if(cls)n.className=cls
  if(text!=null)n.textContent=text
  return n
 }
 const questions=()=>data?.set?.questions||[]
 const letter=i=>String.fromCharCode(65+i)
 const state=(q,a)=>a[q.id]==null?'unanswered':a[q.id]===q.answer?'correct':'missed'
 function load(){
  if(!key)return {}
  let raw
  try{raw=localStorage.getItem(key)}catch{storage=false;return memory[key]||{}}
  if(raw==null&&memory[key])return memory[key]
  try{const v=JSON.parse(raw||'{}');return v&&typeof v==='object'?v:{}}catch{return {}}
 }
 function save(answers){
  memory[key]=answers
  try{localStorage.setItem(key,JSON.stringify(answers))}catch{storage=false}
 }
 // The next unanswered question after from, or -1.
 function nextOpen(from,a=load()){
  const qs=questions()
  for(let k=1;k<=qs.length;k++){const i=(from+k+qs.length)%qs.length;if(i!==from&&a[qs[i].id]==null)return i}
  return -1
 }
 function label(){
  const qs=questions(),a=load(),n=qs.filter(q=>a[q.id]!=null).length,total=qs.length||10
  button.textContent='Daily 10 · '+n+'/'+total
  button.setAttribute('aria-label','Daily 10, '+n+' of '+total+' answered')
 }
 function go(i,next='question'){
  index=i
  view=next
  render()
  ;(box.querySelector('#daily10-q')||box.querySelector('h2')).focus()
 }
 function show(){
  box.hidden=false
  button.setAttribute('aria-expanded','true')
  go(Math.max(0,nextOpen(-1)))
 }
 function hide(){
  box.hidden=true
  button.setAttribute('aria-expanded','false')
  button.focus()
 }
 // Sources stay text. A document this listener shares at the set's revision,
 // or an authorized guide link, becomes a link to Product, Project guide.
 function sources(q){
  const list=q.sources||[],p=el('p',list.length?'Source: ':'Source withheld','meta')
  list.forEach((s,i)=>{
   if(i)p.append(', ')
   const text=s.path+(s.line?':'+s.line:'')
   const href=data.documents?.includes(s.path)?'/product/guide?doc='+encodeURIComponent(s.path):typeof s.guide==='string'&&s.guide.startsWith('/product/guide?doc=')?s.guide:''
   if(href){const a=el('a',text);a.href=href;p.append(a)}
   else p.append(text)
  })
  p.append(' at revision '+data.set.revision.slice(0,7))
  return p
 }
 function render(){
  const a=load(),qs=questions(),set=data.set,head=el('div',null,'daily10-head'),title=el('h2','Daily 10'),close=el('button','Close')
  title.tabIndex=-1
  close.type='button'
  close.onclick=hide
  head.append(title,close)
  const nodes=[head]
  if(!set){
   nodes.push(el('p',data.failed_day===data.today?'Questions for today could not be made. Mainworks tries again later.':'Questions for today are not ready yet.','meta'))
   box.replaceChildren(...nodes)
   return
  }
  nodes.push(el('p','How this project works, from main at revision '+set.revision.slice(0,7)+' · '+set.day,'meta'))
  if(data.stale)nodes.push(el('p','Questions for today are not ready'+(data.failed_day===data.today?' because generation failed':'')+'. These are from '+set.day+'.','warn'))
  if(!storage)nodes.push(el('p','This browser blocks storage, so answers last until you leave this page.','meta'))
  const nav=el('div',null,'daily10-nav')
  nav.setAttribute('role','group')
  nav.setAttribute('aria-label','Questions')
  qs.forEach((q,i)=>{
   const b=el('button',String(i+1))
   b.type='button'
   b.dataset.state=state(q,a)
   b.setAttribute('aria-label','Question '+(i+1)+', '+state(q,a))
   if(view==='question'&&i===index)b.setAttribute('aria-current','step')
   b.onclick=()=>go(i)
   nav.append(b)
  })
  const score=el('button','Score')
  score.type='button'
  score.onclick=()=>go(index,'score')
  if(view==='score')score.setAttribute('aria-current','step')
  nav.append(score)
  nodes.push(nav,view==='score'?scoreView(qs,a):question(qs[index]||qs[0],a))
  box.replaceChildren(...nodes)
 }
 function question(q,a){
  const wrap=el('div',null,'daily10-question'),chosen=a[q.id],done=chosen!=null,title=el('h3','Question '+(index+1)+' of '+questions().length+' · '+q.question)
  title.id='daily10-q'
  title.tabIndex=-1
  const list=el('div',null,'daily10-options')
  list.setAttribute('role','group')
  list.setAttribute('aria-labelledby','daily10-q')
  q.options.forEach((text,i)=>{
   const b=el('button',letter(i)+'. '+text)
   b.type='button'
   if(done){
    b.setAttribute('aria-disabled','true')
    b.setAttribute('aria-pressed',String(i===chosen))
    if(i===q.answer)b.dataset.state='correct'
    else if(i===chosen)b.dataset.state='missed'
   }
   b.onclick=()=>{
    const now=load()
    if(now[q.id]!=null)return
    now[q.id]=i
    save(now)
    label()
    render()
    box.querySelector('.daily10-feedback')?.focus()
   }
   list.append(b)
  })
  wrap.append(title,list)
  if(done){
   const feedback=el('div',null,'daily10-feedback')
   feedback.tabIndex=-1
   feedback.setAttribute('role','status')
   feedback.append(el('b',chosen===q.answer?'Correct.':'Not quite. The answer is '+letter(q.answer)+'. '+q.options[q.answer]+'.'),el('p',q.explanation),sources(q))
   wrap.append(feedback)
  }
  const target=nextOpen(index,a),move=el('button',done?(target<0?'See your score':'Next question'):'Skip for now'),actions=el('div',null,'daily10-actions')
  move.type='button'
  move.onclick=()=>target<0?go(index,'score'):go(target)
  actions.append(move)
  wrap.append(actions)
  return wrap
 }
 function scoreView(qs,a){
  const wrap=el('div',null,'daily10-score'),right=qs.filter(q=>state(q,a)==='correct').length,open=qs.filter(q=>a[q.id]==null).length,title=el('h3','Score · '+right+' of '+qs.length+' correct')
  title.id='daily10-q'
  title.tabIndex=-1
  wrap.append(title)
  if(open)wrap.append(el('p',open+' still open. Pick a number above to answer it.','meta'))
  const missed=qs.filter(q=>state(q,a)==='missed')
  if(missed.length){
   const list=el('ul')
   for(const q of missed){
    const item=el('li'),again=el('button',q.question)
    again.type='button'
    again.onclick=()=>go(qs.indexOf(q))
    item.append(again,el('p','Answer: '+q.options[q.answer]+'. '+q.explanation,'meta'))
    list.append(item)
   }
   wrap.append(el('h4','Review your misses'),list)
  }else if(open<qs.length)wrap.append(el('p','No misses so far.'))
  return wrap
 }
 async function refresh(){
  let d=null
  try{
   const r=await fetch('/api/daily10',{cache:'no-store',signal:AbortSignal.timeout(5000)})
   if(r.ok)d=await r.json()
  }catch{}
  if(!d||d.enabled!==true){
   if(!data)button.hidden=true
   return
  }
  const changed=!data||d.stale!==data.stale||d.set?.day!==data.set?.day||d.set?.revision!==data.set?.revision||JSON.stringify(d.documents)!==JSON.stringify(data.documents)
  data=d
  key=d.set?'mainworks.daily10:'+location.host+':'+d.set.day+':'+d.set.revision:''
  button.hidden=false
  label()
  if(changed&&!box.hidden){index=0;view='question';render()}
 }
 function mount(){
  const header=document.querySelector('body>header')||document.querySelector('header')
  if(!header||button)return
  const style=el('style',css)
  style.id='daily10-style'
  document.head.append(style)
  const help=header.querySelector('.help-link')
  button=el('button','Daily 10','daily10-link')
  button.id='daily10-link'
  button.type='button'
  button.hidden=true
  button.setAttribute('aria-expanded','false')
  button.setAttribute('aria-controls','daily10')
  button.onclick=()=>box.hidden?show():hide()
  // Beside the guide link where the page has one, else at the end of the header.
  if(help)help.before(button)
  else header.append(button)
  box=el('section',null,'panel daily10')
  box.id='daily10'
  box.hidden=true
  box.setAttribute('aria-label','Daily 10')
  box.addEventListener('keydown',e=>{if(e.key==='Escape')hide()})
  header.after(box)
  refresh()
  setInterval(()=>{if(!document.hidden)refresh()},300000)
 }
 if(document.readyState==='loading')document.addEventListener('DOMContentLoaded',mount)
 else mount()
})()
