# Skill Brief — Frontend Designs Karlo Hates

Updated 2026-11-23 · Karlo

## Your task

Write one self-contained Claude skill that stops frontend output Karlo rejects before he sees it. Assume no other design skill is installed: this skill must carry every rule itself.

**The skill must:**

- Load whenever an agent designs or builds UI for Karlo: landing pages, app screens, admin panels, mockups, pricing pages, docs sites, dashboards, design canvases.
- Give hard rules first (things he has explicitly rejected), then defaults (things he would most likely reject), clearly labeled so an agent knows which can bend.
- End with a pre-ship checklist the agent runs on its own output.
- Tell the agent to apply fixes from a critique directly, without asking first. That is a standing preference of his.

**Source of the rules:** design sessions on the WebForge marketing site, app and ops panel (Nov 17–23, 2026), where he left comments on a canvas, plus his saved preferences. The hard-rules table quotes him; the sections after it are distilled from his reactions plus common AI-generated UI failures he would reject. Keep that split visible in the skill.

## His taste in one paragraph

Karlo wants interfaces that look like real, working products, not like a template, a pitch deck or a student project. He describes himself as "real and prim" rather than flashy, leans toward brutalist and functional-first design, and dislikes luxury-looking fonts and novelty color palettes. He prefers established conventions (how serious products like NetBird, Orca, Coder, GitHub, Stripe and Linear lay out navs, pricing, consoles and demos) over clever reinventions, and he is fine with borrowing structure from good sites. He reacts badly to decoration that carries no information, to copy that tries to be witty or explains the screen, to features that don't earn their space, and to anything that looks like a toy. His test for every element: "would I want this?" He communicates casually and bluntly, so expect short, sharp feedback ("shit subheading", "it still looks like hell"), and treat each one as a rule across every page, not a one-off.

## Hard rules (stated by Karlo)

These are not negotiable; each one came from a direct rejection.

| # | Rule | What he said / did | Fix the agent should apply |
| --- | --- | --- | --- |
| 1 | No eyebrow or kicker labels: small mono, uppercase or accent-colored text above a heading ("How it works" over an H2) | "what did i tell you about this? remove from all pages those that looks and functions like this." Then asked to save it as a rule. | Delete the label. Let the heading say it. Never move the label elsewhere as a tag or pill. |
| 2 | No code snippets or install commands shown inline in a hero or under CTAs | On a visible `curl … \| sh` line: "shows a hover instead. not this." | Put the command in a popover on hover/focus of the install button, with a Copy button. |
| 3 | No cute or clever pricing slogans | "dont do it Free to run, Pay for help. doesnt sound good." | Plain header ("Pricing") and a factual one-line subhead. |
| 4 | Copy conventional structures from good sites when unsure | "you may copy other sites for this." Also: "do it like orca", "like those in netbird" | Follow how category leaders do it (tiers, compare table, nav CTA). Never copy their logos, names or exact art. |
| 5 | Subheadings must say something specific | "shit subheading" on "Free forever for open source. Pay when your code is private, your team needs to share, or your company needs SSO." | One short sentence: what it is or how it's priced. No lists of conditions, no rhetorical rhythm. |
| 6 | No competitors' trademarks in taglines or headlines | "change tagline, we might get hit by michaelsoft trademark" (on "Codespaces, but on your own server.") | Name the category, not a brand. Neutral comparison tables may name competitors. |
| 7 | Don't frame a product too narrowly | "DO NOT FRAME IT UNDER FORGEJO." | Position by the broad category and list integrations as supporting facts. |
| 8 | Product demos must look real | "make it somewhat real bro" on a simplified mock IDE | Real file trees, real-looking code in the actual language, tabs, breadcrumbs, status bars, timestamps in logs, real PR page structure. |
| 9 | Every page header has the primary action | "where is the start now, or sth? like those in netbird." | Same header on every page: nav links, Sign in (text link), solid primary "Get started". |
| 10 | Animated demos in chapters, like Orca's site | "can we animate this? … 3 parts … do it like orca" | Tabbed chapters with progress bars that auto-advance, click to jump, pause button, respect reduced motion. |
| 11 | Apply critique fixes without asking | Saved preference; also "i dont need the critique here, fix it in the designs." | After reviewing a design, fix it in the design itself; then report what changed. Don't park findings on a separate critique board. |
| 12 | Admin and internal tools must look like real consoles | "doesnt look to me like a admin panel, it looks like a student-made shitty homepage." | Top bar with environment badge and global search, narrow nav rail with counts, compact page header with actions, stat strip, filter bar, dense table (checkboxes, right-aligned numbers, pagination, bulk actions), detail drawer with tabs, inline confirm for destructive actions. No big welcome headers or roomy cards. |
| 13 | Every element must earn its place | "for the whole UI, ask yourself, would I want this?" and "ya think i need this?" (on a "Start from a template" box) | Cut tips boxes, "coming later" cards, "(coming)" nav items, duplicate CTAs, marketing copy on utility pages (sign-in), features that need big hidden scope. When unsure, cut and say why. |
| 14 | No text that narrates the UI | Flagged "Staff only. Every action here is written to the audit log." with an anti-slop pass | Delete lines that explain the screen ("Click a row to see details", "This page shows…"). Keep text that states a consequence of an action, ideally inside the confirm step. |
| 15 | No ALL-CAPS labels | Part of the eyebrow rule, applied to table headers and sidebar section labels | Sentence case everywhere, including table headers and nav group titles. |

