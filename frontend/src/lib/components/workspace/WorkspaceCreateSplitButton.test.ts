import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/svelte";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";
import type { LaunchTarget } from "../../api/types.js";
import WorkspaceCreateSplitButton from "./WorkspaceCreateSplitButtonRuntimeHarness.svelte";
import { itemAt } from "../../testing/arrays.js";

const targets: LaunchTarget[] = [
  {
    key: "codex",
    label: "Codex",
    kind: "agent",
    source: "builtin",
    command: ["codex"],
    available: true,
    disabled_reason: "",
  },
  {
    key: "review",
    label: "Review Agent",
    kind: "agent",
    source: "config",
    command: ["review-agent"],
    available: false,
    disabled_reason: "review-agent not found on PATH",
  },
  {
    key: "claude",
    label: "Claude",
    kind: "agent",
    source: "builtin",
    command: ["claude"],
    available: true,
    disabled_reason: "",
  },
  {
    key: "shell",
    label: "Shell",
    kind: "plain_shell",
    source: "system",
    command: [],
    available: true,
    disabled_reason: "",
  },
];

describe("WorkspaceCreateSplitButton", () => {
  afterEach(() => {
    cleanup();
  });

  it("composes kit-ui buttons and keeps the primary action create-only", async () => {
    const onCreate = vi.fn();
    render(WorkspaceCreateSplitButton, {
      props: { label: "Create Workspace", launchTargets: targets, onCreate },
    });

    const primary = screen.getByRole("button", { name: "Create Workspace" });
    const options = screen.getByRole("button", { name: "Create Workspace options" });
    expect(primary.classList.contains("kit-button")).toBe(true);
    expect(options.classList.contains("kit-button")).toBe(true);

    await fireEvent.click(primary);

    expect(onCreate).toHaveBeenCalledWith(undefined);
  });

  it("associates an optional description with only the primary action", async () => {
    render(WorkspaceCreateSplitButton, {
      props: {
        label: "Create Workspace",
        launchTargets: targets,
        descriptionId: "workspace-create-description",
        onCreate: vi.fn(),
      },
    });

    expect(screen.getByRole("button", { name: "Create Workspace" }).getAttribute("aria-describedby")).toBe(
      "workspace-create-description",
    );
    expect(
      screen.getByRole("button", { name: "Create Workspace options" }).getAttribute("aria-describedby"),
    ).toBeNull();

    await fireEvent.click(screen.getByRole("button", { name: "Create Workspace options" }));
    expect(screen.getByRole("menuitem", { name: "Codex" }).getAttribute("aria-describedby")).toBeNull();
  });

  it("sorts available agents by case-insensitive label and passes the chosen target", async () => {
    const onCreate = vi.fn();
    render(WorkspaceCreateSplitButton, {
      props: {
        label: "Create Workspace",
        launchTargets: [...targets, { ...itemAt(targets, 0), key: "custom", label: "alpha agent" }],
        onCreate,
      },
    });

    await fireEvent.click(screen.getByRole("button", { name: "Create Workspace options" }));

    expect(screen.getAllByRole("menuitem").map((item) => item.textContent?.trim())).toEqual([
      "alpha agent",
      "Claude",
      "Codex",
    ]);
    expect(screen.queryByText("Create and launch")).toBeNull();
    expect(screen.queryByRole("menuitem", { name: "Shell" })).toBeNull();

    await fireEvent.click(screen.getByRole("menuitem", { name: "Codex" }));

    expect(onCreate).toHaveBeenCalledWith("codex");
  });

  it("hides unavailable agents from the create-and-launch menu", async () => {
    render(WorkspaceCreateSplitButton, {
      props: {
        label: "Create Workspace",
        launchTargets: targets,
        onCreate: vi.fn(),
      },
    });

    await fireEvent.click(screen.getByRole("button", { name: "Create Workspace options" }));

    expect(screen.queryByRole("menuitem", { name: "Review Agent" })).toBeNull();
  });

  it("blocks both segments and exposes the blocking reason", () => {
    render(WorkspaceCreateSplitButton, {
      props: {
        label: "Create Workspace",
        launchTargets: targets,
        disabled: true,
        disabledReason: "Refresh details before creating a workspace.",
        onCreate: vi.fn(),
      },
    });

    const primary = screen.getByRole("button", { name: "Create Workspace" });
    const options = screen.getByRole("button", {
      name: "Create Workspace options",
    });

    expect((primary as HTMLButtonElement).disabled).toBe(true);
    expect((options as HTMLButtonElement).disabled).toBe(true);
    expect(primary.getAttribute("title")).toBe("Refresh details before creating a workspace.");
    expect(options.getAttribute("title")).toBe("Refresh details before creating a workspace.");
  });

  it("shows the busy label and blocks both segments", () => {
    render(WorkspaceCreateSplitButton, {
      props: {
        label: "Create Workspace",
        busyLabel: "Creating...",
        launchTargets: targets,
        busy: true,
        onCreate: vi.fn(),
      },
    });

    expect((screen.getByRole("button", { name: "Creating..." }) as HTMLButtonElement).disabled).toBe(true);
    expect(
      (
        screen.getByRole("button", {
          name: "Create Workspace options",
        }) as HTMLButtonElement
      ).disabled,
    ).toBe(true);
  });

  it("supports menu arrow, boundary, and selection", async () => {
    const onCreate = vi.fn();
    render(WorkspaceCreateSplitButton, {
      props: { label: "Create Workspace", launchTargets: targets, onCreate },
    });
    const trigger = screen.getByRole("button", {
      name: "Create Workspace options",
    });

    await fireEvent.keyDown(trigger, { key: "ArrowDown" });

    const claude = screen.getByRole("menuitem", { name: "Claude" });
    const codex = screen.getByRole("menuitem", { name: "Codex" });
    expect(document.activeElement).toBe(claude);

    await fireEvent.keyDown(claude, { key: "ArrowDown" });
    expect(document.activeElement).toBe(codex);
    await fireEvent.keyDown(codex, { key: "ArrowUp" });
    expect(document.activeElement).toBe(claude);
    await fireEvent.keyDown(claude, { key: "End" });
    expect(document.activeElement).toBe(codex);
    await fireEvent.keyDown(codex, { key: "Home" });
    expect(document.activeElement).toBe(claude);
    await fireEvent.keyDown(claude, { key: "ArrowDown" });
    expect(document.activeElement).toBe(codex);
    await fireEvent.click(codex);

    expect(onCreate).toHaveBeenCalledWith("codex");

    await fireEvent.click(trigger);
    await fireEvent.click(screen.getByRole("menuitem", { name: "Claude" }));

    expect(onCreate).toHaveBeenCalledTimes(2);
    expect(onCreate).toHaveBeenLastCalledWith("claude");
  });

  it("dismisses on Escape, Tab, and outside press", async () => {
    render(WorkspaceCreateSplitButton, {
      props: {
        label: "Create Workspace",
        launchTargets: targets,
        onCreate: vi.fn(),
      },
    });
    const trigger = screen.getByRole("button", {
      name: "Create Workspace options",
    });

    await fireEvent.click(trigger);
    await fireEvent.keyDown(screen.getByRole("menuitem", { name: "Codex" }), { key: "Escape" });
    expect(screen.queryByRole("menu")).toBeNull();
    expect(document.activeElement).toBe(trigger);

    await fireEvent.click(trigger);
    await fireEvent.keyDown(screen.getByRole("menuitem", { name: "Codex" }), { key: "Tab" });
    expect(screen.queryByRole("menu")).toBeNull();

    await fireEvent.click(trigger);
    await fireEvent.mouseDown(document.body);
    expect(screen.queryByRole("menu")).toBeNull();
  });

  it("disables create-and-launch options when every agent is unavailable", async () => {
    const unavailableTargets = targets.map((target) =>
      target.kind === "agent" ? { ...target, available: false } : target,
    );
    render(WorkspaceCreateSplitButton, {
      props: {
        label: "Create Workspace",
        launchTargets: unavailableTargets,
        onCreate: vi.fn(),
      },
    });
    const trigger = screen.getByRole("button", {
      name: "Create Workspace options",
    });

    expect((trigger as HTMLButtonElement).disabled).toBe(true);
    await fireEvent.click(trigger);
    expect(screen.queryByRole("menu")).toBeNull();
  });
});

