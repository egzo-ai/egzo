import { readFileSync } from 'node:fs';
import { docsSchema } from '@astrojs/starlight/schema';
import { defineCollection } from 'astro:content';
import { glob } from 'astro/loaders';
import { docs, slug } from '../repo.mjs';

// The pages are docs/ of the repository, as they are: no frontmatter, the title is the "# " heading.
const files = glob({ base: docs, pattern: '**/*.md', generateId: ({ entry }) => slug(entry) });

function title(file: string): string {
  const heading = /^# (.+)$/m.exec(readFileSync(file, 'utf8'));
  if (!heading) throw new Error(`${file}: no "# " heading to use as the title`);
  return heading[1];
}

export const collections = {
  docs: defineCollection({
    schema: docsSchema(),
    loader: {
      name: 'repository-docs',
      load: (ctx) =>
        files.load({
          ...ctx,
          parseData: (entry) => ctx.parseData({ ...entry, data: { title: title(entry.filePath!), ...entry.data } }),
        }),
    },
  }),
};
