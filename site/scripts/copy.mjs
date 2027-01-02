// Copies pages and JS into dist after Tailwind compiles the CSS.
import { cpSync, mkdirSync, readdirSync } from "node:fs";
import { fileURLToPath } from "node:url";
import { dirname, join } from "node:path";

const root = join(dirname(fileURLToPath(import.meta.url)), "..");
const src = join(root, "src");
const dist = join(root, "dist");

mkdirSync(join(dist, "assets"), { recursive: true });
for (const f of readdirSync(src)) {
  if (f === "favicon.svg") {
    cpSync(join(src, f), join(dist, f));
  }
  if (f.endsWith(".html") || (f.endsWith(".js") && f !== "worker.js")) {
    cpSync(join(src, f), join(dist, f));
  }
}
