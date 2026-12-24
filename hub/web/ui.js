const $=q=>document.querySelector(q), dlg=$('#dialog'), names={tg:'Telegram',x:'X',li:'LinkedIn',ig:'Instagram'}
let data,page=location.hash.startsWith('#study')?6:location.hash==='#settings'?5:0,timer,files=[],previous='',busy=false
const pages=['Обзор','Исследования','Instagram','Архив','Сервисы','Настройки','viblearn']
const states={review:'На проверке',scheduled:'Запланировано',sending:'Отправка',test:'Репетиция',posted:'Опубликовано',rejected:'Отложено',unknown:'Проверьте профиль',checked:'Проверено вручную',exported:'Выгружено'}
const esc=s=>String(s??'').replaceAll('&','&amp;').replaceAll('<','&lt;').replaceAll('>','&gt;').replaceAll('"','&quot;')
const btn=(a,t,c='',id='')=>`<button type="button" class="${c}" data-a="${a}" data-id="${id}">${t}</button>`
const fmt=t=>new Date(t*1000).toLocaleString('ru',{dateStyle:'short',timeStyle:'short'})
function toast(t){clearTimeout(timer);let el=$('#toast');(dlg.open?dlg:document.body).append(el);el.textContent=t;el.hidden=false;timer=setTimeout(()=>{el.hidden=true;document.body.append(el)},4400)}
function close(){current=null;shared=[];files=[];document.body.append($('#toast'));dlg.close();dlg.replaceChildren()}
function hasChanges(){
 return !!current && (JSON.stringify(files)!==JSON.stringify(current.data.files||[]) ||
  [...dlg.querySelectorAll('textarea')].some(t=>t.value!==t.defaultValue))
}
function updateEditor(){
 const zip=$('#zip')
 if(!zip)return
 const dirty=hasChanges()
 if(dirty)zip.removeAttribute('href')
 else zip.href='/export/'+current.id+'?rev='+current.rev
 zip.setAttribute('aria-disabled',String(dirty))
 $('#revision').textContent=dirty?'Не сохранено · сохраните изменения для ZIP':'Версия '+current.rev
 const save=dlg.querySelector('[data-a=save]')
 if(save)save.disabled=!dirty
}
function requestClose(){
 if(!busy && (!(hasChanges()||modifiedSettings())||confirm('Закрыть без сохранения правок?')))close()
}
dlg.oninput=updateEditor
dlg.oncancel=e=>{e.preventDefault();requestClose()}
window.addEventListener('beforeunload',e=>{
 if(hasChanges()||suspended||modifiedSettings()){e.preventDefault();e.returnValue=''}
})
let suspended=false,sequence=0,listPage=1
const sections=['active','research','media','archive']
let requestedPost=Number(location.hash.match(/^#post-(\d+)$/)?.[1])

async function api(url,body){
 let r=await fetch('/'+url,body?{method:'POST',headers:{'X-Home':'1','Content-Type':'application/json'},body:JSON.stringify(body)}:{})
 if(url==="connections"&&body){
  if(r.status===401){
   const session=await fetch('/connections')
   if(session.ok)throw Error('Неверный пароль подтверждения. Повторите ввод.')
  }
  if(r.status===422){
   const {field}=await r.json()
   const input=Array.from(dlg.querySelectorAll('[data-setting]')).find(el=>el.dataset.setting===field)
   input?.focus()
   throw Error('Проверьте поле «'+(settingLabels[field]||'Параметры подключения')+'»')
  }
  if(r.status===409)throw Error('Идёт отправка. Повторите после её завершения.')
  if(r.status===503)throw Error('Не удалось записать настройки. Проверьте права на /data.')
 }
 if(r.status===401){
 if(hasChanges()){dlg.close();suspended=true}
 else if(!suspended)close()
 $('#login').hidden=false;$('#shell').hidden=true;data=null;throw Error(url==='login'?'Неверный пароль':suspended?'Войдите снова, чтобы продолжить правку':'')}
 if(r.status===409)throw Error('Материал изменился. Правки сохранены в этом окне. Скопируйте текст перед повторным открытием.')
 if(r.status===403&&url==='connections')throw Error('На сервере укажите PUBLIC_URL, совпадающий с HTTPS-адресом Studio')
 if(!r.ok)throw Error(r.status===429?'Слишком много попыток. Подождите минуту.':'Проверьте поля и срок. Если версия изменилась, откройте карточку заново.')
 return r.json()
}
async function refresh(force=false,success=''){
 const ticket=++sequence
 const section=sections[page]||'summary'
 try{
  const d=await api('state?section='+section+'&page='+listPage)
  if(ticket!==sequence||(!force&&dlg.open))return
  const snapshot=JSON.stringify(d)
  if(!force&&previous===snapshot)return
  const focus=document.activeElement
  const restore=focus.dataset.a ? [focus.dataset.a,focus.dataset.id] : null
  data=d;listPage=d.page;previous=snapshot
  $('#login').hidden=true;$('#shell').hidden=false
  render()
  if(restore)Array.from(document.querySelectorAll('[data-a]')).find(el=>
    el.dataset.a===restore[0]&&el.dataset.id===restore[1])?.focus({preventScroll:true})
  if(suspended){
   suspended=false;dlg.showModal();updateEditor()
   toast('Правки восстановлены. При конфликте версии скопируйте текст перед закрытием.')
  }else if(requestedPost){
   const id=requestedPost;requestedPost=null
   history.replaceState(null,'',location.pathname)
   const result=await api('state?id='+id)
   if(ticket!==sequence||dlg.open)return
   if(result.posts.length)openPost(id,result.posts[0])
   else toast('Материал больше недоступен')
  }else if(success)toast(success)
  return true
 }catch(e){
  if(ticket!==sequence||!force)return
  if(success&&data)toast(success+' · список не обновился. Обновите страницу.')
  else if(e.message)toast(e.message)
 }
}
$('#login').onsubmit=async e=>{e.preventDefault();try{await api('login',{password:$('#password').value});$('#password').value='';await refresh(true)}catch(err){toast(err.message)}}
$('#exit').onclick=async()=>{await api('logout',{});location.reload()}
function media(f,full=false){return f.endsWith('.mp4')?`<video ${full?'controls':'muted'} playsinline preload="metadata" class="cover" src="/media/${f}"></video>`:`<img loading="lazy" class="cover" src="/media/${f}" alt="Обработанный кадр">`}
function card(p){
 let d=p.data
 return `<article><div class="row"><small>${p.kind==='media'?'Instagram':'Исследования'} · №${p.id}</small><span class="badge ${p.state==='unknown'?'warn':''}">${states[p.state]}</span></div>
 ${d.files?media(d.files[0]):''}<h3>${esc(d.title)}</h3><p>${esc(d.ig||d.tg)}</p>
 <footer class="row"><small>${p.state==='scheduled'?fmt(p.due):d.files?d.files.length+' медиа':'TG · X · LinkedIn'}</small>${btn('open',p.state==='review'?'Проверить →':'Открыть','soft',p.id)}</footer></article>`
}
const days=['Выкл.','Пн','Вт','Ср','Чт','Пт','Сб','Вс']
const schedule=k=>days[data[k][0]]+(data[k][0]?' · '+String(data[k][1]).padStart(2,'0')+':00':'')
function services(){return data.links.map(([n,u])=>`<div class="row line"><a target="_blank" rel="noopener noreferrer" href="${esc(u)}">${esc(n)} ↗</a><small class="${data.health[n]?'dot':'muted'}">${Object.hasOwn(data.health,n)?data.health[n]?'● Доступен':'Нет ответа':'Ссылка'}</small></div>`).join('')}
function editLink(n='',u=''){return `<div class="row line"><input placeholder="Сервис" value="${esc(n)}"><input type="url" placeholder="https://…" value="${esc(u)}">${btn('remove','×','plain')}</div>`}
function settings(){return `<h2>Подготовка черновиков</h2><p>Часовой пояс сервера · ${esc(data.zone)}. Время публикации выбирается при согласовании.</p>`+
['research','media'].map(k=>`<label>${k==='media'?'Instagram':'Исследования'}</label><div class="row" id="${k}"><select>${days.map((d,i)=>`<option value="${i}" ${data[k][0]===i?'selected':''}>${d}</option>`).join('')}</select><select>${Array.from({length:24},(_,i)=>`<option value="${i}" ${data[k][1]===i?'selected':''}>${i}:00</option>`).join('')}</select></div>`).join('')+
`<h2>Домашние сервисы</h2><div id="links">${data.links.map(a=>editLink(...a)).join('')}</div><div class="row">${btn('add','+ Сервис','soft')}${btn('settings','Сохранить')}</div><h2>Подключения</h2><p>Здесь показано наличие настроек. Проверка обращается к API сервисов без публикации и генерации. Доступ к профилю не гарантирует право публикации.</p><div class="row">${btn('connect','Настроить')}${btn('diagnose','Проверить','soft')}</div><p></p>${Object.entries({...data.integrations,...data.configured}).map(([k,v])=>`<div class="row line">${esc(names[k]||k)} <small>${v?'Настроено':'Нет данных'} ${esc(data.channels[k])}</small></div>`).join('')}`}
function render(){
 document.title=page===6?'viblearn · Контур':'Контур · Домашняя студия'
 $('nav').innerHTML=[0,6,1,2,3,4,5].map(i=>btn('page',pages[i],page===i?'active':'',i)).join('')
 $('#date').textContent=new Date().toLocaleDateString('ru',{weekday:'long',day:'numeric',month:'long'})
 $('#mode').hidden=page===6
 $('#mode').textContent=data.live?'Публикация включена':'Режим репетиции'
 if(page===6){window.studyView?.();return}
 let all=data.posts, active=all.filter(p=>['review','scheduled','unknown','sending'].includes(p.state))
 let list=page===3?all.filter(p=>!active.includes(p)):page===1?active.filter(p=>p.kind==='research'):page===2?active.filter(p=>p.kind==='media'):active
 let html=`<div class="title"><h1>${page?pages[page]:'Домашняя студия'}</h1>${page<2?btn('idea','+ Идея'):page===2?btn('collect','Собрать из Immich'):page===4?btn('page','Настроить','soft',5):''}</div>`
 if(!page&&data.study)html+='<div class="row line"><div><b>viblearn</b><p>Повторить · '+data.study.due+'　Новых уроков · '+data.study.new+'</p></div>'+btn('page','Открыть viblearn →','soft',6)+'</div>'
 if(page===5)html+=settings()
 else if(page===4)html+='<h2>Быстрый доступ</h2>'+services()
 else{
 if(!page)html+=`<section class="hero"><div><b>${data.counts.review}</b>На проверке</div><div><b>${data.counts.scheduled}</b>В плане</div><div><b>${data.counts.media}</b>Instagram</div>${btn('collect','Собрать из Immich')}</section><h2>Очередь публикаций</h2>`
 if(page===1||page===2)html+=`<p class="padded">Еженедельная подготовка · ${schedule(page===1?'research':'media')} · ${esc(data.zone)}</p>`
 html+=`<div class="grid">${list.map(card).join('')||'<article>Здесь пока нет публикаций.</article>'}</div>`
 if(data.pages>1)html+='<div class="row pager">'+(data.page>1?btn('list','← Назад','soft',data.page-1):'')+'<span>Страница '+data.page+' из '+data.pages+'</span>'+(data.page<data.pages?btn('list','Далее →','soft',data.page+1):'')+'</div>'
 if(page!==3&&data.jobs.length)html+='<h2>Последние задания</h2>'+data.jobs.filter(j=>!page||j.kind===(page===1?'research':'media')).slice(0,6).map(j=>`<div class="row line"><span>${j.kind==='media'?'Instagram':'Исследования'} · №${j.id}</span><small>${esc(({running:(j.kind==='media'&&j.note)||'Подготовка…',queued:'В очереди',done:'Готово'})[j.status]||j.status)}</small>${['done','queued','running'].includes(j.status)?'':btn('retry',j.kind==='media'?'Собрать заново':'Повторить','soft',j.id)}</div>`).join('')
 if(!page)html+='<h2>Домашние сервисы</h2>'+services()
 }
 $('#view').innerHTML=html
}
function modal(title,body){if(dlg.open)close();dlg.innerHTML=`<div class="row"><h2 id="modalTitle">${esc(title)}</h2>${btn('close','Закрыть','plain')}</div>`+body;dlg.setAttribute("aria-labelledby","modalTitle");dlg.showModal();dlg.scrollTop=0}
function shots(){ updateEditor();shared=[]; $('#shots').innerHTML=files.map((f,i)=>`<div>${media(f,true)}<div class="row">${i?btn('left','← Раньше','soft',i):'<small>Обложка</small>'}${files.length>1?btn('drop','Убрать','plain',i):''}</div></div>`).join('')}
let current=null,shared=[]
function openPost(id,post){
 const p=current=post||data.posts.find(a=>a.id===id),d=p.data,edit=p.state==='review'
 files=[...(d.files||[])]
 const keys=d.files?['ig']:['tg','x','li']
 const personal=edit&&files.length&&!data.configured.ig
 modal(d.title,`<p class="padded">${esc(d.check)}</p>${d.source&&/^https:\/\//.test(d.source)?`<a href="${esc(d.source)}" target="_blank" rel="noreferrer">Первоисточник ↗</a>`:''}
 ${files.length?'<div class="shots" id="shots"></div>':''}
 ${keys.map(k=>`<label for="copy-${k}">${names[k]} · ${esc(data.channels[k])}</label><textarea id="copy-${k}" rows="${k==='x'?4:k==='ig'?4:9}" ${edit?'':'readonly'}>${esc(d[k])}</textarea>`).join('')}
 ${d.next?`<details><summary>Следующие темы</summary><p>${esc(d.next)}</p></details>`:''}
 ${personal?'<p>Личный аккаунт · скопируйте подпись и передайте файлы в Instagram. Подтвердите публикацию в самом Instagram.</p>':edit?`<h2>Площадки</h2><div class="row">${keys.map(k=>`<label><input type="checkbox" name="dest" value="${k}" ${data.live&&!data.configured[k]?'disabled':'checked'}> ${names[k]}</label>`).join('')}</div>
 <label for="due">Когда отправить · время устройства</label><input type="datetime-local" id="due"><small>Оставьте пустым для немедленной отправки. ZIP содержит последнюю сохранённую версию.</small>`:`<p>${states[p.state]} ${p.due?fmt(p.due):''} ${esc(Object.entries(p.targets).map(([k,v])=>names[k]+' '+v).join(' · '))}</p>`}
 <div class="savebar"><small id="revision" role="status"></small>${edit?btn('save','Сохранить'):''}</div>
 <footer>${edit?(personal?btn('share','Поделиться')+btn('caption','Копировать подпись','soft'):btn('approve',data.live?'Опубликовать':'Провести репетицию'))+btn('reject','В архив','plain')+(personal?btn('exported','Отметить выгруженным','soft'):''):p.state==='scheduled'?btn('cancel','Отменить отправку','danger'):p.state==='rejected'?btn('restore','Вернуть'):p.state==='unknown'?btn('resolve','Проверено вручную'):''}
 <a class="btn soft" id="zip" download>Скачать ZIP</a></footer>`)
 updateEditor()
 if(files.length){shots();if(!edit)dlg.querySelectorAll('.shots button').forEach(b=>b.remove())}
}
const settingLabels={
 DEEPSEEK_API_KEY:'Ключ DeepSeek',DEEPSEEK_MODEL:'Модель DeepSeek',
 IMMICH_KEY:'Ключ Immich',IMMICH_ALBUM:'ID альбома (необязательно)',SCOPE:'Область поиска без альбома',
 HERMES_KEY:'Ключ Hermes Gateway',HERMES_MODEL:'Модель Gateway',VISION_MODEL:'Модель Ollama',
 ALERT_BOT:'Токен бота уведомлений',ALERT_OWNER:'Числовой ID личного чата',
 TG_PUBLISH_BOT:'Токен бота публикаций',TG_CHANNEL:'Канал · @имя или -100…',
 X_TOKEN:'Пользовательский токен X',X_NAME:'Имя профиля X',
 LI_TOKEN:'Токен LinkedIn',LI_PERSON:'Автор · urn:li:person:…',
 IG_TOKEN:'Токен Instagram',IG_ACCOUNT:'Числовой ID аккаунта'
}
function secureUrl(origin){
 const url=new URL(origin)
 if(url.protocol!=='https:'||url.username||url.password)throw Error('Проверьте PUBLIC_URL')
 return url.origin+'/'+(/^#post-[0-9]+$/.test(location.hash)?location.hash:'#settings')
}
function secureAnchor(origin){
 return '<a class="btn" href="'+esc(secureUrl(origin))+'">Открыть настройки по HTTPS ↗</a>'
}
function settingInput(item){
 const k=item.key,v=esc(item.value),status=item.overridden?'из панели':item.configured?'с сервера':'не задано'
 const attrs='data-setting="'+esc(k)+'" data-original="'+v+'"'
 const input=k==='SCOPE'?
  '<select '+attrs+'><option value="">Как на сервере</option><option value="timeline" '+(v==='timeline'?'selected':'')+'>Вся лента</option><option value="favorites" '+(v==='favorites'?'selected':'')+'>Избранное</option></select>':
  '<input '+attrs+' type="'+(item.secret?'password':'text')+'" autocomplete="'+(item.secret?'new-password':'off')+'" value="'+v+'" placeholder="'+(item.secret&&item.configured?'Сохранено · введите для замены':'')+'">'
 return '<label>'+esc(settingLabels[k]||k)+' <small>'+status+'</small>'+input+'</label>'
}
function connectionForm(info){
 const groups=info.groups
 return '<p>Выберите один сервис. Пустое поле ключа сохраняет прежний секрет. Публикация не запускается.</p>'+
 '<label>Сервис<select id="serviceChoice">'+groups.map((g,i)=>'<option value="'+i+'">'+esc(g.title)+'</option>').join('')+
 '<option value="pair">Hermes → viblearn</option></select></label>'+
 '<label>Пароль Контура для подтверждения<input type="password" id="reauth" autocomplete="current-password"></label>'+
 groups.map((group,i)=>'<fieldset data-group="'+i+'" '+(i?'hidden':'')+'><legend>'+esc(group.title)+'</legend>'+
 (group.hint?'<p>'+esc(group.hint)+'</p>':'')+group.items.map(settingInput).join('')+
 '<footer>'+btn('saveKeys','Сохранить подключение')+
 (group.items.some(item=>item.overridden)?btn('resetKeys','Вернуть настройки сервера','plain'):'')+'</footer></fieldset>').join('')+
 '<fieldset hidden data-group="pair"><legend>Импорт курсов</legend><p>Код действует пять минут. Привязка заменит предыдущий компьютер.</p><footer>'+
 btn('pair','Получить код','soft')+(info.paired?btn('revoke','Отвязать','plain'):'')+'</footer></fieldset>'
}
function modifiedSettings(){
 return [...dlg.querySelectorAll('fieldset:not([hidden]) [data-setting]')].some(e=>e.value.trim()!==e.dataset.original)
}
dlg.addEventListener('change',e=>{
 if(e.target.id!=='serviceChoice')return
 const active=dlg.querySelector('fieldset:not([hidden])')
 if(modifiedSettings()&&!confirm('Переключить сервис без сохранения изменений?')){
  e.target.value=active.dataset.group
  return
 }
 for(const field of active.querySelectorAll('[data-setting]'))field.value=field.dataset.original
 for(const group of dlg.querySelectorAll('[data-group]'))group.hidden=group.dataset.group!==e.target.value
})
document.addEventListener('click',async e=>{
 const b=e.target.closest('[data-a]');if(!b||busy)return
 const a=b.dataset.a,id=Number(b.dataset.id)
 if(a==='connect'){
  busy=true
  try{
   if(location.protocol!=='https:'||data.publicUrl && new URL(data.publicUrl).origin!==location.origin){
    const entry=await api("entry")
    if(!entry.origin)return toast("Задайте PUBLIC_URL на сервере для защищённого входа")
    modal("Защищённое подключение",secureAnchor(entry.origin))
   }else{
    const info=await api("connections")
    modal("Подключения",connectionForm(info))
   }
  }catch(err){if(err.message)toast(err.message)}
  finally{busy=false}
  return
 }
 if(['diagnose','saveKeys','resetKeys','pair','revoke'].includes(a)){
 busy=true
 try{
 if(a==='diagnose'){
 modal('Проверка подключений','<p>Запрашиваю сервисы…</p><div id="probe"></div>')
 const el=$('#probe'),result=await api('diagnose',{})
 if(el.isConnected)el.parentElement.querySelector('p').textContent='Результаты проверки'
 el.innerHTML=Object.entries(result).map(([k,v])=>`<div class="row line">${esc(k)}<small>${esc(v)}</small></div>`).join('')
 return}
 const password=$('#reauth').value
 if(!password){$('#reauth').focus();return toast('Введите пароль Контура')}
 if(a==='revoke'&&!confirm('Отключить компьютер от импорта курсов?'))return
 const values={}
 if(a==='saveKeys'||a==='resetKeys'){
  const group=b.closest('fieldset')
  const reset=a==='resetKeys'
  if(reset&&!confirm('Вернуть настройки «'+group.querySelector('legend').textContent+'» к значениям сервера?'))return
  for(const field of group.querySelectorAll('[data-setting]')){
   const key=field.dataset.setting
   if(reset)values[key]=null
   else if(field.value.trim() && (field.type==='password'||field.value!==field.dataset.original))values[key]=field.value.trim()
   else if(!field.value.trim() && field.dataset.original)values[key]=null
  }
  if(!Object.keys(values).length)return toast('Введите новые значения')
 }
 const r=await api('connections',{action:a,password,values})
 if(r.code)modal('Привязка на 5 минут',`<p>На компьютере Hermes из папки проекта запустите</p><code>python3 hermes/connect.py ${esc(location.origin)}</code><p>Введите код только в терминале</p><input readonly value="${esc(r.code)}">`)
 else{
  close()
  await refresh(true,a==='revoke'?'Компьютер отвязан':'Подключение сохранено. Нажмите «Проверить» для диагностики.')
 }
 }catch(err){if(a==='diagnose'&&$('#probe'))$('#probe').parentElement.querySelector('p').textContent='Проверка не завершена';toast(err.message||'Проверьте пароль Контура')}
 finally{busy=false}
 return}
 if(a==='caption'){
 try{await navigator.clipboard.writeText($('#copy-ig').value);toast('Подпись скопирована')}
 catch{$('#copy-ig').select();toast('Скопируйте выделенную подпись')}
 return}
 if(a==='share'){
 if(!navigator.canShare||!navigator.share)return toast('Используйте HTTPS на телефоне или сохраните ZIP')
 try{
 if(!shared.length){
 busy=true;b.textContent='Подготовка…'
 shared=await Promise.all(files.map(async(f,i)=>{
 const r=await fetch('/media/'+f);if(!r.ok)throw Error()
 const blob=await r.blob();return new File([blob],String(i+1)+f.slice(-4),{type:blob.type})
 }))
 b.textContent='Передать в Instagram'
 }
 if(!navigator.canShare({files:shared}))return toast('Устройство не поддерживает эти файлы. Сохраните ZIP')
 if(navigator.userActivation&&!navigator.userActivation.isActive)return toast('Файлы готовы. Нажмите ещё раз')
 await navigator.share({files:shared})
 }catch(err){if(err.name!=='AbortError')toast('Передача недоступна. Сохраните ZIP')}
 finally{busy=false;b.textContent='Поделиться'}
 return}
 if(a==='page'||a==='list'){
  const oldPage=page,oldList=listPage
  if(a==='page'){page=id;listPage=1}else listPage=id
  busy=true
  try{
   if(await refresh(true)){
    history.replaceState(null,'',page===6?'#study':page===5?'#settings':'/')
    window.scrollTo(0,0)
   }else{page=oldPage;listPage=oldList}
  }finally{busy=false}
  return
 }
 if(a==='close')return requestClose()
 if(['exported','reject'].includes(a)&&hasChanges())return toast('Сначала сохраните изменения')
 if(a==='exported'&&!confirm('Файлы уже переданы? Вернуть материал на проверку будет нельзя.'))return
 if(a==='open')return openPost(id)
 if(a==='left'){[files[id],files[id-1]]=[files[id-1],files[id]];return shots()}
 if(a==='drop'){files.splice(id,1);return shots()}
 if(a==='add')return $('#links').insertAdjacentHTML('beforeend',editLink())
 if(a==='remove')return b.parentNode.remove()
 if(a==='idea')return modal('Новая идея',`<label for="type">Рубрика</label><select id="type"><option value="/paper">Научная статья</option><option value="/project">Мой проект</option><option value="/win">Достижение</option></select><label for="note">Материал</label><textarea rows="7" maxlength="6900" id="note" placeholder="Ссылка на статью или заметка. Оставьте пустым для поиска свежей работы."></textarea><footer>${btn('create','Подготовить черновик')}</footer>`)
 let req={action:a,id}
 if(a==='settings'){
 for(const k of ['research','media'])req[k]=Array.from(document.querySelectorAll('#'+k+' select'),s=>Number(s.value))
 req.links=Array.from(document.querySelectorAll('#links .line'),row=>Array.from(row.querySelectorAll('input'),i=>i.value.trim()))
 }else if(a==='collect'||a==='create'){
 let note=''
 if(a==='create'){
 let raw=$('#note').value.trim()
 if(!raw&&$('#type').value!=='/paper')return toast('Укажите подтверждённые факты')
 if(raw)note=$('#type').value+' '+raw
 }
 req={action:'generate',kind:a==='create'?'research':'media',note}
 }else if(a!=='retry'){
 if(!dlg.open||!current)return
 req.id=current.id;req.rev=current.rev
 if(a==='save'||a==='approve'){
 req.copy=Object.fromEntries(Array.from(dlg.querySelectorAll('textarea'),t=>[t.id.slice(5),t.value]));req.files=files
 if(a==='approve'){
 req.targets=Array.from(dlg.querySelectorAll('input:checked'),i=>i.value)
 if(!req.targets.length)return toast('Выберите подключённую площадку')
 req.due=$('#due').value?new Date($('#due').value).getTime()/1000:null
 if(data.live&&!confirm('Опубликовать в '+req.targets.map(k=>names[k]).join(', ')+' · '+(req.due?fmt(req.due):'сейчас')+'?'))return
 }}
 }
 busy=true
 try{
  dlg.inert=true
  await api('action',req)
  dlg.inert=false
  close()
  const fresh=await refresh(true,req.action==='generate'?'Задание в очереди':'Готово')
  if(a==='save'&&fresh){
   let post=data.posts.find(p=>p.id===req.id)
   if(!post){
    try{post=(await api('state?id='+req.id)).posts[0]}
    catch{if(data)toast('Сохранено · откройте материал повторно');return}
   }
   if(post?.rev===req.rev+1){
    openPost(req.id)
    toast('Сохранено · ZIP обновлён')
   }else toast('Сохранено · версия уже изменилась, проверьте материал')
  }
 }
 catch(err){if(err.message)toast(err.message)}
 finally{busy=false;dlg.inert=false}
})
async function startStudio(){
 if(location.protocol==='http:'){
  try{
   const entry=await api('entry')
   if(entry.origin){
    $('#secureEntry').hidden=false
    $('#secureLink').href=secureUrl(entry.origin)
    return
   }
  }catch{
   $('#secureEntry').hidden=false
   $('#secureEntry p').textContent='Не удалось проверить адрес входа. Обновите страницу.'
   $('#secureLink').hidden=true
   return
  }
 }
 await refresh(true)
}
startStudio()
setInterval(()=>{if(data&&!busy&&!dlg.open&&page!==6&&page!==5&&!document.hidden)refresh()},6000)
