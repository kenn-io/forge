import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/svelte";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import ApproveButton from "./ApproveButtonRuntimeHarness.svelte";
import { STORES_KEY } from "../../context.js";
import type { ProblemBody } from "../../api/problems.js";
import type { ProviderRouteRef } from "../../api/provider-routes.js";
import type { ProviderActionCallbacks } from "../../stores/detail.svelte.js";
import { pressBackdrop } from "../../../test/pressBackdrop.js";
import { itemAt } from "../../testing/arrays.js";

const { showFlash } = vi.hoisted(() => ({ showFlash: vi.fn() }));

vi.mock("../../stores/flash.svelte.js", () => ({ showFlash }));

type PostResult = { error?: ProblemBody };
type PostAction = (path: string, request: { body: unknown }) => Promise<PostResult>;

function detailActions(post: PostAction) {
  const run = (path: string, body: unknown, callbacks: ProviderActionCallbacks) => {
    post(path, { body }).then((result) => {
      if (result.error !== undefined) {
        callbacks.onProblem?.(result.error);
        callbacks.onFailure?.(result.error.detail ?? result.error.title ?? "provider action failed");
      } else {
        callbacks.onSuccess?.();
      }
      callbacks.onSettled?.();
    });
  };
  return {
    approvePull: vi.fn((_ref: ProviderRouteRef, _number: number, body: unknown, callbacks: ProviderActionCallbacks) =>
      run("/approve", body, callbacks),
    ),
    requestPullChanges: vi.fn(
      (_ref: ProviderRouteRef, _number: number, body: unknown, callbacks: ProviderActionCallbacks) =>
        run("/request-changes", body, callbacks),
    ),
  };
}

