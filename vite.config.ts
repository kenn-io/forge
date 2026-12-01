import { defineConfig } from "vite-plus";

const rootVP = "node node_modules/vite-plus/bin/vp";
const frontendVP = "node ../node_modules/vite-plus/bin/vp";
const packageVP = "node ../../node_modules/vite-plus/bin/vp";
const effectDiagnostics =
  "(cd frontend && NODE_PATH=../node_modules node node_modules/@effect/language-service/cli.js diagnostics --project tsconfig.json --format text --severity error)";

export default defineConfig({
  run: {
    tasks: {
      "frontend-check": {
        command: [
          `${rootVP} run frontend-fmt`,
          `${rootVP} run frontend-lint`,
          `${rootVP} run kit-ui-check`,
          `${rootVP} run svelte-check`,
          effectDiagnostics,
        ],
        cache: false,
      },
      "kit-ui-check": {
        command: `(cd frontend && node node_modules/@kenn-io/kit-ui/bin/kit-ui-check.mjs src)`,
        cache: false,
      },
      "frontend-fmt": {
        command: `${rootVP} fmt --check frontend packages/github-app-ui --no-error-on-unmatched-pattern --threads=1`,
        cache: false,
      },
      "frontend-lint": {
        command: [
          "node scripts/check-dev-auth-proxy.mjs",
          `${rootVP} lint frontend packages/github-app-ui '!frontend/dist/**' '!packages/github-app-ui/dist/**' '!frontend/test-results/**' '!packages/github-app-ui/test-results/**' '!frontend/src/lib/api/generated/**' '!frontend/src/lib/api/roborev/generated/**' --no-error-on-unmatched-pattern --threads=1`,
        ],
        cache: false,
      },
      "frontend-package-check": {
        command: [
          `${rootVP} fmt --check frontend --no-error-on-unmatched-pattern --threads=1`,
          `${rootVP} run frontend-package-typecheck`,
        ],
        cache: false,
      },
      "frontend-package-typecheck": {
        command: [
          `${rootVP} lint frontend '!frontend/dist/**' '!frontend/test-results/**' --no-error-on-unmatched-pattern --threads=1`,
          `${rootVP} run svelte-check`,
          effectDiagnostics,
        ],
        cache: false,
      },
      // svelte-check behaves poorly with concurrent processes. Keep one task
      // name and route package wrappers through it; cache hits keep repeated
      // package-local typechecks cheap without exposing per-package tasks.
      "svelte-check": {
        command: [
          `(cd frontend && ${frontendVP} exec -- svelte-check --config ./vite.config.ts --tsconfig ./tsconfig.json --fail-on-warnings --tsgo)`,
          `(cd packages/github-app-ui && ${packageVP} exec -- svelte-check --config ./vite.config.ts --tsconfig ./tsconfig.json --fail-on-warnings --tsgo)`,
        ],
        cache: {
          input: [
            { auto: true },
            "!node_modules/.vite-temp/**",
            "!frontend/node_modules/.vite-temp/**",
            "!packages/github-app-ui/node_modules/.vite-temp/**",
            "!node_modules/.vite/task-cache/**",
            "!frontend/node_modules/.vite/task-cache/**",
            "!packages/github-app-ui/node_modules/.vite/task-cache/**",
            "!frontend/.svelte-check/**",
            "!packages/github-app-ui/.svelte-check/**",
          ],
        },
      },
      "github-app-ui-package-check": {
        command: [
          `${rootVP} fmt --check packages/github-app-ui --no-error-on-unmatched-pattern --threads=1`,
          `${rootVP} run github-app-ui-package-typecheck`,
        ],
        cache: false,
      },
      "github-app-ui-package-typecheck": {
        command: [
          `${rootVP} lint packages/github-app-ui '!packages/github-app-ui/dist/**' --no-error-on-unmatched-pattern --threads=1`,
          `${rootVP} run svelte-check`,
        ],
        cache: false,
      },
    },
  },
  staged: {
    "*": `${rootVP} check --fix`,
  },
  fmt: {
    ignorePatterns: [
      "frontend/dist/**",
      "packages/github-app-ui/dist/**",
      "frontend/test-results/**",
      "packages/github-app-ui/test-results/**",
      "frontend/src/lib/api/generated/**",
      "frontend/src/lib/api/roborev/generated/**",
    ],
    printWidth: 120,
    sortImports: false,
  },
  lint: {
    ignorePatterns: [
      "frontend/scripts/**",
      "packages/github-app-ui/dist/**",
      "packages/github-app-ui/test-results/**",
      "frontend/src/lib/api/generated/**",
      "frontend/src/lib/api/roborev/generated/**",
    ],
    rules: {
      // Oxlint does not yet model Svelte template writes reliably. Watch the
      // embedded-framework RFC for the eventual fix path; the direct open
      // evidence is a bind:this false positive in a related rule.
      // https://github.com/oxc-project/oxc/discussions/21936
      // https://github.com/oxc-project/oxc/issues/19470
      // https://github.com/oxc-project/oxc/issues/15761
      "eslint/no-unassigned-vars": "off",
      // These type-aware rules are useful for cleanup work, but enabling them
      // during the Vite+ migration would turn existing non-buggy code into
      // unrelated churn that the previous frontend check never enforced.
      "typescript/no-base-to-string": "off",
      "typescript/no-duplicate-type-constituents": "off",
      "typescript/no-floating-promises": "off",
      "typescript/no-redundant-type-constituents": "off",
      // Keep the migration scoped to tool consolidation; these style rules
      // disagree with existing readable test and store code but do not affect
      // the consistency gains from moving checks under Vite+.
      "unicorn/no-useless-fallback-in-spread": "off",
      "unicorn/prefer-string-starts-ends-with": "off",
    },
    overrides: [
      {
        // `any` switches off type checking for everything it touches. Parse
        // untrusted data into `unknown` and narrow it instead.
        files: ["**/*.{ts,mts,cts,tsx,svelte}"],
        rules: {
          "typescript/no-explicit-any": "error",
          "typescript/no-unsafe-argument": "error",
          "typescript/no-unsafe-assignment": "error",
          "typescript/no-unsafe-call": "error",
          "typescript/no-unsafe-member-access": "error",
          "typescript/no-unsafe-return": "error",
        },
      },
      {
        // Test files that still read untyped values when type-aware linting
        // arrived. This list may only shrink: fix a file and remove it here.
        // Every other file, including every new test, is enforced.
        files: [
          "frontend/src/App.activity-cached-detail.browser.svelte.ts",
          "frontend/src/App.description-wrapping.browser.svelte.ts",
          "frontend/src/App.issue-label-filter.browser.svelte.ts",
          "frontend/src/App.item-reference-routing.browser.svelte.ts",
          "frontend/src/App.pull-label-filter.browser.svelte.ts",
          "frontend/src/App.pull-stack-tree.browser.svelte.ts",
          "frontend/src/App.test.ts",
          "frontend/src/App.workflow-actions.browser.svelte.ts",
          "frontend/src/App.workspace-host-startup.browser.svelte.ts",
          "frontend/src/App.workspace-targets.browser.svelte.ts",
          "frontend/src/PullDetail.workflow-actions.browser.svelte.ts",
          "frontend/src/lib/api/docs/folderLinks.test.ts",
          "frontend/src/lib/api/kata/integration.test.ts",
          "frontend/src/lib/api/project-intake.test.ts",
          "frontend/src/lib/api/workspace-targets.test.ts",
          "frontend/src/lib/app/app-stores.test.ts",
          "frontend/src/lib/app/telemetry.test.ts",
          "frontend/src/lib/components/acp/ACPWorkspace.browser.svelte.ts",
          "frontend/src/lib/components/acp/ACPWorkspace.test.ts",
          "frontend/src/lib/components/acp/chat-session.test.ts",
          "frontend/src/lib/components/acp/mcp-app.browser.svelte.ts",
          "frontend/src/lib/components/detail-comment-persistence.test.ts",
          "frontend/src/lib/components/detail/ApproveButton.svelte.test.ts",
          "frontend/src/lib/components/detail/IssueDetail.test.ts",
          "frontend/src/lib/components/detail/PullDetail.test.ts",
          "frontend/src/lib/components/detail/PullDetailPane.errors.test.ts",
          "frontend/src/lib/components/detail/UserListEditor.test.ts",
          "frontend/src/lib/components/detail/labelCatalogRefresh.test.ts",
          "frontend/src/lib/components/diff/DiffFile.test.ts",
          "frontend/src/lib/components/diff/DiffReviewThreadInlineComment.test.ts",
          "frontend/src/lib/components/diff/DiffView.test.ts",
          "frontend/src/lib/components/diff/PierreFileDiff.test.ts",
          "frontend/src/lib/components/diff/pierre-worker-pool.test.ts",
          "frontend/src/lib/components/docs/AddFolderDialog.test.ts",
          "frontend/src/lib/components/docs/DocsWorkspace.test.ts",
          "frontend/src/lib/components/docs/PublishDocsDialog.test.ts",
          "frontend/src/lib/components/docs/issueCompletion.test.ts",
          "frontend/src/lib/components/kata/KataLinksPanel.test.ts",
          "frontend/src/lib/components/keyboard/Palette.svelte.test.ts",
          "frontend/src/lib/components/layout/StatusBar.airplane.browser.svelte.ts",
          "frontend/src/lib/components/layout/StatusBar.counts.browser.svelte.ts",
          "frontend/src/lib/components/merge-queues/MergeQueuesPage.test.ts",
          "frontend/src/lib/components/mobile/MobileWorkspaceList.browser.svelte.ts",
          "frontend/src/lib/components/mobile/MobileWorkspaceList.test.ts",
          "frontend/src/lib/components/mobile/MobileWorkspaceTerminal.test.ts",
          "frontend/src/lib/components/repositories/RepoSummaryPage.test.ts",
          "frontend/src/lib/components/settings/ACPSettings.test.ts",
          "frontend/src/lib/components/settings/ActivitySettings.test.ts",
          "frontend/src/lib/components/settings/AgentSettings.test.ts",
          "frontend/src/lib/components/settings/DetailSettings.test.ts",
          "frontend/src/lib/components/settings/DevboxSettings.test.ts",
          "frontend/src/lib/components/settings/FleetSettings.test.ts",
          "frontend/src/lib/components/settings/KataProjectMappingsSettings.test.ts",
          "frontend/src/lib/components/settings/MCPSettings.test.ts",
          "frontend/src/lib/components/settings/ModeVisibilitySettings.test.ts",
          "frontend/src/lib/components/settings/PullRequestSettings.test.ts",
          "frontend/src/lib/components/settings/QuickActionSettings.test.ts",
          "frontend/src/lib/components/settings/RepoImportModal.test.ts",
          "frontend/src/lib/components/settings/RepoSettings.test.ts",
          "frontend/src/lib/components/settings/SettingsPage.test.ts",
          "frontend/src/lib/components/settings/SyncBudgetSettings.test.ts",
          "frontend/src/lib/components/settings/TerminalSettings.test.ts",
          "frontend/src/lib/components/settings/WorkspaceSettings.test.ts",
          "frontend/src/lib/components/sidebar/ItemActionsMenu.test.ts",
          "frontend/src/lib/components/sidebar/SearchTelemetry.test.ts",
          "frontend/src/lib/components/terminal/NewWorkspaceDialog.test.ts",
          "frontend/src/lib/components/terminal/TerminalOptionsMenu.test.ts",
          "frontend/src/lib/components/terminal/TerminalPane.test.ts",
          "frontend/src/lib/components/terminal/WorkspaceListSidebar.test.ts",
          "frontend/src/lib/components/terminal/WorkspaceTerminalView.test.ts",
          "frontend/src/lib/components/terminal/WorkspaceTerminalViewPane.test.ts",
          "frontend/src/lib/components/terminal/XtermTerminalPane.appearance.browser.svelte.ts",
          "frontend/src/lib/components/terminal/XtermTerminalPane.focus.browser.svelte.ts",
          "frontend/src/lib/components/terminal/XtermTerminalPane.links.browser.svelte.ts",
          "frontend/src/lib/components/terminal/terminalSettingsPersistence.test.ts",
          "frontend/src/lib/components/terminal/terminalZoom.test.ts",
          "frontend/src/lib/features/repo-browser/PierreFileContents.test.ts",
          "frontend/src/lib/features/repo-browser/RepoBrowserFeature.test.ts",
          "frontend/src/lib/stores/activity.svelte.test.ts",
          "frontend/src/lib/stores/bulk-quick-action.test.ts",
          "frontend/src/lib/stores/detail.svelte.test.ts",
          "frontend/src/lib/stores/diff.svelte.test.ts",
          "frontend/src/lib/stores/events.svelte.test.ts",
          "frontend/src/lib/stores/issues.svelte.test.ts",
          "frontend/src/lib/stores/item-actions.test.ts",
          "frontend/src/lib/stores/item-preview.test.ts",
          "frontend/src/lib/stores/kata-links.svelte.test.ts",
          "frontend/src/lib/stores/label-editing.test.ts",
          "frontend/src/lib/stores/provider-actions.test.ts",
          "frontend/src/lib/stores/provider-detail-routes.svelte.test.ts",
          "frontend/src/lib/stores/pulls.svelte.test.ts",
          "frontend/src/lib/stores/roborev-jobs.test.ts",
          "frontend/src/lib/stores/roborev-mutations.test.ts",
          "frontend/src/lib/stores/router.initialization.test.ts",
          "frontend/src/lib/stores/settings-workflow.test.ts",
          "frontend/src/lib/stores/workspace-quick-actions.test.ts",
          "frontend/src/lib/stores/workspace-sessions-stop.test.ts",
          "frontend/src/lib/utils/appStartup.test.ts",
          "frontend/src/lib/utils/e2eServerOwnership.test.ts",
          "frontend/src/lib/utils/itemRefHandler.test.ts",
          "frontend/src/lib/views/MobileActivityView.test.ts",
          "frontend/tests/e2e-full/00-e2e-server-signal-cleanup.spec.ts",
          "frontend/tests/e2e-full/00-inline-workspace-continuity.spec.ts",
          "frontend/tests/e2e-full/00-workspace-create-and-launch.spec.ts",
          "frontend/tests/e2e-full/acp-fleet.spec.ts",
          "frontend/tests/e2e-full/acp-resume.spec.ts",
          "frontend/tests/e2e-full/acp-workspace.spec.ts",
          "frontend/tests/e2e-full/activity-filters.spec.ts",
          "frontend/tests/e2e-full/comment-editor.spec.ts",
          "frontend/tests/e2e-full/detail-action-buttons.spec.ts",
          "frontend/tests/e2e-full/diff-view.spec.ts",
          "frontend/tests/e2e-full/labels.spec.ts",
          "frontend/tests/e2e-full/mobile-routes.spec.ts",
          "frontend/tests/e2e-full/pr-timeline-filters.spec.ts",
          "frontend/tests/e2e-full/repo-presets.spec.ts",
          "frontend/tests/e2e-full/repo-summaries.spec.ts",
          "frontend/tests/e2e-full/roborev-e2e.spec.ts",
          "frontend/tests/e2e-full/settings-activity-defaults.spec.ts",
          "frontend/tests/e2e-full/settings-globs.spec.ts",
          "frontend/tests/e2e-full/support/e2eServer.ts",
          "frontend/tests/e2e-full/untracked-repositories.spec.ts",
          "frontend/tests/e2e-full/utc-maintainer-flows.spec.ts",
          "frontend/tests/e2e-full/workspace-compact-header.spec.ts",
          "frontend/tests/e2e/detail-stale-actions.spec.ts",
          "frontend/tests/e2e/devbox-settings.spec.ts",
          "frontend/tests/e2e/head-pinned-actions.spec.ts",
          "frontend/tests/e2e/list-agent-status.spec.ts",
          "frontend/tests/e2e/pr-size-history.spec.ts",
          "frontend/tests/e2e/workspace-sidebar.spec.ts",
          "frontend/tests/profiling/workspace-switch.spec.ts",
        ],
        rules: {
          "typescript/no-unsafe-argument": "off",
          "typescript/no-unsafe-assignment": "off",
          "typescript/no-unsafe-call": "off",
          "typescript/no-unsafe-member-access": "off",
          "typescript/no-unsafe-return": "off",
        },
      },
    ],
    options: { typeAware: true, typeCheck: true },
  },
});
