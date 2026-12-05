import { cleanup, fireEvent, render, screen, within } from "@testing-library/svelte";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import LaunchMenu from "./LaunchMenu.svelte";

describe("LaunchMenu", () => {
  afterEach(() => cleanup());

  it("offers sorted quick actions beside Launch and disables unavailable agents", async () => {
    const onQuickAction = vi.fn();
    const { rerender } = render(LaunchMenu, {
      props: {
        launchTargets: [
          { key: "codex", label: "Codex", kind: "agent", source: "builtin", available: true },
          { key: "claude", label: "Claude", kind: "agent", source: "builtin", available: false },
        ],
        quickActions: [
          { label: "Review", agent: "codex", prompt: "Review this change" },
          { label: "audit", agent: "claude", prompt: "Audit this change" },
          { label: "Missing", agent: "missing", prompt: "Check this change" },
        ],
        onQuickAction,
      },
    });
    await fireEvent.click(screen.getByRole("button", { name: "Launch" }));
    await fireEvent.click(screen.getByRole("button", { name: "Quick actions" }));
    expect(screen.queryByRole("dialog", { name: "Run configurations" })).toBeNull();
    const menu = screen.getByRole("dialog", { name: "Quick actions" });
    expect(
      within(menu)
        .getAllByRole("button")
        .map((button) => button.textContent?.replace(/\s+/g, " ").trim()),
    ).toEqual(["audit Claude", "Missing missing", "Review Codex"]);
    expect((within(menu).getByRole("button", { name: "audit Claude" }) as HTMLButtonElement).disabled).toBe(true);
    expect((within(menu).getByRole("button", { name: "Missing missing" }) as HTMLButtonElement).disabled).toBe(true);
    await fireEvent.click(within(menu).getByRole("button", { name: "Review Codex" }));
    expect(onQuickAction).toHaveBeenCalledExactlyOnceWith({
      label: "Review",
      agent: "codex",
      prompt: "Review this change",
    });
    expect(screen.queryByRole("dialog", { name: "Quick actions" })).toBeNull();
    await fireEvent.click(screen.getByRole("button", { name: "Quick actions" }));
    await rerender({ hostVisible: false });
    expect(screen.queryByRole("dialog", { name: "Quick actions" })).toBeNull();
  });

  it("lists same-label quick actions with each agent name and launches the picked one", async () => {
    const onQuickAction = vi.fn();
    const onQuickActionInSession = vi.fn();
    const antigravity = { label: "triage-pr", agent: "antigravity-acp", prompt: "/triage-pr" };
    const claude = { label: "triage-pr", agent: "claude-acp", prompt: "/triage-pr" };
    render(LaunchMenu, {
      props: {
        launchTargets: [
          { key: "claude-acp", label: "Claude (ACP)", kind: "acp", source: "builtin", available: true },
          { key: "antigravity-acp", label: "Antigravity (ACP)", kind: "acp", source: "builtin", available: true },
        ],
        quickActions: [claude, antigravity],
        onQuickAction,
        onQuickActionInSession,
        currentSession: { label: "Chat" },
      },
    });

    await fireEvent.click(screen.getByRole("button", { name: "Quick actions" }));
    const menu = screen.getByRole("dialog", { name: "Quick actions" });
    expect(
      within(menu)
        .getAllByRole("button")
        .map((button) => button.getAttribute("aria-label") ?? button.textContent?.replace(/\s+/g, " ").trim()),
    ).toEqual([
      "triage-pr Antigravity (ACP)",
      "Send triage-pr (Antigravity (ACP)) to Chat",
      "triage-pr Claude (ACP)",
      "Send triage-pr (Claude (ACP)) to Chat",
    ]);

    await fireEvent.click(within(menu).getByRole("button", { name: "triage-pr Claude (ACP)" }));
    expect(onQuickAction).toHaveBeenCalledExactlyOnceWith(claude);
  });

  it("names each same-label quick action's agent on its draft button and drafts the picked one", async () => {
    const onQuickAction = vi.fn();
    const onQuickActionInSession = vi.fn();
    const onQuickActionDraftInSession = vi.fn();
    const antigravity = { label: "triage-pr", agent: "antigravity-acp", prompt: "/triage-pr" };
    const claude = { label: "triage-pr", agent: "claude-acp", prompt: "/triage-pr" };
    render(LaunchMenu, {
      props: {
        launchTargets: [
          { key: "claude-acp", label: "Claude (ACP)", kind: "acp", source: "builtin", available: true },
          { key: "antigravity-acp", label: "Antigravity (ACP)", kind: "acp", source: "builtin", available: true },
        ],
        quickActions: [claude, antigravity],
        onQuickAction,
        onQuickActionInSession,
        onQuickActionDraftInSession,
        currentSession: { label: "Chat" },
      },
    });

    await fireEvent.click(screen.getByRole("button", { name: "Quick actions" }));
    const menu = screen.getByRole("dialog", { name: "Quick actions" });
    await fireEvent.click(within(menu).getByRole("button", { name: "Edit triage-pr (Claude (ACP)) in Chat" }));
    expect(onQuickActionDraftInSession).toHaveBeenCalledExactlyOnceWith(claude);

    await fireEvent.click(screen.getByRole("button", { name: "Quick actions" }));
    await fireEvent.click(
      within(screen.getByRole("dialog", { name: "Quick actions" })).getByRole("button", {
        name: "Edit triage-pr (Antigravity (ACP)) in Chat",
      }),
    );
    expect(onQuickActionDraftInSession).toHaveBeenLastCalledWith(antigravity);
    expect(onQuickActionInSession).not.toHaveBeenCalled();
    expect(onQuickAction).not.toHaveBeenCalled();
  });

  it("sends a quick action to the session open beside it without launching", async () => {
    const onQuickAction = vi.fn();
    const onQuickActionInSession = vi.fn();
    const quickActions = [
      { label: "Review", agent: "codex", prompt: "Review this change" },
      { label: "audit", agent: "missing", prompt: "Audit this change" },
    ];
    const { rerender } = render(LaunchMenu, {
      props: {
        launchTargets: [{ key: "codex", label: "Codex", kind: "agent", source: "builtin", available: true }],
        quickActions,
        onQuickAction,
        onQuickActionInSession,
        currentSession: { label: "Claude" },
      },
    });
    await fireEvent.click(screen.getByRole("button", { name: "Quick actions" }));
    const menu = screen.getByRole("dialog", { name: "Quick actions" });
    // The session is already running, so an action whose own agent is missing
    // can still be sent to it.
    expect((within(menu).getByRole("button", { name: "audit missing" }) as HTMLButtonElement).disabled).toBe(true);
    const sendAudit = within(menu).getByRole("button", { name: "Send audit to Claude" }) as HTMLButtonElement;
    expect(sendAudit.disabled).toBe(false);
    await fireEvent.click(sendAudit);
    expect(onQuickActionInSession).toHaveBeenCalledExactlyOnceWith(quickActions[1]);
    expect(onQuickAction).not.toHaveBeenCalled();
    expect(screen.queryByRole("dialog", { name: "Quick actions" })).toBeNull();

    await rerender({ currentSession: null });
    await fireEvent.click(screen.getByRole("button", { name: "Quick actions" }));
    expect(
      within(screen.getByRole("dialog", { name: "Quick actions" }))
        .getAllByRole("button")
        .map((button) => button.getAttribute("aria-label") ?? button.textContent?.replace(/\s+/g, " ").trim()),
    ).toEqual(["audit missing", "Review Codex"]);
  });

  it("still sends to the open session while a quick action launch is pending", async () => {
    const onQuickAction = vi.fn();
    const onQuickActionInSession = vi.fn();
    const review = { label: "Review", agent: "codex", prompt: "Review this change" };
    render(LaunchMenu, {
      props: {
        launchTargets: [{ key: "codex", label: "Codex", kind: "agent", source: "builtin", available: true }],
        quickActions: [review],
        quickActionBusy: true,
        onQuickAction,
        onQuickActionInSession,
        currentSession: { label: "Claude" },
      },
    });
    const trigger = screen.getByRole("button", { name: "Quick actions" });
    expect(trigger.hasAttribute("disabled")).toBe(false);
    await fireEvent.click(trigger);
    const menu = screen.getByRole("dialog", { name: "Quick actions" });
    // A second launch still waits for the first.
    expect((within(menu).getByRole("button", { name: "Review Codex" }) as HTMLButtonElement).disabled).toBe(true);
    await fireEvent.click(within(menu).getByRole("button", { name: "Send Review to Claude" }));
    expect(onQuickActionInSession).toHaveBeenCalledExactlyOnceWith(review);
    expect(onQuickAction).not.toHaveBeenCalled();
  });

  it("enables quick actions that target available ACP agents", async () => {
    const onQuickAction = vi.fn();
    const { rerender } = render(LaunchMenu, {
      props: {
        launchTargets: [{ key: "claude-acp", label: "Claude (ACP)", kind: "acp", source: "builtin", available: true }],
        quickActions: [{ label: "triage", agent: "claude-acp", prompt: "Triage this change" }],
        onQuickAction,
      },
    });

    await fireEvent.click(screen.getByRole("button", { name: "Quick actions" }));
    const triage = within(screen.getByRole("dialog", { name: "Quick actions" })).getByRole("button", {
      name: "triage Claude (ACP)",
    }) as HTMLButtonElement;
    expect(triage.disabled).toBe(false);
    await fireEvent.click(triage);
    expect(onQuickAction).toHaveBeenCalledExactlyOnceWith({
      label: "triage",
      agent: "claude-acp",
      prompt: "Triage this change",
    });
    await rerender({ quickActionBusy: true });
    expect(screen.getByRole("button", { name: "Quick actions" }).hasAttribute("disabled")).toBe(true);
    expect(screen.getByRole("button", { name: "Launch" }).hasAttribute("disabled")).toBe(false);
    await rerender({ quickActionBusy: false });
    expect(screen.getByRole("button", { name: "Quick actions" }).hasAttribute("disabled")).toBe(false);
  });

  it("hides disabled configured targets but keeps unavailable detected targets visible", async () => {
    const onLaunch = vi.fn();

    render(LaunchMenu, {
      props: {
        launchTargets: [
          {
            key: "codex",
            label: "Codex",
            kind: "agent",
            source: "builtin",
            available: true,
          },
          {
            key: "missing",
            label: "Missing",
            kind: "agent",
            source: "builtin",
            available: false,
            disabled_reason: "missing not found on PATH",
          },
          {
            key: "disabled_config",
            label: "Disabled config",
            kind: "agent",
            source: "config",
            available: false,
            disabled_reason: "disabled by config",
          },
          {
            key: "plain_shell",
            label: "Plain shell",
            kind: "plain_shell",
            source: "system",
            available: true,
          },
        ],
        onLaunch,
      },
    });

    await fireEvent.click(screen.getByRole("button", { name: "Launch" }));

    expect(screen.queryByRole("button", { name: "Quick actions" })).toBeNull();

    const codexOption = screen.getByRole("button", { name: /Codex/ });
    expect(codexOption.textContent?.trim()).toBe("Codex");
    expect((screen.getByRole("button", { name: /Missing/ }) as HTMLButtonElement).disabled).toBe(true);
    expect(screen.queryByRole("button", { name: /Disabled config/ })).toBeNull();
    expect(screen.getByRole("button", { name: /Shell/ }).textContent?.trim()).toBe("Shell");

    await fireEvent.click(codexOption);
    expect(onLaunch).toHaveBeenCalledWith("codex");
  });

  it("lists configured and builtin agents alphabetically with the shell last", async () => {
    render(LaunchMenu, {
      props: {
        launchTargets: [
          { key: "claude", label: "Claude", kind: "agent", source: "config", available: true },
          { key: "pi", label: "pi", kind: "agent", source: "config", available: true },
          { key: "claude-acp", label: "claude-acp", kind: "acp", source: "config", available: true },
          { key: "gemini", label: "Gemini", kind: "agent", source: "builtin", available: true },
          { key: "aider", label: "aider", kind: "agent", source: "builtin", available: false },
          { key: "plain_shell", label: "Shell", kind: "plain_shell", source: "system", available: true },
        ],
        onLaunch: vi.fn(),
      },
    });

    await fireEvent.click(screen.getByRole("button", { name: "Launch" }));

    const menu = screen.getByRole("dialog", { name: "Run configurations" });
    expect(
      within(menu)
        .getAllByRole("button")
        .map((button) => button.textContent?.trim()),
    ).toEqual(["aider", "Claude", "claude-acp", "Gemini", "pi", "Shell"]);
  });

  it("draws a harness glyph for agents whose key matches one and keeps the generic icon otherwise", async () => {
    render(LaunchMenu, {
      props: {
        launchTargets: [
          { key: "claude", label: "Claude", kind: "agent", source: "builtin", available: true },
          { key: "codex-review", label: "Review Agent", kind: "agent", source: "config", available: true },
          { key: "mystery", label: "mystery", kind: "agent", source: "config", available: true },
        ],
        onLaunch: vi.fn(),
      },
    });

    await fireEvent.click(screen.getByRole("button", { name: "Launch" }));

    const claude = screen.getByRole("button", { name: "Claude" });
    expect(claude.querySelector(".kit-harness-icon--claude svg")).not.toBeNull();
    expect(claude.querySelector(".launch-target-label")?.textContent).toBe("Claude");

    // The glyph comes from the key's leading segment; the configured label is untouched.
    const review = screen.getByRole("button", { name: "Review Agent" });
    expect(review.querySelector(".kit-harness-icon--openai")).not.toBeNull();
    expect(review.querySelector(".launch-target-label")?.textContent).toBe("Review Agent");

    const mystery = screen.getByRole("button", { name: "mystery" });
    expect(mystery.querySelector(".kit-harness-icon")).toBeNull();
    expect(mystery.querySelector(".launch-target-icon svg")).not.toBeNull();
  });
});
