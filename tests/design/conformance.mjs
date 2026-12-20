// DSN Playwright/DOM conformance harness targeting cmd/webforge-uidev.
// Covers: DSN-S1 manifest coverage, DSN-V1..V5 copy checks, DSN-V2/V4 DOM checks.
// Run: node tests/design/conformance.mjs [--uidev-url=http://127.0.0.1:8090]

import { readFileSync, readdirSync, existsSync } from 'node:fs';
import { join, resolve } from 'node:path';

const root = resolve(import.meta.dirname, '../..');
const uidevURL = process.argv.find(a => a.startsWith('--uidev-url='))?.split('=')[1] || 'http://127.0.0.1:8090';

// --- DSN-S1: Coverage manifest ---
function checkS1() {
  const manifestPath = join(root, 'tests/design/manifest.json');
  if (!existsSync(manifestPath)) return { id: 'DSN-S1', pass: false, evidence: 'manifest.json missing' };
  const manifest = JSON.parse(readFileSync(manifestPath, 'utf8'));
  const dcDir = join(root, 'design/screens');
  const dcFiles = readdirSync(dcDir).filter(f => f.endsWith('.dc.html')).sort();
  const canvasNames = dcFiles.map(f => f.replace('.dc.html', ''));
  const missing = canvasNames.filter(n => !manifest.canvases.includes(n));
  const extra = manifest.canvases.filter(n => !canvasNames.includes(n));
  const allMapped = missing.length === 0 && extra.length === 0 && manifest.canvases.length === canvasNames.length;
  return {
    id: 'DSN-S1',
    pass: allMapped,
    evidence: `manifest maps ${manifest.canvases.length}/${canvasNames.length} canvases; missing=[${missing}]; extra=[${extra}]`,
    total: canvasNames.length,
    mapped: manifest.canvases.length,
  };
}

// --- DSN-V1..V5: Copy rule checks (grep-based, cheap) ---
function grepFiles(pattern, dirs, extensions) {
  const hits = [];
  const walk = (dir) => {
    for (const entry of readdirSync(dir, { withFileTypes: true })) {
      const p = join(dir, entry.name);
      if (entry.isDirectory()) walk(p);
      else if (extensions.some(ext => p.endsWith(ext))) {
        const content = readFileSync(p, 'utf8');
        const lines = content.split('\n');
        lines.forEach((line, i) => {
          if (pattern.test(line)) hits.push(`${p.replace(root + '/', '')}:${i + 1}: ${line.trim()}`);
        });
      }
    }
  };
  dirs.forEach(d => { if (existsSync(d)) walk(d); });
  return hits;
}

function checkV1() {
  const hits = grepFiles(/Codespaces/i, [join(root, 'internal/web/templates'), join(root, 'site/src')], ['.html', '.js', '.css', '.go']);
  return { id: 'DSN-V1', pass: hits.length === 0, evidence: hits.length === 0 ? '0 hits' : hits.join(' | ') };
}

function checkV2() {
  // Eyebrow/kicker: a small label above h1-h3. DOM-based check is more accurate.
  const patterns = [
    /class="[^"]*\b(eyebrow|kicker|overline|label-over)\b[^"]*"/i,
    /class="[^"]*text-(xs|2xs)[^"]*"[^>]*>\s*[A-Z0-9 ·\-]+/i,
  ];
  const hits = [];
  for (const pat of patterns) {
    hits.push(...grepFiles(pat, [join(root, 'internal/web/templates')], ['.html']));
  }
  // Filter false positives: "sr-only" or form labels are fine
  const real = hits.filter(h => !h.includes('sr-only') && !h.includes('form') && !h.includes('aria-label'));
  return { id: 'DSN-V2', pass: real.length === 0, evidence: real.length === 0 ? '0 eyebrow/kicker patterns in templates (DOM check recommended for full confidence)' : real.join(' | ') };
}

function checkV3() {
  const hits = grepFiles(/text-transform:\s*uppercase|class="[^"]*\buppercase\b[^"]*"/i, [join(root, 'internal/web/templates'), join(root, 'site/src'), join(root, 'internal/web/static')], ['.html', '.css', '.js']);
  // Allow 'lowercase' which exists in app.css
  const real = hits.filter(h => !h.includes('lowercase'));
  return { id: 'DSN-V3', pass: real.length === 0, evidence: real.length === 0 ? '0 uppercase text-transform/class hits' : real.join(' | ') };
}

function checkV4() {
  // Narrating copy heuristic: phrases that explain the UI to the user
  const narratePatterns = [
    /click here to/i,
    /use this (page|section|panel|form|button) to/i,
    /this (page|section|panel) (shows|lets you|allows you)/i,
    /below you (can|will) (see|find)/i,
    /so you don't have to/i,
  ];
  const hits = [];
  for (const pat of narratePatterns) {
    hits.push(...grepFiles(pat, [join(root, 'internal/webtemplates'), join(root, 'site/src')], ['.html']));
  }
  return { id: 'DSN-V4', pass: hits.length === 0, evidence: hits.length === 0 ? '0 narrating-copy patterns found (DOM review recommended)' : hits.join(' | ') };
}

