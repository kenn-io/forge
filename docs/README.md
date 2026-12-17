# Documentation development

The public site build downloads its current workflow screenshots from the
orphan `docs-assets` branch. It does not launch the application or a browser.

Build the public site from those published assets:

```sh
make docs-build
```

The build writes the rendered site to `site/`. Both the rendered site and the
synced screenshot cache are ignored local artifacts. Verify the rendered site
in Chromium and WebKit separately:

```sh
make docs-check
```

The site is tiered: `site/` holds the static marketing pages copied from
`website/` (the pitch page at `/` and the Guide at `/guide/`), and the Zensical
build renders the docs under `site/docs/`. The build also copies `docs/llms.txt`
to `/llms.txt` and places each published page's raw markdown beside its
rendered directory (`/docs/index.md`, `/docs/<page>.md`) for machine readers, then
fails if any rendered page, markdown twin, or `llms.txt` entry is missing. New
pages must be added in four places: the file itself, the `zensical.toml` nav,
the allowlist in `scripts/build-docs.mjs`, and `docs/llms.txt`.

## Publishing

Production deploys of `forge.kenn.io` run through the external publishing
pipeline, which builds the static site into `site/` with
`scripts/build-docs.mjs` and publishes that prebuilt output with `vercel.json`.
This repository has no production deploy workflow, Make target, or Vercel Git
integration. Each build downloads the complete screenshot set from the
`docs-assets` tip and writes `site/` without building the Go application or
running Playwright.

## Updating workflow screenshots

Screenshot generation is an authoring workflow, not part of deployment. It
requires Poppler's `pdftocairo`, the root Bun dependencies, and Playwright
Chromium. Generate a complete replacement set with:

```sh
make docs-screenshots
```

With `DOCS_SCREENSHOTS_OUTPUT` set, `make docs-screenshots` runs the same
generator inside `docs/screenshots/Dockerfile` and writes the complete set to
`$DOCS_SCREENSHOTS_OUTPUT/assets`; the host then needs only Bash and Docker.

Set `OUTPUT_DIR=/tmp/kenn-forge-docs-assets` to write elsewhere.

To publish screenshots, accept a reviewed capture set to write it to the
orphan `docs-assets` branch. Then trigger the external publishing pipeline for
the commit that production should describe; publishing pairs that commit's docs
text with the accepted screenshots without a pull request on `main`.

Docs builds force-fetch `origin/docs-assets` and use its tip, so a stale local
ref is never used. Builds without a Git checkout download the same tip as one
archive. Either way the build rejects an incomplete or unsafe SVG set and keeps
the previously synced set. To test an unpublished local `docs-assets` branch,
build with `DOCS_ASSETS_USE_LOCAL_BRANCH=1 make docs-build`. Each build uses
the checkout's own `scripts/sync-docs-assets.sh`, and release tags older than
the tip-reading script still read a pinned screenshot commit.
