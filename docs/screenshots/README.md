# Docs screenshots

The documentation screenshot generator uses these Playwright cases to produce
the screenshots used by the user workflow docs. They use the real seeded e2e
backend from `cmd/e2e-server`, not mocked API fixtures or a local developer
daemon.

Run from the repository root:

```sh
make docs-screenshots
```

With `DOCS_SCREENSHOTS_OUTPUT` set, `make docs-screenshots` runs the same
generator inside `docs/screenshots/Dockerfile` and writes the complete set to
`$DOCS_SCREENSHOTS_OUTPUT/assets`. Generated screenshots are published on the
orphan `docs-assets` branch and are not tracked on `main`; `make docs-build`
syncs the pinned commit recorded in `scripts/docs-assets.ref`.

Each capture prints the stabilized Chromium page to a one-page vector PDF.
Poppler's `pdftocairo` converts that page into native SVG paths, clips,
gradients, and embedded icon data so responsive images render consistently in
WebKit. Install Poppler before running the build (`brew install poppler` on
macOS or the `poppler-utils` package on Linux).

The generated files are:

- `issue-triager-light.svg`
- `issue-triager-dark.svg`
- `code-reviewer-light.svg`
- `code-reviewer-dark.svg`
- `maintainer-overview-light.svg`
- `maintainer-overview-dark.svg`
- `first-run-light.svg`
- `first-run-dark.svg`
- `code-reviewer-agent-launch-light.svg`
- `code-reviewer-agent-launch-dark.svg`
- `repository-source-light.svg`
- `repository-source-dark.svg`
- `repository-security-light.svg`
- `repository-security-dark.svg`
- `repository-security-modal-light.svg`
- `repository-security-modal-dark.svg`
- `docs-workspace-light.svg`
- `docs-workspace-dark.svg`
- `workspace-codex-session-light.svg`
- `workspace-codex-session-dark.svg`
- `workspace-pr-details-light.svg`
- `workspace-pr-details-dark.svg`
- `mobile-workspace-session-light.svg`
- `mobile-workspace-session-dark.svg`
- `settings-overview-light.svg`
- `settings-overview-dark.svg`
- `worklist-light.svg`
- `worklist-dark.svg`
- `pull-list-bulk-actions-light.svg`
- `pull-list-bulk-actions-dark.svg`
- `activity-threaded-light.svg`
- `activity-threaded-dark.svg`

Workflow captures use a configured seeded server. First-run captures use a
second isolated server with its repositories removed and a synthetic tooling
response. Neither path reads a developer config, database, or running daemon.
The workspace cases configure a synthetic Codex target backed by an isolated
long-running shell. They never start the installed Codex binary or read agent
credentials.

The maintainer overview opens the seeded pull request from Activity, hosts its
ready workspace in the detail layout, and selects the running Codex session
before export.

The pull request workspace capture keeps that Codex session selected and opens
the linked PR in the workspace's right sidebar. The Settings capture opens the
seeded repository controls and the complete category menu.

The worklist capture imports a synthetic review queue through the same endpoint
a shared worklist link uses, marks one item handled, and opens the seeded pull
request beside the rail. The pull request list capture selects three seeded
pull requests and opens the selection's action menu. The Activity capture
switches the seeded feed to Threaded.

The mobile workspace capture opens the same synthetic Codex session at a
390-by-844 viewport and opens the terminal composer. It uses the isolated
workspace and sanitized transcript from the desktop capture.

The repository source capture reads the seeded repository clone through the
real source-browser routes. The repository security captures sort the seeded
Repositories overview by Security severity and open the security alerts modal
for `acme/widgets` using seeded Dependabot alert records. The Docs capture
registers a temporary synthetic Markdown folder with the isolated server.
Neither capture reads a developer worktree or personal notes folder.

The visible Codex pane contains a short static transcript derived from a
one-time real Codex run in a synthetic widget-cache repository. The capture
harness injects the sanitized text into the terminal DOM before printing. Its
prompt composer and model/path status reproduce the same captured Codex TUI
with the temporary path replaced by the public synthetic repository path. Docs
builds never run Codex or read agent credentials. This synthetic overlay
follows the capture's light or dark theme; theme-aware live terminals are a
separate product concern.

Dark captures print with the active screen theme. Before export, the task waits
for sync UI to return to idle and rejects transient syncing labels or private
temporary paths. The generated SVG contract rejects `foreignObject`, scripts,
remote asset URLs, and private build paths; the rendered-site suite also checks
responsive painting in iPhone-sized WebKit.
