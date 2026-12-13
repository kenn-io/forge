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

function renderDialog() {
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

    expect(props.onConfirm).toHaveBeenCalledOnce();
  });

  it("asks twice when commits are at risk", async () => {
    stubCount(async () => Response.json({ count: 1 }));
    const { props } = renderDialog();

    expect(
      await screen.findByText(
        "1 commit on this branch exists only in this workspace. This removes its managed worktree.",
      ),
    ).toBeTruthy();
    await fireEvent.click(button("Delete workspace"));

    expect(props.onConfirm).not.toHaveBeenCalled();
    expect(screen.getByRole("dialog", { name: "Delete 1 commit?" })).toBeTruthy();
    await fireEvent.click(button("Delete workspace and commits"));
    expect(props.onConfirm).toHaveBeenCalledOnce();
  });

  it("ignores a double-click on the second ask", async () => {
    stubCount(async () => Response.json({ count: 1 }));
    const { props } = renderDialog();
    await waitFor(() => expect(button("Delete workspace").disabled).toBe(false));

    await fireEvent.click(button("Delete workspace"), { detail: 1 });
    await fireEvent.click(button("Delete workspace and commits"), { detail: 2 });
    expect(props.onConfirm).not.toHaveBeenCalled();

    await fireEvent.click(button("Delete workspace and commits"), { detail: 1 });
    expect(props.onConfirm).toHaveBeenCalledOnce();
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
    expect(props.onConfirm).toHaveBeenCalledOnce();
  });

  it("checks again from the first ask after a cancel", async () => {
    const fetchCount = stubCount(async () => Response.json({ count: 2 }));
    const { props, view } = renderDialog();
    await waitFor(() => expect(button("Delete workspace").disabled).toBe(false));
    await fireEvent.click(button("Delete workspace"));

    await fireEvent.click(button("Cancel"));
    expect(props.onCancel).toHaveBeenCalledOnce();
    await view.rerender({ component: WorkspaceDeleteDialog, componentProps: { ...props, open: false } });
    await view.rerender({ component: WorkspaceDeleteDialog, componentProps: { ...props, open: true } });

    await waitFor(() => expect(button("Delete workspace").disabled).toBe(false));
    expect(screen.getByRole("dialog", { name: "Delete workspace?" })).toBeTruthy();
    expect(fetchCount).toHaveBeenCalledTimes(2);
    expect(props.onConfirm).not.toHaveBeenCalled();
  });
});
