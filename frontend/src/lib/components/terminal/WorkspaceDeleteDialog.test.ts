import { cleanup, fireEvent, screen, waitFor } from "@testing-library/svelte";
import { afterAll, afterEach, beforeAll, describe, expect, it, vi } from "vite-plus/test";

import WorkspaceDeleteDialog from "./WorkspaceDeleteDialog.svelte";
import { installOffsetParentStub, removeOffsetParentStub } from "../../../test/stubOffsetParent.js";
import { renderWithAppRuntime } from "../../../test/renderWithAppRuntime.js";

beforeAll(installOffsetParentStub);
afterAll(removeOffsetParentStub);

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

function stubCount(respond: () => Promise<Response>) {
  const fetchCount = vi.fn(respond);
  vi.stubGlobal("fetch", fetchCount);
  return fetchCount;
}

function renderDialog(
  overrides: {
    workspaceIds?: string[];
    bulk?: boolean;
    uncheckedRemote?: boolean;
    serverCommitCount?: number;
    serverDiscardToken?: string;
  } = {},
) {
  const props = {
    workspaceIds: ["ws-1"],
    open: true,
    title: "Delete workspace?",
    message: 'Delete workspace "Demo"?',
    hint: "This removes its managed worktree.",
    confirmLabel: "Delete workspace",
    tone: "danger" as const,
    onCancel: vi.fn(),
    onConfirm: vi.fn(),
    ...overrides,
  };
  const view = renderWithAppRuntime(WorkspaceDeleteDialog, props);
  return { props, view };
}

const button = (name: string) => screen.getByRole<HTMLButtonElement>("button", { name });

