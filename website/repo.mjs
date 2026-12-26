// The checkout the docs come from: this one, or the one EGZO_DOCS_ROOT names (a release's, when the site is published).
// EGZO_DOCS_REF is its git ref, for links to files that are not on the site.
import path from 'node:path';
import { fileURLToPath } from 'node:url';

const here = path.dirname(fileURLToPath(import.meta.url));
export const root = path.resolve(here, process.env.EGZO_DOCS_ROOT || '..');
export const ref = process.env.EGZO_DOCS_REF || 'main';
export const docs = path.join(root, 'docs');
export const github = 'https://github.com/egzo-ai/egzo';

// "reference/oauth.md" -> "docs/reference/oauth"; docs/README.md is the docs' index.
export const slug = (file) => ('docs/' + file.replace(/\.md$/, '')).replace(/\/README$/, '');
