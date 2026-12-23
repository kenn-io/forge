import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/svelte";
import { Effect } from "effect";
import type { ComponentProps } from "svelte";
import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";

import type { OwnedAppRuntime } from "../app/runtime.js";
import { makeTestAppRuntime } from "../testing/effect-layers.js";
import { makeGeneratedClient } from "../testing/generated-client.js";
import {
  finishCommentSubmit,
  getCommentDraft,
  getCommentDraftKey,
  isCommentSubmitPending,
  setCommentDraft,
} from "./detail/comment-drafts.svelte.js";
import CommentBoxContextHarness from "./CommentBoxContextHarness.svelte";

type HarnessProps = Omit<ComponentProps<typeof CommentBoxContextHarness>, "runtime">;

let runtime: OwnedAppRuntime;
let runtimeAutocompleteResponse: AutocompleteResponse = { users: [], references: [] };
let runtimeAutocompleteQuery: ((query: Record<string, unknown> | undefined) => void) | undefined;

interface AutocompleteResponse {
  users: string[];
  references: Array<{
    kind: string;
    number: number;
    title: string;
    state: string;
  }>;
}

function mockAutocompleteClient() {
  const response = async (
    path: { provider: string; owner: string; name: string; platformHost?: string },
    query?: Record<string, unknown>,
  ) => {
    runtimeAutocompleteQuery?.({
      path: {
        provider: path.provider,
        owner: path.owner,
        name: path.name,
        ...(path.platformHost === undefined ? {} : { platform_host: path.platformHost }),
      },
      query,
    });
    return runtimeAutocompleteResponse;
  };
  return makeGeneratedClient({
    RepositoriesService: {
      getCommentAutocomplete: response,
      getCommentAutocompleteOnHost: response,
    },
  });
}

function renderCommentHarness(props: HarnessProps) {
  runtimeAutocompleteResponse = props.autocompleteResponse ?? { users: [], references: [] };
  runtimeAutocompleteQuery = props.onAutocompleteQuery;
  const rendered = render(CommentBoxContextHarness, { props: { ...props, runtime } });
  return {
    ...rendered,
    rerender: (next: HarnessProps) => {
      runtimeAutocompleteResponse = next.autocompleteResponse ?? { users: [], references: [] };
      runtimeAutocompleteQuery = next.onAutocompleteQuery;
      return rendered.rerender({ ...next, runtime });
    },
  };
}

function draftKey(
  target: "pull" | "issue",
  owner: string,
  name: string,
  number: number,
  platformHost = "github.com",
  provider = "github",
): string {
  return getCommentDraftKey(target, { provider, platformHost, owner, name, number });
}

function getCommentEditor(): HTMLElement {
  const editor = document.querySelector(".comment-editor-input");
  if (!(editor instanceof HTMLElement)) {
    throw new Error("comment editor not found");
  }
  return editor;
}

function getCommentEditorText(): string {
  return getCommentEditor().textContent ?? "";
}

function isCommentEditorDisabled(): boolean {
  return getCommentEditor().getAttribute("contenteditable") === "false";
}

async function waitForCommentButtonEnabled(name = "Comment"): Promise<void> {
  await waitFor(() => {
    expect((screen.getByRole("button", { name }) as HTMLButtonElement).disabled).toBe(false);
  });
}

function deferred(): {
  promise: Promise<void>;
  resolve: () => void;
} {
  let resolve = () => {};
  const promise = new Promise<void>((r) => {
    resolve = r;
  });
  return { promise, resolve };
}

function deferredByNumber(numbers: number[]): Map<number, ReturnType<typeof deferred>> {
  return new Map(numbers.map((number) => [number, deferred()]));
}

function renderPullCommentBox(owner = "octo", name = "repo", number = 1) {
  return renderCommentHarness({
    kind: "pull",
    provider: "github",
    platformHost: "github.com",
    owner,
    name,
    repoPath: `${owner}/${name}`,
    number,
  });
}

function renderIssueCommentBox(owner = "octo", name = "repo", number = 1) {
  return renderCommentHarness({
    kind: "issue",
    provider: "github",
    platformHost: "github.com",
    owner,
    name,
    repoPath: `${owner}/${name}`,
    number,
  });
}

