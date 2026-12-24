self.addEventListener('push',e=>{
 e.waitUntil(self.registration.showNotification('Контур · viblearn',{body:e.data?.text()||'Время занятия',tag:'study',icon:'/icon.svg'}))
})
self.addEventListener('notificationclick',e=>{
 e.notification.close()
 e.waitUntil(clients.openWindow('/#study'))
})