describe("WorkspaceCreateSplitButton quick actions", () => {
  afterEach(() => {
    cleanup();
  });

  const quickActions = [
    { label: "Rebase", agent: "codex", prompt: "rebase this pull request onto main" },
    { label: "Deep review", agent: "review", prompt: "review every assumption" },
    { label: "Ghost", agent: "missing", prompt: "never runs" },
  ];

  it("renders no quick-actions segment without configured actions", () => {
    render(WorkspaceCreateSplitButton, {
      props: { label: "Create Workspace", launchTargets: targets, onCreate: vi.fn(), onQuickAction: vi.fn() },
    });

    expect(screen.queryByRole("button", { name: "Quick actions" })).toBeNull();
  });

  it("lists quick actions, disables those whose agent cannot launch, and reports the pick", async () => {
    const onCreate = vi.fn();
    const onQuickAction = vi.fn();
    render(WorkspaceCreateSplitButton, {
      props: { label: "Create Workspace", launchTargets: targets, onCreate, onQuickAction, quickActions },
    });

    await fireEvent.click(screen.getByRole("button", { name: "Quick actions" }));

    const rebase = screen.getByRole("menuitem", { name: /Rebase/ });
    const deepReview = screen.getByRole("menuitem", { name: /Deep review/ }) as HTMLButtonElement;
    const ghost = screen.getByRole("menuitem", { name: /Ghost/ }) as HTMLButtonElement;
    expect(document.activeElement).toBe(rebase);
    expect(deepReview.disabled).toBe(true);
    expect(deepReview.getAttribute("title")).toBe("Review Agent · review-agent not found on PATH");
    // The reason is visible text, not only a hover title, so it can be read
    // without pointer hover or focus on the disabled item.
    expect(deepReview.textContent).toContain("review-agent not found on PATH");
    expect(ghost.disabled).toBe(true);
    expect(ghost.getAttribute("title")).toBe('Agent "missing" is not configured');
    expect(ghost.textContent).toContain('Agent "missing" is not configured');
    expect(screen.queryByRole("menuitem", { name: "Codex" })).toBeNull();

    await fireEvent.click(rebase);

    expect(onQuickAction).toHaveBeenCalledWith(quickActions[0]);
    expect(onCreate).not.toHaveBeenCalled();
    expect(screen.queryByRole("menu")).toBeNull();
  });

  it.each([false, true])("offers T3 Code only for a workspace on this machine (remote: %s)", async (remoteHost) => {
    const t3code: LaunchTarget = {
      key: "t3code",
      label: "T3 Code",
      kind: "t3code",
      source: "builtin",
      available: true,
    };
    render(WorkspaceCreateSplitButton, {
      props: {
        label: "Create Workspace",
        launchTargets: [...targets, t3code],
        onCreate: vi.fn(),
        onQuickAction: vi.fn(),
        quickActions: [...quickActions, { label: "Chat", agent: "t3code", prompt: "summarize this change" }],
        remoteHost,
      },
    });

    await fireEvent.click(screen.getByRole("button", { name: "Create Workspace options" }));
    expect(screen.getAllByRole("menuitem").map((item) => item.textContent?.trim())).toEqual(
      remoteHost ? ["Claude", "Codex"] : ["Claude", "Codex", "T3 Code"],
    );
    if (!remoteHost) {
      const item = screen.getByRole("menuitem", { name: "T3 Code" });
      expect(item.querySelector(".kit-harness-icon--t3code svg")).not.toBeNull();
    }
    await fireEvent.keyDown(document.activeElement ?? document.body, { key: "Escape" });
    await waitFor(() => expect(screen.queryByRole("menuitem")).toBeNull());

    // With only this Forge's agents to go on, another machine checks its own,
    // including refusing T3 Code, so its quick actions stay offered there.
    await fireEvent.click(screen.getByRole("button", { name: "Quick actions" }));
    const chat = screen.getByRole("menuitem", { name: /Chat/ }) as HTMLButtonElement;
    expect(chat.disabled).toBe(false);
    expect((screen.getByRole("menuitem", { name: /Ghost/ }) as HTMLButtonElement).disabled).toBe(!remoteHost);
  });

  it("uses the remote workspace's own agent when it shares a key with local T3 Code", async () => {
    // Keys and protocols are configured per machine: here "t3code" is an
    // ordinary terminal agent on the remote workspace's machine.
    const remoteAgent: LaunchTarget = {
      key: "t3code",
      label: "Remote agent",
      kind: "agent",
      source: "config",
      available: true,
    };
    const localT3: LaunchTarget = {
      key: "t3code",
      label: "T3 Code",
      kind: "t3code",
      source: "builtin",
      available: true,
    };
    const onQuickAction = vi.fn();
    const chat = { label: "Chat", agent: "t3code", prompt: "summarize this change" };
    render(WorkspaceCreateSplitButton, {
      props: {
        label: "Create Workspace",
        launchTargets: [...targets, remoteAgent],
        quickActionTargets: [...targets, localT3],
        onCreate: vi.fn(),
        onQuickAction,
        quickActions: [chat],
        remoteHost: true,
      },
    });

    await fireEvent.click(screen.getByRole("button", { name: "Quick actions" }));
    const item = screen.getByRole("menuitem", { name: /Chat/ }) as HTMLButtonElement;
    expect(item.disabled).toBe(false);
    await fireEvent.click(item);
    expect(onQuickAction).toHaveBeenCalledWith(chat);
  });

  it("refuses a remote T3 Code quick action even when this Forge's agent of that key is a terminal", async () => {
    // A remote workspace's runtime read keeps T3 Code, unavailable there.
    const remoteT3: LaunchTarget = {
      key: "t3code",
      label: "T3 Code",
      kind: "t3code",
      source: "builtin",
      available: false,
      disabled_reason: "T3 Code is not available on other machines",
    };
    const localTerminal: LaunchTarget = {
      key: "t3code",
      label: "Local agent",
      kind: "agent",
      source: "config",
      available: true,
    };
    const onQuickAction = vi.fn();
    render(WorkspaceCreateSplitButton, {
      props: {
        label: "Create Workspace",
        launchTargets: [...targets, remoteT3],
        quickActionTargets: [...targets, localTerminal],
        onCreate: vi.fn(),
        onQuickAction,
        quickActions: [{ label: "Chat", agent: "t3code", prompt: "summarize this change" }],
        remoteHost: true,
      },
    });

    await fireEvent.click(screen.getByRole("button", { name: "Quick actions" }));
    const item = screen.getByRole("menuitem", { name: /Chat/ }) as HTMLButtonElement;
    expect(item.disabled).toBe(true);
    expect(item.textContent).toContain("T3 Code is not available on other machines");
  });

  it("names the agent of disabled quick actions that share a label", async () => {
    const disabled = targets
      .filter(({ key }) => key === "claude" || key === "codex")
      .map((target) => ({ ...target, available: false, disabled_reason: "disabled by config" }));
    render(WorkspaceCreateSplitButton, {
      props: {
        label: "Create Workspace",
        launchTargets: disabled,
        onCreate: vi.fn(),
        onQuickAction: vi.fn(),
        quickActions: [
          { label: "Review", agent: "claude", prompt: "review" },
          { label: "Review", agent: "codex", prompt: "review" },
        ],
      },
    });

    await fireEvent.click(screen.getByRole("button", { name: "Quick actions" }));
    expect(screen.getAllByRole("menuitem").map((item) => item.textContent?.replace(/\s+/g, " ").trim())).toEqual([
      "Review Claude · disabled by config",
      "Review Codex · disabled by config",
    ]);
  });

  it("lists quick actions by title, ignoring case", async () => {
    render(WorkspaceCreateSplitButton, {
      props: {
        label: "Create Workspace",
        launchTargets: targets,
        onCreate: vi.fn(),
        onQuickAction: vi.fn(),
        quickActions: [
          { label: "rebase", agent: "codex", prompt: "rebase" },
          { label: "Deep review", agent: "codex", prompt: "review" },
          { label: "apply fixes", agent: "codex", prompt: "fix" },
        ],
      },
    });

    await fireEvent.click(screen.getByRole("button", { name: "Quick actions" }));

    const labels = screen
      .getAllByRole("menuitem")
      .map((item) => item.querySelector(".launch-target-label")?.textContent?.trim());
    expect(labels).toEqual(["apply fixes", "Deep review", "rebase"]);
  });

  it("keeps the agent menu and the quick-actions menu independent", async () => {
    render(WorkspaceCreateSplitButton, {
      props: {
        label: "Create Workspace",
        launchTargets: targets,
        onCreate: vi.fn(),
        onQuickAction: vi.fn(),
        quickActions,
      },
    });

    await fireEvent.click(screen.getByRole("button", { name: "Create Workspace options" }));
    expect(screen.getByRole("menu", { name: "Create and launch" })).toBeTruthy();
    expect(screen.queryByRole("menu", { name: "Quick actions" })).toBeNull();

    await fireEvent.click(screen.getByRole("button", { name: "Quick actions" }));
    expect(screen.getByRole("menu", { name: "Quick actions" })).toBeTruthy();
    expect(screen.queryByRole("menu", { name: "Create and launch" })).toBeNull();
  });

  it("anchors the agent menu to the agent segment and restores its focus on Escape", async () => {
    render(WorkspaceCreateSplitButton, {
      props: {
        label: "Create Workspace",
        launchTargets: targets,
        onCreate: vi.fn(),
        onQuickAction: vi.fn(),
        quickActions,
      },
    });
    const agentTrigger = screen.getByRole("button", { name: "Create Workspace options" });
    const quickTrigger = screen.getByRole("button", { name: "Quick actions" });

    await fireEvent.keyDown(agentTrigger, { key: "ArrowDown" });
    expect(document.activeElement).toBe(screen.getByRole("menuitem", { name: "Claude" }));
    await fireEvent.keyDown(document.activeElement!, { key: "Escape" });
    await waitFor(() => expect(screen.queryByRole("menu")).toBeNull());
    expect(document.activeElement).toBe(agentTrigger);

    await fireEvent.keyDown(quickTrigger, { key: "ArrowDown" });
    expect(document.activeElement).toBe(screen.getByRole("menuitem", { name: /Rebase/ }));
    await fireEvent.keyDown(document.activeElement!, { key: "Escape" });
    await waitFor(() => expect(screen.queryByRole("menu")).toBeNull());
    expect(document.activeElement).toBe(quickTrigger);
  });

  it("lists same-label quick actions ordered by agent name and picks the chosen agent", async () => {
    const onQuickAction = vi.fn();
    const antigravity = { label: "triage-pr", agent: "antigravity-acp", prompt: "/triage-pr" };
    const claude = { label: "triage-pr", agent: "claude-acp", prompt: "/triage-pr" };
    render(WorkspaceCreateSplitButton, {
      props: {
        label: "Create Workspace",
        launchTargets: [
          {
            key: "claude-acp",
            label: "Claude (ACP)",
            kind: "acp",
            source: "builtin",
            command: ["claude"],
            available: true,
            disabled_reason: "",
          },
          {
            key: "antigravity-acp",
            label: "Antigravity (ACP)",
            kind: "acp",
            source: "builtin",
            command: ["agy"],
            available: true,
            disabled_reason: "",
          },
        ],
        onCreate: vi.fn(),
        onQuickAction,
        quickActions: [claude, antigravity],
      },
    });

    await fireEvent.click(screen.getByRole("button", { name: "Quick actions" }));

    expect(screen.getAllByRole("menuitem").map((item) => item.textContent?.replace(/\s+/g, " ").trim())).toEqual([
      "triage-pr Antigravity (ACP)",
      "triage-pr Claude (ACP)",
    ]);

    await fireEvent.click(screen.getByRole("menuitem", { name: "triage-pr Claude (ACP)" }));
    expect(onQuickAction).toHaveBeenCalledExactlyOnceWith(claude);
  });

  it("blocks the quick-actions segment while busy or disabled", () => {
    render(WorkspaceCreateSplitButton, {
      props: {
        label: "Create Workspace",
        launchTargets: targets,
        busy: true,
        onCreate: vi.fn(),
        onQuickAction: vi.fn(),
        quickActions,
      },
    });

    expect((screen.getByRole("button", { name: "Quick actions" }) as HTMLButtonElement).disabled).toBe(true);
  });
});
