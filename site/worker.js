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
    if (url.pathname === "/install.sh" && response.status === 200) {
      const headers = new Headers(response.headers);
      headers.set("Content-Type", "text/plain; charset=utf-8");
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
