// Network-only service worker: it caches NOTHING — not even the app shell.
// Static files are cached by HTTP headers at their content-hashed URLs;
// /api/* responses (medical data, documents) are never cached. The fetch
// handler exists to satisfy PWA installability.
self.addEventListener('install', () => self.skipWaiting());
self.addEventListener('activate', e => e.waitUntil(clients.claim()));
self.addEventListener('fetch', e => {
  if (e.request.method === 'GET') e.respondWith(fetch(e.request));
});
