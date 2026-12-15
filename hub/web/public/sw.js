// The egzo hub service worker: the app shell's hashed Vite assets, an offline page, and Web Push notifications.
//
// What it caches and what it never caches:
// - It caches only same-origin GET responses under /assets/, whose names carry Vite's content hash. Those are the app shell.
// - It never caches index.html, /api responses, events, terminals, previews or anything behind a session. The hub is live data, and
//   stale approvals would be dangerous. A navigation that cannot reach the hub gets the "hub unreachable" page instead.
//
// Vite replaces __EGZO_BUILD__ with a hash of the built assets, so a deploy activates a new cache and drops the old one.

const CACHE_PREFIX = "egzo-hub-assets-";
const CACHE = CACHE_PREFIX + "__EGZO_BUILD__";

const OFFLINE_HTML = `<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>Hub unreachable · egzo hub</title>
<style>
:root { color-scheme: dark; }
body { margin: 0; min-height: 100vh; display: grid; place-items: center; background: #000; color: #f5f5f5;
  font-family: "JetBrains Mono", ui-monospace, Menlo, Consolas, monospace; }
main { max-width: 32rem; padding: 2rem; }
h1 { margin: 0 0 1rem; font-size: 1.5rem; }
p { color: #b3b3b3; line-height: 1.5; }
a { display: inline-block; margin-top: 1rem; padding: 0.5rem 1rem; background: #ff9500; color: #140a00; text-decoration: none;
  border-radius: 4px; font-weight: 700; }
</style>
</head>
<body>
<main>
<h1>Hub unreachable</h1>
<p>The egzo hub cannot be reached. Check your connection and try again.</p>
<p><a href="/">Try again</a></p>
</main>
</body>
</html>`;

self.addEventListener("install", () => {
  // A new hub version takes over at once; activate drops the previous assets cache.
  self.skipWaiting();
});

self.addEventListener("activate", (event) => {
  event.waitUntil(
    (async () => {
      const keys = await caches.keys();
      await Promise.all(keys.filter((k) => k.startsWith(CACHE_PREFIX) && k !== CACHE).map((k) => caches.delete(k)));
      await self.clients.claim();
    })(),
  );
});

self.addEventListener("fetch", (event) => {
  const req = event.request;
  if (req.method !== "GET") return;
  const url = new URL(req.url);
  if (url.origin !== self.location.origin) return;

  if (req.mode === "navigate") {
    // Network only: the app is live data, and index.html is never cached. Offline, show "hub unreachable" rather than a stale shell.
    event.respondWith(
      fetch(req).catch(
        () =>
          new Response(OFFLINE_HTML, {
            status: 503,
            statusText: "Service Unavailable",
            headers: { "Content-Type": "text/html; charset=utf-8", "Cache-Control": "no-store" },
          }),
      ),
    );
    return;
  }

  if (url.pathname.startsWith("/assets/")) {
    event.respondWith(
      (async () => {
        const cache = await caches.open(CACHE);
        const hit = await cache.match(req);
        if (hit) return hit;
        const response = await fetch(req);
        if (response.ok && response.type === "basic") await cache.put(req, response.clone());
        return response;
      })(),
    );
  }
  // Everything else (API, events, terminals, previews) goes straight to the network and is never cached.
});

// Web Push: the payload is only "something needs you" and a link. Details load after sign-in.
self.addEventListener("push", (event) => {
  let data = {};
  try {
    if (event.data) data = event.data.json();
  } catch {
    try {
      data = { body: event.data ? event.data.text() : "" };
    } catch {
      data = {};
    }
  }
  const title = typeof data.title === "string" && data.title ? data.title : "Something needs you";
  const body = typeof data.body === "string" && data.body ? data.body : "Open the hub to see what is waiting.";
  const url = typeof data.url === "string" && data.url.startsWith("/") && !data.url.startsWith("//") ? data.url : "/inbox";
  event.waitUntil(
    self.registration.showNotification(title, {
      body,
      icon: "/icons/icon-192.png",
      badge: "/icons/icon-192.png",
      tag: "egzo-inbox",
      renotify: true,
      data: { url },
    }),
  );
});

self.addEventListener("notificationclick", (event) => {
  event.notification.close();
  const raw = event.notification.data && event.notification.data.url;
  let target = new URL(self.location.origin + "/inbox");
  try {
    const parsed = new URL(raw, self.location.origin);
    if (parsed.origin === self.location.origin) target = parsed;
  } catch {
    /* keep /inbox */
  }
  event.waitUntil(
    (async () => {
      const windows = await self.clients.matchAll({ type: "window", includeUncontrolled: true });
      for (const client of windows) {
        if (new URL(client.url).origin !== self.location.origin) continue;
        try {
          await client.focus();
        } catch {
          /* the client may have gone away */
        }
        if ("navigate" in client) {
          try {
            const navigated = await client.navigate(target.href);
            if (navigated) return;
          } catch {
            /* an uncontrolled client cannot navigate: open the link in a window instead */
          }
        }
        break;
      }
      await self.clients.openWindow(target.href);
    })(),
  );
});
