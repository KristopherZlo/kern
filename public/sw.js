const CACHE = 'kern-shell-v5'
const SHELL = ['/', '/index.html', '/manifest.webmanifest', '/icon.svg', '/icon-192.png', '/icon-512.png']
const RUNTIME_LIMIT = 32

self.addEventListener('install', event => {
  event.waitUntil(caches.open(CACHE).then(cache => cache.addAll(SHELL)).then(() => self.skipWaiting()))
})

self.addEventListener('activate', event => {
  event.waitUntil(caches.keys()
    .then(keys => Promise.all(keys.filter(key => key !== CACHE).map(key => caches.delete(key))))
    .then(() => self.clients.claim()))
})

self.addEventListener('message', event => {
  if (event.data === 'SKIP_WAITING') void self.skipWaiting()
})

self.addEventListener('push', event => {
  let message = {}
  try {
    message = event.data?.json() || {}
  } catch {
    message = {}
  }
  const conversationId = typeof message.conversationId === 'string' ? message.conversationId : ''
  const url = conversationId ? `/?conversation=${encodeURIComponent(conversationId)}` : '/'
  event.waitUntil(self.registration.showNotification(message.title || 'New email', {
    body: message.body || 'Open Kern to read the message.',
    icon: '/icon-192.png',
    badge: '/icon-192.png',
    tag: conversationId ? `conversation:${conversationId}` : 'new-email',
    data: { url },
  }))
})

self.addEventListener('notificationclick', event => {
  event.notification.close()
  const target = new URL(event.notification.data?.url || '/', self.location.origin).href
  event.waitUntil(self.clients.matchAll({ type: 'window', includeUncontrolled: true }).then(async clients => {
    for (const client of clients) {
      if (!client.url.startsWith(self.location.origin)) continue
      try {
        await client.navigate(target)
        return client.focus()
      } catch {
        // Try another window or open a new one.
      }
    }
    return self.clients.openWindow(target)
  }))
})

const storeRuntimeResponse = async (request, response) => {
  if (!response.ok || response.type !== 'basic') return
  const cache = await caches.open(CACHE)
  await cache.put(request, response)
  const requests = await cache.keys()
  const runtime = requests.filter(item => !SHELL.includes(new URL(item.url).pathname))
  await Promise.all(runtime.slice(0, Math.max(0, runtime.length - RUNTIME_LIMIT)).map(item => cache.delete(item)))
}

self.addEventListener('fetch', event => {
  if (event.request.method !== 'GET') return
  const url = new URL(event.request.url)
  if (url.origin !== self.location.origin || url.pathname.startsWith('/api/') || url.pathname === '/healthz') return

  if (event.request.mode === 'navigate') {
    event.respondWith(fetch(event.request)
      .then(response => {
        void storeRuntimeResponse('/index.html', response.clone())
        return response
      })
      .catch(() => caches.match('/index.html')))
    return
  }

  event.respondWith(caches.match(event.request).then(cached => cached || fetch(event.request).then(response => {
    void storeRuntimeResponse(event.request, response.clone())
    return response
  })))
})