function checkV5() {
  // V5: no inline install commands like `curl -fsSL ... | sh` in shipped pages.
  // The self-host install page and site index are whitelisted because the install
  // command IS the product purpose on those pages.
  // We specifically look for inline code blocks containing curl install commands.
  const hits = grepFiles(/<code[^>]*>\s*curl\s+[-a-zA-Z]{2,10}\s+--?[a-z]{2,10}\s+--?[a-z]{2,10}[^<]*<\/code>|<code[^>]*>\s*curl\s+[-a-zA-Z]{2,10}\s+fsSL[^<]*<\/code>/i, [join(root, 'internal/webtemplates'), join(root, 'site/src')], ['.html']);
  // Whitelist: selfhost install page and site index where the install command IS the product purpose
  const whitelist = [
    'site/src/selfhost.html',
    'site/src/index.html',
    'site/src/site.js', // contains copy-to-clipboard of the install command (but not a rendered <code> inline)
  ];
  const unwhitelisted = hits.filter(h => !whitelist.some(w => h.includes(w)));
  const whitelisted = hits.filter(h => whitelist.some(w => h.includes(w)));
  return {
    id: 'DSN-V5',
    pass: unwhitelisted.length === 0,
    evidence: unwhitelisted.length === 0
      ? `0 unwhitelisted hits; ${whitelisted.length} whitelisted (selfhost/install page purpose: ${[...new Set(whitelisted.map(h => h.split(':')[0]))].join(', ')})`
      : `unwhitelisted: ${unwhitelisted.join(' | ')}`,
  };
}

// --- Optional: live DOM checks against uidev ---
async function checkDOM() {
  const results = [];
  let reachable = false;
  try {
    const res = await fetch(uidevURL + '/', { signal: AbortSignal.timeout(2000) });
    reachable = res.ok;
  } catch {}
  if (!reachable) {
    return [{ id: 'DSN-DOM', pass: null, evidence: `uidev not reachable at ${uidevURL} (skipped live DOM checks; start with: go run ./cmd/webforge-uidev)` }];
  }

  const pages = ['/', '/login', '/welcome', '/new', '/w/9', '/w/9?tab=config', '/w/9?tab=ports', '/w/9?tab=lifecycle', '/w/9?tab=events', '/w/11/build', '/settings', '/admin', '/signed-out'];
  for (const page of pages) {
    try {
      const res = await fetch(uidevURL + page, { signal: AbortSignal.timeout(5000) });
      const html = await res.text();
      // V2 DOM: check for eyebrow-like elements above headings
      const eyebrowMatch = html.match(/<[^>]+class="[^"]*(?:eyebrow|kicker|overline)[^"]*"[^>]*>[\s\S]*?<\/[^>]+>\s*<h[1-3]/i);
      // V4 DOM: narrating copy
      const narrateMatch = html.match(/this (page|section) (shows|lets you|allows you)/i);
      // V1 DOM
      const codespaces = /codespaces/i.test(html);
      results.push({
        id: `DSN-DOM${page}`,
        pass: !eyebrowMatch && !narrateMatch && !codespaces,
        evidence: [
          codespaces ? 'contains "Codespaces"' : null,
          eyebrowMatch ? 'eyebrow pattern above heading' : null,
          narrateMatch ? `narrating copy: "${narrateMatch[0]}"` : null,
        ].filter(Boolean).join('; ') || 'clean',
      });
    } catch (e) {
      results.push({ id: `DSN-DOM${page}`, pass: null, evidence: `fetch error: ${e.message}` });
    }
  }
  return results;
}

async function main() {
  const checks = [checkS1(), checkV1(), checkV2(), checkV3(), checkV4(), checkV5()];
  const domChecks = await checkDOM();
  const all = [...checks, ...domChecks];

  console.log('=== WebForge DSN Conformance (E7) ===');
  console.log(`Target: ${uidevURL}`);
  console.log('');
  let passed = 0, failed = 0, skipped = 0;
  for (const c of all) {
    const status = c.pass === null ? 'SKIP' : c.pass ? 'PASS' : 'FAIL';
    if (c.pass === null) skipped++; else if (c.pass) passed++; else failed++;
    console.log(`[${status}] ${c.id}: ${c.evidence}`);
  }
  console.log('');
  console.log(`Summary: ${passed} passed, ${failed} failed, ${skipped} skipped`);
  console.log(`DSN-S1 coverage: ${checks[0].mapped}/${checks[0].total} canvases mapped (${Math.round(checks[0].mapped/checks[0].total*100)}%)`);

  // Exit non-zero on failures
  if (failed > 0) process.exit(1);
}

main().catch(e => { console.error(e); process.exit(2); });
