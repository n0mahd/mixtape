export default {
  fetch(request, env) {
    const url = new URL(request.url);
    if (url.hostname !== "docs.mxtp.dev") {
      return Response.redirect(
        `https://docs.mxtp.dev${url.pathname}${url.search}`,
        301,
      );
    }
    return env.ASSETS.fetch(request);
  },
};
