import { cleanup, render, screen, waitFor, within } from "@testing-library/svelte";
import { Effect } from "effect";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";
import type { StackContextResponse } from "../../api/generated/models/stackContextResponse.js";
import type { StackMemberResponse } from "../../api/generated/models/stackMemberResponse.js";
import type { OwnedAppRuntime } from "../../app/runtime.js";
import type { RouteMockClient } from "../../testing/test/route-mock-client.js";
import { NAVIGATE_KEY, STORES_KEY } from "../../context.js";
import { makeTestAppRuntime } from "../../testing/effect-layers.js";
import StackStatusTestHarness from "./StackStatusTestHarness.svelte";

type StackMember = StackMemberResponse;
type StackContext = StackContextResponse;

function member(overrides: Partial<StackMember> & Pick<StackMember, "number" | "position">): StackMember {
  return {
    title: `PR ${overrides.number}`,
    state: "open",
    ci_status: "success",
    review_decision: "APPROVED",
    mergeable_state: "",
    is_draft: false,
    base_branch: "main",
    blocked_by: null,
    reviewed_head_sha: "",
    ...overrides,
  };
}

function stack(overrides: Partial<StackContext> = {}): StackContext {
  return {
    stack_id: 1,
    stack_name: "feature-stack",
    position: 2,
    size: 3,
    health: "blocked",
    native: false,
    members: [
      member({ number: 1, position: 1, ci_status: "failure" }),
      member({ number: 2, position: 2, ci_status: "pending" }),
      member({ number: 3, position: 3 }),
    ],
    ...overrides,
  };
}

const baseProps = {
  owner: "acme",
  name: "widget",
  number: 2,
  provider: "github",
  platformHost: "github.com",
  repoPath: "acme/widget",
  expanded: true,
};

const runtimes = new Set<OwnedAppRuntime>();

function renderStackStatus(
  initialStack: StackContext | null,
  options: {
    readonly client?: RouteMockClient;
    readonly sync?: { readonly subscribeSyncComplete: (callback: () => void) => () => void };
  } = {},
) {
  const client = options.client ?? { GET: vi.fn(async () => ({ data: null })) };
  const runtime = makeTestAppRuntime(client);
  runtimes.add(runtime);
  const rendered = render(StackStatusTestHarness, {
    props: {
      runtime,
      stackProps: {
        ...baseProps,
        initialStack,
      },
    },
    context: new Map<symbol, unknown>([
      [STORES_KEY, options.sync === undefined ? {} : { sync: options.sync }],
      [NAVIGATE_KEY, vi.fn()],
    ]),
  });
  return {
    ...rendered,
    rerenderStackStatus: (nextStack: StackContext | null) =>
      rendered.rerender({
        runtime,
        stackProps: {
          ...baseProps,
          initialStack: nextStack,
        },
      }),
  };
}

