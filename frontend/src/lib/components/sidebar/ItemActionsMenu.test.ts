import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/svelte";
import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";
import { GeneratedProblemResponse } from "../../api/runtime.js";
import type { PullRequest } from "../../api/types.js";
import { createMockApiFetch, mockIssueFixture, mockPullFixture } from "../../../test/mockApiFetch.js";
import { withoutWorkspace } from "../../testing/api-fixtures.js";
import { makeGeneratedClient } from "../../testing/generated-client.js";
import type { ListItemTarget } from "../../stores/item-actions.js";
import ItemActionsMenu from "./ItemActionsMenuTestHarness.svelte";
import { createSettingsStore } from "../../stores/settings.svelte.js";
import {
  recordWorkspaceCreated,
  resetWorkspaceCreatePendingForTest,
} from "../../stores/workspace-create-pending.svelte.js";

const pullOnGitHub = mockPullFixture(42);
pullOnGitHub.repo.capabilities = { ...pullOnGitHub.repo.capabilities, merge_credential_rules: true };
const pullOnMirror = mockPullFixture(84);
const issue = mockIssueFixture(7);

const mixed: ListItemTarget[] = [
  { kind: "pull", item: pullOnGitHub },
  { kind: "issue", item: issue },
  { kind: "pull", item: pullOnMirror },
];

function serverError(): GeneratedProblemResponse {
  const failure = {
    type: "about:blank",
    title: "Internal error",
    status: 500,
    code: "internalError" as const,
    detail: "boom",
  };
  return new GeneratedProblemResponse(failure, Response.json(failure, { status: 500 }));
}