describe("WorkspaceDeleteDialog", () => {
  it("holds the confirm button while checking", async () => {
    stubCount(() => new Promise(() => {}));
    renderDialog();

    expect(await screen.findByText("Checking for commits that exist only here…")).toBeTruthy();
    expect(button("Delete workspace").disabled).toBe(true);
  });

  it("confirms once when nothing is at risk", async () => {
    stubCount(async () => Response.json({ count: 0 }));
    const { props } = renderDialog();

    await waitFor(() => expect(button("Delete workspace").disabled).toBe(false));
    expect(screen.getByText("This removes its managed worktree.")).toBeTruthy();
    await fireEvent.click(button("Delete workspace"));

    await waitFor(() =>
      expect(props.onConfirm).toHaveBeenCalledWith(expect.any(MouseEvent), { discardCommits: false }),
    );
  });

  it.each([
    { name: "finds a new commit", answer: () => Response.json({ count: 1 }), secondTitle: "Delete 1 commit?" },
    { name: "fails", answer: () => new Response(null, { status: 500 }), secondTitle: "Delete without checking?" },
  ])("asks again when the check on submit $name", async (tt) => {
    const fetchCount = stubCount(async () => Response.json({ count: 0 }));
    const { props } = renderDialog();
    await waitFor(() => expect(button("Delete workspace").disabled).toBe(false));

    fetchCount.mockImplementation(async () => tt.answer());
    button("Delete workspace").focus();
    await fireEvent.click(button("Delete workspace"));

    expect(await screen.findByRole("dialog", { name: tt.secondTitle })).toBeTruthy();
    expect(document.activeElement).toBe(button("Cancel"));
    expect(props.onConfirm).not.toHaveBeenCalled();
  });

  it("ignores the check on submit once the dialog closes", async () => {
    const fetchCount = stubCount(async () => Response.json({ count: 0 }));
    const { props, view } = renderDialog();
    await waitFor(() => expect(button("Delete workspace").disabled).toBe(false));

    let answer: (response: Response) => void = () => {};
    fetchCount.mockImplementation(() => new Promise((resolve) => (answer = resolve)));
    await fireEvent.click(button("Delete workspace"));
    expect(button("Delete workspace").disabled).toBe(true);
    await waitFor(() => expect(fetchCount).toHaveBeenCalledTimes(2));
    await view.rerender({ component: WorkspaceDeleteDialog, componentProps: { ...props, open: false } });
    answer(Response.json({ count: 0 }));
    await new Promise((resolve) => setTimeout(resolve));

    expect(props.onConfirm).not.toHaveBeenCalled();
  });

  it.each([
    {
      name: "one workspace",
      props: {},
      count: 1,
      warning: "1 commit exists only in this workspace.",
      secondTitle: "Delete 1 commit?",
      secondLabel: "Delete workspace and commits",
    },
    {
      name: "a bulk delete",
      props: { workspaceIds: ["ws-1", "ws-2"], bulk: true },
      count: 5,
      warning: "5 commits exist only in these workspaces.",
      secondTitle: "Delete 5 commits?",
      secondLabel: "Delete workspaces and commits",
    },
  ])("asks twice when commits are at risk in $name", async (tt) => {
    const fetchCount = stubCount(async () => Response.json({ count: tt.count }));
    const { props, view } = renderDialog(tt.props);

    expect(await screen.findByText(`${tt.warning} This removes its managed worktree.`)).toBeTruthy();
    await fireEvent.click(button("Delete workspace"), { detail: 1 });
    expect(props.onConfirm).not.toHaveBeenCalled();
    expect(screen.getByRole("dialog", { name: tt.secondTitle })).toBeTruthy();

    await fireEvent.click(button("Cancel"));
    expect(props.onCancel).toHaveBeenCalledOnce();
    await view.rerender({ component: WorkspaceDeleteDialog, componentProps: { ...props, open: false } });
    await view.rerender({ component: WorkspaceDeleteDialog, componentProps: { ...props, open: true } });

    await waitFor(() => expect(button("Delete workspace").disabled).toBe(false));
    expect(screen.getByRole("dialog", { name: "Delete workspace?" })).toBeTruthy();
    expect(fetchCount).toHaveBeenCalledTimes(2);
    await fireEvent.click(button("Delete workspace"), { detail: 1 });
    await fireEvent.click(button(tt.secondLabel), { detail: 2 });
    expect(props.onConfirm).not.toHaveBeenCalled();

    await fireEvent.click(button(tt.secondLabel), { detail: 1 });
    expect(props.onConfirm).toHaveBeenCalledWith(expect.any(MouseEvent), {
      discardCommits: true,
      discardCommitIds: tt.props.workspaceIds ?? ["ws-1"],
    });
  });

  it("moves focus to Cancel for the second ask", async () => {
    stubCount(async () => Response.json({ count: 1 }));
    renderDialog();

    await waitFor(() => expect(button("Delete workspace").disabled).toBe(false));
    button("Delete workspace").focus();
    await fireEvent.click(button("Delete workspace"));

    expect(document.activeElement).toBe(button("Cancel"));
  });

  it("says remote workspaces were not checked in both asks of a mixed bulk delete", async () => {
    stubCount(async () => Response.json({ count: 2 }));
    renderDialog({ bulk: true, uncheckedRemote: true });
    const note = "The commit check covers only workspaces on this computer; remote workspaces were not checked.";

    expect(
      await screen.findByText(`2 commits exist only in these workspaces. ${note} This removes its managed worktree.`),
    ).toBeTruthy();
    await fireEvent.click(button("Delete workspace"));

    expect(
      screen.getByText(`They exist only in these workspaces and can't be recovered after they're deleted. ${note}`),
    ).toBeTruthy();
  });

  it("says remote workspaces were not checked when a mixed bulk delete has no local commits", async () => {
    stubCount(async () => Response.json({ count: 0 }));
    const { props } = renderDialog({ bulk: true, uncheckedRemote: true });
    const note = "The commit check covers only workspaces on this computer; remote workspaces were not checked.";

    expect(await screen.findByText(`${note} This removes its managed worktree.`)).toBeTruthy();
    await fireEvent.click(button("Delete workspace"));

    await waitFor(() =>
      expect(props.onConfirm).toHaveBeenCalledWith(expect.any(MouseEvent), { discardCommits: false }),
    );
  });

  it("asks twice when the check fails", async () => {
    stubCount(async () => new Response(null, { status: 500 }));
    const { props } = renderDialog();

    await waitFor(() => expect(button("Delete workspace").disabled).toBe(false));
    expect(document.body.textContent).toContain("Forge couldn't check for commits that exist only here.");
    await fireEvent.click(button("Delete workspace"));

    expect(props.onConfirm).not.toHaveBeenCalled();
    expect(screen.getByRole("dialog", { name: "Delete without checking?" })).toBeTruthy();
    await fireEvent.click(button("Delete workspace and commits"));
    expect(props.onConfirm).toHaveBeenCalledWith(expect.any(MouseEvent), {
      discardCommits: true,
      discardCommitIds: ["ws-1"],
    });
  });

  it("limits discardCommitIds to checked_ids returned by the server", async () => {
    stubCount(async () => Response.json({ count: 1, checked_ids: ["ws-1"] }));
    const { props } = renderDialog({ workspaceIds: ["ws-1", "ws-2"], bulk: true });

    await waitFor(() => expect(button("Delete workspace").disabled).toBe(false));
    await fireEvent.click(button("Delete workspace"), { detail: 1 });
    await fireEvent.click(button("Delete workspaces and commits"), { detail: 1 });

    expect(props.onConfirm).toHaveBeenCalledWith(expect.any(MouseEvent), {
      discardCommits: true,
      discardCommitIds: ["ws-1"],
    });
  });

  it("opens straight on the commit warning when serverCommitCount is provided", async () => {
    const fetchCount = stubCount(async () => Response.json({ count: 0 }));
    const { props } = renderDialog({ workspaceIds: [], serverCommitCount: 3, serverDiscardToken: "tok-server" });

    expect(await screen.findByRole("dialog", { name: "Delete 3 commits?" })).toBeTruthy();
    expect(fetchCount).not.toHaveBeenCalled();

    await fireEvent.click(button("Delete workspace and commits"), { detail: 1 });
    expect(props.onConfirm).toHaveBeenCalledWith(expect.any(MouseEvent), {
      discardCommits: true,
      discardCommitIds: [],
      discardToken: "tok-server",
    });
  });

  it("forwards discard_token returned by the local-only commits check", async () => {
    stubCount(async () => Response.json({ count: 1, checked_ids: ["ws-1"], discard_token: "tok-check" }));
    const { props } = renderDialog({ workspaceIds: ["ws-1"] });

    await waitFor(() => expect(button("Delete workspace").disabled).toBe(false));
    await fireEvent.click(button("Delete workspace"), { detail: 1 });
    await fireEvent.click(button("Delete workspace and commits"), { detail: 1 });

    expect(props.onConfirm).toHaveBeenCalledWith(expect.any(MouseEvent), {
      discardCommits: true,
      discardCommitIds: ["ws-1"],
      discardToken: "tok-check",
    });
  });
});