describe("comment draft persistence", () => {
  beforeEach(() => {
    runtimeAutocompleteResponse = { users: [], references: [] };
    runtimeAutocompleteQuery = undefined;
    runtime = makeTestAppRuntime(mockAutocompleteClient());
  });

  afterEach(async () => {
    setCommentDraft(draftKey("pull", "octo", "repo", 1), "");
    setCommentDraft(draftKey("pull", "octo", "repo", 2), "");
    setCommentDraft(draftKey("issue", "octo", "repo", 1), "");
    setCommentDraft(draftKey("issue", "octo", "repo", 2), "");
    setCommentDraft(draftKey("pull", "octo", "repo", 1, "ghe.example.com"), "");
    setCommentDraft(draftKey("issue", "octo", "repo", 1, "ghe.example.com"), "");
    setCommentDraft(draftKey("pull", "group", "project", 1, "gitlab.example.com", "gitlab"), "");
    setCommentDraft(draftKey("issue", "group", "project", 1, "gitlab.example.com", "gitlab"), "");
    finishCommentSubmit(draftKey("pull", "octo", "repo", 1));
    finishCommentSubmit(draftKey("pull", "octo", "repo", 2));
    finishCommentSubmit(draftKey("issue", "octo", "repo", 1));
    finishCommentSubmit(draftKey("issue", "octo", "repo", 2));
    finishCommentSubmit(draftKey("pull", "octo", "repo", 1, "ghe.example.com"));
    finishCommentSubmit(draftKey("issue", "octo", "repo", 1, "ghe.example.com"));
    finishCommentSubmit(draftKey("pull", "group", "project", 1, "gitlab.example.com", "gitlab"));
    finishCommentSubmit(draftKey("issue", "group", "project", 1, "gitlab.example.com", "gitlab"));
    cleanup();
    vi.restoreAllMocks();
    localStorage.clear();
    await Effect.runPromise(runtime.disposeEffect);
  });

  it.each([
    ["pull", "Win32", "Ctrl+Enter"],
    ["issue", "Win32", "Ctrl+Enter"],
    ["pull", "MacIntel", "⌘Enter"],
    ["issue", "MacIntel", "⌘Enter"],
  ] as const)("shows the %s comment shortcut for %s", async (kind, platform, shortcut) => {
    vi.spyOn(navigator, "platform", "get").mockReturnValue(platform);
    renderCommentHarness({ kind });
    await waitFor(() => {
      expect(getCommentEditor().getAttribute("data-placeholder")).toBe(`Write a comment... (${shortcut} to submit)`);
    });
  });

  it.each(["pull", "issue"] as const)(
    "restores a saved %s draft and clears it only after explicit submission",
    async (kind) => {
      const storageKey = `kenn-forge:comment-draft:${draftKey(kind, "acme", "widgets", 7)}`;
      localStorage.setItem(storageKey, "saved before closing the tab");
      const submitComment = vi.fn(async () => true);
      renderCommentHarness({ kind, owner: "acme", name: "widgets", number: 7, submitComment });

      await waitFor(() => expect(getCommentEditorText()).toBe("saved before closing the tab"));
      expect(submitComment).not.toHaveBeenCalled();

      await fireEvent.click(screen.getByRole("button", { name: "Comment" }));

      await waitFor(() => expect(getCommentEditorText()).toBe(""));
      expect(localStorage.getItem(storageKey)).toBeNull();
      expect(submitComment).toHaveBeenCalledWith("acme", "widgets", 7, "saved before closing the tab");
    },
  );

  it.each(["pull", "issue"] as const)("submits indented code in a %s comment as written", async (kind) => {
    setCommentDraft(draftKey(kind, "octo", "repo", 1), "    # Enable tracing\n    trace = true");
    const submitComment = vi.fn(async () => true);
    renderCommentHarness({ kind, owner: "octo", name: "repo", number: 1, submitComment });

    await waitForCommentButtonEnabled();
    await fireEvent.click(screen.getByRole("button", { name: "Comment" }));

    expect(submitComment).toHaveBeenCalledWith("octo", "repo", 1, "    # Enable tracing\n    trace = true");
  });

  it("keeps the pull request comment draft when the box remounts", async () => {
    const firstRender = renderPullCommentBox("octo", "repo", 1);

    setCommentDraft(draftKey("pull", "octo", "repo", 1), "draft review note");
    await waitFor(() => {
      expect(getCommentEditorText()).toBe("draft review note");
    });

    firstRender.unmount();
    renderPullCommentBox("octo", "repo", 1);

    await waitFor(() => {
      expect(getCommentEditorText()).toBe("draft review note");
    });
  });

  it("keeps the issue comment draft when the box remounts", async () => {
    const firstRender = renderIssueCommentBox("octo", "repo", 2);

    setCommentDraft(draftKey("issue", "octo", "repo", 2), "draft issue note");
    await waitFor(() => {
      expect(getCommentEditorText()).toBe("draft issue note");
    });

    firstRender.unmount();
    renderIssueCommentBox("octo", "repo", 2);

    await waitFor(() => {
      expect(getCommentEditorText()).toBe("draft issue note");
    });
  });

  it.each([
    ["pull request", renderPullCommentBox],
    ["issue", renderIssueCommentBox],
  ] as const)("renders the %s comment button inside the editor", async (_kind, renderBox) => {
    renderBox();

    const button = screen.getByRole("button", { name: "Comment" });
    await waitFor(() => {
      expect(document.querySelector(".comment-editor-input")).toBeInstanceOf(HTMLElement);
    });

    const shell = button.closest(".comment-editor-shell");
    expect(shell).not.toBeNull();
    expect(shell?.querySelector(".comment-editor-input")).toBe(getCommentEditor());
  });

  it.each(["pull", "issue"] as const)("keeps %s comment drafts isolated by platform host", async (kind) => {
    const { rerender } = renderCommentHarness({
      kind,
      owner: "octo",
      name: "repo",
      number: 1,
      platformHost: "github.com",
    });

    setCommentDraft(draftKey(kind, "octo", "repo", 1, "github.com"), "github draft");
    await waitFor(() => {
      expect(getCommentEditorText()).toBe("github draft");
    });

    await rerender({
      kind,
      owner: "octo",
      name: "repo",
      number: 1,
      platformHost: "ghe.example.com",
    });

    setCommentDraft(draftKey(kind, "octo", "repo", 1, "ghe.example.com"), "ghe draft");
    await waitFor(() => {
      expect(getCommentEditorText()).toBe("ghe draft");
    });

    await rerender({
      kind,
      owner: "octo",
      name: "repo",
      number: 1,
      platformHost: "github.com",
    });

    await waitFor(() => {
      expect(getCommentEditorText()).toBe("github draft");
    });
    expect(getCommentDraft(draftKey(kind, "octo", "repo", 1, "github.com"))).toBe("github draft");
    expect(getCommentDraft(draftKey(kind, "octo", "repo", 1, "ghe.example.com"))).toBe("ghe draft");
  });

  it.each(["pull", "issue"] as const)("keeps the %s draft when submission fails", async (kind) => {
    renderCommentHarness({
      kind,
      submitComment: async () => false,
    });
    setCommentDraft(draftKey(kind, "octo", "repo", 1, "github.com"), "retry this");
    await waitForCommentButtonEnabled();

    await fireEvent.click(screen.getByRole("button", { name: "Comment" }));

    await waitFor(() => expect(isCommentSubmitPending(draftKey(kind, "octo", "repo", 1, "github.com"))).toBe(false));
    expect(getCommentDraft(draftKey(kind, "octo", "repo", 1, "github.com"))).toBe("retry this");
  });

  it("does not clear the newly selected pull request draft when an earlier submit resolves", async () => {
    const submit = deferred();
    const { rerender } = renderCommentHarness({
      kind: "pull",
      owner: "octo",
      name: "repo",
      number: 1,
      submitComment: async () => submit.promise,
    });

    setCommentDraft(draftKey("pull", "octo", "repo", 1), "old pull draft");
    await waitForCommentButtonEnabled();
    await fireEvent.click(screen.getByRole("button", { name: "Comment" }));

    setCommentDraft(draftKey("pull", "octo", "repo", 2), "new pull draft");
    await rerender({
      kind: "pull",
      owner: "octo",
      name: "repo",
      number: 2,
      submitComment: async () => submit.promise,
    });

    await waitFor(() => {
      expect(isCommentEditorDisabled()).toBe(false);
    });
    expect(isCommentSubmitPending(draftKey("pull", "octo", "repo", 2, "github.com"))).toBe(false);
    expect(
      (
        screen.getByRole("button", {
          name: "Comment",
        }) as HTMLButtonElement
      ).disabled,
    ).toBe(false);

    submit.resolve();

    await waitFor(() => {
      expect(getCommentDraft(draftKey("pull", "octo", "repo", 1, "github.com"))).toBe("");
    });

    await waitFor(() => {
      expect(getCommentEditorText()).toBe("new pull draft");
    });
    expect(getCommentDraft(draftKey("pull", "octo", "repo", 2, "github.com"))).toBe("new pull draft");
  });

  it("does not clear the newly selected issue draft when an earlier submit resolves", async () => {
    const submit = deferred();
    const { rerender } = renderCommentHarness({
      kind: "issue",
      owner: "octo",
      name: "repo",
      number: 1,
      submitComment: async () => submit.promise,
    });

    setCommentDraft(draftKey("issue", "octo", "repo", 1), "old issue draft");
    await waitForCommentButtonEnabled();
    await fireEvent.click(screen.getByRole("button", { name: "Comment" }));

    setCommentDraft(draftKey("issue", "octo", "repo", 2), "new issue draft");
    await rerender({
      kind: "issue",
      owner: "octo",
      name: "repo",
      number: 2,
      submitComment: async () => submit.promise,
    });

    await waitFor(() => {
      expect(isCommentEditorDisabled()).toBe(false);
    });
    expect(isCommentSubmitPending(draftKey("issue", "octo", "repo", 2, "github.com"))).toBe(false);
    expect(
      (
        screen.getByRole("button", {
          name: "Comment",
        }) as HTMLButtonElement
      ).disabled,
    ).toBe(false);

    submit.resolve();

    await waitFor(() => {
      expect(getCommentDraft(draftKey("issue", "octo", "repo", 1, "github.com"))).toBe("");
    });

    await waitFor(() => {
      expect(getCommentEditorText()).toBe("new issue draft");
    });
    expect(getCommentDraft(draftKey("issue", "octo", "repo", 2, "github.com"))).toBe("new issue draft");
  });

  it("keeps the original pull request disabled when returning to it before its submit resolves", async () => {
    const submits = deferredByNumber([1, 2]);
    const submitComment = async (_owner: string, _name: string, number: number) => {
      await submits.get(number)?.promise;
    };
    const { rerender } = renderCommentHarness({
      kind: "pull",
      owner: "octo",
      name: "repo",
      number: 1,
      submitComment,
    });

    setCommentDraft(draftKey("pull", "octo", "repo", 1), "old pull draft");
    await waitForCommentButtonEnabled();
    await fireEvent.click(screen.getByRole("button", { name: "Comment" }));

    setCommentDraft(draftKey("pull", "octo", "repo", 2), "new pull draft");
    await rerender({
      kind: "pull",
      owner: "octo",
      name: "repo",
      number: 2,
      submitComment,
    });
    await waitForCommentButtonEnabled();
    await fireEvent.click(screen.getByRole("button", { name: "Comment" }));

    await rerender({
      kind: "pull",
      owner: "octo",
      name: "repo",
      number: 1,
      submitComment,
    });

    await waitFor(() => {
      expect(isCommentEditorDisabled()).toBe(true);
    });
    expect(isCommentSubmitPending(draftKey("pull", "octo", "repo", 1, "github.com"))).toBe(true);
    expect(
      (
        screen.getByRole("button", {
          name: "Posting…",
        }) as HTMLButtonElement
      ).disabled,
    ).toBe(true);

    submits.get(2)?.resolve();
    await waitFor(() => {
      expect(getCommentDraft(draftKey("pull", "octo", "repo", 2, "github.com"))).toBe("");
    });

    await waitFor(() => {
      expect(isCommentEditorDisabled()).toBe(true);
    });

    submits.get(1)?.resolve();
    await waitFor(() => {
      expect(getCommentDraft(draftKey("pull", "octo", "repo", 1, "github.com"))).toBe("");
    });

    await waitFor(() => {
      expect(isCommentEditorDisabled()).toBe(false);
    });
    expect(isCommentSubmitPending(draftKey("pull", "octo", "repo", 1, "github.com"))).toBe(false);
  });

  it("keeps the original issue disabled when returning to it before its submit resolves", async () => {
    const submits = deferredByNumber([1, 2]);
    const submitComment = async (_owner: string, _name: string, number: number) => {
      await submits.get(number)?.promise;
    };
    const { rerender } = renderCommentHarness({
      kind: "issue",
      owner: "octo",
      name: "repo",
      number: 1,
      submitComment,
    });

    setCommentDraft(draftKey("issue", "octo", "repo", 1), "old issue draft");
    await waitForCommentButtonEnabled();
    await fireEvent.click(screen.getByRole("button", { name: "Comment" }));

    setCommentDraft(draftKey("issue", "octo", "repo", 2), "new issue draft");
    await rerender({
      kind: "issue",
      owner: "octo",
      name: "repo",
      number: 2,
      submitComment,
    });
    await waitForCommentButtonEnabled();
    await fireEvent.click(screen.getByRole("button", { name: "Comment" }));

    await rerender({
      kind: "issue",
      owner: "octo",
      name: "repo",
      number: 1,
      submitComment,
    });

    await waitFor(() => {
      expect(isCommentEditorDisabled()).toBe(true);
    });
    expect(isCommentSubmitPending(draftKey("issue", "octo", "repo", 1, "github.com"))).toBe(true);
    expect(
      (
        screen.getByRole("button", {
          name: "Posting…",
        }) as HTMLButtonElement
      ).disabled,
    ).toBe(true);

    submits.get(2)?.resolve();
    await waitFor(() => {
      expect(getCommentDraft(draftKey("issue", "octo", "repo", 2, "github.com"))).toBe("");
    });

    await waitFor(() => {
      expect(isCommentEditorDisabled()).toBe(true);
    });

    submits.get(1)?.resolve();
    await waitFor(() => {
      expect(getCommentDraft(draftKey("issue", "octo", "repo", 1, "github.com"))).toBe("");
    });

    await waitFor(() => {
      expect(isCommentEditorDisabled()).toBe(false);
    });
    expect(isCommentSubmitPending(draftKey("issue", "octo", "repo", 1, "github.com"))).toBe(false);
  });

  it("keeps a pull request pending submit disabled across remounts", async () => {
    const submit = deferred();
    const firstRender = renderCommentHarness({
      kind: "pull",
      owner: "octo",
      name: "repo",
      number: 1,
      submitComment: async () => submit.promise,
    });

    setCommentDraft(draftKey("pull", "octo", "repo", 1), "draft review note");
    await waitForCommentButtonEnabled();
    await fireEvent.click(screen.getByRole("button", { name: "Comment" }));
    expect(isCommentSubmitPending(draftKey("pull", "octo", "repo", 1, "github.com"))).toBe(true);

    firstRender.unmount();
    renderCommentHarness({
      kind: "pull",
      owner: "octo",
      name: "repo",
      number: 1,
      submitComment: async () => submit.promise,
    });

    await waitFor(() => {
      expect(isCommentEditorDisabled()).toBe(true);
    });

    submit.resolve();
    await waitFor(() => {
      expect(isCommentSubmitPending(draftKey("pull", "octo", "repo", 1, "github.com"))).toBe(false);
    });
  });

  it("keeps an issue pending submit disabled across remounts", async () => {
    const submit = deferred();
    const firstRender = renderCommentHarness({
      kind: "issue",
      owner: "octo",
      name: "repo",
      number: 1,
      submitComment: async () => submit.promise,
    });

    setCommentDraft(draftKey("issue", "octo", "repo", 1), "draft issue note");
    await waitForCommentButtonEnabled();
    await fireEvent.click(screen.getByRole("button", { name: "Comment" }));
    expect(isCommentSubmitPending(draftKey("issue", "octo", "repo", 1, "github.com"))).toBe(true);

    firstRender.unmount();
    renderCommentHarness({
      kind: "issue",
      owner: "octo",
      name: "repo",
      number: 1,
      submitComment: async () => submit.promise,
    });

    await waitFor(() => {
      expect(isCommentEditorDisabled()).toBe(true);
    });

    submit.resolve();
    await waitFor(() => {
      expect(isCommentSubmitPending(draftKey("issue", "octo", "repo", 1, "github.com"))).toBe(false);
    });
  });

  it("shows username autocomplete suggestions and inserts the selected mention", async () => {
    renderCommentHarness({
      kind: "pull",
      autocompleteResponse: {
        users: ["alice", "albert"],
        references: [],
      },
    });

    setCommentDraft(draftKey("pull", "octo", "repo", 1), "@al");
    await waitFor(() => {
      expect(getCommentEditorText()).toBe("@al");
    });

    await fireEvent.focus(getCommentEditor());

    await waitFor(() => {
      expect(screen.getByRole("option", { name: /@alice/i })).toBeTruthy();
    });

    await fireEvent.keyDown(getCommentEditor(), { key: "Enter" });

    await waitFor(() => {
      expect(getCommentDraft(draftKey("pull", "octo", "repo", 1, "github.com"))).toBe("@alice ");
    });
  });

  it("shows issue and pull request reference suggestions and inserts the selected item", async () => {
    renderCommentHarness({
      kind: "issue",
      autocompleteResponse: {
        users: [],
        references: [
          {
            kind: "pull",
            number: 12,
            title: "Polish mentions",
            state: "open",
          },
          {
            kind: "issue",
            number: 17,
            title: "Mention bug",
            state: "open",
          },
        ],
      },
    });

    setCommentDraft(draftKey("issue", "octo", "repo", 1), "#1");
    await waitFor(() => {
      expect(getCommentEditorText()).toBe("#1");
    });

    await fireEvent.focus(getCommentEditor());

    await waitFor(() => {
      expect(screen.getByRole("option", { name: /#12/i })).toBeTruthy();
    });

    await fireEvent.keyDown(getCommentEditor(), { key: "Enter" });

    await waitFor(() => {
      expect(getCommentDraft(draftKey("issue", "octo", "repo", 1, "github.com"))).toBe("#12 ");
    });
  });

  it("uses GitLab issue and merge request reference prefixes for autocomplete", async () => {
    const autocompleteQueries: Array<Record<string, unknown> | undefined> = [];

    renderCommentHarness({
      kind: "issue",
      provider: "gitlab",
      platformHost: "gitlab.example.com",
      owner: "group",
      name: "project",
      repoPath: "group/project",
      autocompleteResponse: {
        users: [],
        references: [
          {
            kind: "pull",
            number: 12,
            title: "Polish mentions",
            state: "open",
          },
          {
            kind: "issue",
            number: 17,
            title: "Mention bug",
            state: "open",
          },
        ],
      },
      onAutocompleteQuery: (query: Record<string, unknown> | undefined) => {
        autocompleteQueries.push(query);
      },
    });

    setCommentDraft(draftKey("issue", "group", "project", 1, "gitlab.example.com", "gitlab"), "#1");
    await waitFor(() => {
      expect(getCommentEditorText()).toBe("#1");
    });

    await fireEvent.focus(getCommentEditor());

    await waitFor(() => {
      expect(screen.getByRole("option", { name: /#17/i })).toBeTruthy();
    });
    expect(screen.queryByRole("option", { name: /#12/i })).toBeNull();
    expect(autocompleteQueries.at(-1)).toMatchObject({
      query: { trigger: "#" },
    });

    await fireEvent.keyDown(getCommentEditor(), { key: "Enter" });

    await waitFor(() => {
      expect(getCommentDraft(draftKey("issue", "group", "project", 1, "gitlab.example.com", "gitlab"))).toBe("#17 ");
    });

    setCommentDraft(draftKey("issue", "group", "project", 1, "gitlab.example.com", "gitlab"), "!1");
    await waitFor(() => {
      expect(getCommentEditorText()).toBe("!1");
    });

    await fireEvent.focus(getCommentEditor());

    await waitFor(() => {
      expect(screen.getByRole("option", { name: /!12/i })).toBeTruthy();
    });
    expect(screen.queryByRole("option", { name: /!17/i })).toBeNull();
    expect(autocompleteQueries.at(-1)).toMatchObject({
      query: { trigger: "!" },
    });

    await fireEvent.keyDown(getCommentEditor(), { key: "Enter" });

    await waitFor(() => {
      expect(getCommentDraft(draftKey("issue", "group", "project", 1, "gitlab.example.com", "gitlab"))).toBe("!12 ");
    });
  });

  it.each(["pull", "issue"] as const)("passes the host and item to %s comment autocomplete", async (kind) => {
    const autocompleteQueries: Array<Record<string, unknown> | undefined> = [];

    renderCommentHarness({
      kind,
      platformHost: "ghe.example.com",
      autocompleteResponse: {
        users: ["alice"],
        references: [],
      },
      onAutocompleteQuery: (query: Record<string, unknown> | undefined) => {
        autocompleteQueries.push(query);
      },
    });

    setCommentDraft(draftKey(kind, "octo", "repo", 1, "ghe.example.com"), "@al");
    await waitFor(() => {
      expect(getCommentEditorText()).toBe("@al");
    });

    await fireEvent.focus(getCommentEditor());

    await waitFor(() => {
      expect(screen.getByRole("option", { name: /@alice/i })).toBeTruthy();
    });

    expect(autocompleteQueries.at(-1)).toMatchObject({
      path: {
        platform_host: "ghe.example.com",
      },
      query: {
        trigger: "@",
        item_type: kind === "pull" ? "pr" : "issue",
        item_number: 1,
      },
    });
  });

  it("does not accept an autocomplete suggestion while IME composition is active", async () => {
    renderCommentHarness({
      kind: "pull",
      autocompleteResponse: {
        users: ["alice", "albert"],
        references: [],
      },
    });

    setCommentDraft(draftKey("pull", "octo", "repo", 1), "@al");
    await waitFor(() => {
      expect(getCommentEditorText()).toBe("@al");
    });

    await fireEvent.focus(getCommentEditor());

    await waitFor(() => {
      expect(screen.getByRole("option", { name: /@alice/i })).toBeTruthy();
    });

    await fireEvent.compositionStart(getCommentEditor());

    await waitFor(() => {
      expect(screen.queryByRole("option", { name: /@alice/i })).toBeNull();
    });

    await fireEvent.keyDown(getCommentEditor(), {
      key: "Enter",
      isComposing: true,
    });

    await waitFor(() => {
      expect(getCommentDraft(draftKey("pull", "octo", "repo", 1, "github.com"))).toBe("@al");
    });
  });

  it("submits with Cmd+Enter even when autocomplete is open", async () => {
    const submitComment = async () => Promise.resolve();
    const submitSpy = vi.fn(submitComment);

    renderCommentHarness({
      kind: "pull",
      submitComment: submitSpy,
      autocompleteResponse: {
        users: ["alice", "albert"],
        references: [],
      },
    });

    setCommentDraft(draftKey("pull", "octo", "repo", 1), "@al");
    await waitFor(() => {
      expect(getCommentEditorText()).toBe("@al");
    });

    await fireEvent.focus(getCommentEditor());
    await waitFor(() => {
      expect(screen.getByRole("option", { name: /@alice/i })).toBeTruthy();
    });

    await fireEvent.keyDown(getCommentEditor(), {
      key: "Enter",
      metaKey: true,
    });

    await waitFor(() => {
      expect(submitSpy).toHaveBeenCalledWith("octo", "repo", 1, "@al");
    });
  });

  it("persists the first typed change after syncing the editor from props", async () => {
    renderCommentHarness({ kind: "pull" });

    setCommentDraft(draftKey("pull", "octo", "repo", 1), "draft review note");
    await waitFor(() => {
      expect(getCommentEditorText()).toBe("draft review note");
    });

    const editor = getCommentEditor();
    await fireEvent.focus(editor);
    await fireEvent.input(editor, {
      inputType: "insertText",
      data: "!",
      target: { textContent: "draft review note!" },
    });

    await waitFor(() => {
      expect(getCommentDraft(draftKey("pull", "octo", "repo", 1, "github.com"))).toBe("draft review note!");
    });
  });

  it.each(["metaKey", "ctrlKey"] as const)("submits from the editor with %s and Enter", async (modifier) => {
    const submitComment = async () => Promise.resolve();
    const submitSpy = vi.fn(submitComment);

    renderCommentHarness({
      kind: "pull",
      submitComment: submitSpy,
    });

    setCommentDraft(draftKey("pull", "octo", "repo", 1), "hello @alice");
    await waitFor(() => {
      expect(getCommentEditorText()).toBe("hello @alice");
    });

    await fireEvent.focus(getCommentEditor());
    await fireEvent.keyDown(getCommentEditor(), {
      key: "Enter",
      [modifier]: true,
    });

    await waitFor(() => {
      expect(submitSpy).toHaveBeenCalledWith("octo", "repo", 1, "hello @alice");
    });
  });
});
