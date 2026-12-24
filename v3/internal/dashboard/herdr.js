;(()=>{
 const tab=document.getElementById('agents'),freeze=document.getElementById('pause')
 if(!tab)return
 function el(tag,text,cls){
  const node=document.createElement(tag)
  if(text!=null)node.textContent=text
  if(cls)node.className=cls
  return node
 }
 const root=document.getElementById('herdr-live')||el('section')
 root.id='herdr-live'
 root.hidden=true
 if(!root.parentNode)tab.prepend(root)
 const grid=el('div',null,'herdr-grid'),notice=el('p')
 notice.role='status'
 root.replaceChildren(el('h2','Herdr · Project sessions'),notice,grid)
 const cards=new Map()
 let timer,controller,busy=false,again=false,disabled=false,sending=false
 const visible=()=>!disabled&&!document.hidden&&!tab.hidden&&freeze?.textContent!=='Resume display'
 function close(card){
  card.open=false
  card.screen.textContent=''
  card.screen.hidden=card.full.hidden=card.form.hidden=true
  card.input.value=''
  card.toggle.textContent='Open preview'
  card.toggle.setAttribute('aria-expanded','false')
  if(card.modal.open)card.modal.close()
 }
 function makeCard(name){
  const box=el('div',null,'herdr-card'),state=el('span'),toggle=el('button','Open preview')
  const screen=el('pre'),full=el('button','Fullscreen'),modal=el('dialog'),back=el('button','Close fullscreen')
  const form=el('form'),input=el('input'),send=el('button','Send prompt'),result=el('p')
  const card={box,state,toggle,screen,full,modal,form,input,send,result,open:false}
  screen.tabIndex=0
  screen.setAttribute('aria-label',name+' visible terminal')
  toggle.setAttribute('aria-label','Toggle private preview for '+name)
  modal.setAttribute('aria-label',name+' terminal preview')
  modal.append(back,el('strong',name))
  back.onclick=()=>modal.close()
  modal.onclose=()=>{
   box.insertBefore(screen,form)
   if(card.open)full.focus()
  }
  full.onclick=()=>{
   modal.append(screen)
   modal.showModal()
   back.focus()
  }
  toggle.onclick=()=>{
   if(card.open){close(card);return}
   card.open=true
   toggle.textContent='Close preview'
   toggle.setAttribute('aria-expanded','true')
   screen.hidden=full.hidden=false
   screen.textContent='Reading visible lines…'
   refresh()
  }
  input.required=true
  input.maxLength=2048
  input.autocomplete='off'
  input.placeholder='One-line prompt'
  input.setAttribute('aria-label','Private prompt for '+name)
  result.role='status'
  form.append(input,send)
  form.onsubmit=async event=>{
   event.preventDefault()
   if(!visible()||sending||!card.open||!card.prompt||!input.value.trim())return
   sending=true
   send.disabled=input.disabled=true
   result.textContent='Sending…'
   clearTimeout(timer)
   controller?.abort()
   try{
    const response=await request('/prompt',{handle:card.handle,text:input.value},AbortSignal.timeout(8000))
    if(!response?.ok)throw Error()
    input.value=''
    result.textContent='Prompt sent.'
   }catch{result.textContent='Delivery unconfirmed. Check the session before retrying.'}
   finally{sending=false;send.disabled=input.disabled=false;refresh()}
  }
  box.append(el('strong',name),state,toggle,full,screen,form,result,modal)
  close(card)
  grid.append(box)
  cards.set(name,card)
  return card
 }
 async function request(path,body,signal){
  const options={cache:'no-store',signal,redirect:'error'}
  if(body)Object.assign(options,{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify(body)})
  const response=await fetch('/api/herdr'+path,options)
  if(response.status===204)return null
  if(!response.ok)throw Error()
  return response.json()
 }
 async function refresh(){
  clearTimeout(timer)
  if(!visible()||sending)return
  if(busy){again=true;return}
  busy=true
  again=false
  controller=new AbortController()
  const signal=controller.signal
  const timeout=()=>AbortSignal.any([signal,AbortSignal.timeout(8000)])
  try{
   const rows=await request('',null,timeout())
   if(signal.aborted||!visible())return
   if(!rows?.length){disabled=true;root.hidden=true;return}
   root.hidden=false
   notice.textContent=''
   for(const [name,card] of cards)if(!rows.some(row=>row.name===name)){
    close(card);card.box.remove();cards.delete(name)
   }
   for(const row of rows){
    const card=cards.get(row.name)||makeCard(row.name)
    if(card.handle!==row.handle)close(card)
    card.handle=row.handle
    card.prompt=row.prompt===true
    card.state.textContent=row.state.replaceAll('_',' ')
    card.toggle.hidden=!row.handle
    card.form.hidden=!card.open||!card.prompt
   }
   for(const card of cards.values()){
    if(signal.aborted||!visible())return
    if(!card.open)continue
    try{
     const data=await request('/preview',{handle:card.handle},timeout())
     if(card.open&&!signal.aborted&&visible()){
      card.screen.textContent=data.text
      card.form.hidden=!card.prompt
     }
    }catch{
     if(!signal.aborted){close(card);card.result.textContent='Preview unavailable.'}
    }
   }
  }catch{
   if(!signal.aborted){
    for(const card of cards.values()){close(card);card.toggle.hidden=true;card.state.textContent='unavailable'}
    notice.textContent='Session status unavailable.'
   }
  }finally{
   busy=false
   controller=null
   if(visible()&&!sending)timer=setTimeout(refresh,again?0:5000)
  }
 }
 function visibility(){
  if(visible()){refresh();return}
  clearTimeout(timer)
  controller?.abort()
  if(document.hidden||tab.hidden)for(const card of cards.values())close(card)
 }
 document.addEventListener('visibilitychange',visibility)
 new MutationObserver(visibility).observe(tab,{attributes:true,attributeFilter:['hidden']})
 if(freeze)new MutationObserver(visibility).observe(freeze,{childList:true})
 visibility()
})()