describe("StackStatus", () => {
  afterEach(async () => {
    cleanup();
    await Promise.all(Array.from(runtimes, (runtime) => Effect.runPromise(runtime.disposeEffect)));
    runtimes.clear();
  });

  it("keeps a later stack refresh authoritative when an older response finishes last", async () => {
    const first = Promise.withResolvers<{ data: StackContext; response: Response }>();
    const latest = stack({
      size: 2,
      health: "healthy",
      members: [member({ number: 1, position: 1 }), member({ number: 2, position: 2 })],
    });
    const get = vi
      .fn()
      .mockImplementationOnce(() => first.promise)
      .mockResolvedValueOnce({ data: latest, response: new Response(null, { status: 200 }) });
    let refresh: () => void = () => undefined;
    renderStackStatus(stack(), {
      client: { GET: get },
      sync: {
        subscribeSyncComplete: (callback) => {
          refresh = callback;
          return () => undefined;
        },
      },
    });

    refresh();
    await waitFor(() => expect(get).toHaveBeenCalledTimes(1));
    refresh();
    await waitFor(() => expect(screen.getByRole("button", { name: /Stacked: 2\/2/i })).toBeTruthy());

    first.resolve({ data: stack(), response: new Response(null, { status: 200 }) });
    await Promise.resolve();

    expect(screen.getByRole("button", { name: /Stacked: 2\/2/i })).toBeTruthy();
    expect(screen.queryByRole("button", { name: /Stacked: 2\/3/i })).toBeNull();
  });

  it("replaces cached stack data with the latest detail stack", async () => {
    const rendered = renderStackStatus(stack());

    expect(
      screen.getByRole("button", {
        name: /Stacked: 2\/3, 1 downstack CI failure/i,
      }),
    ).toBeTruthy();

    await rendered.rerenderStackStatus(
      stack({
        size: 2,
        health: "healthy",
        members: [member({ number: 1, position: 1 }), member({ number: 2, position: 2 })],
      }),
    );

    expect(screen.getByRole("button", { name: /Stacked: 2\/2/i })).toBeTruthy();
    expect(screen.queryByRole("button", { name: /Stacked: 2\/3/i })).toBeNull();
    expect(screen.getByText(/2 PRs . current 2\/2/)).toBeTruthy();
  });

  it("clears cached stack data when the latest detail has no stack", async () => {
    const rendered = renderStackStatus(stack());

    expect(screen.getByRole("button", { name: /Stacked: 2\/3/i })).toBeTruthy();

    await rendered.rerenderStackStatus(null);

    expect(screen.queryByRole("button", { name: /Stacked:/i })).toBeNull();
  });

  it("surfaces downstack merge conflicts on the chip and stack row", () => {
    renderStackStatus(
      stack({
        members: [
          member({ number: 1, position: 1, mergeable_state: "dirty" }),
          member({ number: 2, position: 2, mergeable_state: "dirty" }),
          member({ number: 3, position: 3 }),
        ],
      }),
    );

    expect(
      screen.getByRole("button", {
        name: /Stacked: 2\/3, 1 downstack merge conflict/i,
      }),
    ).toBeTruthy();
    expect(screen.getAllByText("× Conflicts")).toHaveLength(2);
    expect(screen.getByText(/3 PRs . current 2\/3 . downstack conflict/)).toBeTruthy();
  });

  // GitHub sync stores lowercase decisions; Bitbucket sync stores uppercase.
  it.each([
    ["approved", "changes_requested"],
    ["APPROVED", "CHANGES_REQUESTED"],
  ])("shows stored review decisions %s and %s", (approved, changesRequested) => {
    const { container } = renderStackStatus(
      stack({
        members: [
          member({ number: 1, position: 1, review_decision: approved }),
          member({ number: 2, position: 2, review_decision: "review_required" }),
          member({ number: 3, position: 3, review_decision: changesRequested }),
        ],
      }),
    );

    const [top, current, base] = Array.from(
      container.querySelectorAll<HTMLElement>(".stack-row:not(.stack-row--base)"),
    );
    expect(within(top!).getByText("× Changes")).toBeTruthy();
    expect(top!.querySelector(".stack-dot--amber")).toBeTruthy();
    expect(within(current!).getByText("○ Review")).toBeTruthy();
    expect(within(base!).getByText("✓ Approved")).toBeTruthy();
    expect(base!.querySelector(".stack-dot--green")).toBeTruthy();
  });

  it.each([1, 2])("labels merged member #%i without changing stack positions", async (mergedNumber) => {
    const initial = stack({
      members: [
        member({ number: 1, position: 1 }),
        member({ number: 2, position: 2 }),
        member({ number: 3, position: 3, state: "closed" }),
      ],
    });
    const rendered = renderStackStatus(initial);
    expect(screen.queryByText("Merged")).toBeNull();

    await rendered.rerenderStackStatus({
      ...initial,
      members: initial.members.map((entry) =>
        entry.number === mergedNumber
          ? { ...entry, state: "merged", ci_status: "failure", mergeable_state: "dirty" }
          : entry,
      ),
    });

    expect(screen.getAllByText("Merged")).toHaveLength(1);
    const mergedLink = screen.getByRole("button", { name: `#${mergedNumber} PR ${mergedNumber}, Merged` });
    const mergedRow = mergedLink.closest<HTMLElement>(".stack-row")!;
    expect(within(mergedRow).getByText("Merged")).toBeTruthy();
    expect(within(mergedRow).queryByText(/CI|Approved|Conflicts/)).toBeNull();
    expect(screen.getByRole("button", { name: "Stacked: 2/3" }).getAttribute("aria-expanded")).toBe("true");
    expect(screen.getByText(/3 PRs . current 2\/3/)).toBeTruthy();
    expect(
      Array.from(rendered.container.querySelectorAll(".stack-member-link"), (link) => link.textContent?.trim()),
    ).toEqual(["#3 PR 3", "#2 PR 2", "#1 PR 1"]);

    await rendered.rerenderStackStatus(initial);
    expect(screen.queryByText("Merged")).toBeNull();
    expect(screen.getByRole("button", { name: `#${mergedNumber} PR ${mergedNumber}` })).toBeTruthy();
  });
});
