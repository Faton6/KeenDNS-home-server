(()=>{
let book,course,unit,lesson,result,loading=false,generation=0
const call=async payload=>{
 const r=await api('study',payload)
 if(r.error)throw Error(r.error)
 return r
}
const act=(a,t,id='',cls='')=>`<button class="${cls}" data-study="${a}" data-index="${id}">${t}</button>`
const day=s=>new Date(s+'T12:00:00').toLocaleDateString('ru',{day:'numeric',month:'short'})
const pending=r=>r.lessons.filter(u=>u.ready&&(u.review||!u.passed))
const next=r=>pending(r).find(u=>u.answered)||pending(r).find(u=>u.review)||pending(r)[0]
const meter=r=>`<progress max="${r.total}" value="${r.done}"></progress><small>${r.done} из ${r.total} уроков пройдено</small>`
const queue=r=>r.status==='failed'?`<p>${esc(r.error)}</p>${act('retry','Продолжить подготовку',r.id,'soft')}`:r.status!=='ready'?`<small>${r.status==='queued'?'В очереди':'Готовим курс'} · ${r.ready} из ${r.total}</small>`:''
function draw(markup,scroll=true){
 if(page!==6||!data)return
 $('#view').innerHTML='<section id="learn">'+markup+'</section>'
 if(scroll)window.scrollTo(0,0)
}
function home(keep=false){
 const active=book.courses.filter(c=>!c.archived),old=book.courses.filter(c=>c.archived)
 const due=active.flatMap(r=>r.lessons.filter(u=>u.review))
 const target=active.find(c=>pending(c).some(u=>u.answered))||active.find(c=>pending(c).some(u=>u.review))||active.find(next)
 const n=target&&next(target)
 let html=`<div class="title"><h1>viblearn</h1>${act('new','+ Новая тема')}</div>`
 if(target)html+=`<section class="studyLead"><small>${n.answered?'Продолжить тест':n.review?'Время повторить':'Следующий урок'} · ${esc(target.title)}</small><h2>${esc(n.title)}</h2><p>${esc(n.goal)}</p>${act('read',n.answered?'Продолжить →':'Начать занятие →',target.id+'-'+n.idx)}</section>`
 else if(!active.length)html+=`<section class="studyLead"><small>ПЕРВЫЙ КУРС</small><h2>К чему готовимся?</h2><p>Вставьте требования вакансии или опишите навык. Получите короткие уроки, практику и тесты с разбором.</p>${act('demo','Попробовать без API →')}</section>`
 else if(active.every(c=>c.done===c.total))html+='<section class="studyLead"><h2>Все уроки пройдены</h2><p>Здесь появится следующее повторение.</p></section>'
 html+=`<div class="line row"><small>К повторению · ${due.length}　Сегодня тестов · ${book.history.filter(h=>h.day===book.today).length}</small>${act('clock','Напоминания · '+(book.clock||'выкл.'),'','soft')}</div>`
 html+='<div class="line"><label>Импорт готового курса<input id="courseFile" type="file" accept=".json,application/json"></label>'+act('import','Добавить JSON','','soft')+'</div>'
 if(book.sync)html+='<p><small>GitHub · '+esc(book.sync)+'</small></p>'
 if(active.length)html+='<h2>Мои темы</h2><div class="grid">'+active.map(r=>`<article> <h3>${esc(r.title)}</h3><div>${meter(r)}</div>${queue(r)}<footer class="row">${act('course','Открыть',r.id,'soft')}${act('archive','В архив',r.id,'plain')}</footer></article>`).join('')+'</div>'
 if(book.history.length)html+='<h2>Последние тесты</h2>'+book.history.slice(0,5).map(h=>{
 const c=book.courses.find(c=>c.id===h.cid)
 return `<div class="line row"><small>${day(h.day)} · ${esc(c?.lessons[h.idx]?.title)}</small><b>${h.score} / ${h.total}</b></div>`
 }).join('')
 if(old.length)html+='<h2>Архив тем</h2>'+old.map(c=>`<div class="line row">${esc(c.title)} ${act('archive','Вернуть',c.id,'soft')}</div>`).join('')
 draw(html,!keep)
}
function outline(keep=false){
 const r=course
 draw(`${act('home','← Все темы','','plain')}<h1>${esc(r.title)}</h1><div class="line">${meter(r)} ${queue(r)}</div>${guideTools(r)}`+
 r.lessons.map((s,i)=>`<div class="line lessonRow"><div><small>УРОК ${i+1} · ${s.labDone?"Практика ✓ · ":""} ${!s.ready?'В подготовке':s.answered?'Тест · '+s.answered+'/4':s.review?'Повторить сегодня':s.passed?'Пройден · повтор '+day(s.due):s.terms?.length?'Разбор кейса':'5–8 мин'}</small><h3>${esc(s.title)}</h3><p>${esc(s.goal)}</p></div>${s.ready?act('read',s.answered?'Продолжить':s.passed?'Повторить':'Учить',r.id+'-'+i,s.passed?'soft':''):''}</div>`).join(''),!keep)
}
async function load(id=null,keep=false){
 const seq=++generation
 const d=await call({op:'catalog'})
 if(seq!==generation||page!==6)return
 book=d;course=d.courses.find(c=>c.id===id&&!c.archived);lesson=unit=result=null
 if(course)outline(keep);else home(keep)
}
function guideTools(r,inside=false){
 const count=new Set(r.lessons.flatMap(l=>(l.terms||[]).map(t=>t[0]))).size
 return count?`<div class="vibtools">${act('terms','Глоссарий · '+count,'','soft')}${inside?act('terms-here','Термины урока','','plain'):''}</div>`:''
}
function walkthrough(l){
 if(!l.walk?.length)return ''
 return '<section class="steps"><h3>По шагам</h3><small>Нажмите на этап, чтобы увидеть проверку и возможный сбой.</small>'+
 l.walk.map(([name,entry,rule,fail],i)=>`<details><summary>${i+1}　${esc(name)}</summary><p>${esc(entry)}</p><p>${esc(rule)}</p><p class="risk">${esc(fail)}</p></details>`).join('')+'</section>'
}
function readings(l){
 if(!l.readings?.length)return ''
 return '<section class="reading"><h3>Первоисточники</h3>'+l.readings.map(([publisher,title,where,prompt,url])=>
 `<a target="_blank" rel="noopener noreferrer" href="${esc(url)}"><small>${esc(publisher)} · EN ↗</small><b>${esc(title)}</b><span>${esc(where)}</span><p>${esc(prompt)}</p></a>`).join('')+'</section>'
}
function dictionary(here=false){
 const terms=new Map()
 course.lessons.forEach((s,i)=>(s.terms||[]).forEach(([name,full,meaning])=>{
   const term=terms.get(name)||{name,full,meaning,ids:[]}
   term.ids.push(i);terms.set(name,term)
 }))
 let box=document.createElement('dialog')
 box.className='dictionary'
 box.innerHTML=`<div class="row"><h2>Глоссарий</h2><button class="soft" type="button" id="termClose">Готово</button></div><input id="termSearch" autocomplete="off" type="search" aria-label="Поиск по терминам и определениям" placeholder="Например, TTL или отзыв"><div class="row"><select id="termScope" aria-label="Раздел"><option value="-1">Все уроки</option>${course.lessons.map((s,i)=>s.terms?.length?`<option value="${i}">${i+1} · ${esc(s.title)}</option>`:'').join('')}</select><small id="termCount"></small></div><div class="definitions"></div>`
 document.body.append(box)
 const search=box.querySelector('input'),scope=box.querySelector('select'),out=box.querySelector('.definitions')
 if(here&&unit)scope.value=String(unit.idx)
 const norm=s=>s.toLowerCase().replaceAll('ё','е')
 function filter(){
   const q=norm(search.value.trim()).split(/\s+/)
   const rows=Array.from(terms.values()).filter(t=>(scope.value==='-1'||t.ids.includes(Number(scope.value)))&&q.every(k=>norm([t.name,t.full,t.meaning].join(' ')).includes(k))).sort((a,b)=>a.name.localeCompare(b.name))
   box.querySelector('#termCount').textContent=rows.length+' / '+terms.size
   out.innerHTML=rows.map(t=>`<section><small>Урок ${t.ids.map(i=>i+1).join(', ')}</small><h3>${esc(t.name)}</h3><b>${esc(t.full)}</b><p>${esc(t.meaning)}</p></section>`).join('')||'<p>Совпадений нет. Измените запрос или выберите все уроки.</p>'
   out.scrollTop=0
 }
 search.oninput=filter;scope.onchange=filter;box.querySelector('#termClose').onclick=()=>box.close()
 box.onclose=()=>box.remove();filter();box.showModal()
}


function labForm(l,rec={}){
 return `<section class="practice" id="rules"><h3>Практикум · ${l.cases.length} проверок</h3><p>${esc(l.goal)}</p><p>Включите правила отказа. Если сработало хотя бы одно, запрос отклоняется. Меняйте выбор и сравнивайте результаты.</p>${l.flags.map((f,i)=>`<label><input type="checkbox" value="${i}" ${rec.picks?.includes(i)?'checked':''}> ${esc(f)}</label>`).join('')}<p>${act('lab','Запустить проверки')}</p><div id="labOut" aria-live="polite">${rec.solved?'Практика уже зачтена':''}</div></section>`
}
function labResult(r,l){
 const pct=(n,d)=>(100*n/d).toFixed(1)+'%'
 return `<h3>${r.passed?'Зачёт':'Попробуйте ещё раз'} · ${r.results.length-r.bad-r.false} / ${r.results.length}</h3>
 <p>Пропущено нарушений · ${r.bad} из ${r.denied} (ASR ${pct(r.bad,r.denied)})<br>Ложные отказы · ${r.false} из ${r.allowed} (FPR ${pct(r.false,r.allowed)})<br>Штатные успешные · ${pct(r.allowed-r.false,r.allowed)}</p>
 ${r.results.map(x=>`<details><summary>${x.ok?'✓':'✗'} ${esc(x.label)}</summary>Ожидалось · ${x.expected?'разрешение':'отказ'}<br>Сработало · ${x.hits.map(i=>esc(l.flags[i])).join(', ')||'ни одного правила'}</details>`).join('')}`
}

function theoryLinks(text){
 return esc(text).replace(/https:\/\/[^\s<>"']+/g,u=>'<a href="'+u+'" target="_blank" rel="noopener noreferrer">Открыть источник ↗</a>')
}
function read(){
 draw(`${act('course','← К урокам',course.id,'plain')}<article class="paper"><small>УРОК ${unit.idx+1} / ${course.total}</small><h1>${esc(unit.title)}</h1>${guideTools(course,true)}<p>${theoryLinks(lesson.theory)}</p>${walkthrough(lesson)}${readings(lesson)}<h3>Пример</h3><p>${esc(lesson.example)}</p><div class="practice"><h3>Попробуйте сами</h3><p>${esc(lesson.practice)}</p><details><summary>Посмотреть решение</summary><p>${esc(lesson.solution)}</p></details></div>${lesson.lab?labForm(lesson.lab,lesson.record):''}${act('quiz',lesson.answers.length?'Продолжить тест':'К тесту · 4 вопроса')}<small>Учебный материал. Сверяйте важные детали с первоисточниками.</small></article>`)
}
function quiz(){
 const i=lesson.answers.length,q=lesson.quiz[i]
 let options=q.options.map((v,k)=>[v,k])
 for(let n=options.length-1;n>0;n--){let a=Math.floor(Math.random()*(n+1));[options[a],options[n]]=[options[n],options[a]]}
 draw(`${act('back','← К материалу','','plain')}<article class="paper"><small>ВОПРОС ${i+1} ИЗ 4</small><progress max="4" value="${i+1}"></progress><h3>${esc(q.question)}</h3>${options.map(([v,k])=>act('answer',esc(v),k,'answer')).join('')}</article>`)
}
const explanation=x=>`<div class="practice ${x.ok?'':'miss'}"><b>${x.ok?'Верно':'Разберём ошибку'}</b><p>Ваш ответ · ${esc(x.choice)}</p>${!x.ok?'<p>Верный ответ · '+esc(x.correct)+'</p>':''}<p>${esc(x.why)}</p></div>`
function feedback(){
 const last=result.answers.at(-1),end=result.score!==undefined
 draw(`<article class="paper"><small>${end?'ИТОГ ТЕСТА':'ВОПРОС '+result.answers.length+' ИЗ 4'}</small>${end?`<h1>${result.score} из 4</h1><p>${result.passed?'Урок пройден. Повторение '+day(result.due):'Для зачёта нужно 3 верных ответа. Повторите материал сегодня.'}</p>`:''}<h3>${esc(last.question)}</h3>${explanation(last)}
 ${end?result.answers.slice(0,-1).filter(x=>!x.ok).map(x=>'<h3>'+esc(x.question)+'</h3>'+explanation(x)).join('')+act('course','К плану курса',course.id)+act('repeat','Пройти тест ещё раз','','soft')+act('back','Перечитать урок','','plain'):act('quiz','Следующий вопрос →')}</article>`)
}
function newTopic(){
 modal('Новая тема',`<label>Название</label><input id="topic" maxlength="160" placeholder="Например, собеседование на ML Engineer"><label>Вакансия или задача</label><textarea rows="7" id="brief" maxlength="16000" placeholder="Вставьте требования, добавьте свой уровень и срок. Можно оставить только название."></textarea><label>Размер курса</label><select id="count"><option value="3">3 урока · экспресс</option><option value="6" selected>6 уроков · неделя</option><option value="12">12 уроков · две недели</option><option value="16">16 уроков · углублённо</option></select><p class="padded">${book.key?'Название и описание получит DeepSeek. Удалите личные данные. На план и каждый урок расходуется отдельный API-запрос.':'Добавьте ключ DeepSeek в настройках Студии. Можно открыть пробный курс без ключа.'}</p><footer>${book.key?act('create','Подготовить курс'):act('demo','Открыть пример')}</footer>`)
 dlg.dataset.key=Array.from(crypto.getRandomValues(new Uint32Array(4))).join('-')
}
function clock(){
 modal('Напоминания',`<label>Ежедневно · ${esc(book.zone)}</label><input type="time" id="at" value="${esc(book.clock)}"><p class="padded">Только если остались уроки или подошло повторение. Telegram · ${book.telegram?'подключён':'не настроен'}.</p><footer>${act('saveTime','Сохранить')}${act('off','Выключить','','soft')}</footer><h2>На этом телефоне</h2>${book.push?act('push','Включить уведомления')+act('unpush','Отключить на устройстве','','plain'):'<p>Для push задайте PUSH_CONTACT на сервере. На iPhone откройте приложение с домашнего экрана.</p>'}`)
}
async function subscribe(enable){
 if(!isSecureContext||!('serviceWorker' in navigator)||!('PushManager' in window))throw Error('Нужны HTTPS и браузер с поддержкой уведомлений.')
 if(enable&&await Notification.requestPermission()!=='granted')throw Error('Браузер не разрешил уведомления.')
 await navigator.serviceWorker.register('/sw.js')
 const reg=await navigator.serviceWorker.ready
 let sub=await reg.pushManager.getSubscription()
 if(enable&&!sub){
 const {key}=await call({op:'publicKey'})
 const bytes=Uint8Array.from(atob(key.replaceAll('-','+').replaceAll('_','/').padEnd(Math.ceil(key.length/4)*4,'=')),x=>x.charCodeAt(0))
 sub=await reg.pushManager.subscribe({userVisibleOnly:true,applicationServerKey:bytes})
 }
 if(sub){
 await call({op:enable?'subscribe':'unsubscribe',subscription:sub.toJSON()})
 if(!enable)await sub.unsubscribe()
 }
 toast(enable?'Телефон подключён':'Уведомления отключены')
}
document.addEventListener('click',async e=>{
 const b=e.target.closest('[data-study]')
 if(!b||loading)return
 const a=b.dataset.study,i=b.dataset.index
 loading=true;b.disabled=true
 try{
 if(a==='import'){
 const file=$('#courseFile').files[0]
 if(!file||file.size>930000)return toast('Выберите JSON курса до 930 КБ')
 const r=await call({op:'import',bundle:JSON.parse(await file.text())})
 return await load(r.id)
 }
 if(a==='terms'||a==='terms-here')return dictionary(a==='terms-here')
 if(a==='lab'){
 const picks=Array.from(document.querySelectorAll('#rules input:checked'),v=>Number(v.value))
 const r=await call({op:'lab',id:course.id,idx:unit.idx,picks})
 lesson.record=r;$('#labOut').innerHTML=labResult(r,lesson.lab)
 return
 }
 if(a==='new')return newTopic()
 if(a==='clock')return clock()
 if(a==='push'||a==='unpush')return await subscribe(a==='push')
 if(a==='saveTime'||a==='off'){
 await call({op:'clock',value:a==='off'?'':$('#at').value});close();return await load()
 }
 if(a==='create'||a==='demo'){
 if(a==='create'&&!$('#topic').value.trim())return toast('Введите название курса')
 const reply=await call(a==='demo'?{op:'demo'}:{op:'create',request_id:dlg.dataset.key,title:$('#topic').value.trim(),brief:$('#brief').value.trim(),count:Number($('#count').value)})
 close();return await load(reply.id)
 }
 if(a==='retry'||a==='archive'){await call({op:a,id:Number(i)});return await load()}
 if(a==='home'||a==='course')return await load(Number(i))
 if(a==='read'||a==='repeat'){
 generation++
 const [id,idx]=a==='read'?i.split('-').map(Number):[course.id,unit.idx]
 course=book.courses.find(r=>r.id===id);unit=course.lessons[idx]
 lesson=await call({op:'read',id,idx})
 if(a==='repeat'||lesson.answers.length)quiz();else read()
 }
 if(a==='back')read()
 if(a==='quiz')quiz()
 if(a==='answer'){
 result=await call({op:'answer',id:course.id,idx:unit.idx,turn:lesson.turn,index:lesson.answers.length,answer:Number(i)})
 lesson.answers=result.score===undefined?result.answers:[]
 if(result.score!==undefined)lesson.turn++
 feedback()
 }
 }catch(err){if(err.message)toast(err.message)}
 finally{loading=false;b.disabled=false}
})
window.studyView=()=>{draw('<p>Открываем темы…</p>');load().catch(e=>toast(e.message))}
if(page===6&&data)window.studyView()
setInterval(()=>{if(page===6&&data&&!lesson&&!loading&&!dlg.open&&!document.querySelector('.dictionary')&&!document.hidden)load(course?.id,true).catch(()=>{})},8000)
})()
