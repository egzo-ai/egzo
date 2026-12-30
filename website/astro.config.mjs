import starlight from '@astrojs/starlight';
import { defineConfig } from 'astro/config';
import remarkDocs from './remark-docs.mjs';
import { base, github, site } from './repo.mjs';
import { sidebar } from './sidebar.mjs';

export default defineConfig({
  site: site.origin,
  base: base || '/',
  markdown: { remarkPlugins: [remarkDocs] },
  // The preview through the egzo hub has a host name of its own.
  server: { host: true, port: 8080, allowedHosts: true },
  integrations: [
    starlight({
      title: 'egzo',
      logo: {
        light: './src/assets/brand/egzo-wave-compact-light.svg',
        dark: './src/assets/brand/egzo-wave-compact-dark.svg',
        alt: 'egzo',
        replacesTitle: true,
      },
      favicon: '/favicon.svg',
      customCss: ['./src/styles/theme.css'],
      social: [{ icon: 'github', label: 'GitHub', href: github }],
      sidebar: sidebar(),
    }),
  ],
});