describe("ItemActionsMenu with a mixed selection", () => {
  const originalFetch = globalThis.fetch;
  const mergePull = vi.fn();
  const mergePullOnHost = vi.fn();
  const approvePullWorkflows = vi.fn();
  const approvePullWorkflowsOnHost = vi.fn();
  const getRepo = vi.fn();
  const getRepoOnHost = vi.fn();
  const listRepoLabels = vi.fn();
  const getCommentAutocomplete = vi.fn();
  const getCommentAutocompleteOnHost = vi.fn();
  const getWorkspace = vi.fn();

  beforeEach(() => {
    globalThis.fetch = createMockApiFetch().fetch;
    mergePull.mockReset().mockResolvedValue({ merged: true, sha: "", message: "" });
    mergePullOnHost.mockReset().mockResolvedValue({ merged: true, sha: "", message: "" });
    approvePullWorkflows.mockReset().mockResolvedValue({ status: "approved_workflows", approved_count: 1 });
    approvePullWorkflowsOnHost.mockReset().mockResolvedValue({ status: "approved_workflows", approved_count: 1 });
    getWorkspace.mockReset();
    // The two repositories share only rebase merges.
    getRepo
      .mockReset()
      .mockResolvedValue({ AllowSquashMerge: true, AllowMergeCommit: false, AllowRebaseMerge: true, operations: {} });
    getRepoOnHost
      .mockReset()
      .mockResolvedValue({ AllowSquashMerge: false, AllowMergeCommit: true, AllowRebaseMerge: true, operations: {} });
  });

  afterEach(() => {
    cleanup();
    globalThis.fetch = originalFetch;
  });

  function renderMenu(targets: readonly ListItemTarget[]) {
    return render(ItemActionsMenu, {
      props: {
        client: makeGeneratedClient({
          PullRequestsService: { mergePull, mergePullOnHost, approvePullWorkflows, approvePullWorkflowsOnHost },
          RepositoriesService: {
            getRepo,
            getRepoOnHost,
            listRepoLabels,
            getCommentAutocomplete,
            getCommentAutocompleteOnHost,
          },
          WorkspacesService: { getWorkspace },
        }),
        anchor: { x: 10, y: 10 },
        returnFocus: undefined,
        targets,
        selectionActive: true,
        onClearSelection: () => {},
        onChanged: () => {},
      },
    });
  }

  it("counts items rather than calling them all pull requests", () => {
    renderMenu(mixed);

    expect(screen.getByRole("menu", { name: "Actions for 3 items" })).toBeTruthy();
    expect(screen.getByRole("menuitem", { name: "Star 3 items" })).toBeTruthy();
  });

  it("merges only the pull requests in the selection, with a method both repositories allow", async () => {
    renderMenu(mixed);

    await fireEvent.click(screen.getByRole("menuitem", { name: "Merge 2 of 3 items..." }));
    const dialog = await screen.findByRole("dialog", { name: "Merge 2 PRs?" });
    const confirm = await waitFor(() => {
      const button = within(dialog).getByRole("button", { name: "Merge 2 PRs" });
      expect(button.hasAttribute("disabled")).toBe(false);
      return button;
    });
    // With one shared method there is nothing to choose.
    expect(within(dialog).queryByRole("radiogroup", { name: "Merge method" })).toBeNull();
    await fireEvent.click(confirm);

    await waitFor(() => expect(mergePull.mock.calls.length + mergePullOnHost.mock.calls.length).toBe(2));
    const calls = [...mergePull.mock.calls, ...mergePullOnHost.mock.calls];
    expect(calls.map((call) => call[0].number).sort()).toEqual([42, 84]);
    expect(calls.map((call) => call[1].method)).toEqual(["rebase", "rebase"]);
    expect(mergePull.mock.calls[0]?.[1]).toMatchObject({
      commit_title: "Add browser regression coverage (#42)",
      expected_head_sha: pullOnGitHub.platform_head_sha,
    });
  });

  it("closes the merge dialog at once and merges in the background", async () => {
    const response = Promise.withResolvers<{ merged: boolean; sha: string; message: string }>();
    mergePull.mockReturnValue(response.promise);
    const onChanged = vi.fn();
    render(ItemActionsMenu, {
      props: {
        client: makeGeneratedClient({
          PullRequestsService: { mergePull, mergePullOnHost },
          RepositoriesService: { getRepo, getRepoOnHost },
        }),
        anchor: { x: 10, y: 10 },
        returnFocus: undefined,
        targets: [{ kind: "pull", item: pullOnGitHub }],
        selectionActive: false,
        onClearSelection: () => {},
        onChanged,
      },
    });

    await fireEvent.click(screen.getByRole("menuitem", { name: "Merge PR..." }));
    const dialog = await screen.findByRole("dialog", { name: "Merge 1 PR?" });
    const confirm = await waitFor(() => {
      const button = within(dialog).getByRole("button", { name: "Merge 1 PR" });
      expect(button.hasAttribute("disabled")).toBe(false);
      return button;
    });
    await fireEvent.click(confirm);

    await waitFor(() => expect(mergePull).toHaveBeenCalledTimes(1));
    expect(screen.queryByRole("dialog", { name: "Merge 1 PR?" })).toBeNull();
    expect(onChanged).not.toHaveBeenCalled();

    response.resolve({ merged: true, sha: "abc", message: "" });
    await waitFor(() => expect(onChanged).toHaveBeenCalledTimes(1));
  });

  function pullWithWorkspace(number: number): ListItemTarget {
    return {
      kind: "pull",
      item: { ...pullOnGitHub, Number: number, workspace: { id: `ws-${number}`, status: "ready" } },
    };
  }

  async function openBulkMerge(count: number) {
    await fireEvent.click(screen.getByRole("menuitem", { name: `Merge ${count} PRs...` }));
    const dialog = within(await screen.findByRole("dialog", { name: `Merge ${count} PRs?` }));
    const confirm = dialog.getByRole("button", { name: `Merge ${count} PRs` });
    await waitFor(() => expect(confirm.hasAttribute("disabled")).toBe(false));
    return {
      dialog,
      confirm,
      checkbox: dialog.getByRole<HTMLInputElement>("checkbox", { name: "Delete workspaces after merge" }),
    };
  }

  const deletedWorkspaces = () =>
    Object.fromEntries(mergePull.mock.calls.map((call) => [call[0].number, call[1].delete_workspace_id]));

  it("deletes only the workspaces known to hold nothing their pull request lacks", async () => {
    const notFound = { type: "about:blank", title: "Not found", status: 404, code: "notFound" as const };
    getWorkspace.mockImplementation(({ id }: { id: string }) => {
      if (id === "ws-42") return Promise.resolve({ commits_not_in_pr_head: 0 });
      if (id === "ws-43") return Promise.resolve({ commits_not_in_pr_head: 2 });
      // A workspace that is not ready reports no count.
      if (id === "ws-44") return Promise.resolve({});
      if (id === "ws-45") {
        return Promise.reject(new GeneratedProblemResponse(notFound, Response.json(notFound, { status: 404 })));
      }
      return new Promise(() => {});
    });
    renderMenu([42, 43, 44, 45, 46].map(pullWithWorkspace));

    const { dialog, confirm, checkbox } = await openBulkMerge(5);
    await waitFor(() => expect(checkbox.checked).toBe(true));
    await waitFor(() =>
      expect(dialog.getAllByRole("status").map((note) => note.textContent?.trim())).toEqual([
        "Keeps acme/widgets#43: 2 commits in this workspace aren't in the pull request",
        "Keeps acme/widgets#44, acme/widgets#45, acme/widgets#46: commits not checked",
      ]),
    );
    expect(getWorkspace.mock.calls[0]?.slice(0, 2)).toEqual([
      { id: "ws-42" },
      { pr_head: pullOnGitHub.platform_head_sha },
    ]);
    await fireEvent.click(confirm);

    await waitFor(() => expect(mergePull).toHaveBeenCalledTimes(5));
    expect(deletedWorkspaces()).toEqual({
      42: "ws-42",
      43: undefined,
      44: undefined,
      45: undefined,
      46: undefined,
    });
  });

  it("keeps every workspace when the counts arrive after the merge was confirmed", async () => {
    const count = Promise.withResolvers<{ commits_not_in_pr_head: number }>();
    getWorkspace.mockReturnValue(count.promise);
    renderMenu([42, 43].map(pullWithWorkspace));

    const { confirm, checkbox } = await openBulkMerge(2);
    expect(checkbox.checked).toBe(false);
    expect(checkbox.disabled).toBe(true);
    await fireEvent.click(confirm);
    count.resolve({ commits_not_in_pr_head: 0 });

    await waitFor(() => expect(mergePull).toHaveBeenCalledTimes(2));
    expect(deletedWorkspaces()).toEqual({ 42: undefined, 43: undefined });
  });

  it("keeps the workspaces the user unticked when another count arrives", async () => {
    const late = Promise.withResolvers<{ commits_not_in_pr_head: number }>();
    getWorkspace.mockImplementation(({ id }: { id: string }) =>
      id === "ws-42" ? Promise.resolve({ commits_not_in_pr_head: 0 }) : late.promise,
    );
    renderMenu([42, 43].map(pullWithWorkspace));

    const { dialog, confirm, checkbox } = await openBulkMerge(2);
    await waitFor(() => expect(checkbox.checked).toBe(true));
    await fireEvent.click(checkbox);
    late.resolve({ commits_not_in_pr_head: 0 });
    await waitFor(() => expect(dialog.queryByRole("status")).toBeNull());
    expect(checkbox.checked).toBe(false);
    await fireEvent.click(confirm);

    await waitFor(() => expect(mergePull).toHaveBeenCalledTimes(2));
    expect(deletedWorkspaces()).toEqual({ 42: undefined, 43: undefined });
  });

  // Forge ignores a second request while its own merge waits for CI, so the
  // dialog could not keep a promise about that pull request's workspace.
  it("leaves out a pull request that Forge already merges after CI", async () => {
    getWorkspace.mockResolvedValue({ commits_not_in_pr_head: 2 });
    const waiting = pullWithWorkspace(43);
    Object.assign(waiting.item, { CIStatus: "pending", deferred_merge_pending: true });
    renderMenu([pullWithWorkspace(42), waiting]);

    await fireEvent.click(screen.getByRole("menuitem", { name: "Merge 1 of 2 PRs..." }));
    const dialog = await screen.findByRole("dialog", { name: "Merge 1 PR?" });
    await waitFor(() => expect(within(dialog).getByRole("status").textContent).toContain("2 commits"));
    expect(dialog.textContent).not.toContain("#43");
  });

  it.each([
    { state: "Forge's merge waits for CI", row: { CIStatus: "pending" }, reason: "Merges after CI" },
    // The provider's auto-merge takes the workspace choice of a repeated request.
    { state: "auto-merge is on", row: { CIStatus: "pending", auto_merge_enabled: true }, reason: null },
    // With CI done the merge runs now and replaces the one that waited.
    { state: "CI has finished", row: { CIStatus: "success", CIChecksJSON: "[]" }, reason: null },
  ])("offers a merge again only when it takes effect: $state", ({ row, reason }) => {
    renderMenu([{ kind: "pull", item: { ...pullOnGitHub, deferred_merge_pending: true, ...row } }]);

    const merge = screen.getByRole("menuitem", { name: /^Merge PR/ });
    expect(merge.getAttribute("aria-disabled") === "true" || merge.hasAttribute("disabled")).toBe(reason !== null);
    if (reason) expect(merge.textContent).toContain(reason);
  });

  it("says when a repository's merge settings could not load instead of loading forever", async () => {
    getRepo.mockRejectedValue(serverError());
    // A repository no earlier test loaded, so no cached methods hide the failure.
    const gadgets = { ...pullOnGitHub, repo: { ...pullOnGitHub.repo, name: "gadgets", repo_path: "acme/gadgets" } };
    renderMenu([{ kind: "pull", item: gadgets }]);

    await fireEvent.click(screen.getByRole("menuitem", { name: "Merge PR..." }));
    const dialog = await screen.findByRole("dialog", { name: "Merge 1 PR?" });

    await waitFor(() =>
      expect(dialog.textContent).toContain(
        "Could not load merge settings for acme/gadgets. Close and reopen this dialog to try again.",
      ),
    );
    expect(dialog.textContent).not.toContain("Loading merge methods...");
    expect(within(dialog).getByRole("button", { name: "Merge 1 PR" }).hasAttribute("disabled")).toBe(true);
  });

  it("counts an item once when two of its labels share a name", async () => {
    const bug = { name: "bug", color: "d73a4a", description: "", is_default: false };
    listRepoLabels.mockReset().mockResolvedValue({ labels: [bug] });
    const updateIssueLabels = vi.fn().mockResolvedValue({ labels: [bug] });
    render(ItemActionsMenu, {
      props: {
        client: makeGeneratedClient({
          IssuesService: { updateIssueLabels },
          RepositoriesService: { getRepo, getRepoOnHost, listRepoLabels },
        }),
        anchor: { x: 10, y: 10 },
        returnFocus: undefined,
        targets: [
          { kind: "issue", item: { ...issue, labels: [bug, { ...bug, color: "0075ca" }] } },
          { kind: "issue", item: { ...issue, ID: issue.ID + 1, Number: 8, labels: [] } },
        ],
        selectionActive: true,
        onClearSelection: () => {},
        onChanged: () => {},
      },
    });

    await fireEvent.click(screen.getByRole("menuitem", { name: /^Edit labels/ }));
    const dialog = await screen.findByRole("dialog");
    const option = await within(dialog).findByRole("checkbox", { name: /bug/ });
    expect(option.getAttribute("aria-checked")).toBe("mixed");
    const apply = within(dialog).getByRole("button", { name: "Apply" });
    await fireEvent.click(option);
    expect(option.getAttribute("aria-checked")).toBe("true");
    await waitFor(() => expect(apply.hasAttribute("disabled")).toBe(false));
    await fireEvent.click(apply);

    await waitFor(() => expect(updateIssueLabels).toHaveBeenCalled());
    expect(updateIssueLabels.mock.calls[0]?.[1]).toEqual({ add: ["bug"], remove: [] });
  });

  it("offers Retry when the label catalog fails, without calling the list empty", async () => {
    listRepoLabels
      .mockReset()
      .mockRejectedValueOnce(serverError())
      .mockResolvedValue({ labels: [{ name: "triage", color: "ededed", description: "" }] });
    renderMenu([{ kind: "issue", item: { ...issue, labels: [] } }]);

    await fireEvent.click(screen.getByRole("menuitem", { name: "Edit labels..." }));
    const dialog = await screen.findByRole("dialog");
    await waitFor(() =>
      expect(within(dialog).getByRole("alert").textContent).toContain(
        "Could not load some repository labels, so those repositories only get removals.",
      ),
    );
    expect(dialog.textContent).not.toContain("No labels found");
    expect(within(dialog).queryByRole("group", { name: /^Labels for / })).toBeNull();

    const retry = within(dialog).getByRole("button", { name: "Retry" });
    retry.focus();
    await fireEvent.click(retry);
    expect(document.activeElement).toBe(within(dialog).getByRole("searchbox"));
    await waitFor(() => expect(within(dialog).getByRole("checkbox", { name: /triage/ })).toBeTruthy());
    expect(within(dialog).queryByRole("alert")).toBeNull();
  });

  it("keeps the people it found and names the repository it could not search", async () => {
    getCommentAutocomplete.mockReset().mockResolvedValue({ users: ["alex"] });
    getCommentAutocompleteOnHost
      .mockReset()
      .mockRejectedValueOnce(serverError())
      .mockResolvedValue({ users: ["sam"] });
    const repo = { ...pullOnGitHub.repo, capabilities: { ...pullOnGitHub.repo.capabilities, assignee_mutation: true } };
    const mirror = { ...repo, platform_host: "git.example.com" };
    renderMenu([
      { kind: "pull", item: { ...pullOnGitHub, assignees: [], repo } },
      { kind: "pull", item: { ...pullOnMirror, assignees: [], repo: mirror } },
    ]);

    await fireEvent.click(screen.getByRole("menuitem", { name: "Edit assignees..." }));
    const dialog = await screen.findByRole("dialog", { name: "Assignees for 2 PRs" });
    await waitFor(() =>
      expect(within(dialog).getByRole("alert").textContent).toContain(
        "Could not search for people in git.example.com/acme/widgets, so some may be missing from this list.",
      ),
    );
    expect(within(dialog).getByRole("checkbox", { name: "alex" })).toBeTruthy();

    // A later search that reaches both repositories clears the error.
    await fireEvent.input(within(dialog).getByRole("searchbox"), { target: { value: "a" } });
    await waitFor(() => expect(within(dialog).queryByRole("alert")).toBeNull());
    const sam = within(dialog).getByRole("checkbox", { name: "sam" });

    // Someone already checked stays listed when their repository fails again.
    await fireEvent.click(sam);
    getCommentAutocompleteOnHost.mockRejectedValue(serverError());
    await fireEvent.input(within(dialog).getByRole("searchbox"), { target: { value: "al" } });
    await waitFor(() => expect(within(dialog).getByRole("alert")).toBeTruthy());
    await fireEvent.input(within(dialog).getByRole("searchbox"), { target: { value: "" } });
    expect(within(dialog).getByRole("checkbox", { name: "sam" }).getAttribute("aria-checked")).toBe("true");
  });

  it("explains why a pull request with failed CI cannot be merged from the list", () => {
    renderMenu([{ kind: "pull", item: { ...pullOnGitHub, CIStatus: "failure" } }]);

    const merge = screen.getByRole("menuitem", { name: /^Merge PR/ });
    expect(merge.getAttribute("aria-disabled") === "true" || merge.hasAttribute("disabled")).toBe(true);
    expect(merge.textContent).toContain("CI failed");
  });

  it("explains why a pull request blocked by branch protection cannot be merged from the list", () => {
    renderMenu([
      {
        kind: "pull",
        item: {
          ...pullOnGitHub,
          MergeableState: "blocked",
          merge_rules: "blocked",
          CIStatus: "success",
          CIChecksJSON: "",
        },
      },
    ]);

    const merge = screen.getByRole("menuitem", { name: /^Merge PR/ });
    expect(merge.getAttribute("aria-disabled") === "true" || merge.hasAttribute("disabled")).toBe(true);
    expect(merge.textContent).toContain("Blocked by branch protection or repository rules");
  });

  it("keeps a blocked pull request blocked on a provider without merge credential rules", () => {
    // GitLab reports the same blocked state to every caller and has no bypass.
    const repo = {
      ...pullOnGitHub.repo,
      capabilities: { ...pullOnGitHub.repo.capabilities, merge_credential_rules: false },
    };
    renderMenu([
      {
        kind: "pull",
        item: {
          ...pullOnGitHub,
          repo,
          MergeableState: "blocked",
          merge_rules: "",
          CIStatus: "success",
          CIChecksJSON: "",
        },
      },
    ]);

    const merge = screen.getByRole("menuitem", { name: /^Merge PR/ });
    expect(merge.getAttribute("aria-disabled") === "true" || merge.hasAttribute("disabled")).toBe(true);
    expect(merge.textContent).toContain("Blocked by branch protection or repository rules");
  });

  it("follows the merge credential's view of the rules over the synced state", () => {
    const blocked = { ...pullOnGitHub, MergeableState: "blocked", CIStatus: "success", CIChecksJSON: "" };
    renderMenu([{ kind: "pull", item: { ...blocked, merge_rules: "clear" } }]);

    const merge = screen.getByRole("menuitem", { name: /^Merge PR/ });
    expect(merge.getAttribute("aria-disabled") === "true" || merge.hasAttribute("disabled")).toBe(false);
  });

  it("sends a pull request that needs a bypass to its page, which has the checkbox", () => {
    renderMenu([
      {
        kind: "pull",
        item: {
          ...pullOnGitHub,
          MergeableState: "blocked",
          merge_rules: "blocked_bypassable",
          CIStatus: "success",
          CIChecksJSON: "",
        },
      },
    ]);

    const merge = screen.getByRole("menuitem", { name: /^Merge PR/ });
    expect(merge.getAttribute("aria-disabled") === "true" || merge.hasAttribute("disabled")).toBe(true);
    expect(merge.textContent).toContain("merge it from the pull request page");
  });

  it("still offers a merge after CI for a blocked pull request with pending checks", () => {
    renderMenu([{ kind: "pull", item: { ...pullOnGitHub, MergeableState: "blocked", CIStatus: "pending" } }]);

    const merge = screen.getByRole("menuitem", { name: /^Merge PR/ });
    expect(merge.getAttribute("aria-disabled") === "true" || merge.hasAttribute("disabled")).toBe(false);
  });

  it("offers no merge for issues alone", () => {
    renderMenu([mixed[1]!]);

    expect(screen.queryByRole("menuitem", { name: /^Merge/ })).toBeNull();
  });

  it("approves pending workflow runs on a pull request from the list", async () => {
    const waiting = { ...pullOnGitHub, workflow_approval: { checked: true, required: true, count: 3 } };
    renderMenu([{ kind: "pull", item: waiting }]);

    await fireEvent.click(screen.getByRole("menuitem", { name: "Approve workflows (3)" }));

    await waitFor(() => expect(approvePullWorkflows).toHaveBeenCalledTimes(1));
    expect(approvePullWorkflows.mock.calls[0]?.[0]).toMatchObject({ owner: "acme", name: "widgets", number: 42 });
  });

  it("confirms before approving workflows on several pull requests, skipping ones with nothing waiting", async () => {
    const approval = { checked: true, required: true, count: 1 };
    renderMenu([
      { kind: "pull", item: { ...pullOnGitHub, workflow_approval: approval } },
      { kind: "pull", item: { ...pullOnMirror, workflow_approval: approval } },
      {
        kind: "pull",
        item: { ...pullOnGitHub, Number: 43, workflow_approval: { checked: true, required: false, count: 0 } },
      },
    ]);

    await fireEvent.click(screen.getByRole("menuitem", { name: "Approve workflows on 2 of 3 PRs" }));
    const dialog = await screen.findByRole("dialog", { name: "Approve workflows on 2 PRs?" });
    expect(approvePullWorkflows.mock.calls.length + approvePullWorkflowsOnHost.mock.calls.length).toBe(0);
    await fireEvent.click(within(dialog).getByRole("button", { name: "Approve workflows on 2 PRs" }));

    await waitFor(() =>
      expect(approvePullWorkflows.mock.calls.length + approvePullWorkflowsOnHost.mock.calls.length).toBe(2),
    );
    const calls = [...approvePullWorkflows.mock.calls, ...approvePullWorkflowsOnHost.mock.calls];
    expect(calls.map((call) => call[0].number).sort()).toEqual([42, 84]);
  });

  it("offers no workflow approval when nothing is waiting or the state is unchecked", () => {
    renderMenu([
      { kind: "pull", item: { ...pullOnGitHub, workflow_approval: { checked: true, required: false, count: 0 } } },
      { kind: "pull", item: pullOnMirror },
    ]);

    expect(screen.queryByRole("menuitem", { name: /^Approve workflows/ })).toBeNull();
  });
});

