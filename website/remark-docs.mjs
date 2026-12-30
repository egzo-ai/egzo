// The docs are written to be read on GitHub. On the site, the "# " heading is dropped (it is the page's title, see
// src/content.config.ts), the hub's image gets the version these docs are of, a link to a page of docs/ goes to its page here, and one to any other file goes to GitHub.
import path from 'node:path';
import { base, docs, github, hubImage, ref, root, slug } from './repo.mjs';

export default function remarkDocs() {
  return (tree, file) => {
    if (!file.path?.startsWith(docs + path.sep)) return;
    const h1 = tree.children.findIndex((n) => n.type === 'heading' && n.depth === 1);
    if (h1 >= 0) tree.children.splice(h1, 1);
    const visit = (node) => {
      if (node.type === 'code') node.value = node.value.replace(/ghcr\.io\/egzo-ai\/egzo-hub:(latest|\d[\w.-]*)/g, hubImage);
      if ((node.type === 'link' || node.type === 'definition') && !/^([a-z]+:|#|\/)/i.test(node.url)) {
        const [target, hash] = node.url.split('#');
        const abs = path.resolve(path.dirname(file.path), target);
        const inDocs = abs.startsWith(docs + path.sep) && abs.endsWith('.md');
        node.url = inDocs ? `${base}/${slug(path.relative(docs, abs))}/` : `${github}/blob/${ref}/${path.relative(root, abs)}`;
        if (hash) node.url += `#${hash}`;
      }
      node.children?.forEach(visit);
    };
    visit(tree);
  };
}
