// Shared header. Shows the public project label beside Mainworks and opens a
// read-only Agent setup view. Counts describe the project file, not who is
// available. Aliases, registry data and health stay with mw agents.
;(()=>{
 let data=null,reading=null
 function el(tag,text,cls){
  const n=document.createElement(tag)
  if(cls)n.className=cls
  if(text!=null)n.textContent=text
  return n
 }
 function read(){
  if(!reading)reading=fetch('/api/project',{cache:'no-store',signal:AbortSignal.timeout(5000)})
   .then(r=>{if(!r.ok)throw Error('unavailable');return r.json()})
   .then(d=>(data=d))
   .catch(()=>null)
   .finally(()=>{reading=null})
  return reading
 }
 const pool=n=>n>0?n+' account'+(n===1?'':'s')+' configured':'None configured'
 function render(box,d,loading){
  box.replaceChildren()
  if(!d){
   box.append(el('p',loading?'Reading the project configuration\u2026':'Agent setup unavailable. Reload to try again.',loading?'meta':'warn'))
   return
  }
  box.append(el('p','Pools listed in the project file. Counts describe configuration, not which accounts are available now.'))
  const list=el('dl')
  for(const [term,value,setting] of [['Builder pool',pool(d.builders),'BuilderAccounts'],['Reviewer pool',pool(d.reviewers),'ReviewAccounts'],['Shared registry',d.registry?'Configured':'Not configured','Registry']]){
   const def=el('dd',value+' \u00b7 ')
   def.append(el('code',setting))
   list.append(el('dt',term),def)
  }
  const next=el('p','Run ')
  next.append(el('code','mw agents'),' on the Coordinator for aliases, health records and active work. Run ',el('code','mw attention'),' for account waits and parked items. Keep that output private.')
  box.append(list,next)
  if(!d.builders&&!d.reviewers)box.append(el('p','Without pools, the Builder and Code Reviewer commands use the project\u2019s single identity.','meta'))
  box.append(el('p','Read only. Change these settings in the project file.','meta'))
 }
 function mount(){
  const brand=document.querySelector('header .brand'),help=document.querySelector('header .help-link')
  if(!brand||!help||document.getElementById('agent-setup'))return
  const name=el('span','','project-name')
  name.id='project-name'
  name.title='Active project'
  const line=brand.querySelector('.brand-line')||brand,text=brand.querySelector('.brand-text')||brand
  line.append(name)
  const engine=el('span','','engine-version')
  engine.id='engine-version'
  text.append(engine)
  const open=el('button','Agents','agents-link')
  open.type='button'
  open.setAttribute('aria-haspopup','dialog')
  open.setAttribute('aria-controls','agent-setup')
  const view=el('dialog',null,'agent-setup')
  view.id='agent-setup'
  view.setAttribute('aria-labelledby','agent-setup-title')
  const title=el('h2','Agent setup')
  title.id='agent-setup-title'
  const body=el('div')
  const close=el('button','Close','agents-close')
  close.type='button'
  close.onclick=()=>view.close()
  view.append(title,body,close)
  view.addEventListener('close',()=>open.focus())
  open.onclick=async()=>{
   render(body,data,true)
   if(!view.open)view.showModal()
   if(!data)render(body,await read(),false)
  }
  help.before(open)
  document.body.append(view)
  read().then(d=>{name.textContent=d?.name||'Project'})
  fetch('/api/version',{cache:'no-store',signal:AbortSignal.timeout(5000)}).then(r=>r.ok?r.json():null).catch(()=>null).then(v=>showVersion(engine,v))
 }
 // Version, short revision and last update of the running process. The
 // server reads install metadata once at startup and never sends paths.
 function showVersion(box,v){
  if(!v||typeof v.version!=='string'||!/^[0-9A-Za-z.+-]{1,40}$/.test(v.version)){box.textContent='Version unknown';box.title='Version information unavailable';return}
  const rev=/^[0-9a-f]{7,64}$/.test(v.revision||'')?v.revision.slice(0,7):''
  const at=Date.parse(v.updated),known=!Number.isNaN(at)&&['activated','binary'].includes(v.updated_source)
  const source=known?v.updated_source:'unknown',day=new Date(at)
  const short=known?day.toLocaleString(undefined,{month:'short',day:'numeric',hour:'numeric',minute:'2-digit'}):'',full=known?day.toLocaleString(undefined,{dateStyle:'medium',timeStyle:'short'}):''
  box.textContent=['v'+v.version,rev,{activated:'Updated '+short,binary:'Binary date '+short,unknown:'Update unknown'}[source]].filter(Boolean).join(' \u00b7 ')
  box.title=['Mainworks '+v.version,rev?'Revision '+v.revision:'Revision unknown',{activated:'Release activated '+full+' local time',binary:'Binary file date '+full+', not a confirmed update',unknown:'Last update unknown'}[source]].join('. ')
 }
 if(document.readyState==='loading')document.addEventListener('DOMContentLoaded',mount)
 else mount()
})()
