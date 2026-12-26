import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/svelte";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";
import { Effect } from "effect";

import { STORES_KEY } from "../../context.js";
import type { OwnedAppRuntime } from "../../app/runtime.js";
import type { GeneratedClient } from "../../api/generated-api.js";
import type { ProviderRouteRef } from "../../api/provider-routes.js";
import { createDiffReviewDraftStore } from "../../stores/diff-review-draft.svelte.js";
import { makeTestAppRuntime } from "../../testing/effect-layers.js";
import DiffReviewDraftInlineComment from "./DiffReviewDraftInlineCommentRuntimeHarness.svelte";
import DiffReviewDraftTray from "./DiffReviewDraftTrayRuntimeHarness.svelte";
import { itemAt } from "../../testing/arrays.js";
import { pendingEditField, prDraftKey, readPRDraft, writePRDraft } from "../../stores/pr-drafts.svelte.js";

const runtimes = new Set<OwnedAppRuntime>();

function providerRef(): ProviderRouteRef {
  return {
    provider: "github",
    platformHost: "github.com",
    owner: "acme",
    name: "widgets",
    repoPath: "acme/widgets",
  };
}

function draftComment() {
  return {
    id: "1",
    body: "Draft note",
    path: "src/foo.ts",
    side: "right",
    line: 12,
    new_line: 12,
    line_type: "add",
    diff_head_sha: "head-sha",
    created_at: "2026-03-30T14:01:00Z",
    updated_at: "2026-03-30T14:01:00Z",
  };
}

async function renderTray(
  publishResult: boolean,
  draftKey?: string,
  discardResult = true,
  publishWait?: Promise<void>,
  discardWait?: Promise<void>,
  comments = [draftComment()],
) {
  const publish = vi.fn((_action?: string, _body?: string) => Promise.resolve(publishResult));
  const discard = vi.fn(() => Promise.resolve(true));
  const editComment = vi.fn((_comment: unknown, _body?: string) => Promise.resolve(true));
  const comment = comments[0]!;
  const client = {
    GET: vi.fn(() =>
      Promise.resolve({
        data: {
          comments,
          supported_actions: ["comment"],
          native_multiline_ranges: true,
        },
        response: { ok: true, status: 200 },
      }),
    ),
    POST: vi.fn(async (_path: string, opts: { body?: { action?: string; body?: string } }) => {
      publish(opts.body?.action, opts.body?.body);
      await publishWait;
      if (publishResult) return { data: { status: "published" }, response: { ok: true, status: 200 } };
      return { error: { title: "publish failed" }, response: { ok: false, status: 500 } };
    }),
    PATCH: vi.fn((_path: string, opts: { body?: { body?: string } }) => {
      editComment(comment, opts.body?.body);
      return Promise.resolve({
        data: { ...comment, body: opts.body?.body ?? comment.body },
        response: { ok: true, status: 200 },
      });
    }),
    DELETE: vi.fn(async () => {
      discard();
      await discardWait;
      return discardResult
        ? { data: undefined, response: { ok: true, status: 200 } }
        : { error: { title: "discard failed" }, response: { ok: false, status: 500 } };
    }),
  } as unknown as GeneratedClient;
  const runtime = makeTestAppRuntime(client);
  runtimes.add(runtime);
  const diffReviewDraft = createDiffReviewDraftStore({ runtime });
  diffReviewDraft.setContext(providerRef(), 12, true, "head-sha");
  await waitFor(() => {
    expect(diffReviewDraft.getComments()).toHaveLength(comments.length);
  });
  const context = new Map([[STORES_KEY, { diffReviewDraft }]]);
  const rendered = render(DiffReviewDraftTray, {
    props: { runtime, draftKey },
    context,
  });
  return { ...rendered, context, diffReviewDraft, discard, editComment, publish, runtime };
}

