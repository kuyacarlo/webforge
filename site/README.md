The public landing page stays at `/`. Cloudflare serves its static files through
the existing `webforge.kuyacarlo.dev` custom domain. The dashboard is available
at `/app`; `src/worker.js` forwards that path and Caddy's ACME HTTP-01 challenge
path to the configured origin hostname while the browser stays on the public URL.

Before deploying the Worker, add the `webforge-origin.kuyacarlo.dev` public-hostname
rule to the existing Cloudflare Tunnel and point it at the local demo service.
Keep that hostname out of the Worker custom-domain route. `WEBFORGE_ORIGIN_HOST`
is the Worker-to-origin target and is not a browser URL.
