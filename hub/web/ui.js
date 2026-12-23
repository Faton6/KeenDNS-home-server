const $=q=>document.querySelector(q), dlg=$('#dialog'), names={tg:'Telegram',x:'X',li:'LinkedIn',ig:'Instagram'}
let data,page=location.hash.startsWith('#study')?6:0,timer,files=[],previous='',busy=false
const pages=['Обзор','Исследования','Instagram','Архив','Сервисы','Настройки','viblearn']
const states={review:'На проверке',scheduled:'Запланировано',sending:'Отправка',test:'Репетиция',posted:'Опубликовано',rejected:'Отклонено',unknown:'Проверьте профиль',checked:'Проверено вручную',exported:'Выгружено'}
const esc=s=>String(s??'').replaceAll('&','&amp;').replaceAll('<','&lt;').replaceAll('>','&gt;').replaceAll('"','&quot;')
const btn=(a,t,c='',id='')=>`<button type="button" class="${c}" data-a="${a}" data-id="${id}">${t}</button>`
const fmt=t=>new Date(t*1000).toLocaleString('ru',{dateStyle:'short',timeStyle:'short'})
function toast(t){clearTimeout(timer);let el=$('#toast');(dlg.open?dlg:document.body).append(el);el.textContent=t;el.hidden=false;timer=setTimeout(()=>{el.hidden=true;document.body.append(el)},4400)}
function close(){document.body.append($('#toast'));dlg.close();dlg.replaceChildren()}
dlg.oncancel=e=>{e.preventDefault();close()}
async function api(url,body){
 let r=await fetch('/'+url,body?{method:'POST',headers:{'X-Home':'1','Content-Type':'application/json'},body:JSON.stringify(body)}:{})
 if(r.status===401){close();$('#login').hidden=false;$('#shell').hidden=true;data=null;throw Error(url==='login'?'Неверный пароль':'')}
 if(r.status===403&&url==='connections')throw Error('На сервере укажите PUBLIC_URL, совпадающий с HTTPS-адресом Studio')
 if(!r.ok)throw Error(r.status===429?'Слишком много попыток. Подождите минуту.':'Проверьте поля и срок. Если версия изменилась, откройте карточку заново.')
 return r.json()
}
async function refresh(force=false){
 try{let d=await api('state'),s=JSON.stringify(d)
 if(!force&&previous===s)return
 data=d;previous=s;$('#login').hidden=true;$('#shell').hidden=false;render()
 }catch(e){if(e.message&&force)toast(e.message)}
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
`<h2>Домашние сервисы</h2><div id="links">${data.links.map(a=>editLink(...a)).join('')}</div><div class="row">${btn('add','+ Сервис','soft')}${btn('settings','Сохранить')}</div><h2>Подключения</h2><p>Проверка не запускает генерацию и не отправляет сообщения. Ниже показано наличие настроек.</p><div class="row">${btn('connect','Настроить')}${btn('diagnose','Проверить','soft')}</div><p></p>${Object.entries({...data.integrations,...data.configured}).map(([k,v])=>`<div class="row line">${esc(names[k]||k)} <small>${v?'Настроено':'Нет данных'} ${esc(data.channels[k])}</small></div>`).join('')}`}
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
 if(!page)html+=`<section class="hero"><div><b>${active.filter(p=>p.state==='review').length}</b>На проверке</div><div><b>${active.filter(p=>p.state==='scheduled').length}</b>В плане</div><div><b>${active.filter(p=>p.kind==='media').length}</b>Instagram</div>${btn('collect','Собрать из Immich')}</section><h2>Очередь публикаций</h2>`
 if(page===1||page===2)html+=`<p class="padded">Еженедельная подготовка · ${schedule(page===1?'research':'media')} · ${esc(data.zone)}</p>`
 html+=`<div class="grid">${list.map(card).join('')||'<article>Здесь пока нет публикаций.</article>'}</div>`
 if(page!==3&&data.jobs.length)html+='<h2>Последние задания</h2>'+data.jobs.filter(j=>!page||j.kind===(page===1?'research':'media')).slice(0,6).map(j=>`<div class="row line"><span>${j.kind==='media'?'Instagram':'Исследования'} · №${j.id}</span><small>${esc(({running:(j.kind==='media'&&j.note)||'Подготовка…',queued:'В очереди',done:'Готово'})[j.status]||j.status)}</small>${['done','queued','running'].includes(j.status)?'':btn('retry','Повторить','soft',j.id)}</div>`).join('')
 if(!page)html+='<h2>Домашние сервисы</h2>'+services()
 }
 $('#view').innerHTML=html
}
function modal(title,body){if(dlg.open)close();dlg.innerHTML=`<div class="row"><h2>${esc(title)}</h2>${btn('close','Закрыть','plain')}</div>`+body;dlg.showModal();dlg.scrollTop=0}
function shots(){ shared=[]; $('#shots').innerHTML=files.map((f,i)=>`<div>${media(f,true)}<div class="row">${i?btn('left','← Раньше','soft',i):'<small>Обложка</small>'}${files.length>1?btn('drop','Убрать','plain',i):''}</div></div>`).join('')}
let current,shared=[]
function openPost(id){
 const p=current=data.posts.find(a=>a.id===id),d=p.data,edit=p.state==='review'
 files=[...(d.files||[])]
 const keys=d.files?['ig']:['tg','x','li']
 const personal=files.length&&!data.configured.ig
 modal(d.title,`<p class="padded">${esc(d.check)}</p>${d.source&&/^https:\/\//.test(d.source)?`<a href="${esc(d.source)}" target="_blank" rel="noreferrer">Первоисточник ↗</a>`:''}
 ${files.length?'<div class="shots" id="shots"></div>':''}
 ${keys.map(k=>`<label>${names[k]} · ${esc(data.channels[k])}</label><textarea id="copy-${k}" rows="${k==='x'?4:k==='ig'?4:9}" ${edit?'':'readonly'}>${esc(d[k])}</textarea>`).join('')}
 ${d.next?`<details><summary>Следующие темы</summary><p>${esc(d.next)}</p></details>`:''}
 ${personal?'<p>Личный аккаунт · скопируйте подпись и передайте файлы в Instagram. Подтвердите публикацию в самом Instagram.</p>':edit?`<h2>Площадки</h2><div class="row">${keys.map(k=>`<label><input type="checkbox" name="dest" value="${k}" ${data.live&&!data.configured[k]?'disabled':'checked'}> ${names[k]}</label>`).join('')}</div>
 <label>Когда отправить · время устройства</label><input type="datetime-local" id="due"><small>Оставьте пустым для немедленной отправки. ZIP содержит последнюю сохранённую версию.</small>`:`<p>${states[p.state]} ${p.due?fmt(p.due):''} ${esc(Object.entries(p.targets).map(([k,v])=>names[k]+' '+v).join(' · '))}</p>`}
 <footer>${edit?(personal?btn('share','Поделиться')+btn('caption','Копировать подпись','soft'):btn('approve',data.live?'Опубликовать':'Провести репетицию'))+btn('save','Сохранить','soft')+btn('reject','Отклонить','danger')+btn('exported','В архив','plain'):p.state==='scheduled'?btn('cancel','Отменить отправку','danger'):p.state==='rejected'?btn('restore','Вернуть'):p.state==='unknown'?btn('resolve','Проверено вручную'):''}
 <a class="btn soft" download href="/export/${id}">Скачать ZIP</a></footer>`)
 if(files.length){shots();if(!edit)dlg.querySelectorAll('.shots button').forEach(b=>b.remove())}
}
document.addEventListener('click',async e=>{
 const b=e.target.closest('[data-a]');if(!b||busy)return
 const a=b.dataset.a,id=Number(b.dataset.id)
 if(a==='connect'){
 if(location.protocol!=='https:')return toast('Откройте Studio через HTTPS')
 modal('Подключения',`<p>Пустые поля сохраняют прежние настройки. Для Telegram укажите оба поля и сначала отправьте боту /start. Бот уведомлений не читает команды.</p>
 ${Object.entries({DEEPSEEK_API_KEY:'Ключ DeepSeek',IMMICH_KEY:'Ключ Immich',HERMES_KEY:'Ключ Gateway · адрес задаётся на сервере',ALERT_BOT:'Telegram · токен бота',ALERT_OWNER:'Telegram · ваш числовой ID'}).map(([k,n])=>`<label>${n}<input data-secret="${k}" type="password" autocomplete="new-password"></label>`).join('')}
 <label>Подтвердите пароль Studio<input type="password" id="reauth" autocomplete="current-password"></label>
 ${btn('saveKeys','Сохранить')} ${btn('resetKeys','Сбросить к hub.env','plain')}
 <h3>Hermes → viblearn</h3><p>Введите пароль выше и получите код. Новый компьютер заменит предыдущий после привязки.</p>
 ${btn('pair','Получить код','soft')} ${btn('revoke','Отвязать','plain')}`)
 return}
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
 if(!password)return toast('Введите пароль Studio')
 if(a==='resetKeys'&&!confirm('Удалить все ключи, введённые через панель, и вернуться к hub.env?'))return
 if(a==='revoke'&&!confirm('Отключить компьютер от импорта курсов?'))return
 const values=Object.fromEntries([...dlg.querySelectorAll('[data-secret]')].filter(e=>e.value.trim()||a==='resetKeys').map(e=>[e.dataset.secret,a==='resetKeys'?null:e.value.trim()]))
 if(a==='saveKeys'&&!!values.ALERT_OWNER!==!!values.ALERT_BOT)return toast('Заполните оба поля Telegram')
 const r=await api('connections',{action:a,password,values})
 if(r.code)modal('Привязка на 5 минут',`<p>На компьютере Hermes из папки проекта запустите</p><code>python3 hermes/connect.py ${esc(location.origin)}</code><p>Введите код только в терминале</p><input readonly value="${esc(r.code)}">`)
 else{close();await refresh(true);toast('Готово')}
 }catch(err){toast(err.message||'Проверьте пароль Studio')}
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
 if(a==='page'){page=id;history.replaceState(null,'',id===6?'#study':'/');render();window.scrollTo(0,0);return}
 if(a==='close')return close()
 if(a==='open')return openPost(id)
 if(a==='left'){[files[id],files[id-1]]=[files[id-1],files[id]];return shots()}
 if(a==='drop'){files.splice(id,1);return shots()}
 if(a==='add')return $('#links').insertAdjacentHTML('beforeend',editLink())
 if(a==='remove')return b.parentNode.remove()
 if(a==='idea')return modal('Новая идея',`<label>Рубрика</label><select id="type"><option value="/paper">Научная статья</option><option value="/project">Мой проект</option><option value="/win">Достижение</option></select><label>Материал</label><textarea rows="7" maxlength="6900" id="note" placeholder="Ссылка на статью или заметка. Оставьте пустым для поиска свежей работы."></textarea><footer>${btn('create','Подготовить черновик')}</footer>`)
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
 try{await api('action',req);close();await refresh(true);toast(req.action==='generate'?'Задание добавлено':'Готово')}
 catch(err){if(err.message)toast(err.message)}
 finally{busy=false}
})
refresh(true)
setInterval(()=>{if(data&&!dlg.open&&page!==6&&page!==5&&!document.hidden)refresh()},6000)
