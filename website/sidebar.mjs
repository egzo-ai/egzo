// The sidebar is docs/README.md's: a group for each "## " heading, an entry for each list item that starts with a link. It comes
// with the docs, so a page that is only on main cannot break the build of a release's docs.
import { readFileSync } from 'node:fs';
import path from 'node:path';
import { docs, slug } from './repo.mjs';

export function sidebar() {
  const groups = [];
  for (const line of readFileSync(path.join(docs, 'README.md'), 'utf8').split('\n')) {
    const heading = /^## (.+)$/.exec(line);
    if (heading) groups.push({ label: heading[1], items: [] });
    const item = /^\s*(?:\d+\.|-) \[([^\]]+)\]\(([^):#]+\.md)\)/.exec(line);
    if (item && groups.length) groups.at(-1).items.push({ label: item[1], link: `/${slug(item[2])}/` });
  }
  return groups.filter((g) => g.items.length);
}
