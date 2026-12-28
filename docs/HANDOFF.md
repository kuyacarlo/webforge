# WebForge — Build Handoff

Updated 2026-11-23 · Karlo

## Mission

Build the month-3 proof of concept of WebForge: a self-hostable cloud development environment (CDE) that opens any Git repo in a ready-to-code container with an editor in the browser. Nothing exists yet; you start from an empty repo.

**Positioning (do not drift from this):** a self-hostable CDE in the spirit of GitHub Codespaces that works with **any Git host** (GitHub, GitLab, Forgejo, Gitea). It is **not** a Forgejo-only tool. Never use the word "Codespaces" in product copy or UI (trademark risk); compare to it only in neutral tables.

**Two ways to run it:**

- **Self-hosted:** one Linux box with a Docker-compatible engine. This is the PoC target.
- **WebForge Cloud:** a hosted version, later. Design data models so the same code can run multi-tenant, but build nothing Cloud-specific in the PoC.

**The thinnest end-to-end slice to ship first:** sign in with a Git provider → pick a repo → workspace built from base config + optional devcontainer.json → openvscode-server in the browser on its own subdomain → stop, start, rebuild, delete.

**Non-goals for the PoC:** Kubernetes or multi-host, prebuilds, live PR twins, docker-compose devcontainers, SSO/SCIM, billing, the hosted Cloud, desktop IDE/SSH access, the in-workspace AI agents panel shown in the marketing demo. Each of these appears in the designs as a future feature; build the UI slot only where it is cheap, otherwise leave it out.

## Design source of truth

