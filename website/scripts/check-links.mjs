// Every link and image of the built site that stays on the site must exist, its #anchor included. (starlight-links-validator only
// understands pages that live in src/content/docs.)
import { existsSync, readdirSync, readFileSync, statSync } from 'node:fs';
import path from 'node:path';
import { base } from '../repo.mjs';

const dist = path.resolve(process.argv[2] ?? 'dist');
const unescape = (s) => s.replace(/&#(\d+);/g, (_, n) => String.fromCodePoint(+n)).replace(/&quot;/g, '"').replace(/&amp;/g, '&');
const pages = new Map();
for (const f of readdirSync(dist, { recursive: true })) {
  if (f.endsWith('.html')) pages.set(path.join(dist, f), readFileSync(path.join(dist, f), 'utf8'));
}
const ids = new Map([...pages].map(([f, html]) => [f, new Set([...html.matchAll(/\sid="([^"]+)"/g)].map((m) => unescape(m[1])))]));

let checked = 0;
const broken = new Set();
for (const [file, html] of pages) {
  const from = base + '/' + path.relative(dist, file).replace(/index\.html$/, '');
  for (const [, , raw] of html.matchAll(/<(a|img|link|script)\b[^>]*?\s(?:href|src)="([^"]*)"/g)) {
    const url = new URL(unescape(raw), `http://site${from}`);
    if (url.host !== 'site' || url.protocol !== 'http:') continue;
    checked++;
    if (!`${url.pathname}/`.startsWith(`${base}/`)) {
      broken.add(`${from}: ${raw} (outside ${base}/)`);
      continue;
    }
    let target = path.join(dist, decodeURIComponent(url.pathname.slice(base.length)));
    if (existsSync(target) && statSync(target).isDirectory()) target = path.join(target, 'index.html');
    const anchor = decodeURIComponent(url.hash.slice(1));
    if (!existsSync(target) || (anchor && !ids.get(target)?.has(anchor))) broken.add(`${from}: ${raw}`);
  }
}
for (const b of broken) console.error(`broken link: ${b}`);
console.log(`${checked} links checked in ${pages.size} pages, ${broken.size} broken`);
if (!checked || broken.size) process.exit(1);