describe("ApproveButton", () => {
  afterEach(() => {
    cleanup();
    showFlash.mockReset();
  });

  it("discards the review message when Cancel is selected", async () => {
    const post = vi.fn<PostAction>().mockResolvedValue({});
    render(ApproveButton, {
      props: {
        owner: "acme",
        name: "widget",
        number: 96,
        provider: "github",
        repoPath: "acme/widget",
        repositoryKey: { kind: "id", id: 996 },
        supportedReviewActions: ["comment", "approve"],
      },
      context: new Map<symbol, unknown>([[STORES_KEY, { detail: detailActions(post), pulls: { loadPulls: vi.fn() } }]]),
    });
    await fireEvent.click(screen.getByRole("button", { name: "Approve" }));
    await fireEvent.input(screen.getByRole("textbox"), { target: { value: "Discard this review" } });
    await fireEvent.click(screen.getByRole("button", { name: "Cancel" }));
    await fireEvent.click(screen.getByRole("button", { name: "Approve" }));
    expect((screen.getByRole("textbox") as HTMLTextAreaElement).value).toBe("");
    expect(post).not.toHaveBeenCalled();
  });

  it("shows an empty review form after remounting during approval", async () => {
    const pending = Promise.withResolvers<PostResult>();
    const post = vi.fn<PostAction>(() => pending.promise);
    const oncompleted = vi.fn();
    const props = {
      owner: "acme",
      name: "widget",
      number: 98,
      provider: "github",
      repoPath: "acme/widget",
      repositoryKey: { kind: "id" as const, id: 998 },
      supportedReviewActions: ["comment", "approve"],
      oncompleted,
    };
    const context = new Map<symbol, unknown>([
      [STORES_KEY, { detail: detailActions(post), pulls: { loadPulls: vi.fn() } }],
    ]);
    const view = render(ApproveButton, { props, context });
    await fireEvent.click(screen.getByRole("button", { name: "Approve" }));
    await fireEvent.input(screen.getByRole("textbox"), { target: { value: "Sending" } });
    await fireEvent.click(within(screen.getByRole("dialog")).getByRole("button", { name: "Approve" }));
    await waitFor(() => expect(post).toHaveBeenCalledTimes(1));
    view.unmount();
    render(ApproveButton, { props, context });
    await fireEvent.click(screen.getByRole("button", { name: "Approve" }));
    expect((screen.getByRole("textbox") as HTMLTextAreaElement).value).toBe("");
    pending.resolve({});
    await waitFor(() => expect(oncompleted).toHaveBeenCalledTimes(1));
    expect((screen.getByRole("textbox") as HTMLTextAreaElement).value).toBe("");
  });

  it("restores a conflicted review before text entered while sending", async () => {
    const pending = Promise.withResolvers<PostResult>();
    const post = vi.fn<PostAction>(() => pending.promise);
    const onheadconflict = vi.fn();
    render(ApproveButton, {
      props: {
        owner: "acme",
        name: "widget",
        number: 99,
        provider: "github",
        repoPath: "acme/widget",
        repositoryKey: { kind: "id", id: 999 },
        supportedReviewActions: ["comment", "request_changes"],
        onheadconflict,
      },
      context: new Map<symbol, unknown>([[STORES_KEY, { detail: detailActions(post), pulls: { loadPulls: vi.fn() } }]]),
    });
    await fireEvent.click(screen.getByRole("button", { name: "Approve" }));
    const comment = screen.getByRole("textbox");
    await fireEvent.input(comment, { target: { value: "First" } });
    await fireEvent.click(screen.getByRole("button", { name: "Request changes" }));
    await waitFor(() => expect(post).toHaveBeenCalledTimes(1));
    await fireEvent.input(comment, { target: { value: "Second" } });
    pending.resolve({ error: { code: "conflict", detail: "head changed", details: { reason: "head_unknown" } } });
    await waitFor(() => expect(onheadconflict).toHaveBeenCalledTimes(1));
    await fireEvent.click(screen.getByRole("button", { name: "Approve" }));
    expect((screen.getByRole("textbox") as HTMLTextAreaElement).value).toBe("First\nSecond");
  });

  it("clears an approval message even when the next provider cannot comment", async () => {
    const pending = Promise.withResolvers<PostResult>();
    const post = vi.fn<PostAction>(() => pending.promise);
    const oncompleted = vi.fn();
    const props = {
      owner: "acme",
      name: "widget",
      number: 97,
      provider: "github",
      repoPath: "acme/widget",
      repositoryKey: { kind: "id" as const, id: 997 },
      supportedReviewActions: ["comment", "approve"],
      oncompleted,
    };
    const context = new Map<symbol, unknown>([
      [STORES_KEY, { detail: detailActions(post), pulls: { loadPulls: vi.fn() } }],
    ]);
    const view = render(ApproveButton, { props, context });
    await fireEvent.click(screen.getByRole("button", { name: "Approve" }));
    await fireEvent.input(screen.getByRole("textbox"), { target: { value: "Posted review" } });
    await fireEvent.click(within(screen.getByRole("dialog")).getByRole("button", { name: "Approve" }));
    await waitFor(() => expect(post).toHaveBeenCalledTimes(1));
    await view.rerender({ ...props, provider: "bitbucket", supportedReviewActions: ["approve"] });
    pending.resolve({});
    await waitFor(() => expect(oncompleted).toHaveBeenCalledTimes(1));
    await view.rerender(props);
    await fireEvent.click(screen.getByRole("button", { name: "Approve" }));
    expect((screen.getByRole("textbox") as HTMLTextAreaElement).value).toBe("");
  });

  it("sends indented code in a change request as written", async () => {
    const post = vi.fn<PostAction>().mockResolvedValue({});
    render(ApproveButton, {
      props: {
        owner: "acme",
        name: "widget",
        number: 90,
        provider: "github",
        repoPath: "acme/widget",
        repositoryKey: { kind: "id", id: 990 },
        supportedReviewActions: ["comment", "request_changes"],
      },
      context: new Map<symbol, unknown>([[STORES_KEY, { detail: detailActions(post), pulls: { loadPulls: vi.fn() } }]]),
    });
    await fireEvent.click(screen.getByRole("button", { name: "Approve" }));
    await fireEvent.input(screen.getByRole("textbox"), { target: { value: "    # Enable tracing\n    trace = true" } });
    await fireEvent.click(screen.getByRole("button", { name: "Request changes" }));

    await waitFor(() =>
      expect(post).toHaveBeenCalledWith("/request-changes", {
        body: { body: "    # Enable tracing\n    trace = true" },
      }),
    );
  });

  it("restores a review across PR switches and remounts, then clears it after submission", async () => {
    const post = vi.fn<PostAction>().mockResolvedValue({});
    const props = {
      owner: "acme",
      name: "widget",
      number: 91,
      provider: "github",
      repoPath: "acme/widget",
      repositoryKey: { kind: "id" as const, id: 991 },
      supportedReviewActions: ["comment", "request_changes"],
    };
    const context = new Map<symbol, unknown>([
      [STORES_KEY, { detail: detailActions(post), pulls: { loadPulls: vi.fn() } }],
    ]);
    const view = render(ApproveButton, { props, context });
    await fireEvent.click(screen.getByRole("button", { name: "Approve" }));
    await fireEvent.input(screen.getByRole("textbox"), { target: { value: "Please revise" } });
    await view.rerender({ ...props, number: 92 });
    await fireEvent.click(screen.getByRole("button", { name: "Approve" }));
    expect((screen.getByRole("textbox") as HTMLTextAreaElement).value).toBe("");
    view.unmount();
    render(ApproveButton, { props, context });
    await fireEvent.click(screen.getByRole("button", { name: "Approve" }));
    expect((screen.getByRole("textbox") as HTMLTextAreaElement).value).toBe("Please revise");
    await fireEvent.click(screen.getByRole("button", { name: "Request changes" }));
    await waitFor(() => expect(post).toHaveBeenCalled());
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    await fireEvent.click(screen.getByRole("button", { name: "Approve" }));
    expect((screen.getByRole("textbox") as HTMLTextAreaElement).value).toBe("");
  });

  it.each(["Approve", "Request changes"] as const)("keeps text typed while %s is sending", async (action) => {
    const pending = Promise.withResolvers<PostResult>();
    const post = vi.fn<PostAction>(() => pending.promise);
    render(ApproveButton, {
      props: {
        owner: "acme",
        name: "widget",
        number: 91,
        provider: "github",
        repoPath: "acme/widget",
        repositoryKey: { kind: "id", id: action === "Approve" ? 992 : 993 },
        supportedReviewActions: ["comment", "request_changes"],
      },
      context: new Map<symbol, unknown>([[STORES_KEY, { detail: detailActions(post), pulls: { loadPulls: vi.fn() } }]]),
    });
    await fireEvent.click(screen.getByRole("button", { name: "Approve" }));
    const dialog = screen.getByRole("dialog", { name: "Submit pull request review" });
    const comment = within(dialog).getByRole("textbox") as HTMLTextAreaElement;
    await fireEvent.input(comment, { target: { value: "First message" } });
    await fireEvent.click(within(dialog).getByRole("button", { name: action }));
    await waitFor(() => expect(post).toHaveBeenCalledTimes(1));
    expect(comment.disabled).toBe(false);
    await fireEvent.input(comment, { target: { value: "Second message" } });
    pending.resolve({});
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    await fireEvent.click(screen.getByRole("button", { name: "Approve" }));
    expect((screen.getByRole("textbox") as HTMLTextAreaElement).value).toBe("Second message");
  });

  it.each([
    { provider: "bitbucket", host: "bitbucket.example.com", actions: ["approve"], comment: "" },
    { provider: "github", host: "github.com", actions: ["comment", "approve"], comment: "Looks good." },
  ])("submits approval with supported actions $actions", async ({ provider, host, actions, comment }) => {
    const post = vi.fn<PostAction>().mockResolvedValue({});
    render(ApproveButton, {
      props: {
        owner: "acme",
        name: "widget",
        number: 7,
        provider,
        platformHost: host,
        repoPath: "acme/widget",
        supportedReviewActions: actions,
      },
      context: new Map<symbol, unknown>([[STORES_KEY, { detail: detailActions(post) }]]),
    });

    await fireEvent.click(screen.getByRole("button", { name: "Approve" }));
    const dialog = screen.getByRole("dialog", { name: "Submit pull request review" });
    if (comment) {
      await fireEvent.input(within(dialog).getByRole("textbox", { name: "Review comment" }), {
        target: { value: comment },
      });
    } else {
      expect(within(dialog).queryByRole("textbox")).toBeNull();
    }
    await fireEvent.click(within(dialog).getByRole("button", { name: "Approve" }));
    await waitFor(() => expect(post).toHaveBeenCalledWith("/approve", { body: { body: comment } }));
  });

  for (const action of [
    { label: "Approve", supportedReviewActions: [] as string[], error: "approval rejected" },
    {
      label: "Request changes",
      supportedReviewActions: ["comment", "request_changes"],
      error: "change request rejected",
    },
  ]) {
    it(`flashes a delayed ${action.label.toLowerCase()} failure after route navigation`, async () => {
      let resolvePost!: (value: PostResult) => void;
      const post = vi.fn<PostAction>().mockReturnValue(
        new Promise<PostResult>((resolve) => {
          resolvePost = resolve;
        }),
      );
      const props = {
        owner: "acme",
        name: "widget",
        number: 7,
        provider: "github",
        platformHost: "github.com",
        repoPath: "acme/widget",
        supportedReviewActions: action.supportedReviewActions,
      };
      const { rerender } = render(ApproveButton, {
        props,
        context: new Map<symbol, unknown>([
          [STORES_KEY, { detail: detailActions(post), pulls: { loadPulls: vi.fn() } }],
        ]),
      });

      await fireEvent.click(screen.getByRole("button", { name: "Approve" }));
      if (action.label === "Request changes") {
        await fireEvent.input(screen.getByRole("textbox"), { target: { value: "Please revise this." } });
      }
      await fireEvent.click(
        action.label === "Approve"
          ? screen.getByTitle("Submit an approving code review on this pull request")
          : screen.getByRole("button", { name: action.label }),
      );
      await waitFor(() => expect(post).toHaveBeenCalledTimes(1));

      await rerender({ ...props, name: "other-widget", number: 8, repoPath: "acme/other-widget" });
      expect(screen.queryByRole("dialog", { name: "Submit pull request review" })).toBeNull();
      resolvePost({ error: { code: "upstreamError", detail: action.error } });

      await waitFor(() => expect(showFlash).toHaveBeenCalledWith(action.error, { tone: "danger" }));
      expect(showFlash).toHaveBeenCalledTimes(1);
    });
  }

  it("opens request changes from the review menu and submits a comment with the captured head", async () => {
    const post = vi.fn<PostAction>().mockResolvedValue({});
    const props = {
      owner: "acme",
      name: "widget",
      number: 7,
      provider: "github",
      repoPath: "acme/widget",
      platformHeadSha: "original-head",
      supportedReviewActions: ["request_changes"],
    };
    render(ApproveButton, {
      props,
      context: new Map<symbol, unknown>([[STORES_KEY, { detail: detailActions(post) }]]),
    });

    await fireEvent.click(screen.getByRole("button", { name: "Review options" }));
    await fireEvent.click(screen.getByRole("menuitem", { name: "Request changes" }));
    const dialog = screen.getByRole("dialog", { name: "Submit pull request review" });
    const submit = within(dialog).getByRole("button", { name: "Request changes" });
    expect(submit.hasAttribute("disabled")).toBe(true);
    expect(within(dialog).queryByRole("button", { name: "Approve" })).toBeNull();
    expect(post).not.toHaveBeenCalled();
    await fireEvent.input(within(dialog).getByRole("textbox", { name: "Requested changes" }), {
      target: { value: "Please revise this." },
    });
    await fireEvent.click(submit);
    await waitFor(() =>
      expect(post).toHaveBeenCalledWith("/request-changes", {
        body: { body: "Please revise this.", expected_head_sha: "original-head" },
      }),
    );
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
  });

  it("only offers the review menu when request changes is supported and disables it with approval", async () => {
    const props = {
      owner: "acme",
      name: "widget",
      number: 7,
      provider: "github",
      repoPath: "acme/widget",
      supportedReviewActions: [] as string[],
    };
    const { rerender } = render(ApproveButton, {
      props,
      context: new Map<symbol, unknown>([[STORES_KEY, { detail: detailActions(vi.fn()) }]]),
    });
    expect(screen.queryByRole("button", { name: "Review options" })).toBeNull();
    await rerender({ ...props, supportedReviewActions: ["request_changes"], disabled: true });
    expect(screen.getByRole("button", { name: "Review options" }).hasAttribute("disabled")).toBe(true);
  });

  it("keeps a request-changes head conflict parent-handled without a danger flash", async () => {
    const post = vi.fn().mockResolvedValue({
      error: {
        code: "conflict",
        detail: "target changed since it was reviewed",
        details: { reason: "head_unknown" },
      },
    });
    const onheadconflict = vi.fn();
    render(ApproveButton, {
      props: {
        owner: "acme",
        name: "widget",
        number: 7,
        provider: "github",
        platformHost: "github.com",
        repoPath: "acme/widget",
        expectedHeadSha: "reviewed-sha",
        supportedReviewActions: ["comment", "request_changes"],
        repositoryKey: { kind: "id", id: 7101 },
        onheadconflict,
      },
      context: new Map<symbol, unknown>([[STORES_KEY, { detail: detailActions(post), pulls: { loadPulls: vi.fn() } }]]),
    });

    await fireEvent.click(screen.getByRole("button", { name: "Approve" }));
    await fireEvent.input(screen.getByRole("textbox"), { target: { value: "Please revise this." } });
    await fireEvent.click(screen.getByRole("button", { name: "Request changes" }));

    await waitFor(() => expect(onheadconflict).toHaveBeenCalledTimes(1));
    expect(onheadconflict.mock.calls[0]?.[3]).toMatchObject({ repositoryKey: { kind: "id", id: 7101 } });
    expect(screen.queryByRole("dialog", { name: "Submit pull request review" })).toBeNull();
    expect(showFlash).not.toHaveBeenCalled();
  });

  it.each(["Approve", "Request changes"] as const)(
    "flashes the provider's reason when it refuses %s for a moved head",
    async (action) => {
      const post = vi.fn<PostAction>().mockResolvedValue({
        error: { code: "conflict", detail: "head changed", details: { reason: "stale_state", provider: "github" } },
      });
      const onheadconflict = vi.fn();
      render(ApproveButton, {
        props: {
          owner: "acme",
          name: "widget",
          number: 7,
          provider: "github",
          repoPath: "acme/widget",
          expectedHeadSha: "reviewed-sha",
          supportedReviewActions: ["comment", "request_changes"],
          repositoryKey: { kind: "id", id: action === "Approve" ? 7102 : 7103 },
          onheadconflict,
        },
        context: new Map<symbol, unknown>([
          [STORES_KEY, { detail: detailActions(post), pulls: { loadPulls: vi.fn() } }],
        ]),
      });

      await fireEvent.click(screen.getByRole("button", { name: "Approve" }));
      await fireEvent.input(screen.getByRole("textbox"), { target: { value: "Please revise this." } });
      await fireEvent.click(within(screen.getByRole("dialog")).getByRole("button", { name: action }));

      await waitFor(() => expect(showFlash).toHaveBeenCalledWith("head changed", { tone: "danger" }));
      expect(onheadconflict).toHaveBeenCalledTimes(1);
    },
  );

  it("approves without the draft comment on double-click", async () => {
    const post = vi.fn<PostAction>().mockResolvedValue({});
    render(ApproveButton, {
      props: {
        owner: "acme",
        name: "widget",
        number: 7,
        provider: "github",
        platformHost: "github.com",
        repoPath: "acme/widget",
        platformHeadSha: "head-sha",
        supportedReviewActions: ["comment", "approve"],
      },
      context: new Map<symbol, unknown>([[STORES_KEY, { detail: detailActions(post) }]]),
    });

    const trigger = screen.getByRole("button", { name: "Approve" });
    await fireEvent.click(trigger);
    await fireEvent.input(screen.getByRole("textbox", { name: "Review comment" }), {
      target: { value: "Draft note" },
    });
    await fireEvent.click(trigger, { detail: 1 });
    await fireEvent.click(trigger, { detail: 2 });

    await waitFor(() =>
      expect(post).toHaveBeenCalledWith("/approve", { body: { body: "", expected_head_sha: "head-sha" } }),
    );
    expect(post).toHaveBeenCalledTimes(1);
    expect(screen.queryByRole("dialog", { name: "Submit pull request review" })).toBeNull();
  });

  it.each([
    { arrival: "while the form is open", pushBeforeFirstClick: true },
    { arrival: "between the two clicks", pushBeforeFirstClick: false },
  ])("approves the head the form was opened for when a push arrives $arrival", async ({ pushBeforeFirstClick }) => {
    const post = vi.fn<PostAction>().mockResolvedValue({});
    const props = {
      owner: "acme",
      name: "widget",
      number: 7,
      provider: "github",
      platformHost: "github.com",
      repoPath: "acme/widget",
      platformHeadSha: "opened-head",
      supportedReviewActions: ["comment", "approve"],
    };
    const { rerender } = render(ApproveButton, {
      props,
      context: new Map<symbol, unknown>([[STORES_KEY, { detail: detailActions(post) }]]),
    });
    const pushed = { ...props, platformHeadSha: "pushed-head" };

    const trigger = screen.getByRole("button", { name: "Approve" });
    await fireEvent.click(trigger, { detail: 1 });
    if (pushBeforeFirstClick) await rerender(pushed);
    await fireEvent.click(trigger, { detail: 1 });
    if (!pushBeforeFirstClick) await rerender(pushed);
    await fireEvent.click(trigger, { detail: 2 });

    await waitFor(() => expect(post).toHaveBeenCalledTimes(1));
    expect(post).toHaveBeenCalledWith("/approve", { body: { body: "", expected_head_sha: "opened-head" } });
  });

  it("submits the latest synced platform head when it differs from reviewed head", async () => {
    const post = vi.fn().mockResolvedValue({
      data: { status: "approved" },
      error: undefined,
      response: new Response("{}"),
    });
    render(ApproveButton, {
      props: {
        owner: "acme",
        name: "widget",
        number: 7,
        provider: "github",
        platformHost: "github.com",
        repoPath: "acme/widget",
        expectedHeadSha: "reviewed-sha",
        platformHeadSha: "platform-head-sha",
      },
      context: new Map<symbol, unknown>([
        [
          STORES_KEY,
          {
            detail: detailActions(post),
            pulls: { loadPulls: vi.fn().mockResolvedValue(undefined) },
          },
        ],
      ]),
    });

    await fireEvent.click(screen.getByRole("button", { name: "Approve" }));
    const dialog = screen.getByRole("dialog", { name: "Submit pull request review" });
    await fireEvent.click(within(dialog).getByRole("button", { name: "Approve" }));

    await waitFor(() => expect(post).toHaveBeenCalledTimes(1));
    const [, init] = itemAt(post.mock.calls, 0);
    expect(init.body).toMatchObject({ expected_head_sha: "platform-head-sha" });
  });

  it("presents the review form as a modal inside the phone shell", async () => {
    const post = vi.fn<PostAction>().mockResolvedValue({});
    render(ApproveButton, {
      props: {
        owner: "acme",
        name: "widget",
        number: 7,
        provider: "github",
        platformHost: "github.com",
        repoPath: "acme/widget",
        supportedReviewActions: ["comment", "request_changes"],
        phoneShell: true,
      },
      context: new Map<symbol, unknown>([[STORES_KEY, { detail: detailActions(post) }]]),
    });

    await fireEvent.click(screen.getByRole("button", { name: "Approve" }));
    const dialog = screen.getByRole("dialog", { name: "Submit pull request review" });
    expect(dialog.getAttribute("aria-modal")).toBe("true");
    await pressBackdrop(document.querySelector<HTMLElement>(".kit-modal-overlay")!);
    expect(screen.queryByRole("dialog")).toBeNull();

    await fireEvent.click(screen.getByRole("button", { name: "Approve" }));
    const reopened = screen.getByRole("dialog", { name: "Submit pull request review" });
    const comment = within(reopened).getByRole("textbox", { name: "Review comment" });
    await fireEvent.pointerDown(comment);
    await fireEvent.input(comment, { target: { value: "Looks good." } });
    await fireEvent.click(within(reopened).getByRole("button", { name: "Approve" }));
    await waitFor(() => expect(post).toHaveBeenCalledWith("/approve", { body: { body: "Looks good." } }));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());

    // Android Back changes the route under an open modal; the modal closes
    // instead of covering the next view.
    await fireEvent.click(screen.getByRole("button", { name: "Approve" }));
    expect(screen.getByRole("dialog", { name: "Submit pull request review" })).toBeTruthy();
    history.pushState({}, "", "/pulls/github/acme/widget/7/files");
    window.dispatchEvent(new PopStateEvent("popstate"));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
  });

  it("closes the phone review modal on navigation while its submission is pending", async () => {
    const post = vi.fn<PostAction>(() => new Promise(() => {}));
    render(ApproveButton, {
      props: {
        owner: "acme",
        name: "widget",
        number: 7,
        provider: "github",
        platformHost: "github.com",
        repoPath: "acme/widget",
        phoneShell: true,
      },
      context: new Map<symbol, unknown>([[STORES_KEY, { detail: detailActions(post) }]]),
    });

    await fireEvent.click(screen.getByRole("button", { name: "Approve" }));
    const dialog = screen.getByRole("dialog", { name: "Submit pull request review" });
    await fireEvent.click(within(dialog).getByRole("button", { name: "Approve" }));
    await waitFor(() => expect(post).toHaveBeenCalledTimes(1));
    expect(within(dialog).getByRole("button", { name: "Approving\u2026" })).toBeTruthy();

    history.pushState({}, "", "/pulls/github/acme/widget/7/files");
    window.dispatchEvent(new PopStateEvent("popstate"));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
  });
});
