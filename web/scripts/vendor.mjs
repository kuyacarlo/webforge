// Copies pinned htmx, its SSE extension and latin font subsets into the Go-embedded static dir.
import { copyFileSync, mkdirSync } from 'node:fs';

const out = new URL('../../internal/web/static/', import.meta.url);
const nm = new URL('../node_modules/', import.meta.url);
const files = {
  'vendor/htmx.min.js': 'htmx.org/dist/htmx.min.js',
  'vendor/htmx-ext-sse.js': 'htmx-ext-sse/dist/sse.min.js',
  'fonts/inter.woff2': '@fontsource-variable/inter/files/inter-latin-wght-normal.woff2',
  'fonts/jetbrains-mono.woff2': '@fontsource-variable/jetbrains-mono/files/jetbrains-mono-latin-wght-normal.woff2',
  'fonts/space-grotesk-600.woff2': '@fontsource/space-grotesk/files/space-grotesk-latin-600-normal.woff2',
};
for (const [dst, src] of Object.entries(files)) {
  const target = new URL(dst, out);
  mkdirSync(new URL('.', target), { recursive: true });
  copyFileSync(new URL(src, nm), target);
}