describe("DiffReviewDraftTray", () => {
  afterEach(async () => {
    cleanup();
    vi.unstubAllGlobals();
    await Promise.all(Array.from(runtimes, (runtime) => Effect.runPromise(runtime.disposeEffect)));
    runtimes.clear();
  });

  it("restores a summary after remount and clears it after publishing", async () => {
    const first = await renderTray(true, "summary-test");
    await fireEvent.input(screen.getByPlaceholderText("Review summary"), { target: { value: "A summary" } });
    first.unmount();
    const next = await renderTray(true, "summary-test");
    expect((screen.getByPlaceholderText("Review summary") as HTMLTextAreaElement).value).toBe("A summary");
    await fireEvent.click(screen.getByRole("button", { name: "Publish review" }));
    await waitFor(() => expect(next.publish).toHaveBeenCalledWith("comment", "A summary"));
    await waitFor(() => expect(screen.getByPlaceholderText("Review summary")).toBeTruthy());
    expect((screen.getByPlaceholderText("Review summary") as HTMLTextAreaElement).value).toBe("");
    expect(readPRDraft("summary-test")).toBeUndefined();
  });

  it("shows an empty summary after remounting during a successful publish", async () => {
    const gate = Promise.withResolvers<void>();
    const first = await renderTray(true, "summary-inflight", true, gate.promise);
    const commands = vi.spyOn(first.runtime, "runCommand");
    await fireEvent.input(screen.getByPlaceholderText("Review summary"), { target: { value: "Sending" } });
    await fireEvent.click(screen.getByRole("button", { name: "Publish review" }));
    await waitFor(() => expect(first.publish).toHaveBeenCalledTimes(1));
    const index = commands.mock.calls.findIndex(
      ([, options]) => options.operation === "publish pull request review draft",
    );
    const execution = commands.mock.results[index];
    if (execution?.type !== "return") throw new Error("publish did not start");
    first.unmount();
    await renderTray(true, "summary-inflight");
    expect((screen.getByPlaceholderText("Review summary") as HTMLTextAreaElement).value).toBe("");
    gate.resolve();
    expect((await execution.value.exit)._tag).toBe("Success");
    expect((screen.getByPlaceholderText("Review summary") as HTMLTextAreaElement).value).toBe("");
    expect(readPRDraft("summary-inflight")).toBeUndefined();
  });

  it("restores a failed summary before text entered while sending", async () => {
    const gate = Promise.withResolvers<void>();
    const current = await renderTray(false, "summary-failure-newer", true, gate.promise);
    await fireEvent.input(screen.getByPlaceholderText("Review summary"), { target: { value: "First" } });
    await fireEvent.click(screen.getByRole("button", { name: "Publish review" }));
    await waitFor(() => expect(current.publish).toHaveBeenCalledTimes(1));
    writePRDraft("summary-failure-newer", "Second");
    gate.resolve();
    await waitFor(() => expect(readPRDraft("summary-failure-newer")).toBe("First\nSecond"));
    expect((screen.getByPlaceholderText("Review summary") as HTMLTextAreaElement).value).toBe("First\nSecond");
  });

  it("clears the discarded summary after confirmation without affecting another PR", async () => {
    const other = await renderTray(true, "discard-other");
    await fireEvent.input(screen.getByPlaceholderText("Review summary"), { target: { value: "Another review" } });
    other.unmount();
    const current = await renderTray(true, "discard-current");
    await fireEvent.input(screen.getByPlaceholderText("Review summary"), { target: { value: "Discard this summary" } });
    await fireEvent.click(screen.getByRole("button", { name: "Discard review draft" }));
    await waitFor(() => expect(current.diffReviewDraft.getComments()).toHaveLength(0));
    current.unmount();
    const reopened = await renderTray(true, "discard-current");
    expect((screen.getByPlaceholderText("Review summary") as HTMLTextAreaElement).value).toBe("");
    reopened.unmount();
    await renderTray(true, "discard-other");
    expect((screen.getByPlaceholderText("Review summary") as HTMLTextAreaElement).value).toBe("Another review");
  });

  it("keeps a newer summary after returning while a discard is pending", async () => {
    const gate = Promise.withResolvers<void>();
    const current = await renderTray(true, "discard-pending-12", true, undefined, gate.promise);
    const commands = vi.spyOn(current.runtime, "runCommand");
    await fireEvent.input(screen.getByPlaceholderText("Review summary"), { target: { value: "Original summary" } });
    await fireEvent.click(screen.getByRole("button", { name: "Discard review draft" }));
    await waitFor(() => expect(current.discard).toHaveBeenCalled());
    const commandIndex = commands.mock.calls.findIndex(
      ([, options]) => options.operation === "discard pull request review draft",
    );
    expect(commandIndex).toBeGreaterThanOrEqual(0);
    const execution = commands.mock.results[commandIndex];
    if (execution?.type !== "return") throw new Error("discard did not start");
    current.diffReviewDraft.setContext(providerRef(), 13, true, "head-sha");
    await current.rerender({ runtime: current.runtime, draftKey: "discard-pending-13" });
    current.diffReviewDraft.setContext(providerRef(), 12, true, "head-sha");
    await current.rerender({ runtime: current.runtime, draftKey: "discard-pending-12" });
    await waitFor(() => expect(current.diffReviewDraft.getComments()).toHaveLength(1));
    const summary = screen.getByPlaceholderText("Review summary") as HTMLTextAreaElement;
    expect(summary.disabled).toBe(false);
    await fireEvent.input(summary, { target: { value: "Newer summary" } });
    gate.resolve();
    expect((await execution.value.exit)._tag).toBe("Success");
    await waitFor(() => expect(summary.value).toBe("Newer summary"));
    expect(readPRDraft("discard-pending-12")).toBe("Newer summary");
  });

  it("keeps the summary after a failed discard and remount", async () => {
    const current = await renderTray(true, "discard-failure", false);
    await fireEvent.input(screen.getByPlaceholderText("Review summary"), { target: { value: "Keep this summary" } });
    await fireEvent.click(screen.getByRole("button", { name: "Discard review draft" }));
    await waitFor(() => expect(current.discard).toHaveBeenCalled());
    await waitFor(() => expect(current.diffReviewDraft.isSubmitting()).toBe(false));
    current.unmount();
    await renderTray(true, "discard-failure");
    expect((screen.getByPlaceholderText("Review summary") as HTMLTextAreaElement).value).toBe("Keep this summary");
  });

  it("keeps a newer summary written while a publish is pending", async () => {
    const gate = Promise.withResolvers<void>();
    const current = await renderTray(true, "publish-newer", true, gate.promise);
    const summary = screen.getByPlaceholderText("Review summary") as HTMLTextAreaElement;
    await fireEvent.input(summary, { target: { value: "First summary" } });
    await fireEvent.click(screen.getByRole("button", { name: "Publish review" }));
    await waitFor(() => expect(current.diffReviewDraft.isSubmitting()).toBe(true));
    writePRDraft("publish-newer", "Newer summary");
    await waitFor(() => expect(summary.value).toBe("Newer summary"));
    gate.resolve();
    await waitFor(() => expect(current.diffReviewDraft.isSubmitting()).toBe(false));
    await waitFor(() =>
      expect((screen.getByPlaceholderText("Review summary") as HTMLTextAreaElement).value).toBe("Newer summary"),
    );
    expect(readPRDraft("publish-newer")).toBe("Newer summary");
  });

  it.each([
    [false, false],
    [true, false],
    [true, true],
  ] as const)(
    "keeps an unsent GitLab summary after partial publication (navigate=%s, newer=%s)",
    async (navigate, newer) => {
      const gate = Promise.withResolvers<void>();
      const post = vi.fn(async () => {
        await gate.promise;
        return { data: { status: "partially_published" }, response: { ok: true, status: 200 } };
      });
      const client = {
        GET: vi.fn(async () => ({
          data: { comments: [draftComment()], supported_actions: ["comment"], native_multiline_ranges: true },
          response: { ok: true, status: 200 },
        })),
        POST: post,
      } as unknown as GeneratedClient;
      const runtime = makeTestAppRuntime(client);
      runtimes.add(runtime);
      const commands = vi.spyOn(runtime, "runCommand");
      const diffReviewDraft = createDiffReviewDraftStore({ runtime });
      const ref: ProviderRouteRef = {
        provider: "gitlab",
        platformHost: "gitlab.com",
        owner: "acme",
        name: "widgets",
        repoPath: "acme/widgets",
        repositoryKey: { kind: "id", id: 4321 },
      };
      const key = prDraftKey(ref, 42, "summary");
      diffReviewDraft.setContext(ref, 42, true, "head-sha");
      await waitFor(() => expect(diffReviewDraft.getComments()).toHaveLength(1));
      const view = render(DiffReviewDraftTray, {
        props: { runtime, draftKey: key },
        context: new Map([[STORES_KEY, { diffReviewDraft }]]),
      });
      await fireEvent.input(screen.getByPlaceholderText("Review summary"), {
        target: { value: "Summary still to post" },
      });
      await fireEvent.click(screen.getByRole("button", { name: "Publish review" }));
      await waitFor(() => expect(post).toHaveBeenCalledTimes(1));
      expect(readPRDraft(key)).toBeUndefined();
      const index = commands.mock.calls.findIndex(
        ([, options]) => options.operation === "publish pull request review draft",
      );
      expect(index).toBeGreaterThanOrEqual(0);
      const execution = commands.mock.results[index];
      if (execution?.type !== "return") throw new Error("publish did not start");
      if (navigate) {
        diffReviewDraft.setContext(ref, 43, true, "head-sha");
        await view.rerender({ runtime, draftKey: prDraftKey(ref, 43, "summary") });
      }
      if (newer) {
        diffReviewDraft.setContext(ref, 42, true, "head-sha");
        await view.rerender({ runtime, draftKey: key });
        await waitFor(() => expect(diffReviewDraft.getComments()).toHaveLength(1));
        await fireEvent.input(screen.getByPlaceholderText("Review summary"), { target: { value: "Newer summary" } });
        diffReviewDraft.setContext(ref, 43, true, "head-sha");
        await view.rerender({ runtime, draftKey: prDraftKey(ref, 43, "summary") });
      }
      gate.resolve();
      expect((await execution.value.exit)._tag).toBe("Success");
      const expected = newer ? "Summary still to post\nNewer summary" : "Summary still to post";
      expect(readPRDraft(key)).toBe(expected);
      if (navigate) {
        diffReviewDraft.setContext(ref, 42, true, "head-sha");
        await view.rerender({ runtime, draftKey: key });
      } else {
        expect(diffReviewDraft.getWarning()).toContain("partially published");
      }
      await waitFor(() =>
        expect((screen.getByPlaceholderText("Review summary") as HTMLTextAreaElement).value).toBe(expected),
      );
    },
  );

  it("offers the unsent summary after all inline comments post", async () => {
    let posted = false;
    const post = vi.fn(async (_path: string, _opts: { body?: { action?: string; body?: string } }) => {
      if (posted) return { data: { status: "published" }, response: { ok: true, status: 200 } };
      posted = true;
      return { data: { status: "partially_published" }, response: { ok: true, status: 200 } };
    });
    const client = {
      GET: vi.fn(async () => ({
        data: {
          comments: posted ? [] : [draftComment()],
          supported_actions: ["comment"],
          native_multiline_ranges: true,
        },
        response: { ok: true, status: 200 },
      })),
      POST: post,
    } as unknown as GeneratedClient;
    const runtime = makeTestAppRuntime(client);
    runtimes.add(runtime);
    const diffReviewDraft = createDiffReviewDraftStore({ runtime });
    const ref: ProviderRouteRef = {
      provider: "gitlab",
      platformHost: "gitlab.com",
      owner: "acme",
      name: "widgets",
      repoPath: "acme/widgets",
      repositoryKey: { kind: "id", id: 4321 },
    };
    const key = prDraftKey(ref, 42, "summary");
    diffReviewDraft.setContext(ref, 42, true, "head-sha");
    await waitFor(() => expect(diffReviewDraft.getComments()).toHaveLength(1));
    render(DiffReviewDraftTray, {
      props: { runtime, draftKey: key },
      context: new Map([[STORES_KEY, { diffReviewDraft }]]),
    });
    await fireEvent.input(screen.getByPlaceholderText("Review summary"), {
      target: { value: "Summary still to post" },
    });
    await fireEvent.click(screen.getByRole("button", { name: "Publish review" }));
    await waitFor(() => expect(diffReviewDraft.getComments()).toHaveLength(0));
    const summary = (await screen.findByPlaceholderText("Review summary")) as HTMLTextAreaElement;
    expect(summary.value).toBe("Summary still to post");
    expect(screen.queryByText(/0 draft comments/)).toBeNull();
    expect(screen.getByText("Unsent review summary")).toBeTruthy();

    await fireEvent.input(summary, { target: { value: "" } });
    expect(screen.queryByPlaceholderText("Review summary")).not.toBeNull();
    await fireEvent.input(screen.getByPlaceholderText("Review summary"), { target: { value: "Replacement summary" } });
    await fireEvent.click(screen.getByRole("button", { name: "Publish review" }));
    await waitFor(() => expect(post).toHaveBeenCalledTimes(2));
    expect(post.mock.calls[1]?.[1].body).toEqual({
      action: "comment",
      body: "Replacement summary",
      expected_head_sha: "head-sha",
    });
    await waitFor(() => expect(readPRDraft(key)).toBeUndefined());
    await waitFor(() => expect(screen.queryByPlaceholderText("Review summary")).toBeNull());
  });

  it("keeps review summary text when publishing fails", async () => {
    const { publish } = await renderTray(false);
    const summary = screen.getByPlaceholderText("Review summary") as HTMLTextAreaElement;

    await fireEvent.input(summary, {
      target: { value: "Keep this summary" },
    });
    await fireEvent.click(screen.getByRole("button", { name: "Publish review" }));

    await waitFor(() => expect(publish).toHaveBeenCalledWith("comment", "Keep this summary"));
    expect(summary.value).toBe("Keep this summary");
  });

  it("lets a draft comment body be edited before publishing", async () => {
    const { editComment } = await renderTray(true);

    await fireEvent.click(screen.getByRole("button", { name: "Edit draft comment" }));
    const editor = screen.getByLabelText("Draft comment body") as HTMLTextAreaElement;
    expect(editor.value).toBe("Draft note");

    await fireEvent.input(editor, {
      target: { value: "    # Enable tracing\n    trace = true" },
    });
    await fireEvent.click(screen.getByRole("button", { name: "Save draft comment" }));

    await waitFor(() =>
      expect(editComment).toHaveBeenCalledWith(
        expect.objectContaining({ id: "1", body: "Draft note" }),
        "    # Enable tracing\n    trace = true",
      ),
    );
    await waitFor(() => {
      expect(screen.queryByLabelText("Draft comment body")).toBeNull();
    });
  });

  it("keeps publish and discard unavailable while a draft comment edit is open", async () => {
    const { discard, publish } = await renderTray(true);

    await fireEvent.click(screen.getByRole("button", { name: "Edit draft comment" }));
    const editor = screen.getByLabelText("Draft comment body") as HTMLTextAreaElement;
    await fireEvent.input(editor, {
      target: { value: "Visible unsaved edit" },
    });

    const publishButton = screen.getByRole("button", { name: "Publish review" }) as HTMLButtonElement;
    const discardButton = screen.getByRole("button", { name: "Discard review draft" }) as HTMLButtonElement;
    expect(publishButton.disabled).toBe(true);
    expect(discardButton.disabled).toBe(true);

    await fireEvent.click(publishButton);
    await fireEvent.click(discardButton);

    expect(publish).not.toHaveBeenCalled();
    expect(discard).not.toHaveBeenCalled();

    await fireEvent.click(screen.getByRole("button", { name: "Cancel editing draft comment" }));

    expect(publishButton.disabled).toBe(false);
    expect(discardButton.disabled).toBe(false);
  });

  it("keeps indented code when an inline draft comment is edited", async () => {
    const { context, diffReviewDraft, editComment } = await renderTray(true);
    render(DiffReviewDraftInlineComment, {
      props: { comment: itemAt(diffReviewDraft.getComments(), 0) },
      context,
    });
    const inlineComment = within(document.querySelector<HTMLElement>("[data-draft-comment-id='1']")!);

    await fireEvent.click(inlineComment.getByRole("button", { name: "Edit draft comment" }));
    await fireEvent.input(inlineComment.getByLabelText("Draft comment body"), {
      target: { value: "    # Enable tracing\n    trace = true" },
    });
    await fireEvent.click(inlineComment.getByRole("button", { name: "Save draft comment" }));

    await waitFor(() =>
      expect(editComment).toHaveBeenCalledWith(expect.anything(), "    # Enable tracing\n    trace = true"),
    );
  });

  it("keeps publish and discard unavailable while an inline draft comment edit is open", async () => {
    const { context, diffReviewDraft, discard, publish } = await renderTray(true);
    render(DiffReviewDraftInlineComment, {
      props: { comment: itemAt(diffReviewDraft.getComments(), 0) },
      context,
    });
    const inlineComment = document.querySelector("[data-draft-comment-id='1']");
    expect(inlineComment).not.toBeNull();

    await fireEvent.click(within(inlineComment as HTMLElement).getByRole("button", { name: "Edit draft comment" }));
    const editor = within(inlineComment as HTMLElement).getByLabelText("Draft comment body") as HTMLTextAreaElement;
    await fireEvent.input(editor, {
      target: { value: "Inline visible unsaved edit" },
    });

    const publishButton = screen.getByRole("button", { name: "Publish review" }) as HTMLButtonElement;
    const discardButton = screen.getByRole("button", { name: "Discard review draft" }) as HTMLButtonElement;
    expect(publishButton.disabled).toBe(true);
    expect(discardButton.disabled).toBe(true);

    await fireEvent.click(publishButton);
    await fireEvent.click(discardButton);

    expect(publish).not.toHaveBeenCalled();
    expect(discard).not.toHaveBeenCalled();
  });

  it("blocks publishing an edit whose file is collapsed, and saves it from either editor", async () => {
    const { context, diffReviewDraft, editComment, rerender } = await renderTray(true);
    const ref = { ...providerRef(), repositoryKey: { kind: "id" as const, id: 2929 } };
    const editDraftKey = (comment: { id: string; created_at: string }) =>
      prDraftKey(ref, 12, pendingEditField(comment));
    await rerender({ editDraftKey });
    const comment = itemAt(diffReviewDraft.getComments(), 0);
    const props = { comment, draftKey: editDraftKey(comment) };
    const publish = screen.getByRole<HTMLButtonElement>("button", { name: "Publish review" });

    const expanded = render(DiffReviewDraftInlineComment, { props, context });
    await fireEvent.click(within(expanded.container).getByRole("button", { name: "Edit draft comment" }));
    await fireEvent.input(within(expanded.container).getByLabelText("Draft comment body"), {
      target: { value: "new wording" },
    });
    expanded.unmount();
    expect(publish.disabled).toBe(true);

    const tray = within(document.querySelector<HTMLElement>(".draft-tray")!);
    const reopened = within(render(DiffReviewDraftInlineComment, { props, context }).container);
    await fireEvent.click(tray.getByRole("button", { name: "Edit draft comment" }));
    expect(tray.getByLabelText<HTMLTextAreaElement>("Draft comment body").value).toBe("new wording");
    await fireEvent.click(tray.getByRole("button", { name: "Save draft comment" }));

    await waitFor(() => expect(editComment).toHaveBeenCalledWith(expect.anything(), "new wording"));
    await waitFor(() => expect(reopened.queryByLabelText("Draft comment body")).toBeNull());
    await waitFor(() => expect(publish.disabled).toBe(false));
  });

  it("does not offer a deleted comment's unsaved edit on a new comment that got its ID", () => {
    const ref = { ...providerRef(), repositoryKey: { kind: "id" as const, id: 2930 } };
    writePRDraft(prDraftKey(ref, 12, pendingEditField(draftComment())), "for the deleted comment");
    const next = { ...draftComment(), created_at: "2026-03-30T15:00:00Z" };
    expect(readPRDraft(prDraftKey(ref, 12, pendingEditField(next)))).toBeUndefined();
  });

  it("closes an open editor when another comment takes over the edited comment's ID", async () => {
    const comments = [draftComment()];
    const { diffReviewDraft } = await renderTray(true, undefined, true, undefined, undefined, comments);
    await fireEvent.click(screen.getByRole("button", { name: "Edit draft comment" }));
    await fireEvent.input(screen.getByLabelText("Draft comment body"), { target: { value: "about foo" } });

    comments[0] = {
      ...draftComment(),
      body: "A different comment",
      path: "src/bar.ts",
      created_at: "2026-03-30T15:00:00Z",
    };
    // Any change to the review reads its comments again.
    diffReviewDraft.createComment("unrelated", { path: "src/baz.ts", side: "right", line: 1, line_type: "add" });

    await waitFor(() => expect(screen.getByText("A different comment")).toBeTruthy());
    expect(screen.queryByLabelText("Draft comment body")).toBeNull();
  });

  it.each(["tray", "file"])("drops a comment's unsaved edit once the %s deletes it", async (place) => {
    const { context, diffReviewDraft, discard, rerender } = await renderTray(true);
    const ref = { ...providerRef(), repositoryKey: { kind: "id" as const, id: place === "tray" ? 2931 : 2932 } };
    const comment = itemAt(diffReviewDraft.getComments(), 0);
    const key = prDraftKey(ref, 12, pendingEditField(comment));
    let editor = document.querySelector<HTMLElement>(".draft-tray")!;
    if (place === "tray") await rerender({ editDraftKey: () => key });
    else editor = render(DiffReviewDraftInlineComment, { props: { comment, draftKey: key }, context }).container;
    writePRDraft(key, "unsaved edit");

    await fireEvent.click(within(editor).getByRole("button", { name: "Delete draft comment" }));
    await waitFor(() => expect(discard).toHaveBeenCalled());
    await waitFor(() => expect(readPRDraft(key)).toBeUndefined());
  });

  it("marks only comments written on an older commit", async () => {
    const comments = [
      { ...draftComment(), id: "old", diff_head_sha: "old-sha" },
      { ...draftComment(), id: "unknown", diff_head_sha: "" },
      { ...draftComment(), id: "current" },
    ];
    const { context, diffReviewDraft, container } = await renderTray(
      true,
      undefined,
      true,
      undefined,
      undefined,
      comments,
    );

    const trayMarks = Array.from(
      container.querySelectorAll(".draft-item"),
      (item) => within(item as HTMLElement).queryByText("older commit") !== null,
    );
    expect(trayMarks).toEqual([true, true, false]);

    for (const comment of diffReviewDraft.getComments()) {
      const inline = render(DiffReviewDraftInlineComment, { props: { comment }, context });
      expect(within(inline.container).queryByText("older commit") !== null).toBe(comment.id !== "current");
      inline.unmount();
    }
  });

  it("interrupts pending measurement and editor focus when the tray unmounts", async () => {
    const frameCallbacks: FrameRequestCallback[] = [];
    const cancelFrame = vi.fn();
    vi.stubGlobal(
      "requestAnimationFrame",
      vi.fn((callback: FrameRequestCallback) => {
        frameCallbacks.push(callback);
        return frameCallbacks.length;
      }),
    );
    vi.stubGlobal("cancelAnimationFrame", cancelFrame);
    const focus = vi.spyOn(HTMLTextAreaElement.prototype, "focus");
    const view = await renderTray(true);
    await waitFor(() => expect(frameCallbacks.length).toBeGreaterThan(0));

    screen.getByRole("button", { name: "Edit draft comment" }).click();
    view.unmount();
    for (const callback of frameCallbacks) callback(performance.now());
    await Promise.resolve();
    await Promise.resolve();

    expect(cancelFrame).toHaveBeenCalled();
    expect(focus).not.toHaveBeenCalled();
    focus.mockRestore();
  });
});
