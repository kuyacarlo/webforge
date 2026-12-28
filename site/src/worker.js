export default {
  async fetch(request, env) {
    const url = new URL(request.url);
    if (url.pathname === "/app" || url.pathname.startsWith("/app/") || url.pathname.startsWith("/.well-known/acme-challenge/")) {
      const origin = new URL(request.url);
      origin.hostname = env.WEBFORGE_ORIGIN_HOST;
      return fetch(new Request(origin, request));
    }
    return env.ASSETS.fetch(request);
  },
};