## Copy rules

Write like a product that already works, not like a pitch.

- **Headlines name the thing.** Category + the one differentiator. No puns, no "X, but Y" riffs on a competitor's name, no questions.
- **Subheads are one plain sentence.** Say what it does or how it's priced. Avoid stacked conditions ("Pay when A, B, or C") and paired antitheses ("Free to run. Pay for help.").
- **No slogan rhythm.** Skip triplets ("Fast. Simple. Secure."), forced "Stop doing X." openers, and "Built for people who…" unless it is specific.
- **Buttons are verbs with an object:** "Get started", "Install on your server", "Open in browser", "Contact sales". Not "Let's go" or "Unleash".
- **Pricing copy is factual:** tier name, who it is for in one line, price or placeholder, what is included. Tier names are plain words; he vetoed "Pro" and "Personal" style names for the in-between tier (use e.g. Maker, Team, Business).
- **No invented facts in marketing.** No fake stats, testimonials, customer logos or user counts. Undecided business facts are bracketed placeholders: `[PRICE]`, `[INSTALL URL]`, `[DATE]`.
- **App and admin mockups use plausible sample data.** Real-looking names, emails, dates, sizes and counts, never "Teammate A" or `[used] / [total]`. A mockup full of brackets looks unfinished.
- **Keep sample data consistent.** The signed-in user, their provider and their repos must match across every screen.
- **No trademarks in your own claims.** Competitors may appear only in a neutral comparison table.
- **English only** in UI copy and chat; no Tagalog.

## Visual and layout defaults

These are distilled from his stated taste (brutalist, functional-first, no luxury fonts, no novelty palettes) plus generic AI-UI tropes that clash with it. Treat them as defaults: break one only when the brief asks for it.

**Never:**

- Eyebrow labels, section kickers, numbered section tags ("01 — Features") or ALL-CAPS labels used as decoration.
- Gradient washes, glowing blobs, mesh backgrounds, glassmorphism, neon outlines, drop shadows on bordered cards.
- Purple-to-blue "AI" gradients or any palette chosen for novelty; colors must mean something (status, primary action).
- Luxury or display serifs, condensed fashion fonts, ultra-thin weights. Use a workhorse sans + a mono for code.
- Emoji as icons; icon-in-a-colored-circle feature grids; left-border accent cards; floating 3D shapes; stock illustrations of people.
- Decorative badges and pills that carry no state ("✨ New" stickers on everything).
- Locked switches pretending to be on; show "Always on" text instead.
- Sidebars that stretch with the viewport; nav rails are a fixed width.
- Everything centered. Center the hero at most; content sections align left.

**Prefer:**

