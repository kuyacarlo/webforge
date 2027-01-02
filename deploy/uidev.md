# Hosted dashboard demo

This image runs the seeded, fake-auth UI demo without Postgres, OAuth, or the
production workspace engine. It listens on the container's port 8090 and serves
the dashboard under `/app`.

Deploy this UI alongside both demo projects from the workspace root:

```sh
./projects/webforge/deploy/deploy-demos.sh
```

The command rebuilds this UI, starts its Quadlet, deploys WebForge’s landing
Worker and `/app` route, then deploys Outpost’s landing and console Workers.
Override `WEBFORGE_DEMO_HOST`, `WEBFORGE_DEMO_HOSTNAME`, or `SSH_CONFIG` when
the demo host differs from the default.

To install only this UI service, build and install the user Quadlet:

```sh
podman build -f deploy/Containerfile.uidev -t localhost/webforge-uidev:latest .
install -D -m 0644 deploy/quadlet/webforge-uidev.container \
  "$HOME/.config/containers/systemd/webforge-uidev.container"
systemctl --user daemon-reload
systemctl --user enable --now webforge-uidev.service
```

The container joins the existing `ferretops-app` Podman network used by the
`ferretops-app-origin` Cloudflare Tunnel. Add the
`webforge-origin.kuyacarlo.dev` public-hostname rule and forward it to
`http://webforge-uidev:8090`. The Worker uses that hostname as its origin
target; the browser stays on `webforge.kuyacarlo.dev/app`.

For a different instance, set `WEBFORGE_UI_LISTEN` and
`WEBFORGE_UI_BASE_PATH` in the Quadlet, and configure the Worker
`WEBFORGE_ORIGIN_HOST` variable to the corresponding tunnel public hostname.
