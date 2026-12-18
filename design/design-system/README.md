# WebForge

WebForge is a self-hostable cloud development environment: open any Git repo in a ready-to-code container with an editor in the browser. This design system covers the app (dashboard, workspace screens, admin) and the marketing site. It is dark-first, dense, and built to look like a tool developers already trust.

## Color, and why these colors

Developers spend hours in dark editors and terminals, so the palette borrows that world instead of fighting it.

- **Cool near-black ground (`bg`, `surface`).** Pure black against white text causes halation and fatigue over long sessions; a slightly blue-tinted charcoal reads as calm and "technical" and matches most editor themes.
- **Cobalt accent (`accent`).** Blue is the color developers already associate with links, selection, focus and the cursor; it signals trust and concentration rather than urgency. It is used for the one primary action on a view, focus rings and progress, never for decoration.
- **Status colors carry the CI mental model.** Green (`running`) is a passing build: it means "go". Amber (`building`) means work in progress or attention, like a yellow check. Red (`failed`) is a failed build. These are the colors developers react to instantly from GitHub, GitLab and every CI tool, so we keep their meaning exactly and never reuse them for branding.
- **Blue and amber, not red and green, separate the two most common states** (building vs running), and every status also shows a word, so color-blind users never depend on hue.
- **Low saturation everywhere else.** Greys (`text-2`, `text-3`) are slightly cool to match the ground. Nothing glows, nothing gradients.

Contrast: body text on `bg` and `surface` is above 10:1; `text-3` is the lowest grey allowed for text and stays above 4.5:1 on `surface`. Primary buttons use `on-accent` text on `accent`.

## Type

- **Inter** (`sans`) for all UI text.
- **Space Grotesk** 600 (`display`) for page titles, hero headlines and the wordmark only.
- **JetBrains Mono** (`mono`) for anything a developer would copy: repo names, branches, ports, URLs, logs, code.

All three are Google-hosted. Sizes are in the Text, Display and Code groups; body is 14 px in the app and 16–18 px on the marketing site.

## Layout and shape

- Spacing steps of 4 and 8 (`space-1` to `space-8`). Cards pad at `space-4`; pages at `space-8`.
- Small radii: `radius-sm` for controls, `radius-lg` for cards, `radius-pill` only for status pills and tags.
- Borders, not shadows, separate surfaces. The only shadows are on floating things (popovers, the product demo window).
- App pages: a 232 px sidebar plus fluid content; under phone width the sidebar stacks on top, tables scroll inside their box.

## Voice

Plain, specific, developer-to-developer. Headlines name the category ("Cloud dev environments on hardware you own"). Subheads are one factual sentence. Buttons are verbs with an object ("Get started", "Open in browser"). Unknown facts are placeholders in brackets (`[PRICE]`), never invented numbers.

## Rules (do not break)

- No eyebrow or kicker labels above headings.
- No code or install commands shown inline in a hero; put them in a popover on the button.
- No competitor trademarks in our own headlines or taglines.
- No gradients, glows, glassmorphism, emoji icons or left-border accent cards.
- Every page header carries Sign in and a solid "Get started".
- Status is always a colored dot plus a word.

## Iconography

Inline stroke icons, 16 px, 2 px stroke, round caps, `currentColor`. The mark is a stylised anvil-and-hammer line drawing in `accent`; no logo file exists yet, so use the wordmark set in Space Grotesk 600.
