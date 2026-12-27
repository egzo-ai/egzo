# egzo.ai

The landing page (`src/pages/index.astro`) and the docs, built with [Astro](https://astro.build) and
[Starlight](https://starlight.astro.build). The docs are `docs/` of the repository, unchanged; the sidebar is the lists of
`docs/README.md`.

```console
$ npm ci
$ npm run dev                   # http://localhost:8080, with this checkout's docs
$ npm run build                 # the same into dist/, and checks the links
$ scripts/build-release.sh      # what is published: this checkout's site, the latest release's docs
```

`.github/workflows/website.yml` publishes to GitHub Pages from `main`, when `website/` changes and after each release. The docs on
`main` describe the next version, so they are only built (on pull requests), never published.

The site is built for the address set in the repository's Pages settings (`EGZO_SITE_URL`, `https://egzo.ai/` by default). After a
change of domain there, run the workflow by hand: `gh workflow run website.yml`.
