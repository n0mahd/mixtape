const ASSET_CONTENT_TYPES = {
  "/install.sh": "text/plain; charset=utf-8",
  "/site.css": "text/css; charset=utf-8",
  "/site.js": "application/javascript; charset=utf-8",
};

export default {
  async fetch(request, env) {
    const url = new URL(request.url);
    if (url.hostname !== "mxtp.dev") {
      return Response.redirect(
        `https://mxtp.dev${url.pathname}${url.search}`,
        301,
      );
    }
    const response = await env.ASSETS.fetch(request);
    const contentType = ASSET_CONTENT_TYPES[url.pathname];
    if (contentType && response.status === 200) {
      const headers = new Headers(response.headers);
      headers.set("Content-Type", contentType);
      headers.set("Cache-Control", "public, max-age=300");
      headers.set("X-Content-Type-Options", "nosniff");
      return new Response(response.body, {
        status: response.status,
        statusText: response.statusText,
        headers,
      });
    }
    return response;
  },
};