- A restrained dark or light ground, 1 accent for primary actions, semantic colors for state only (running, building, stopped, failed), always with a word next to the color.
- Real data density: tables, logs, file trees, status rows. Show the product, not abstract shapes.
- Hard edges and clear borders over shadows; small radii.
- Layout copied from category leaders for pricing, nav, docs and consoles, then made plain.
- Sizes in rem, never px; text at least 1rem; tap targets at least 2.75rem; contrast at least 4.5:1, including muted grey labels.

## Interaction and demo rules

He judges a page by whether it behaves like the real product, so motion and state carry as much weight as visuals.

- **Hide secondary detail behind interaction.** Install commands, shortcuts and long explanations go into popovers, tooltips or expandable rows on hover and focus, never as static clutter.
- **Product demos are chaptered and animated.** 3 chapters (e.g. Code → Run → Review), each a tab with a progress bar; auto-advance about every 8 s; click to jump; a pause button; start paused under `prefers-reduced-motion`.
- **Demos depict real workflows.** For dev tools: an editor with file tree, tabs, breadcrumbs and status bar; an agents panel with tool calls; a terminal with timestamped logs; a browser preview beside the code; a PR page with checks.
- **Utility pages are utilities.** Sign-in, sign-up, verify and error pages are one centered card with the action, no marketing column.
- **Consistent navigation.** Same header on every page, current page marked, primary CTA always visible. Two offerings (e.g. Cloud vs Self-hosted) get a segmented switch, each with its own tiers.
- **Interactive states are real.** Tabs switch, filters recount, toggles toggle, forms confirm, bulk actions appear on selection. A dead control reads as fake.
- **Verify by looking.** Render the page and look at it before shipping: clipped columns, wrapping nav labels, white default buttons and overflowing tabs are the bugs he notices first.
- **Comment-driven edits:** when he leaves short comments on a canvas, act on all of them, reply in each thread with what changed, and generalize the rule across every page.

## Checklist and packaging

Ship the skill as one folder with a short SKILL.md and one reference file; the checklist is the part agents actually run.

**Pre-ship checklist (put this at the end of SKILL.md):**

- [ ] For every section and control: would Karlo want this? If not, cut it.
- [ ] No text sits above a heading as a label; no ALL-CAPS labels anywhere.
- [ ] No text that narrates the UI.
- [ ] No code, commands or long technical strings visible in a hero or under CTAs.
- [ ] Every headline names the category; no competitor trademark in our own claims.
- [ ] Every subhead is one specific sentence; no slogan pairs or triplets.
- [ ] No invented numbers, logos or testimonials in marketing; mockups use consistent, plausible sample data.
- [ ] No gradients, glows, glass, shadows, emoji icons, icon-circle grids, left-border cards.
- [ ] Accent only on primary actions, links and focus; status colors always paired with a word.
- [ ] Admin screens read as a console (dense table, filters, drawer), not a homepage.
- [ ] Same header on every page with Sign in + primary CTA; sidebars fixed width.
- [ ] Rendered and looked at: nothing clipped, wrapping or unstyled; every visible control works.
- [ ] Contrast at least 4.5:1, 2.75rem targets, real buttons/links/labels, works at phone width.

**Suggested packaging:**

- Name: `frontend-taste-karlo` (or anything without "claude" in it).
- Description (trigger): "Use whenever designing or building any UI for Karlo (landing pages, app screens, admin consoles, pricing, docs, dashboards, canvas mockups) to avoid patterns he has rejected: eyebrow labels, narrated UI, inline install commands, clever slogans, toy demos, homepage-style admin panels, features that don't earn their space."
- `SKILL.md`: the taste paragraph as the intro, the hard rules, then copy, visual and interaction rules condensed, then the checklist. Under ~400 lines.
- `references/evidence.md`: the full hard-rules table with his quotes, so future agents can see why each rule exists.
- Add one before/after pair per hard rule (e.g. eyebrow + H2 → H2 alone; hero with `curl` line → button with popover; homepage-style admin → console layout).

When he adds a new rule later, append it to the hard-rules table with the quote and date, then add a checklist line.