The approved designs live on the [WebForge UI canvas](https://claude.ai/artifact/UA1diqnZDDVmqQ7cEGmK6q). Every screen there is a working page with real markup, copy and interactions. Match layout, copy and behavior; read its HTML for exact values. Where this doc and the canvas disagree, the canvas wins on look, this doc wins on behavior.

**App (PoC scope)**

| Screen | Canvas file | Route | Notes |
| --- | --- | --- | --- |
| Sign in | Login.dc.html | /login | Centered card: one "Continue with <provider>" button per configured provider (host shown on the right), scope list, links to Sign up and "Can't sign in?" |
| Sign up | Signup.dc.html | /signup | Provider buttons only, plus "By continuing you agree to Terms and Privacy". Email comes from the provider and is confirmed on /verify |
| Verify email | VerifyEmail.dc.html | /verify | 6-digit code, 15-minute expiry, single use; unverified users can't create workspaces |
| Signed out | SignedOut.dc.html | /signed-out | Reminds people to sign out of their Git provider on shared machines |
| First run | Onboarding.dc.html | /welcome | Filterable list of the user's repos with Open buttons, clone-URL field, compact Setup checklist (1 of 3). No templates |
| Workspaces dashboard | Main.dc.html | / | Filter tabs with counts, search, table (workspace, status, machine, last active, actions). No tips box, no subtitle |
| New workspace | NewWorkspace.dc.html | /new | Repo, branch, machine, live Resolved config panel |
| Building | Building.dc.html | /w/:id/build | Step list + streaming log, Cancel build |
| Workspace detail | Workspace.dc.html | /w/:id | Tabs: Ports, Config, Lifecycle, Events (fixed-height panels) |
| In-browser IDE | IDE.dc.html | /w/:id/ide | WebForge bar over openvscode-server, ports popover, idle warning with Keep running |
| Team | Team.dc.html | /team | Invite, roles (Owner, Admin, Billing, Member), remove, revoke invite |
| Settings: Profile | Settings.dc.html | /settings | Change email (code to new address), Git connections, dotfiles, secrets, defaults, link to delete |
| Settings: Notifications | Notifications.dc.html | /settings/notifications | Toggles; security + billing rows show "Always on" text, not a locked switch |
| Settings: API keys & webhooks | ApiKeys.dc.html | /settings/api | Keys shown once, 90-day max expiry; HMAC-signed webhooks |
| Settings: Billing (Cloud only) | Billing.dc.html | /settings/billing | Upgrade, downgrade, self-serve cancel, invoices (PDF), payment portal |
| Settings: License (self-hosted only) | License.dc.html | /settings/license | Activate key (online/offline), instance info, seat assignment |
| Delete account | DeleteAccount.dc.html | /settings/delete | Lists deleted vs anonymized data, export first, type username to confirm |
| Instance admin | Admin.dc.html | /admin | Self-hosted admins only: host meters, webforge.yml, policies, Git providers, users (disable), feature flags, all workspaces (Force stop on running rows only) |
| Unsubscribe | Unsubscribe.dc.html | /unsubscribe?t= | One click, no sign-in |
| Not found / Error | NotFound.dc.html, ServerError.dc.html | 404, 500 | Error ID on 500, never a stack trace |

**Ops panel (WebForge Cloud staff only, separate auth, every action audited)**

| Screen | Canvas file | Route | Notes |
| --- | --- | --- | --- |
| Users | OpsUsers.dc.html | /ops/users | Console layout: stat strip that filters, search + plan + provider filters, checkbox rows with bulk bar, pagination, right drawer (Overview / Workspaces / Sessions / Notes), inline confirm before disabling |
| Workspaces & hosts | OpsFleet.dc.html | /ops/hosts | Fleet stat strip, host table (CPU/mem/disk meters, agent version, drain), sortable running-workspaces table with Force stop |
| Feature flags | OpsFlags.dc.html | /ops/flags | Off / 5% / 25% / 50% / On with rollout bar, On/Partial/Off filter, sticky per org, per-org overrides |
| Audit log | OpsAudit.dc.html | /ops/audit | Append-only; filter by action, actor type, time range, text; risky actions tinted red; rows expand to JSON payload; CSV export |

**Marketing site (separate, can be static)**

| Page | Canvas file | Notes |
| --- | --- | --- |
| Home | Home.dc.html | 3-chapter demo (Code with agents panel, Run with live app preview, Review with PR twin), install popover |
| Pricing | Pricing.dc.html | Cloud / Self-hosted switch, own tiers and compare table each |
| Education | Education.dc.html | Course flow, pilot request form |
| Self-host | SelfHost.dc.html | Requirements, OAuth app, DNS, install script or Compose |
| Docs | Docs.dc.html | Fixed 16rem sidebar; every nav item is a real page at launch (no "(coming)" items) |
| Changelog | Changelog.dc.html | Release list (no filter until there are more entries) |
| Upgrade notes | UpgradeNotes.dc.html | docker compose upgrade, backup and rollback steps |
| Help center | Help.dc.html | FAQ, including sign-in help (there are no WebForge passwords) |
| Contact | Contact.dc.html | Form + visible support@ address |
| Terms, Privacy | Terms.dc.html, Privacy.dc.html | Drafts: fill [COMPANY], [REGION], processors; lawyer review before launch |

The marketing site is lower priority than the app. Build it after the PoC slice works, or in parallel by a separate agent.

## Architecture

One Go control plane talks to one container engine; every workspace is a container with a small Go agent inside, and all browser traffic enters through Caddy.

_(Diagram: see the live handoff doc at https://claude.ai/artifact/ShdZFTEcsJ6CAAY37st37h)_

| Decision | Choice | Why |
| --- | --- | --- |
| API / control plane | Go (single binary) | Owner's stack; one process to run on a homelab |
| Database | PostgreSQL | Planned stack; use `pgx` + plain SQL migrations (`goose` or `golang-migrate`) |
| App frontend | Next.js 15 (App Router) | Planned stack. If it slows you down, server-rendered Go templates + htmx are acceptable; ask first |
| Reverse proxy / TLS | Caddy | Wildcard TLS for `*.ws.<domain>`; Caddy only terminates TLS and forwards to the Go API |
| Workspace routing | Inside the Go API (`httputil.ReverseProxy`) | Auth check + subdomain → container lookup in one place; no Caddy admin-API churn |
| Container engine | Docker Engine API via the official Go SDK | Must also work against **Podman's Docker-compatible socket**: the owner's server runs rootless Podman |
| Devcontainer build | **Wrap** `@devcontainers/cli` (`up`, `build`, `read-configuration`, `exec`) | Do not fork it. A thin Go wrapper named `forge-container` shells out to the upstream CLI |
| Browser IDE | openvscode-server, injected into the workspace image at `/opt/webforge` | Works in arbitrary images; extensions from Open VSX |
| In-workspace agent | Small static Go binary, also in `/opt/webforge` | Heartbeat, idle detection, port discovery, lifecycle-hook status |
| License | MIT (decided 2026-12-25) | `LICENSE` holds the MIT text |

Repo layout (monorepo, pnpm for JS):

```
webforge/
  cmd/webforge/        # API + proxy binary
  cmd/agent/           # in-workspace agent
  cmd/forge-container/ # wrapper around @devcontainers/cli
  internal/            # config, workspace, provider, proxy, store
  migrations/
  web/                 # Next.js app
  site/                # marketing site (later)
  deploy/              # install.sh, compose.yaml, Caddyfile
```

## Config layering

WebForge works like a devcontainers backend with its own config underneath: the admin's `webforge.yml` is the base, the repo's devcontainer.json is an optional overlay, and the user layer adds dotfiles and secrets. This is the core product idea; get it right before anything else.

**Precedence, highest first:**

1. `locked:` fields in `webforge.yml` (resources, idle timeout, network, port visibility ceiling, runArgs policy). Never overridable.
2. The repo's `.devcontainer/devcontainer.json` (or `.devcontainer.json`).
3. `defaults:` in `webforge.yml` (image, features, IDE).
4. User layer: dotfiles repo + install command, secrets as env vars.

**Merge rules:**

- Scalars in devcontainer.json replace the base value.
- `features` and `forwardPorts` merge, repo entries last; duplicates collapse to the repo's version.
- A repo asking above a locked limit is capped, and the build log says which field was capped and why.
- `runArgs`, `privileged`, `capAdd`, `mounts` outside the workspace are ignored unless the admin allows them.
- No devcontainer.json → the workspace boots on `defaults.image`. Rebuild picks up a newly added file.
- Keep a record of which layer set each field: the New workspace "Resolved config" panel and the Workspace → Config tab show it with colored chips (grey = platform, orange = repo, blue = user).

**webforge.yml (shape to implement):**

```yaml
defaults:
  image: webforge/base:bookworm
  features:
    - ghcr.io/devcontainers/features/common-utils:2
    - ghcr.io/devcontainers/features/git:1
  ide: openvscode-server

locked:
  resources:
    sizes:
      small:  { cpu: 2, memory: 4Gi, disk: 10Gi }
      medium: { cpu: 4, memory: 8Gi, disk: 20Gi }
    maxPerUser: 2
  idleTimeout: 30m
  network: isolated
  portVisibility: { default: private, max: org }
  runArgs: deny

overlay:
  devcontainer: true
  allowFeatures: ["ghcr.io/devcontainers/*"]
```

Implementation: resolve the merged config in Go first, write it out as a generated devcontainer.json in a temp dir, then hand that to `@devcontainers/cli up`. The upstream CLI never sees the raw repo file. Unit-test the resolver with table tests covering every merge rule above.

## Data model, API and lifecycle

The state machine below is the contract between API, UI and agent: every workspace is in exactly one state, and only the listed transitions are legal.

_(Diagram: see the live handoff doc at https://claude.ai/artifact/ShdZFTEcsJ6CAAY37st37h)_

Stop removes the container but keeps the volume, so start skips the build; rebuild always runs the full build step list.

**Tables (Postgres):**

| Table | Key columns |
| --- | --- |
| users | id, display_name, avatar_url, is_admin, created_at |
| git_providers | id, kind (github, gitlab, forgejo, gitea), base_url, oauth_client_id, oauth_client_secret (encrypted) |
| git_connections | id, user_id, provider_id, external_login, access_token + refresh_token (encrypted), scopes, expires_at |
| workspaces | id, owner_id, name, provider_id, repo_full_name, branch, commit_sha, machine_size, state, container_id, volume_name, last_active_at, created_at |
| workspace_configs | workspace_id, resolved_json, sources_json (field → layer), devcontainer_path |
| builds | id, workspace_id, status, step, started_at, finished_at, log_ref |
| ports | workspace_id, port, label, visibility (private, org, public), source (forwardPorts, agent) |
| secrets | id, user_id, name, value (encrypted), scope_repo (null = all) |
| user_settings | user_id, dotfiles_repo, dotfiles_install, default_size, idle_minutes |
| events | id, workspace_id, actor_id, kind, message, created_at |

Encrypt tokens and secret values with a key from the environment (`WEBFORGE_SECRET_KEY`), AES-GCM. Never log them.

**HTTP API (JSON, cookie session, CSRF on writes):**

```
GET    /auth/:provider/login        start OAuth
GET    /auth/callback               finish OAuth, create session
GET    /api/me
GET    /api/repos?provider=&q=      list repos from the user's Git connection
POST   /api/config/resolve          {repo, branch, size} -> resolved config + per-field sources (powers the New workspace panel)
GET    /api/workspaces
POST   /api/workspaces              create + start build
GET    /api/workspaces/:id
POST   /api/workspaces/:id/start | /stop | /rebuild
DELETE /api/workspaces/:id
GET    /api/workspaces/:id/build/stream   SSE: step changes + log lines
GET    /api/workspaces/:id/ports
PATCH  /api/workspaces/:id/ports/:port    {visibility}
GET    /api/workspaces/:id/events
GET|PUT /api/settings, /api/secrets
GET|PUT /api/admin/config           webforge.yml text, validated server-side
GET    /api/admin/host              cpu, memory, disk, running count
POST   /agent/heartbeat             agent -> API, per-workspace token
```

**Build steps (match the Building screen exactly):** clone (scoped token, depth 1) → resolve config → build image (BuildKit cache) → install features → inject IDE + agent → onCreateCommand → postCreateCommand → apply dotfiles → ready.

**Idle detection:** the agent reports editor connections, terminal input and port traffic every 30 s. No activity for `idleTimeout` → stop. The IDE shows a warning 5 minutes before ("Idle for 25 min. Stopping in 5 min") with a Keep running button.

## Networking, auth and security

Every workspace and every forwarded port gets its own subdomain, and every request to one passes the Go API's auth check before it reaches a container.

**Hostnames:**

- Public site: `webforge.<domain>/` (static marketing site)
- Dashboard: `webforge.<domain>/app`
- IDE: `<workspace>.ws.<domain>` (openvscode-server on an internal port, connection token injected by the proxy)
- Ports: `<port>-<workspace>.ws.<domain>`; PR twins later use `<port>-pr-<n>.ws.<domain>`
- Caddy holds one wildcard cert for `*.ws.<domain>` (DNS-01) and forwards everything to the API.

**Port visibility:** private (owner only) by default; org (signed-in members of the repo's org on the Git host); public only if the admin policy allows it. Enforce in the proxy, never in the container. WebSockets must pass through.

**Subdomain safety:** user content runs on `*.ws.<domain>`, so the session cookie lives on the dashboard host only. Ports get a separate short-lived, host-scoped cookie minted by a redirect through the dashboard. Never set a cookie on the parent domain.

**Auth:** OAuth2 against each configured Git provider (GitHub, GitLab, Forgejo, Gitea). The first user to sign in becomes admin. Clone with a short-lived token scoped to the one repo where the provider supports it; otherwise use the user's token through a git credential helper inside the container that calls back to the API. Tokens never land in the image or on the volume.

**Isolation (PoC baseline):**

- One Docker network per workspace; no workspace can reach another or the API's internal ports except the agent endpoint.
- Drop `--privileged`, no host mounts, cgroup CPU and memory limits from the machine size, disk quota on the volume where the storage driver allows.
- Docker-in-Docker off by default (admin toggle). gVisor (`runsc`) runtime as an admin toggle for untrusted repos.
- Run workspace processes as a non-root user (`dev`).

## Frontend

The UI is a quiet, dark, tool-like interface with one cobalt accent and CI-style status colors. The [WebForge design system](https://claude.ai/artifact/4aMcQbf2CcnNZAub225ZDh) is the source for tokens and the reasoning behind them; read its README first. The canvas already uses these values.

**Tokens:**

| Token | Value | Use |
| --- | --- | --- |
| bg | #0C1017 | Page |
| bg-raised | #10151D | Sidebar, headers |
| surface | #151B24 | Cards, tables, inputs |
| surface-hover | #1C2430 | Active nav, selected rows |
| border | #242D3A | Card and table borders |
| border-strong | #33404F | Inputs, secondary buttons |
| text | #E7ECF2 | Primary text |
| text-2 | #B3BDCA | Secondary text |
| text-3 | #95A1B0 | Muted labels (lowest allowed) |
| accent | #4C9AFF | Primary buttons (text #04101F), focus, active tab underline |
| link | #8EC2FF on accent-soft #0F2340 | Links, tags |
| running | #5EE0A0 on #0F2A1F | Status: running, passed |
| building | #F5C46B on #2D2410 | Status: building, warning |
| stopped | #B3BDCA on #1C2430 | Status |
| failed | #FCA5A5 on #2E1517 | Status, destructive buttons (border #5B2A2D) |

Fonts: Inter (UI), Space Grotesk 600 (page titles and the wordmark), JetBrains Mono (repos, branches, ports, logs, code). Radii: 8 (controls), 10–12 (cards), 999 (pills). Status always shows a word plus a dot, never color alone.

**Components to build once:** sidebar nav, status pill, data table (horizontal scroll under 820 px), tab bar (underline style), segmented control, radio cards (repo, machine), switch, toast/banner, log viewer, code block with copy button, popover.

**Behaviors that matter:**

- Dashboard filter tabs recount live; empty state reads "No workspaces in this view."
- New workspace: picking a repo or machine re-calls `/api/config/resolve` and re-renders the chips; sizes above host capacity are disabled with the reason ("Not enough free memory").
- Building: SSE drives the step list, progress bar and log; "Open when ready" stays disabled until the ready step.
- Workspace detail: port visibility is a select; Public is disabled with "(admin disabled)" when policy forbids it.
- Every page works at phone width: the sidebar stacks, toolbars wrap, tables scroll in their box.
- Real `<button>`, `<a href>`, `<label>` + `<input>`; `aria-label` on icon-only buttons; 44 px touch targets; text contrast at least 4.5:1.

**Marketing-only behaviors:** the Home demo auto-advances through 3 chapters (8 s each), pauses on click, and starts paused under `prefers-reduced-motion`. The install command lives in a popover on hover/focus of "Install on your server", never inline. Every site header has Sign in + a solid "Get started" button.

**Design rules every screen already follows (keep them when you build):**

- Sizes in rem, em, ch, % or viewport units, never px. Text never below 1rem; tap targets at least 2.75rem.
- No shadows on bordered elements, no gradients, glows or glass.
- Accent blue only on primary buttons, links and focus. Status colour always sits next to a word.
- Nothing small above a heading: no eyebrows, badges or breadcrumbs stacked over an h1–h3.
- Icons are inline strokes at 1.5 width, sized in em beside their text.
- Every visible control does something. Where the canvas shows a confirmation message at the bottom of the screen, the real action goes there.
- Popovers hide with display: none; tab panels keep a fixed height so nothing jumps.
- Headings use text-wrap: balance, paragraphs text-wrap: pretty.
- No invented numbers or claims in copy. Bracketed values like [PRICE] are placeholders the owner fills in; a shipped page has none.

## Plan, done criteria and rules

Ship in this order; each step ends with something you can demo on the owner's homelab.

1. **Spikes (week 1–2):** wrap `@devcontainers/cli up` from Go against Podman's Docker socket; inject openvscode-server + agent into an arbitrary image; wildcard TLS through Caddy to a Go proxy.
2. **Auth + repos (week 3–4):** GitHub and Forgejo OAuth first, GitLab and Gitea next; repo list; Postgres schema + migrations.
3. **Config resolver (week 4):** `webforge.yml` + devcontainer.json merge, fully table-tested.
4. **Workspace lifecycle (week 5–7):** create, build with SSE logs, start, stop, rebuild, delete; volumes; scoped clone.
5. **Proxy + ports (week 8–9):** IDE and port subdomains, visibility, WebSockets, cookie isolation.
6. **UI (week 10–11):** the eight app screens from the canvas, idle auto-stop + warning.
7. **Hardening + demo (week 12):** install script, Compose file, run on the owner's server, record a demo.

**Done when:**

- [ ] A fresh Linux box goes from `install.sh` to a signed-in dashboard in under 15 minutes.
- [ ] A repo with no devcontainer.json opens in the browser editor on the base image.
- [ ] A repo with devcontainer.json (image + 2 features + postCreateCommand + forwardPorts) builds, and the Config tab shows the right layer for every field.
- [ ] A repo asking for more CPU than its locked size is capped, and the log says so.
- [ ] Port 3000 is reachable at its subdomain for the owner and returns 403/redirect for anyone else.
- [ ] An idle workspace stops on its own; its volume survives stop and start.
- [ ] Same flow passes on Docker Engine and on rootless Podman.

**Working rules (the owner's standing conventions):**

- State your assumptions before building. TDD: write the failing test first; prefer real end-to-end tests over mocks.
- pnpm only for JS. Podman is the owner's engine; never assume Docker-only behavior.
- Git: GPG-signed commits with Signed-off-by, SSH remotes, branch prefixes `feat/` `fix/` `chore/`, one purpose per commit, no blind `git add .`, no `--no-verify`. One issue → one branch → one PR with "Closes #N".
- Look before you delete or overwrite; prefer reversible actions; never `pkill -f` patterns that could kill your own process.
- Keep this handoff current. If you stop mid-task, commit finished work, write what's left, open a draft PR.
- Frontend: no eyebrow/kicker labels above headings, no inline install commands, no "Codespaces" in copy (see the companion design-skill brief).

**Open decisions (ask, don't guess):**

- License: MIT (decided 2026-12-25). Permissive: commercial use is allowed; revisit only if a source-available license is ever needed.
- Next.js vs Go templates for the app UI.
- Prices, core-hour quotas, install URL and image name are placeholders on the canvas (`[PRICE]`, `[HOURS]`, `[INSTALL URL]`, `[IMAGE]`).

**Added since the first handoff:**

- Build order after the PoC: auth (sign up, verify, sign out) → account (settings tabs, team, delete) → billing or license → system pages (404, 500, contact, help) → ops panel → marketing site.
- Account deletion must really delete: workspaces, volumes, secrets, tokens (revoked at the provider), email and name. Only audit events (anonymized) and invoices remain.
- Billing: cancel is self-serve and takes effect at period end; invoices come from the payment processor's portal.
- Ops panel runs behind separate staff auth; every action writes to an append-only audit log.
- Hide Admin from non-admin users in the app sidebar.
- Still open: free self-hosted has unlimited users and private repos (may undercut Maker); Open Graph preview image; Terms and Privacy need real entity details and legal review.

## Changes on Nov 23 (read this if you saw an earlier version)

The whole UI got a "would I want this?" pass. Build to the canvas as it is now.

- **App sidebar** is a fixed 15rem rail. The host memory/disk box was removed from it (host numbers live on /admin only). The footer is avatar, username, provider host and an icon-only Sign out button.
- **Settings tabs** show one edition's tab: Cloud shows Billing, self-hosted shows License. Never both.
- **Sign in / Sign up** are centered single cards with provider buttons. No marketing column on /login.
- **First run** is repo-first. Templates were cut: a repo with no devcontainer.json already boots on the base image. A "New repo from template" option can come later on /new.
- **Ops panel** was rebuilt as a dense console: top bar with a `production` environment badge and a jump-to search, nav rail with live counts, stat strips, filters, bulk actions, pagination and a detail drawer. Disabling an account needs an inline confirm.
- **Cut:** cookie banner (use cookieless analytics), dashboard tips box, "SSH & desktop editors – Coming later" card, "(coming)" docs nav items, the 404's third button, two false Home claims.
- **Copy:** no ALL-CAPS labels anywhere (table headers included). No lines that narrate the UI ("Click a row to see its details", "Every action here is written to the audit log").
- **Sample data:** in-app mockups use plausible sample values (names, dates, sizes). Only undecided business facts stay bracketed: `[PRICE]`, `[HOURS]`, `[AMOUNT]`, `[DOMAIN]`, `[INSTALL URL]`.

## What's in the handoff zip

- `screens/*.dc.html` + `screens/canvas.json`: the canvas source files. Read these for exact markup, copy, styles and state logic.
- `preview/*.html`: each screen as a standalone page. Open in a browser and click around; no build step.
- `screenshots/*.png`: full-page renders at 1440px wide.
- `design-system/tokens.json`, `design-system/README.md`: color, type and spacing tokens with the reasoning.
- `docs/SKILL-BRIEF.md`: the design-taste brief for the agent writing the frontend skill.
