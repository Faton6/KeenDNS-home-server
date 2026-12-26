if (window.top === window.self) {
  document.body.textContent='Откройте чат на доске Homarr'
} else {
  const el=id=>document.getElementById(id)
  const chats=el('chats'), profile=el('profile'), log=el('messages'), input=el('prompt'), button=el('send')
  const status=text=>el('status').textContent=text
  const notice='DeepSeek · Не отправляйте приватные данные и ключи'
  let controller,thread='',seq=0
  function line(text,me=false){
    const row=document.createElement('article')
    row.textContent=text
    if(me)row.className='me'
    log.append(row)
    log.scrollTop=log.scrollHeight
    return row
  }
  async function post(url,body,signal){
    const r=await fetch(url,{method:'POST',headers:{'X-Home-Chat':'1','Content-Type':'application/json'},body:JSON.stringify(body),signal})
    if(!r.ok)throw Error('request')
    return r
  }
  async function read(id){
    const n=++seq
    button.disabled=true
    try{
      const data=await (await post('/history?thread='+encodeURIComponent(id),{})).json()
      if(n!==seq)return
      thread=id
      chats.replaceChildren(new Option('Новый диалог',''),...data.chats.map(c=>new Option((c.profile?'['+c.profile+'] ':'')+c.title,c.thread)))
      chats.value=id
      if(id&&data.turns.length&&data.turns[data.turns.length-1].profile)profile.value=data.turns[data.turns.length-1].profile
      log.replaceChildren()
      for(const row of data.turns){line(row.question,true);line(row.reply)}
      if(!data.turns.length)line('Чем помочь?')
      status(notice)
      button.disabled=false
    }catch{status('Проверьте вход в Homarr и обновите доску')}
  }
  chats.onchange=()=>read(chats.value)
  el('fresh').onclick=()=>read('')
  button.onclick=async()=>{
    if(controller){controller.abort();return}
    const text=input.value.trim()
    if(!text)return
    controller=new AbortController()
    chats.disabled=el('fresh').disabled=profile.disabled=true
    button.textContent='Стоп'
    line(text,true);input.value=''
    const reply=line('')
    status('Hermes отвечает…')
    let done=false
    try{
      const response=await post('/send',{text,thread,profile:profile.value},controller.signal)
      let pending=''
      for await(const data of response.body.pipeThrough(new TextDecoderStream())){
        const lines=(pending+data).split('\n')
        pending=lines.pop()
        for(const entry of lines){
          if(!entry)continue
          const part=JSON.parse(entry)
          if(part.error)throw Error()
          if(part.chunk){reply.textContent+=part.chunk;log.scrollTop=log.scrollHeight}
          if(part.thread){done=true;thread=part.thread}
        }
      }
      if(!done)throw Error()
      await read(thread)
    }catch{
      status(controller.signal.aborted?'Чтение остановлено. Проверьте состояние агента.':'Ответ прерван. Проверьте подключение и повторите.')
      if(!input.value)input.value=text
    }finally{
      controller=null;button.textContent='Отправить'
      chats.disabled=el('fresh').disabled=profile.disabled=false
    }
  }
  read('')
}
