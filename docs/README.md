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

The Vercel project serves production deployments at `forge.kenn.io`. This
repository has no production deploy path of its own. Production deploys run
only through the shared docs deploy workflow (`Deploy docs`), dispatched for
`kenn-io/forge` at the full 40-character commit SHA to publish. That workflow
checks out the commit, runs `scripts/build-docs.mjs` without deploy
credentials, and uploads the checkout to Vercel, where `vercel.json` runs the
remote build and root `.vercelignore` limits the upload. The project has no
Vercel Git integration. Each remote build installs Zensical, downloads
the complete screenshot set from the `docs-assets` tip, and publishes `site/`.
It does not install Go, build the application, or run Playwright.

To reproduce that remote build after installing its dependencies, run:

```sh
make docs-vercel-build
```

The Vercel install command targets Amazon Linux. On other development hosts,
use `make docs-build`; on-demand Vercel previews verify the exact Amazon Linux
install and static build path.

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

To publish screenshots, capture the set on the managed capture worker, review
it there, and accept it. Accepting publishes exactly the reviewed set to the
orphan `docs-assets` branch, so acceptance is the review gate. Then run the
shared docs deploy workflow for the commit that production should describe;
it publishes that commit's docs text with the accepted screenshots, without a
pull request on `main`.

Docs builds force-fetch `origin/docs-assets` and use its tip, so a stale local
ref is never used. Builds without a Git checkout, such as Vercel's remote
build, download the same tip as one archive. Either way the build rejects an
incomplete or unsafe SVG set and keeps the previously synced set. To test an
unpublished local `docs-assets` branch, build with
`DOCS_ASSETS_USE_LOCAL_BRANCH=1 make docs-build`. Each build uses the
checkout's own `scripts/sync-docs-assets.sh`, and release tags older than the
tip-reading script still read a pinned screenshot commit.

To start a preview build, link a checkout to the project once from the
repository root, then send the current source to Vercel:

```sh
vercel link
make docs-deploy-staging
```

The preview uses the same install and build commands as production.
