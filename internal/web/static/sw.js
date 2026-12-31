// Only says so when the server can't be reached. Nothing of your PRs is kept
// on the phone.
const offline = `<!doctype html><html lang="en"><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
<title>worklist</title><style>:root{color-scheme:light dark}body{font:16px/1.5 system-ui;max-width:320px;margin:25vh auto;padding:0 16px;text-align:center}a{display:inline-block;padding:12px}</style>
<h1>Can't reach worklist</h1><p>Your computer may be asleep, or the VPN is off.</p><a href="">Try again</a>`;

self.addEventListener("install", () => self.skipWaiting());
self.addEventListener("activate", (e) => e.waitUntil(self.clients.claim()));
self.addEventListener("fetch", (e) => {
  if (e.request.mode !== "navigate" || e.request.method !== "GET") return;
  e.respondWith(fetch(e.request).catch(() => new Response(offline, { headers: { "Content-Type": "text/html; charset=utf-8" } })));
});
