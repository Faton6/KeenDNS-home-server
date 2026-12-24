'use strict'
const el = id => document.getElementById(id)
const esc = value => String(value ?? '').replace(/[&<>"]/g, c =>
  ({'&':'&amp;', '<':'&lt;', '>':'&gt;', '"':'&quot;'}[c]))
const split = value => [...new Set(value.trim().split(/[\s,;]+/).filter(Boolean))]
const buttons = ['Маршруты', 'Пользователи', 'Провайдеры', 'Расход LTE']
const view = el('view')
const modal = el('modal')
let tab = 0
let state
let dirty = false
let busy = false
let saveModal

function notice(text, error = false) {
  el('notice').className = error ? 'error' : 'success'
  el('notice').textContent = text
}

async function api(data) {
  const response = await fetch(data ? '/api/change' : '/api/state', data ? {
    method:'POST', headers:{'X-Home-Orbit':'1','Content-Type':'application/json'},
    body:JSON.stringify(data)
  } : {})
  const json = await response.json().catch(() => ({}))
  if (!response.ok) {
    if ([401,403].includes(response.status)) throw Error('Войдите в Homarr как владелец панели')
    throw Error(typeof json.detail === 'string' ? json.detail : 'Ошибка HTTP ' + response.status)
  }
  return json
}

async function run(task) {
  if (busy) return
  busy = true
  view.inert = true
  el('form').inert = true
  el('warning').textContent = ''
  notice('Подождите…')
  try {
    await task()
  } catch (e) {
    notice(e.message, true)
    if (modal.open) el('warning').textContent = e.message
  } finally {
    view.inert = false
    el('form').inert = false
    busy = false
  }
}

async function refresh(message = '') {
  state = await api()
  dirty = false
  render()
  notice(message)
}

async function change(data) {
  await api(data)
  modal.close()
  dirty = false
  try {
    await refresh(data.action === 'rules'
      ? 'Маршруты сохранены. Обновите подписку и переподключитесь в Happ.'
      : 'Изменения сохранены')
  } catch {
    notice('Изменения сохранены. Нажмите «Обновить», чтобы загрузить данные.', true)
  }
}

function dialog(title, html, action, label = 'Сохранить') {
  el('title').textContent = title
  el('fields').innerHTML = html
  el('submit').hidden = !action
  el('submit').textContent = label
  el('warning').textContent = ''
  saveModal = action
  modal.showModal()
}
el('close').onclick = () => modal.close()
modal.oncancel = e => { if (busy) e.preventDefault() }
el('form').onsubmit = e => {
  e.preventDefault()
  const data = Object.fromEntries(new FormData(e.target))
  if (saveModal) run(() => saveModal(data))
}

function navigate(action) {
  if (busy) return
  if (!dirty) return action()
  dialog('Есть несохранённые изменения', '<p>При переходе правки будут потеряны.</p>', async () => {
    modal.close()
    await action()
  }, 'Продолжить без сохранения')
}
el('reload').onclick = () => navigate(refreshWithLock)
function refreshWithLock() {
  if (busy) return refresh()
  return run(() => refresh())
}
el('tabs').onclick = e => {
  if (e.target.dataset.tab === undefined) return
  navigate(() => {
    tab = Number(e.target.dataset.tab)
    dirty = false
    notice('')
    render()
  })
}

function routes() {
  const cards = Object.entries(state.services).map(([key,name], index) => {
    const group = state.shared?.[key]
    const included = state.cidrs?.[key] || []
    const ips = state.networks?.[key] || []
    const custom = ips.filter(s => !s.startsWith('geoip:'))
    const extra = index >= 5 && !state.enabled.includes(key) && !ips.length
    return `<article data-key="${key}" ${extra?'data-extra hidden':''}>
      <label class="switch"><b>${esc(name)}</b><input type="checkbox" class="service" ${state.enabled.includes(key)?'checked':''}></label>
      <small>geosite:${key}${state.dedicated?.[key] ? ' + geoip:'+state.dedicated[key] : ''}</small>
      <details ${custom.length || ips.length ? 'open':''}><summary>Подсети · ${included.length + custom.length}${group?' + '+group:''}</summary>
      ${included.length ? '<small>Встроенные сети: '+esc(included.join(', '))+'</small>' : ''}
      ${group ? `<label class="switch">Все сети ${group==='facebook'?'Meta':'Google'}<input type="checkbox" class="shared" ${ips.includes('geoip:'+group)?'checked':''}></label>
      <small>Затрагивает и другие сервисы этой компании.</small>` : ''}
      <label>Свои IP и CIDR<textarea placeholder="192.0.2.0/24&#10;2001:db8::/32">${esc(custom.join('\n'))}</textarea></label>
      <small>Активны вместе с сервисом.</small></details></article>`
  }).join('')
  view.innerHTML = `<div class="row"><h1>Через доверенный VPN</h1>
    <input class="push" id="search" type="search" placeholder="Поиск сервиса" style="width:185px"></div>
    <p>Остальные соединения идут напрямую. При отказе всех маршрутов прямой доступ включается и для выбранных сервисов.</p>
    <div class="grid">${cards}</div>
    <button id="expand" hidden></button>
    <div class="surface stack"><label>Дополнительные сайты и сети
    <textarea id="domains" placeholder="example.org, *.example.net, 192.0.2.0/24">${esc(state.domains.join('\n'))}</textarea></label>
    <small>Вставьте URL, домены, IPv4 или IPv6 через пробел, запятую или с новой строки. Эти правила действуют независимо от переключателей.</small>
    <details><summary>Предпросмотр маршрутов</summary><div id="preview"></div></details>
    <label class="switch">Плоский формат VLESS для новых ядер Xray<input id="modern" type="checkbox" ${state.modern?'checked':''}></label></div>
    <div class="row bar"><small id="summary"></small><button class="primary push" data-act="save">Сохранить маршруты</button></div>`
  const expand = el('expand')
  const extraCards = view.querySelectorAll('[data-extra]')
  expand.hidden = !extraCards.length
  expand.textContent = 'Ещё сервисы · '+extraCards.length
  expand.onclick = () => {
    for (const card of extraCards) {
      card.hidden = false
      card.removeAttribute('data-extra')
    }
    expand.hidden = true
  }
  preview()
}

function draft() {
  const services = [], networks = {}
  for (const card of view.querySelectorAll('[data-key]')) {
    const key = card.dataset.key
    if (card.querySelector('.service').checked) services.push(key)
    networks[key] = split(card.querySelector('textarea').value)
    if (card.querySelector('.shared:checked')) networks[key].push('geoip:'+state.shared[key])
  }
  return {action:'rules', services, networks, domains:split(el('domains').value),modern:el('modern').checked}
}

function preview() {
  const d = draft()
  const items = d.services.map(k=>'geosite:'+k)
  for (const key of d.services) {
    items.push(...(state.cidrs?.[key] || []))
    if (state.dedicated?.[key]) items.push('geoip:'+state.dedicated[key])
  }
  items.push(...d.services.flatMap(k=>d.networks[k]), ...d.domains)
  el('preview').innerHTML = [...new Set(items)].map(x=>`<code>${esc(x)}</code>`).join(' · ') || 'Всё напрямую'
  el('summary').textContent = (dirty?'Есть изменения · ':'')+'Сервисов: '+d.services.length+' · Дополнительно: '+d.domains.length
}

function button(act,title,id='',style='') {
  return `<button type="button" class="${style}" data-act="${act}" data-id="${id}">${title}</button>`
}
function people() {
  const catalog = state.trusted
  const linked = catalog?.accounts.filter(a => a.uid).length || 0
  const title = catalog?.available ? `Доступно ${catalog.accounts.length - linked} из ${catalog.accounts.length}` : 'Каталог недоступен'
  const stamp = catalog?.issued ? new Date(catalog.issued * 1000).toLocaleString('ru') : 'ожидаем данные'
  const status = catalog?.configured ? `<article class="row">
    <div class="grow"><h2>VLESS Manager · ${title}</h2>
      <small>Домашний — TLS · Мобильный — REALITY Vision, через WebSocket — TLS</small>
      <p class="${catalog.failed?'error':''}">${catalog.failed?'Сбой обновления. Последний каталог':'Каталог'} · ${stamp}</p></div>
      ${button('refresh-trusted','Обновить каталог')}</article>` : ''
  return `<div class="row"><h1>Пользователи · ${state.users.length}</h1>${button('user','Добавить пользователя','','primary push')}</div>`+
    status + (state.users.map(u=>`<article class="row"><div class="grow"><h2>${esc(u.name)}</h2>
      <small>${esc(u.trusted_ref ? (u.trusted_name || 'Нет данных') : 'Ручной выход')} · ${esc(u.host)}</small></div>
      <div class="actions">${button('share','Ссылка и QR',u.id,'primary')}${button('user','Изменить выход',u.id)}
      ${button('rotate','Новый токен',u.id)}${button('remove-user','Удалить',u.id,'danger')}</div></article>`).join('') ||
      `<p>${catalog?.configured?'Выберите имя в каталоге для выпуска подписки.':'Добавьте персональный VLESS-выход для выпуска подписки.'}</p>`)
}

function userForm(user) {
  const catalog = state.trusted
  const uid = user?.id || 0
  const submit = data => change({action:'user', uid, ...data})
  if (!catalog?.configured) {
    return dialog(user?'Изменить выход':'Новый пользователь', `
      <label>Имя<input name="name" required maxlength="60" value="${esc(user?.name)}"></label>
      <label>Доверенный выход<textarea name="data" placeholder="vless://…" required></textarea></label>`, submit)
  }
  const available = catalog.accounts.filter(a => !a.uid || a.uid===uid)
  if (!available.length) {
    return dialog('VLESS Manager',catalog.available?'<p>Все доступные профили уже привязаны к подпискам.</p>':
      '<p>Обновите каталог VPN и повторите попытку.</p>')
  }
  const options = available.map(a=>`<option value="${esc(a.ref)}" ${a.uid===uid?'selected':''}>${esc(a.name)}</option>`)
  dialog(user?'Изменить выход':'Новая подписка', `
    <label>Пользователь VLESS Manager<select required name="trusted_ref">
      <option value="">Выберите профиль</option>${options.join('')}</select></label>
    <label>Имя в Orbit<input name="name" maxlength="60" value="${esc(user?.name)}" placeholder="Как в VLESS Manager"></label>
    <small>Orbit получит оба выхода автоматически. ${user?'Ссылка подписки сохранится.':'После выпуска будут доступны ссылка и QR.'}</small>`,
    submit, user?'Сохранить':'Выпустить')
}

function providers() {
  return `<div class="row"><h1>Провайдеры · ${state.providers.length}</h1>${button('provider','Новый источник','','primary push')}</div>
    <p>На LTE сначала используются безлимитные провайдеры. Приоритет 1 — самый высокий.</p>`+
    state.providers.map(p=>`<article class="stack"><div class="row"><h2>${esc(p.name)}</h2>
      <small class="${p.failed?'error':''}">${p.failed?'Ошибка обновления':p.auto?'Подписка':'Ручной импорт'} · ${new Date(p.checked*1000).toLocaleString('ru')}</small></div>
      <p>Приоритет ${p.priority} · Wi-Fi ${p.counts.home} · LTE ${p.counts.lte} · Пропущено ${p.skipped} · Лимит ${p.cap?p.cap+' ГиБ':'∞'}</p>
      <div class="actions">${p.auto?button('refresh','Обновить',p.id):''}${button('edit','Настроить',p.id)}${button('remove-provider','Удалить',p.id,'danger')}</div></article>`).join('')
}
function usage() {
  const limited = state.providers.filter(p=>p.cap)
  if (!limited.length || !state.users.length) return '<p>Для распределения трафика нужны пользователь и провайдер с лимитом LTE.</p>'
  return '<h1>Расход LTE</h1><p>Введите накопленный расход вручную. После достижения доли провайдер исключается при следующем обновлении подписки.</p>'+
    limited.map(p=>{
      const share = p.cap/state.users.length
      return `<article class="stack"><h2>${esc(p.name)} · ${p.cap} ГиБ</h2>
        <div class="grid">${state.users.map(u=>`<label>${esc(u.name)} · доля ${share.toFixed(2)} ГиБ
          <input type="number" min="0" max="10000000" step="any" required data-uid="${u.id}" value="${u.usage[p.id]||0}">
          <progress value="${u.usage[p.id]||0}" max="${share}"></progress></label>`).join('')}</div>
        <div class="row">${button('reset','Новый период',p.id,'danger')}<small class="total"></small></div></article>`
    }).join('') + '<div class="bar row">'+button('usage','Сохранить расход','','primary push')+'</div>'
}

function render() {
  el('base').textContent = state.base
  el('tabs').innerHTML = buttons.map((name,i)=>`<button data-tab="${i}" aria-pressed="${i===tab}">${name}</button>`).join('')
  if (tab===0) return routes()
  view.innerHTML = [null,people,providers,usage][tab]()
  if (tab===3) totals()
}
function totals() {
  for (const card of view.querySelectorAll('article')) {
    let used = 0
    for (const i of card.querySelectorAll('input')) {
      i.nextElementSibling.value = Number(i.value)
      used += Number(i.value)
    }
    card.querySelector('.total').textContent = 'Всего '+used.toFixed(2)+' ГиБ'
  }
}

view.oninput = e => {
  if (e.target.id==='search') {
    const term = e.target.value.toLowerCase().trim()
    for (const c of view.querySelectorAll('[data-key]')) {
      c.hidden = term ? !c.textContent.toLowerCase().includes(term) : c.hasAttribute('data-extra')
    }
    el('expand').hidden = !!term || !view.querySelector('[data-extra]')
    return
  }
  dirty = true
  e.target.closest('[data-extra]')?.removeAttribute('data-extra')
  notice('')
  if (tab===0) preview()
  if (tab===3) totals()
}

view.onclick = e => {
  const b = e.target.closest('[data-act]')
  if (!b || busy) return
  const action = b.dataset.act
  const id = Number(b.dataset.id)
  const user = state.users.find(u=>u.id===id)
  const provider = state.providers.find(p=>p.id===id)
  if (action==='save') return run(()=>change(draft()))
  if (action==='usage') {
    const changes = []
    for (const card of view.querySelectorAll('article')) {
      const pid = Number(card.querySelector('button').dataset.id)
      const readings = {}
      for (const i of card.querySelectorAll('input')) {
        if (!i.reportValidity()) return
        if (i.value!==i.defaultValue) readings[i.dataset.uid] = Number(i.value)
      }
      if (Object.keys(readings).length) changes.push({action,pid,readings})
    }
    if (!changes.length) return notice('Расход не менялся')
    return run(async()=>{
      for (const data of changes) await api(data)
      await refresh('Расход сохранён')
    })
  }
  if (action==='share') {
    dialog('Подписка · '+user.name,`<img src="/api/qr/${id}" alt="QR подписки"><input readonly id="link" value="${esc(user.link)}"><button type="button" id="copy">Копировать ссылку</button>`)
    el('copy').onclick = async()=>{
      el('link').select()
      try {
        await navigator.clipboard.writeText(user.link)
      } catch {
        if (!document.execCommand('copy')) {
          el('warning').textContent = 'Ссылка выделена. Нажмите Ctrl+C.'
          return
        }
      }
      el('copy').textContent = 'Скопировано'
    }
    return
  }
  if (action==='user') return userForm(user)
  if (action==='refresh-trusted') return run(()=>change({action}))
  if (action==='provider' || action==='edit') {
    const source = `<label>Название<input name="name" required maxlength="60"></label>
      <label>Источник<textarea name="data" placeholder="HTTPS-подписка или список VLESS" required></textarea></label>
      <label>Группы<select name="mode"><option value="auto">По заголовкам WiFi и LTE</option><option value="both">Обе группы</option><option value="home">Домашняя</option><option value="lte">Мобильная</option></select></label>`
    return dialog(provider?provider.name:'Новый провайдер',(provider?'':source)+
      `<label>Приоритет<input type="number" required name="priority" min="1" max="999" value="${provider?.priority??1}"></label>
      <label>Лимит LTE, ГиБ · 0 для безлимита<input type="number" required name="cap" min="0" step="any" value="${provider?.cap??0}"></label>`,
      data=>change({action,pid:id,...data,priority:Number(data.priority),cap:Number(data.cap)}))
  }
  if (action==='refresh') return run(()=>change({action,pid:id}))
  const titles = {'remove-user':'Удалить пользователя','remove-provider':'Удалить источник',reset:'Обнулить расход всех пользователей',rotate:'Заменить токен подписки'}
  const isUser = action==='remove-user'||action==='rotate'
  if (action==='reset' && dirty) return notice('Сначала сохраните расход или сбросьте изменения кнопкой «Обновить».',true)
  dialog(titles[action]+' · '+(isUser?user:provider).name,
    isUser?'<p>Старая ссылка перестанет обновляться. Скачанные ключи останутся действующими.</p>':'<p>Показания этого провайдера будут удалены.</p>',
    ()=>change({action,...(isUser?{uid:id}:{pid:id})}),'Подтвердить')
}
refreshWithLock()
