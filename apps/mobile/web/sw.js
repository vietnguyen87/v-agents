// Service worker for Web Push alerts. It has no fetch handler and caches nothing: the app
// is always loaded from hostd. iOS revokes push permission when a push shows nothing, so
// every push event shows a notification, with generic text if the payload is unreadable.
'use strict';

const DEFAULT_TITLE = 'Agent Control Center';
const DEFAULT_BODY = 'An agent needs your attention';
const PENDING = '/__pending-link';
const TASK_LINK = /^\/#tab=inbox&task=[0-9a-f-]{36}$/;

// Only the Inbox link of a task, or the app root, may be opened from an alert.
const safeLink = (u) => (u === '/' || TASK_LINK.test(u || '') ? u : '/');
const str = (v, d) => (typeof v === 'string' && v ? v : d);

self.addEventListener('install', () => self.skipWaiting());
self.addEventListener('activate', (e) => e.waitUntil(self.clients.claim()));

self.addEventListener('push', (e) => {
  let m = {};
  try { m = e.data ? e.data.json() : {}; } catch { m = {}; }
  if (!m || typeof m !== 'object') m = {};
  const title = str(m.title, DEFAULT_TITLE);
  const options = { body: str(m.body, DEFAULT_BODY), tag: str(m.tag, 'agent-control'), renotify: true, data: { url: safeLink(m.url) } };
  e.waitUntil((async () => {
    try {
      await self.registration.showNotification(title, options);
    } catch {
      await self.registration.showNotification(DEFAULT_TITLE, { body: DEFAULT_BODY });
    }
    if (Number.isInteger(m.badge) && self.navigator.setAppBadge) {
      try { await (m.badge > 0 ? self.navigator.setAppBadge(m.badge) : self.navigator.clearAppBadge()); } catch { /* badge permission off */ }
    }
  })());
});

self.addEventListener('notificationclick', (e) => {
  e.notification.close();
  const url = safeLink(e.notification.data && e.notification.data.url);
  e.waitUntil((async () => {
    // Stored first: iOS may open the app root instead of the link, or the open page may
    // not get the message; the page reads (and deletes) this entry when it starts.
    try {
      const c = await caches.open('pending-link');
      await c.put(PENDING, new Response(JSON.stringify({ url, at: Date.now() }), { headers: { 'Content-Type': 'application/json' } }));
    } catch { /* storage unavailable: the link may still open directly */ }
    const wins = await self.clients.matchAll({ type: 'window', includeUncontrolled: true });
    for (const w of wins) {
      try { await w.focus(); w.postMessage({ open: url }); return; } catch { /* backgrounded app may refuse focus */ }
    }
    try { await self.clients.openWindow(url); } catch { /* nothing more to try */ }
  })());
});
