const el = (id) => document.getElementById(id)
const msg = (t) => { el('msg').textContent = t || '' }
const esc = (s) => String(s ?? '').replace(/[&<>"]/g, (c) => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;' }[c]))
let state = null

async function api(path, body) {
  const opt = body === undefined ? {} : { method: 'POST', headers: { 'X-Home-Orbit': '1', 'Content-Type': 'application/json' }, body: JSON.stringify(body) }
  const r = await fetch(path, opt)
  if (!r.ok) throw Error('http ' + r.status)
  return r.json()
}

async function change(action, extra) {
  try {
    await api('/api/change', Object.assign({ action }, extra || {}))
    msg('')
    await load()
  } catch (e) {
    msg('Не удалось: ' + action + ' (' + e.message + ')')
  }
}

async function load() {
  try {
    state = await api('/api/state')
    render()
  } catch (e) {
    msg(state ? 'Orbit недоступен' : 'Нет доступа: войдите в Homarr')
  }
}

function render() {
  el('base').textContent = state.base
  el('users').innerHTML = (state.users || []).map((u) =>
    `<div class="row" style="margin:3px 0"><b>${esc(u.name)}</b> <span class="link">${esc(u.link)}</span>` +
    `<button class="sec" data-a="copy" data-id="${u.id}">Копировать</button>` +
    `<button class="sec" data-a="qr" data-id="${u.id}">QR</button>` +
    `<button class="sec" data-a="rotate" data-id="${u.id}">Новый токен</button>` +
    `<button class="sec" data-a="replace" data-id="${u.id}">Заменить выход</button>` +
    `<button class="sec" data-a="remove" data-id="${u.id}">Удалить</button>` +
    `<small>выход: ${esc(u.host)}</small></div>`).join('') || '<small>Пользователей пока нет</small>'
  el('providers').innerHTML = (state.providers || []).map((p) => {
    const checked = p.checked ? new Date(p.checked * 1000).toLocaleString() : '—'
    return `<div class="row" style="margin:3px 0"><b>${esc(p.name)}</b> <small>приоритет ${p.priority} · лимит ${p.cap ?? 0} ГиБ · узлы home ${p.counts?.home ?? 0} / lte ${p.counts?.lte ?? 0} · проверен ${checked}${p.failed ? ' · ИСТОЧНИК НЕДОСТУПЕН' : ''}</small>` +
      `<button class="sec" data-a="refresh" data-id="${p.id}">Обновить</button>` +
      `<button class="sec" data-a="edit" data-id="${p.id}">Изменить</button>` +
      `<button class="sec" data-a="reset" data-id="${p.id}">Сбросить расход</button>` +
      `<button class="sec" data-a="rmprov" data-id="${p.id}">Удалить</button></div>`
  }).join('') || '<small>Провайдеров пока нет</small>'
  el('rules').innerHTML = Object.entries(state.services || {}).map(([k, v]) =>
    `<label><input type="checkbox" data-s="${k}" ${(state.enabled || []).includes(k) ? 'checked' : ''}> ${esc(v)}</label>`).join('')
  el('domains').value = (state.domains || []).join('\n')
  el('modern').checked = Boolean(state.modern)
  el('usage').innerHTML = (state.users || []).length && (state.providers || []).length
    ? (state.providers || []).map((p) =>
      `<div class="row" style="margin:3px 0"><b>${esc(p.name)}</b> ` +
      (state.users || []).map((u) =>
        `<label>${esc(u.name)} <input type="number" min="0" step="0.1" style="width:72px" data-u="${u.id}" data-p="${p.id}" value="${(u.usage || {})[p.id] ?? 0}"></label>`).join(' ') +
      ` <button class="sec" data-a="saveusage" data-p="${p.id}">Сохранить</button></div>`).join('')
    : '<small>Нужны хотя бы один пользователь и один провайдер</small>'
}

const find = (list, id) => (list || []).find((x) => String(x.id) === String(id))

document.addEventListener('click', async (ev) => {
  const b = ev.target.closest('button[data-a]')
  if (!b) return
  const a = b.dataset.a, id = b.dataset.id
  const user = find(state.users, id), prov = find(state.providers, id)
  if (a === 'copy' && user) { try { await navigator.clipboard.writeText(user.link); msg('Ссылка скопирована') } catch { msg('Скопируйте вручную: ' + user.link) } }
  else if (a === 'qr' && user) window.open('/api/qr/' + user.id, '_blank', 'noopener')
  else if (a === 'rotate' && user && confirm('Выпустить новый токен для ' + user.name + '? Старая ссылка перестанет обновляться.')) change('rotate', { uid: user.id })
  else if (a === 'replace' && user) { const link = prompt('Новая VLESS-ссылка доверенного выхода для ' + user.name, ''); if (link) change('user', { uid: user.id, name: user.name, data: link.trim() }) }
  else if (a === 'remove' && user && confirm('Удалить пользователя ' + user.name + ' и его расход?')) change('remove-user', { uid: user.id })
  else if (a === 'refresh' && prov) change('refresh', { pid: prov.id })
  else if (a === 'edit' && prov) {
    const priority = prompt('Приоритет ' + prov.name + ' (1–999)', prov.priority)
    if (priority === null) return
    const cap = prompt('Лимит LTE, ГиБ (' + prov.name + ')', prov.cap ?? 0)
    if (cap === null) return
    change('edit', { pid: prov.id, priority: Number(priority), cap: Number(cap) })
  }
  else if (a === 'reset' && prov && confirm('Сбросить расход провайдера ' + prov.name + '?')) change('reset', { pid: prov.id })
  else if (a === 'rmprov' && prov && confirm('Удалить провайдера ' + prov.name + '?')) change('remove-provider', { pid: prov.id })
  else if (a === 'saveusage' && prov) {
    const inputs = [...document.querySelectorAll('#usage input[data-p="' + prov.id + '"]')]
    for (const i of inputs) await change('usage', { uid: Number(i.dataset.u), pid: prov.id, cap: Number(i.value) })
  }
})

el('reload').onclick = load
el('addUser').onclick = () => {
  const name = el('uname').value.trim(), data = el('ulink').value.trim()
  if (!name || !data) return msg('Нужны имя и VLESS-ссылка')
  change('user', { name, data }).then(() => { el('uname').value = ''; el('ulink').value = '' })
}
el('addProvider').onclick = () => {
  const name = el('pname').value.trim(), data = el('psource').value.trim()
  if (!name || !data) return msg('Нужны имя и источник')
  change('provider', { name, priority: Number(el('pprio').value), cap: Number(el('pcap').value), mode: el('pmode').value, data }).then(() => {
    el('pname').value = ''; el('psource').value = ''
  })
}
el('saveRules').onclick = () => {
  const services = [...document.querySelectorAll('#rules input[data-s]:checked')].map((i) => i.dataset.s)
  const domains = el('domains').value.split('\n').map((s) => s.trim()).filter(Boolean)
  change('rules', { services, domains, modern: el('modern').checked })
}
load()
