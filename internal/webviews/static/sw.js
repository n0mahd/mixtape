// Mixtape's service worker, served at /sw.js so its scope is the whole hub. It is here only
// so the hub can be installed as an app. It caches nothing and answers no request itself
// (there is no fetch handler), so every page and API call goes to the hub over the network
// and no signed-in page ever lands in CacheStorage. On activation it clears any cache an
// older worker might have left.
self.addEventListener("install", function () {
  self.skipWaiting();
});

self.addEventListener("activate", function (event) {
  event.waitUntil(
    caches.keys()
      .then(function (names) { return Promise.all(names.map(function (n) { return caches.delete(n); })); })
      .then(function () { return self.clients.claim(); })
  );
});