describe("ItemActionsMenu quick actions with a default machine", () => {
  const node = "b".repeat(32);
  const getSnapshot = vi.fn();
  const createFleetWorkspace = vi.fn();
  const launchFleetWorkspaceAgentHandoff = vi.fn();
  const launchWorkspaceAgentHandoff = vi.fn();

  afterEach(() => {
    cleanup();
    // Quick actions record the workspaces they create for the rest of the session.
    resetWorkspaceCreatePendingForTest();
  });

  function renderWithDefault(
    items: PullRequest | PullRequest[],
    hostKind: "self" | "remote",
    configure?: (settings: ReturnType<typeof createSettingsStore>) => void,
  ) {
    getSnapshot.mockReset().mockResolvedValue({
      hosts: [
        {
          configKey: node,
          kind: hostKind,
          name: "build-b",
          operationAvailability: { workspaceWrite: { available: true } },
        },
      ],
    });
    const settings = createSettingsStore();
    // This machine has no "helper" agent.
    settings.setLaunchTargets([]);
    settings.setQuickActions([{ label: "Review", agent: "helper", prompt: "Review this change" }]);
    settings.setWorkspaceSettings({ ...settings.getWorkspaceSettings(), default_execution_target: node });
    configure?.(settings);
    return render(ItemActionsMenu, {
      props: {
        client: makeGeneratedClient({
          FleetService: { getSnapshot, createFleetWorkspace, launchFleetWorkspaceAgentHandoff },
          WorkspacesService: { launchWorkspaceAgentHandoff },
        }),
        settings,
        anchor: { x: 10, y: 10 },
        returnFocus: undefined,
        targets: [items].flat().map((item) => ({ kind: "pull" as const, item })),
        selectionActive: false,
        onClearSelection: () => {},
        onChanged: () => {},
      },
    });
  }

  const reviewDisabled = () =>
    screen.getByRole("menuitem", { name: /^Review/ }).getAttribute("aria-disabled") === "true";

  it("leaves the agent check to another default machine", async () => {
    renderWithDefault(withoutWorkspace(pullOnGitHub), "remote");
    await waitFor(() => expect(getSnapshot).toHaveBeenCalled());
    await waitFor(() => expect(reviewDisabled()).toBe(false));
  });

  it("checks this machine's agents when the item already has a local workspace", async () => {
    renderWithDefault({ ...pullOnGitHub, workspace: { id: "ws-local", status: "ready" } }, "remote");
    await waitFor(() => expect(getSnapshot).toHaveBeenCalled());
    expect(reviewDisabled()).toBe(true);
  });

  it("runs an agent this machine lacks on the selected items that go to the default machine", async () => {
    createFleetWorkspace.mockReset().mockResolvedValue({ id: "ws-remote", status: "ready" });
    launchFleetWorkspaceAgentHandoff.mockReset().mockResolvedValue({ initial_message: { state: "delivered" } });
    launchWorkspaceAgentHandoff.mockReset();
    const remote = withoutWorkspace(pullOnMirror);
    renderWithDefault([{ ...pullOnGitHub, workspace: { id: "ws-local", status: "ready" } }, remote], "remote");
    await waitFor(() => expect(reviewDisabled()).toBe(false));
    const review = screen.getByRole("menuitem", { name: /^Review/ });
    expect(review.textContent).toContain("Review on 1 of 2");
    await fireEvent.click(review);
    await waitFor(() => expect(launchFleetWorkspaceAgentHandoff).toHaveBeenCalledOnce());
    expect(createFleetWorkspace).toHaveBeenCalledExactlyOnceWith(
      { hostKey: node },
      expect.objectContaining({ mr_number: remote.Number }),
      expect.anything(),
    );
    expect(launchWorkspaceAgentHandoff).not.toHaveBeenCalled();
  });

  it("runs an agent this machine lacks in an item's workspace on another machine when the default is this one", async () => {
    createFleetWorkspace.mockReset();
    launchFleetWorkspaceAgentHandoff.mockReset().mockResolvedValue({ initial_message: { state: "delivered" } });
    launchWorkspaceAgentHandoff.mockReset();
    const linked = withoutWorkspace(pullOnGitHub);
    recordWorkspaceCreated(
      {
        provider: linked.repo.provider,
        platformHost: linked.repo.platform_host,
        owner: linked.repo.owner,
        name: linked.repo.name,
        repoPath: linked.repo.repo_path,
        number: linked.Number,
        itemType: "pull",
      },
      { id: "ws-remote", status: "ready", hostKey: node, hostLabel: "build-b" },
    );
    renderWithDefault([linked, withoutWorkspace(pullOnMirror)], "self");
    await waitFor(() => expect(getSnapshot).toHaveBeenCalled());
    await waitFor(() => expect(reviewDisabled()).toBe(false));
    const review = screen.getByRole("menuitem", { name: /^Review/ });
    expect(review.textContent).toContain("Review on 1 of 2");
    await fireEvent.click(review);
    await waitFor(() => expect(launchFleetWorkspaceAgentHandoff).toHaveBeenCalledOnce());
    expect(launchFleetWorkspaceAgentHandoff.mock.calls[0]?.[0]).toEqual({ hostKey: node, id: "ws-remote" });
    expect(createFleetWorkspace).not.toHaveBeenCalled();
    expect(launchWorkspaceAgentHandoff).not.toHaveBeenCalled();
  });

  describe("with a T3 Code quick action", () => {
    const withT3Code = (settings: ReturnType<typeof createSettingsStore>) => {
      settings.setLaunchTargets([
        { key: "t3code", label: "T3 Code", kind: "t3code", source: "builtin", available: true },
      ]);
      settings.setQuickActions([{ label: "Chat", agent: "t3code", prompt: "Summarize this change" }]);
    };
    const chat = () => screen.getByRole("menuitem", { name: /^Chat/ });

    it("leaves an item whose workspace would go to another machine to that machine", async () => {
      // This machine's T3 Code is down, but the other machine checks its own
      // agents and refuses T3 Code itself.
      renderWithDefault(withoutWorkspace(pullOnGitHub), "remote", (settings) => {
        settings.setLaunchTargets([
          {
            key: "t3code",
            label: "T3 Code",
            kind: "t3code",
            source: "builtin",
            available: false,
            disabled_reason: "T3 Code server is not running",
          },
        ]);
        settings.setQuickActions([{ label: "Chat", agent: "t3code", prompt: "Summarize this change" }]);
      });
      await waitFor(() => expect(getSnapshot).toHaveBeenCalled());
      await waitFor(() => expect(chat().getAttribute("aria-disabled")).not.toBe("true"));
      expect(chat().textContent).not.toContain("server is not running");
    });

    it("names the agent and why it cannot run on this machine", async () => {
      renderWithDefault(withoutWorkspace(pullOnGitHub), "self", (settings) => {
        settings.setLaunchTargets([
          {
            key: "t3code",
            label: "T3 Code",
            kind: "t3code",
            source: "builtin",
            available: false,
            disabled_reason: "disabled by config",
          },
        ]);
        settings.setQuickActions([{ label: "Chat", agent: "t3code", prompt: "Summarize this change" }]);
      });
      await waitFor(() => expect(chat().getAttribute("aria-disabled")).toBe("true"));
      expect(chat().textContent).toContain("T3 Code · disabled by config");
    });

    it("offers it when the default names this machine", async () => {
      renderWithDefault(withoutWorkspace(pullOnGitHub), "self", withT3Code);
      await waitFor(() => expect(getSnapshot).toHaveBeenCalled());
      await waitFor(() => expect(chat().getAttribute("aria-disabled")).not.toBe("true"));
      expect(chat().textContent).toContain("T3 Code");
    });
  });

  it("checks this machine's agents when the default names this machine", async () => {
    renderWithDefault(withoutWorkspace(pullOnGitHub), "self");
    await waitFor(() => expect(reviewDisabled()).toBe(true));
  });

  it("keeps per-agent eligibility separate when quick actions share a label", async () => {
    createFleetWorkspace.mockReset().mockResolvedValue({ id: "ws-remote", status: "ready" });
    launchFleetWorkspaceAgentHandoff.mockReset().mockResolvedValue({ initial_message: { state: "delivered" } });
    launchWorkspaceAgentHandoff.mockReset().mockResolvedValue({ initial_message: { state: "delivered" } });
    getSnapshot.mockReset().mockResolvedValue({
      hosts: [
        {
          configKey: node,
          kind: "remote",
          name: "build-b",
          operationAvailability: { workspaceWrite: { available: true } },
        },
      ],
    });
    const settings = createSettingsStore();
    settings.setLaunchTargets([
      {
        key: "claude-acp",
        label: "Claude (ACP)",
        kind: "acp",
        source: "builtin",
        command: ["claude"],
        available: true,
        disabled_reason: "",
      },
    ]);
    settings.setQuickActions([
      { label: "triage-pr", agent: "claude-acp", prompt: "/triage-pr claude" },
      { label: "triage-pr", agent: "antigravity-acp", prompt: "/triage-pr agy" },
    ]);
    settings.setWorkspaceSettings({ ...settings.getWorkspaceSettings(), default_execution_target: node });

    const localPull = { ...pullOnGitHub, workspace: { id: "ws-local", status: "ready" } };
    const remotePull = withoutWorkspace(pullOnMirror);
    render(ItemActionsMenu, {
      props: {
        client: makeGeneratedClient({
          FleetService: { getSnapshot, createFleetWorkspace, launchFleetWorkspaceAgentHandoff },
          WorkspacesService: { launchWorkspaceAgentHandoff },
        }),
        settings,
        anchor: { x: 10, y: 10 },
        returnFocus: undefined,
        targets: [
          { kind: "pull" as const, item: localPull },
          { kind: "pull" as const, item: remotePull },
        ],
        selectionActive: false,
        onClearSelection: () => {},
        onChanged: () => {},
      },
    });

    await waitFor(() => expect(getSnapshot).toHaveBeenCalled());
    await waitFor(() => {
      const items = screen.getAllByRole("menuitem", { name: /^triage-pr/ });
      expect(items).toHaveLength(2);
      expect(items[0]?.getAttribute("aria-disabled")).not.toBe("true");
    });

    const [antigravityItem, claudeItem] = screen.getAllByRole("menuitem", { name: /^triage-pr/ });
    expect(antigravityItem?.textContent).toContain("triage-pr on 1 of 2");
    expect(antigravityItem?.textContent).toContain("antigravity-acp");
    expect(claudeItem?.textContent).toContain("triage-pr on 2 PRs");
    expect(claudeItem?.textContent).toContain("Claude (ACP)");

    await fireEvent.click(antigravityItem!);
    await waitFor(() => expect(launchFleetWorkspaceAgentHandoff).toHaveBeenCalledOnce());
    expect(launchFleetWorkspaceAgentHandoff).toHaveBeenCalledWith(
      { hostKey: node, id: "ws-remote" },
      { target_key: "antigravity-acp", message: "/triage-pr agy" },
      expect.anything(),
    );
    expect(launchWorkspaceAgentHandoff).not.toHaveBeenCalled();
  });
});
