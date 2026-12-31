import { Drafts } from "@kenn-io/kit-ui";
import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/svelte";
import { Effect } from "effect";
import { tick } from "svelte";
import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";
import { makeAppRuntime, type OwnedAppRuntime } from "../../app/runtime.js";
import type { TerminalSessionOptions } from "../terminal/terminal-session.js";
import { fixtureMessages, fixtureState } from "./chat-test-fixtures.js";
import ACPWorkspace from "./ACPWorkspace.svelte";
import SessionTerminalPool from "../terminal/SessionTerminalPool.svelte";
import {
  mountedSessions,
  noteSessionConnection,
  noteSessionMounted,
  noteSessionReleased,
  resetSessionHostForTest,
  setRetainedSessionLimit,
} from "../../stores/session-host.svelte.js";
import { STORES_KEY } from "../../context.js";
import { getStackDepth, getTopFrame } from "../../stores/keyboard/modal-stack.svelte.js";
import { createSettingsStore } from "../../stores/settings.svelte.js";
import { localChatTimestamp } from "../../utils/time.js";

let settings: ReturnType<typeof createSettingsStore>;

// The websocket controller is the only mocked boundary: tests feed it raw
// state frames and read back the raw command frames the chat sends.
const socket = vi.hoisted(() => ({
  options: undefined as TerminalSessionOptions | undefined,
  sent: [] as string[],
}));
const runtimeCapture = vi.hoisted(() => ({ current: undefined as OwnedAppRuntime | undefined }));

vi.mock("../../app/runtime-context.js", () => ({ getAppRuntime: () => runtimeCapture.current }));
vi.mock("../terminal/terminal-session.js", async () => {
  const { Effect } = await import("effect");
  return {
    makeTerminalSessionController: (options: TerminalSessionOptions) => {
      socket.options = options;
      return {
        program: Effect.never,
        send: (data: string | Uint8Array) => {
          if (typeof data === "string") socket.sent.push(data);
        },
        isConnected: () => true,
      };
    },
  };
});

const baseState = {
  messageCursor: 1,
  messages: [],
  configOptions: [],
  configuring: false,
  permissions: [],
  busy: false,
  connected: true,
  error: "",
};

async function openChat(
  state: Record<string, unknown>,
  props: {
    sessionKey?: string;
    status?: string;
    disabled?: boolean;
    onExit?: (code: number) => void;
    onHoldingChange?: (holding: boolean) => void;
  } = {},
) {
  render(ACPWorkspace, {
    context: new Map([[STORES_KEY, { settings }]]),
    props: { websocketPath: "/ws/chat", ...props },
  });
  await waitFor(() => expect(socket.options).toBeDefined());
  socket.options!.onOpen?.();
  await push(state);
}

async function push(state: Record<string, unknown>) {
  // An unpaged fixture is the whole transcript.
  const messages = (state.messages ?? []) as unknown[];
  socket.options!.onMessage(
    JSON.stringify(fixtureState({ ...baseState, messageOffset: 0, messageCount: messages.length, ...state })),
  );
  await tick();
}

function composerBox(): HTMLTextAreaElement | null {
  return screen.queryByRole("textbox", { name: "Message agent" });
}

function sentCommands(): unknown[] {
  return socket.sent.map((frame) => JSON.parse(frame) as unknown);
}

beforeEach(() => {
  settings = createSettingsStore();
  socket.options = undefined;
  socket.sent = [];
  runtimeCapture.current = makeAppRuntime();
  vi.stubGlobal(
    "matchMedia",
    vi.fn(() => ({ matches: false })),
  );
});

afterEach(async () => {
  cleanup();
  resetSessionHostForTest();
  localStorage.clear();
  vi.unstubAllGlobals();
  if (runtimeCapture.current) await Effect.runPromise(runtimeCapture.current.disposeEffect);
  runtimeCapture.current = undefined;
});

describe("ACPWorkspace unsent text", () => {
  async function reopenChat(sessionKey: string) {
    cleanup();
    socket.options = undefined;
    await openChat({}, { sessionKey });
  }

  it("is still there when the same chat is opened again", async () => {
    await openChat({}, { sessionKey: "chat-a" });
    await fireEvent.input(composerBox()!, { target: { value: "half typed" } });

    await reopenChat("chat-b");
    expect(composerBox()!.value).toBe("");

    await reopenChat("chat-a");
    expect(composerBox()!.value).toBe("half typed");
    await fireEvent.keyDown(composerBox()!, { key: "Enter" });
    expect(sentCommands()).toContainEqual(expect.objectContaining({ type: "prompt", text: "half typed" }));

    await reopenChat("chat-a");
    expect(composerBox()!.value).toBe("");
  });

  it("is saved before a background chat over the limit is dropped", async () => {
    vi.spyOn(settings, "getTerminalSettings").mockReturnValue({
      ...settings.getTerminalSettings(),
      retained_sessions: 0,
    });
    setRetainedSessionLimit(0);
    noteSessionMounted({ hostKey: "chat-a", websocketPath: "/ws/chat", status: "running", kind: "acp" });
    render(SessionTerminalPool, { context: new Map([[STORES_KEY, { settings }]]) });
    await waitFor(() => expect(socket.options).toBeDefined());
    socket.options!.onOpen?.();
    noteSessionConnection("chat-a", true);
    const queued = { queue: [{ id: "q1", text: "Describe this image", refused: "no images here" }] };
    await push(queued);
    await fireEvent.click(screen.getByRole("button", { name: "Edit", hidden: true }));
    noteSessionReleased("chat-a");
    await tick();

    await push({ queue: [], withdrawn: ["q1"] });
    expect(new Drafts("forge-chat").get("chat-a")).toBe("Describe this image");
  });

  it("keeps text another tab saved while this chat's box stays empty", async () => {
    await openChat({}, { sessionKey: "chat-a" });
    new Drafts("forge-chat").set("chat-a", "from another tab");
    await push({ busy: true });

    await reopenChat("chat-a");
    expect(composerBox()!.value).toBe("from another tab");
  });
});

describe("ACPWorkspace prompts sent from outside the composer", () => {
  async function openChatComponent(state: Record<string, unknown>, props: { disabled?: boolean } = {}) {
    const { component } = render(ACPWorkspace, {
      context: new Map([[STORES_KEY, { settings }]]),
      props: { websocketPath: "/ws/chat", ...props },
    });
    await waitFor(() => expect(socket.options).toBeDefined());
    socket.options!.onOpen?.();
    await push(state);
    return component;
  }

  it("sends the prompt as a message and leaves the draft alone", async () => {
    const chat = await openChatComponent({});
    const composer = screen.getByRole("textbox") as HTMLTextAreaElement;
    await fireEvent.input(composer, { target: { value: "half typed" } });

    expect(chat.sendPrompt("Review this change")).toBe(true);
    await tick();

    expect(sentCommands()).toEqual([
      { type: "prompt", mode: "send", id: expect.any(String), text: "Review this change" },
    ]);
    expect(composer.value).toBe("half typed");
    expect(document.activeElement).toBe(composer);
  });

  it("starts a parked chat's agent with the prompt", async () => {
    const chat = await openChatComponent({ connected: false, dormant: true });
    expect(chat.sendPrompt("Review this change")).toBe(true);
    expect(sentCommands()).toEqual([
      { type: "prompt", mode: "send", id: expect.any(String), text: "Review this change" },
    ]);
  });

  it("follows Enter while a reply is running", async () => {
    const chat = await openChatComponent({ busy: true });
    expect(chat.sendPrompt("Review this change")).toBe(true);
    expect(sentCommands()).toEqual([
      { type: "prompt", mode: "queue", id: expect.any(String), text: "Review this change" },
    ]);
  });

  it("refuses when the chat is not taking prompts", async () => {
    const chat = await openChatComponent({}, { disabled: true });
    expect(chat.sendPrompt("Review this change")).toBe(false);
    expect(chat.sendPrompt("  ")).toBe(false);
    expect(sentCommands()).toEqual([]);
  });
});

describe("ACPWorkspace final transcript", () => {
  it("keeps a recovery failure and the transcript visible without reporting an agent exit", async () => {
    const onExit = vi.fn();
    await openChat({ messages: [{ role: "assistant", text: "Saved answer" }] }, { status: "error", onExit });
    expect(socket.options!.initialStatus).toBe("running");
    expect(
      socket.options!.onMessage(JSON.stringify({ commandError: "Owner needs recovery", command: "connect", id: "" })),
    ).toBe("stop");
    socket.options!.onDisconnected?.();
    await tick();
    expect(screen.getByText("Owner needs recovery")).toBeTruthy();
    expect(screen.getByText("Saved answer")).toBeTruthy();
    expect(onExit).not.toHaveBeenCalled();
  });

  describe("when the host cannot reload the chat", () => {
    async function failToConnect(message: string) {
      socket.options!.onMessage(JSON.stringify({ commandError: message, command: "connect", id: "" }));
      socket.options!.onDisconnected?.();
      await tick();
    }

    it("reports the failure instead of offering a new chat and a dead composer", async () => {
      render(ACPWorkspace, {
        context: new Map([[STORES_KEY, { settings }]]),
        props: { websocketPath: "/ws/chat", status: "error" },
      });
      await waitFor(() => expect(socket.options).toBeDefined());
      socket.options!.onOpen?.();
      await failToConnect("reload this chat after the Forge upgrade: the agent would not start");

      expect(screen.getByRole("alert").textContent).toContain(
        "reload this chat after the Forge upgrade: the agent would not start",
      );
      expect(screen.queryByText("Send a message to start working in this workspace.")).toBeNull();
      expect(composerBox()).toBeNull();
    });

    it("retries the connection from the error", async () => {
      render(ACPWorkspace, {
        context: new Map([[STORES_KEY, { settings }]]),
        props: { websocketPath: "/ws/chat", status: "error" },
      });
      await waitFor(() => expect(socket.options).toBeDefined());
      socket.options!.onOpen?.();
      await failToConnect("the agent would not start");

      const stale = socket.options;
      await fireEvent.click(screen.getByRole("button", { name: "Retry" }));
      await waitFor(() => expect(socket.options).not.toBe(stale));
      expect(screen.queryByRole("alert")).toBeNull();
      socket.options!.onOpen?.();
      await push({ messages: [{ role: "assistant", text: "Saved answer" }] });

      expect(screen.getByText("Saved answer")).toBeTruthy();
      expect(composerBox()!.disabled).toBe(false);
    });

    it("offers no retry while the chat it loaded stays on screen", async () => {
      await openChat({ messages: [{ role: "assistant", text: "Saved answer" }] }, { status: "error" });
      await failToConnect("the agent would not start");

      expect(screen.getAllByText("Saved answer").length).toBeGreaterThan(0);
      expect(screen.queryByRole("button", { name: "Retry" })).toBeNull();
    });

    it("still offers a new chat its empty message", async () => {
      await openChat({});
      expect(screen.getByText("Send a message to start working in this workspace.")).toBeTruthy();
    });

    it("keeps a typed message through the failure and sends it after the chat reloads", async () => {
      const { rerender } = render(ACPWorkspace, {
        context: new Map([[STORES_KEY, { settings }]]),
        props: { websocketPath: "/ws/chat", status: "running" },
      });
      await waitFor(() => expect(socket.options).toBeDefined());
      socket.options!.onOpen?.();
      await push({});
      await fireEvent.input(composerBox()!, { target: { value: "Do not lose this" } });
      await failToConnect(
        "this chat is still working under the previous Forge version; it reloads when that work finishes",
      );
      expect(composerBox()!.value).toBe("Do not lose this");

      const stale = socket.options;
      await rerender({ status: "error" });
      await waitFor(() => expect(socket.options).not.toBe(stale));
      socket.options!.onOpen?.();
      await push({ messages: [{ role: "assistant", text: "Saved answer" }] });

      expect(screen.queryByRole("alert")).toBeNull();
      expect(screen.getByText("Saved answer")).toBeTruthy();
      await fireEvent.click(screen.getByRole("button", { name: "Send" }));
      expect(sentCommands()).toEqual([
        { type: "prompt", mode: "send", id: expect.any(String), text: "Do not lose this" },
      ]);
    });

    it("recovers on its own when the runtime read reports the chat running again", async () => {
      const { rerender } = render(ACPWorkspace, {
        context: new Map([[STORES_KEY, { settings }]]),
        props: { websocketPath: "/ws/chat", status: "error" },
      });
      await waitFor(() => expect(socket.options).toBeDefined());
      socket.options!.onOpen?.();
      await failToConnect(
        "this chat is still working under the previous Forge version; it reloads when that work finishes",
      );
      expect(composerBox()).toBeNull();

      const stale = socket.options;
      await rerender({ status: "running" });
      await waitFor(() => expect(socket.options).not.toBe(stale));
      socket.options!.onOpen?.();
      await push({ messages: [{ role: "assistant", text: "Saved answer" }] });

      expect(screen.queryByRole("alert")).toBeNull();
      expect(screen.getByText("Saved answer")).toBeTruthy();
      expect(composerBox()!.disabled).toBe(false);
    });
  });

  it("reports exit after the final update batch while showing permission requests immediately", async () => {
    const onExit = vi.fn();
    await openChat(
      {
        messages: [
          { role: "tool", text: "Old result", toolCallId: "tool-1" },
          { role: "assistant", text: "Working" },
        ],
      },
      { onExit },
    );
    const finalState = {
      ...baseState,
      messageCount: 2,
      messageOffset: 0,
      messageCursor: 2,
      lastMessageId: "entry-1",
      connected: false,
    };
    socket.options!.onMessage(
      JSON.stringify({
        updates: {
          ...finalState,
          more: true,
          permissions: [
            {
              id: "approve",
              title: "Edit file",
              options: [{ optionId: "allow", name: "Allow once", kind: "allow_once" }],
            },
          ],
          messages: fixtureMessages([{ role: "tool", text: "Final result", toolCallId: "tool-1", version: 2 }]),
        },
      }),
    );
    await tick();
    expect(onExit).not.toHaveBeenCalled();
    expect(screen.getByRole("button", { name: "Allow once" })).toBeTruthy();
    expect(sentCommands()).toEqual([]);
    socket.options!.onMessage(
      JSON.stringify({
        updates: {
          ...finalState,
          more: false,
          messages: fixtureMessages([{ role: "assistant", text: "Done", version: 2 }], 1),
        },
      }),
    );
    await tick();
    expect(onExit).toHaveBeenCalledExactlyOnceWith(-1);
    await fireEvent.click(screen.getByRole("button", { name: /1 tool/ }));
    expect(screen.getByText("Final result")).toBeTruthy();
    expect(within(screen.getByRole("article", { name: "Assistant" })).getByText("Done")).toBeTruthy();
  });
});

describe("ACPWorkspace elicitations", () => {
  const deployForm = {
    id: "elicit-1",
    message: "Configure the deployment",
    schema: {
      properties: {
        name: { type: "string", title: "Project name", minLength: 2 },
        replicas: { type: "integer", title: "Replicas", minimum: 1, default: 2 },
        ratio: { type: "number", title: "Ratio" },
        verbose: { type: "boolean", title: "Verbose", default: true },
        tier: {
          type: "string",
          title: "Tier",
          oneOf: [
            { const: "free", title: "Free" },
            { const: "pro", title: "Pro" },
          ],
        },
        tags: { type: "array", title: "Tags", items: { type: "string", enum: ["alpha", "beta", "gamma"] } },
        contact: { type: "string", title: "Contact", format: "email" },
        extra: { type: "object", title: "Extra" },
      },
      required: ["name", "tier"],
    },
  };

  it("releases the chat when the last edited form returns to its defaults", async () => {
    const onHoldingChange = vi.fn();
    await openChat({ elicitations: [deployForm, { ...deployForm, id: "second" }] }, { onHoldingChange });
    const [first, second] = screen.getAllByLabelText(/Project name/);
    await fireEvent.input(first!, { target: { value: "Atlas" } });
    await fireEvent.input(second!, { target: { value: "Orbit" } });
    await fireEvent.input(first!, { target: { value: "" } });
    expect(onHoldingChange).toHaveBeenLastCalledWith(true);
    await fireEvent.input(second!, { target: { value: "" } });
    expect(onHoldingChange).toHaveBeenLastCalledWith(false);
  });

  it("holds the chat when a new pick replaces a duplicate default", async () => {
    const onHoldingChange = vi.fn();
    const tags = { ...deployForm.schema.properties.tags, default: ["alpha", "alpha"] };
    const form = { ...deployForm, schema: { properties: { tags } } };
    await openChat({ elicitations: [form] }, { onHoldingChange });
    await fireEvent.click(screen.getByRole("checkbox", { name: "beta" }));
    expect(onHoldingChange).toHaveBeenLastCalledWith(true);
  });

  it("releases the chat when restored picks match defaults listed in a different order", async () => {
    const onHoldingChange = vi.fn();
    const tags = { ...deployForm.schema.properties.tags, default: ["beta", "alpha"] };
    const form = { ...deployForm, schema: { properties: { tags } } };
    await openChat({ elicitations: [form] }, { onHoldingChange });
    const alpha = screen.getByRole("checkbox", { name: "alpha" });
    await fireEvent.click(alpha);
    expect(onHoldingChange).toHaveBeenLastCalledWith(true);
    await fireEvent.click(alpha);
    expect(onHoldingChange).toHaveBeenLastCalledWith(false);
  });

  it("holds a chat across disconnect until its edited question disappears", async () => {
    const onHoldingChange = vi.fn();
    await openChat({ elicitations: [deployForm] }, { onHoldingChange });
    expect(onHoldingChange).toHaveBeenLastCalledWith(false);
    await fireEvent.input(screen.getByLabelText(/Project name/), { target: { value: "Atlas" } });
    socket.options!.onDisconnected?.();
    await tick();
    expect(onHoldingChange).toHaveBeenLastCalledWith(true);
    socket.options!.onOpen?.();
    await push({ elicitations: [deployForm] });
    expect((screen.getByLabelText(/Project name/) as HTMLInputElement).value).toBe("Atlas");
    await push({ elicitations: [] });
    expect(onHoldingChange).toHaveBeenLastCalledWith(false);
  });

  it("renders one labelled field per schema property with defaults", async () => {
    await openChat({ elicitations: [deployForm] });

    expect(screen.getByText("Configure the deployment")).toBeTruthy();
    expect((screen.getByLabelText(/Project name/) as HTMLInputElement).value).toBe("");
    expect((screen.getByLabelText(/Project name/) as HTMLInputElement).required).toBe(true);
    expect((screen.getByLabelText(/Replicas/) as HTMLInputElement).value).toBe("2");
    expect((screen.getByLabelText(/Ratio/) as HTMLInputElement).value).toBe("");
    expect((screen.getByRole("checkbox", { name: /Verbose/ }) as HTMLInputElement).checked).toBe(true);
    const tier = screen.getByRole("radiogroup", { name: /Tier/ });
    expect(tier.getAttribute("aria-required")).toBe("true");
    expect(
      within(tier)
        .getAllByRole("radio")
        .map((radio) => (radio as HTMLInputElement).checked),
    ).toEqual([false, false]);
    const tags = screen.getByRole("group", { name: /Tags/ });
    expect(
      within(tags)
        .getAllByRole("checkbox")
        .map((box) => box.closest("label")?.textContent?.trim()),
    ).toEqual(["alpha", "beta", "gamma"]);
    expect(screen.getByLabelText(/Contact/).getAttribute("type")).toBe("email");
    expect(screen.getByLabelText(/Extra/).getAttribute("type")).toBe("text");
  });

  it("lists required fields first and keeps the remaining order", async () => {
    await openChat({
      elicitations: [
        {
          id: "elicit-order",
          message: "How should the migration run?",
          schema: {
            properties: {
              batchSize: { type: "integer", title: "Batch size" },
              dryRun: { type: "boolean", title: "Dry run first" },
              strategy: { type: "string", title: "Strategy", enum: ["backfill", "skip"] },
            },
            required: ["strategy"],
          },
        },
      ],
    });

    const form = screen.getByText("How should the migration run?").parentElement!;
    const text = form.textContent ?? "";
    const positions = ["Strategy", "Batch size", "Dry run first"].map((label) => text.indexOf(label));
    expect(positions.every((position) => position >= 0)).toBe(true);
    expect(positions).toEqual([...positions].sort((a, b) => a - b));
  });

  it("submits the accept command with coerced content and omits empty optional fields", async () => {
    await openChat({ elicitations: [deployForm] });

    await fireEvent.input(screen.getByLabelText(/Project name/), { target: { value: "web" } });
    await fireEvent.input(screen.getByLabelText(/Replicas/), { target: { value: "3" } });
    await fireEvent.click(screen.getByRole("radio", { name: "Pro" }));
    await fireEvent.click(within(screen.getByRole("group", { name: /Tags/ })).getByRole("checkbox", { name: "gamma" }));
    await fireEvent.click(within(screen.getByRole("group", { name: /Tags/ })).getByRole("checkbox", { name: "alpha" }));
    await fireEvent.input(screen.getByLabelText(/Extra/), { target: { value: "anything" } });
    await fireEvent.click(screen.getByRole("button", { name: "Submit" }));

    expect(sentCommands()).toEqual([
      {
        type: "elicitation",
        id: "elicit-1",
        action: "accept",
        content: { name: "web", replicas: 3, verbose: true, tier: "pro", tags: ["alpha", "gamma"], extra: "anything" },
      },
    ]);
  });

  // The shape claude-agent-acp sends for an AskUserQuestion tool call: titled
  // options with descriptions, an optional preview in _meta, and an optional
  // free-text "Other" companion field.
  const askForm = {
    id: "elicit-ask",
    message: "Which cache should the service use?",
    schema: {
      properties: {
        question_0: {
          type: "string",
          title: "Cache",
          oneOf: [
            { const: "Redis", title: "Redis", description: "Shared across replicas; needs a new service." },
            {
              const: "In-process",
              title: "In-process",
              description: "No new dependency; each replica warms its own copy.",
              _meta: { "_claude/askUserQuestionOption": { preview: "cache := lru.New(1024)" } },
            },
          ],
        },
        question_0_custom: {
          type: "string",
          title: "Other",
          description: "Type your own answer, or add a note to the option you chose above (optional).",
        },
      },
    },
  };

  it("reports every problem on submit instead of sending, then sends once fixed", async () => {
    await openChat({ elicitations: [deployForm] });
    const submit = screen.getByRole("button", { name: "Submit" }) as HTMLButtonElement;
    expect(submit.disabled).toBe(false);
    expect(screen.queryByText("Enter a value.")).toBeNull();

    await fireEvent.click(submit);
    expect(sentCommands()).toEqual([]);
    expect(screen.getByText("Enter a value.")).toBeTruthy();
    expect(screen.getByText("Choose an answer.")).toBeTruthy();
    expect(screen.getByRole("radiogroup", { name: /Tier/ }).getAttribute("aria-invalid")).toBe("true");
    await waitFor(() => expect(document.activeElement).toBe(screen.getByLabelText(/Project name/)));

    await fireEvent.input(screen.getByLabelText(/Project name/), { target: { value: "web" } });
    await fireEvent.click(screen.getByRole("radio", { name: "Free" }));
    expect(screen.queryByText("Enter a value.")).toBeNull();
    expect(screen.queryByText("Choose an answer.")).toBeNull();

    await fireEvent.input(screen.getByLabelText(/Replicas/), { target: { value: "2.5" } });
    expect(screen.getByText("Enter a whole number.")).toBeTruthy();
    await fireEvent.input(screen.getByLabelText(/Contact/), { target: { value: "not-an-email" } });
    await fireEvent.click(submit);
    expect(sentCommands()).toEqual([]);

    await fireEvent.input(screen.getByLabelText(/Replicas/), { target: { value: "4" } });
    await fireEvent.input(screen.getByLabelText(/Contact/), { target: { value: "dev@example.com" } });
    await fireEvent.click(submit);
    expect(sentCommands()).toEqual([
      {
        type: "elicitation",
        id: "elicit-1",
        action: "accept",
        content: { name: "web", replicas: 4, verbose: true, tier: "free", contact: "dev@example.com" },
      },
    ]);
  });

  it("sends one answer per request until a reconnect allows a resend", async () => {
    await openChat({ elicitations: [askForm] });

    await fireEvent.click(screen.getByRole("radio", { name: /Redis/ }));
    await fireEvent.click(screen.getByRole("button", { name: "Submit" }));
    for (const name of ["Submit", "Decline", "Cancel"]) {
      expect((screen.getByRole("button", { name }) as HTMLButtonElement).disabled).toBe(true);
    }
    expect(sentCommands()).toHaveLength(1);

    // The connection drops before the agent answers, then comes back with the
    // request still pending: the user can send again.
    socket.options!.onDisconnected?.();
    await tick();
    socket.options!.onOpen?.();
    await push({ elicitations: [askForm] });
    await waitFor(() =>
      expect((screen.getByRole("button", { name: "Submit" }) as HTMLButtonElement).disabled).toBe(false),
    );
  });

  it("shows the schema's own title and description under the message", async () => {
    await openChat({
      elicitations: [
        {
          id: "elicit-schema",
          message: "The deploy needs a target",
          schema: {
            title: "Deploy target",
            description: "Staging resets nightly.",
            properties: { env: { type: "string", enum: ["staging", "production"] } },
          },
        },
      ],
    });

    expect(screen.getByText("Deploy target")).toBeTruthy();
    expect(screen.getByText("Staging resets nightly.")).toBeTruthy();
  });

  it("shows each option's description and the chosen option's preview", async () => {
    await openChat({ elicitations: [askForm] });

    const cache = screen.getByRole("radiogroup", { name: /Cache/ });
    expect(
      within(cache)
        .getAllByRole("radio")
        .map((radio) => radio.closest("label")?.textContent?.trim()),
    ).toEqual([
      "Redis Shared across replicas; needs a new service.",
      "In-process No new dependency; each replica warms its own copy.",
    ]);
    expect(screen.queryByLabelText("Cache preview")).toBeNull();

    await fireEvent.click(screen.getByRole("radio", { name: /In-process/ }));
    expect(screen.getByLabelText("Cache preview").textContent).toBe("cache := lru.New(1024)");
    await fireEvent.click(screen.getByRole("radio", { name: /Redis/ }));
    expect(screen.queryByLabelText("Cache preview")).toBeNull();
  });

  it("puts a choice's question above its options", async () => {
    const question = "Which cache should the service use?";
    await openChat({
      elicitations: [
        {
          id: "elicit-question",
          message: "Please answer the following questions.",
          schema: {
            properties: {
              question_0: {
                type: "string",
                title: "Cache",
                description: question,
                oneOf: [
                  { const: "Redis", title: "Redis" },
                  { const: "In-process", title: "In-process" },
                ],
              },
            },
          },
        },
      ],
    });

    const cache = screen.getByRole("radiogroup", { name: /Cache/ });
    const text = cache.textContent ?? "";
    expect(text.indexOf(question)).toBeGreaterThanOrEqual(0);
    expect(text.indexOf(question)).toBeLessThan(text.indexOf("Redis"));
    const hint = document.getElementById(cache.getAttribute("aria-describedby") ?? "");
    expect(hint?.textContent).toBe(question);
  });

  it("clears an optional choice when its picked option is activated again", async () => {
    await openChat({ elicitations: [askForm] });

    const redis = screen.getByRole("radio", { name: /Redis/ }) as HTMLInputElement;
    await fireEvent.click(redis);
    expect(redis.checked).toBe(true);
    await fireEvent.click(redis);
    expect(redis.checked).toBe(false);
    await fireEvent.click(redis);
    await fireEvent.keyDown(redis, { key: " " });
    expect(redis.checked).toBe(false);
    await fireEvent.input(screen.getByLabelText(/Other/), { target: { value: "Memcached" } });
    await fireEvent.click(screen.getByRole("button", { name: "Submit" }));

    expect(sentCommands()).toEqual([
      { type: "elicitation", id: "elicit-ask", action: "accept", content: { question_0_custom: "Memcached" } },
    ]);
  });

  it("keeps a required choice picked when its option is activated again", async () => {
    await openChat({ elicitations: [deployForm] });

    const pro = screen.getByRole("radio", { name: "Pro" }) as HTMLInputElement;
    await fireEvent.click(pro);
    await fireEvent.click(pro);
    expect(pro.checked).toBe(true);
  });

  it.each(["Decline", "Cancel"])("sends %s without content", async (name) => {
    await openChat({ elicitations: [deployForm] });

    await fireEvent.click(screen.getByRole("button", { name }));

    expect(sentCommands()).toEqual([{ type: "elicitation", id: "elicit-1", action: name.toLowerCase() }]);
  });

  it("disables every elicitation control while the chat is disabled", async () => {
    await openChat({ elicitations: [deployForm] }, { disabled: true });

    for (const name of ["Submit", "Decline", "Cancel"]) {
      expect((screen.getByRole("button", { name }) as HTMLButtonElement).disabled).toBe(true);
    }
    expect((screen.getByLabelText(/Project name/) as HTMLInputElement).disabled).toBe(true);
  });

  it("treats a missing or null elicitations field as no pending requests", async () => {
    await openChat({});
    expect(screen.queryByRole("button", { name: "Submit" })).toBeNull();
    expect(screen.queryByRole("alert")).toBeNull();

    await push({ elicitations: null, commands: null });
    expect(screen.queryByRole("button", { name: "Submit" })).toBeNull();
    expect(screen.queryByRole("alert")).toBeNull();
  });
});

describe("ACPWorkspace slash commands", () => {
  const commands = [
    { name: "review", description: "Review the current changes", inputHint: "pull request" },
    { name: "compact", description: "Summarize the conversation" },
    { name: "release-notes", description: "Draft release notes" },
    { name: "prereq", description: "Check prerequisites" },
  ];

  function composer(): HTMLTextAreaElement {
    return screen.getByRole("textbox", { name: "Message agent" }) as HTMLTextAreaElement;
  }

  function optionNames(): string[] {
    return within(screen.getByRole("listbox", { name: "Slash commands" }))
      .getAllByRole("option")
      .map((option) => option.querySelector(".command__name")?.textContent ?? "");
  }

  it("lists prefix matches before substring matches for the typed token", async () => {
    await openChat({ commands });

    await fireEvent.input(composer(), { target: { value: "/RE" } });
    expect(optionNames()).toEqual(["/review", "/release-notes", "/prereq"]);
    expect(screen.getByText("Review the current changes")).toBeTruthy();

    await fireEvent.input(composer(), { target: { value: "/review now" } });
    expect(screen.queryByRole("listbox")).toBeNull();
  });

  it("moves the highlight with arrow keys and inserts the command on Enter instead of sending", async () => {
    await openChat({ commands });
    await fireEvent.input(composer(), { target: { value: "/re" } });
    expect(composer().getAttribute("aria-activedescendant")).toBe(screen.getAllByRole("option")[0]!.id);

    await fireEvent.keyDown(composer(), { key: "ArrowDown" });
    expect(screen.getAllByRole("option")[1]!.getAttribute("aria-selected")).toBe("true");
    expect(composer().getAttribute("aria-activedescendant")).toBe(screen.getAllByRole("option")[1]!.id);
    await fireEvent.keyDown(composer(), { key: "ArrowUp" });
    await fireEvent.keyDown(composer(), { key: "ArrowUp" });
    expect(screen.getAllByRole("option")[2]!.getAttribute("aria-selected")).toBe("true");
    await fireEvent.keyDown(composer(), { key: "ArrowDown" });
    await fireEvent.keyDown(composer(), { key: "ArrowDown" });
    await fireEvent.keyDown(composer(), { key: "Enter" });
    await tick();

    expect(composer().value).toBe("/release-notes ");
    expect(screen.queryByRole("listbox")).toBeNull();
    expect(sentCommands()).toEqual([]);
  });

  it("shows the inserted command's input hint until arguments are typed", async () => {
    await openChat({ commands });
    await fireEvent.input(composer(), { target: { value: "/rev" } });
    await fireEvent.click(screen.getByRole("option", { name: /\/review/ }));
    await tick();

    expect(composer().value).toBe("/review ");
    expect(composer().getAttribute("aria-describedby")).not.toBeNull();
    expect(document.getElementById(composer().getAttribute("aria-describedby")!)?.textContent).toContain(
      "pull request",
    );

    await fireEvent.input(composer(), { target: { value: "/review 42" } });
    expect(composer().getAttribute("aria-describedby")).toBeNull();
  });

  it("closes on Escape without changing the text, then Enter sends normally", async () => {
    await openChat({ commands });
    await fireEvent.input(composer(), { target: { value: "/re" } });
    expect(screen.getByRole("listbox")).toBeTruthy();

    await fireEvent.keyDown(composer(), { key: "Escape" });
    expect(screen.queryByRole("listbox")).toBeNull();
    expect(composer().value).toBe("/re");

    await fireEvent.keyDown(composer(), { key: "Enter" });
    expect(sentCommands()).toEqual([{ type: "prompt", mode: "send", id: expect.any(String), text: "/re" }]);
  });

  // Chrome flags the keydown; Safari only sends key code 229.
  it.each([{ isComposing: true }, { keyCode: 229 }])(
    "neither picks a command nor sends for an input method (%o)",
    async (ime) => {
      await openChat({ commands });
      await fireEvent.input(composer(), { target: { value: "/re" } });

      for (const key of ["ArrowDown", "Enter", "Escape"]) await fireEvent.keyDown(composer(), { key, ...ime });

      expect(composer().value).toBe("/re");
      expect(screen.getAllByRole("option")[0]!.getAttribute("aria-selected")).toBe("true");
      await fireEvent.input(composer(), { target: { value: "/zzz" } });
      await fireEvent.keyDown(composer(), { key: "Enter", ...ime });
      expect(sentCommands()).toEqual([]);
    },
  );

  it("sends on Enter when no command popup is open", async () => {
    await openChat({ commands });
    await fireEvent.input(composer(), { target: { value: "/zzz" } });
    expect(screen.queryByRole("listbox")).toBeNull();

    await fireEvent.keyDown(composer(), { key: "Enter" });
    expect(sentCommands()).toEqual([{ type: "prompt", mode: "send", id: expect.any(String), text: "/zzz" }]);
  });

  it("shows no popup when the agent advertises no commands", async () => {
    await openChat({ commands: [] });
    await fireEvent.input(composer(), { target: { value: "/" } });
    expect(screen.queryByRole("listbox")).toBeNull();

    await fireEvent.keyDown(composer(), { key: "Enter" });
    expect(sentCommands()).toEqual([{ type: "prompt", mode: "send", id: expect.any(String), text: "/" }]);
  });
});

describe("ACPWorkspace busy composer", () => {
  function composer(): HTMLTextAreaElement {
    return screen.getByRole("textbox", { name: "Message agent" }) as HTMLTextAreaElement;
  }

  it("stays enabled while busy and steers on Enter when the agent supports steering", async () => {
    await openChat({ busy: true, steeringSupported: true });

    expect(composer().disabled).toBe(false);
    expect(composer().placeholder).toBe("Steer the reply, or queue a follow-up…");
    // Queueing stays one chip away; Enter steers.
    expect(screen.getByRole("button", { name: "Queue" }).getAttribute("aria-keyshortcuts")).toBe("Alt+Enter");
    expect((screen.getByRole("button", { name: "Stop reply" }) as HTMLButtonElement).disabled).toBe(false);

    await fireEvent.input(composer(), { target: { value: "Focus on the tests" } });
    expect((screen.getByRole("button", { name: "Steer reply" }) as HTMLButtonElement).disabled).toBe(false);
    await fireEvent.keyDown(composer(), { key: "Enter" });

    expect(sentCommands()).toEqual([
      { type: "prompt", mode: "steer", id: expect.any(String), text: "Focus on the tests" },
    ]);
  });

  it("queues on Enter while busy when the agent cannot steer", async () => {
    await openChat({ busy: true, steeringSupported: false });

    expect(composer().placeholder).toBe("Queue a follow-up…");
    // The primary action already queues, so there is no second Queue control.
    expect(screen.queryByRole("button", { name: "Queue" })).toBeNull();
    await fireEvent.input(composer(), { target: { value: "Then update the docs" } });
    expect((screen.getByRole("button", { name: "Queue message" }) as HTMLButtonElement).disabled).toBe(false);
    await fireEvent.keyDown(composer(), { key: "Enter" });

    expect(sentCommands()).toEqual([
      { type: "prompt", mode: "queue", id: expect.any(String), text: "Then update the docs" },
    ]);
  });

  it("queues with Alt+Enter or the Queue button while steering is available", async () => {
    await openChat({ busy: true, steeringSupported: true });

    await fireEvent.input(composer(), { target: { value: "First follow-up" } });
    await fireEvent.keyDown(composer(), { key: "Enter", altKey: true });
    const [first] = sentCommands() as Array<{ id: string }>;
    expect(first).toEqual({ type: "prompt", mode: "queue", id: expect.any(String), text: "First follow-up" });
    expect(composer().value).toBe("");
    expect(screen.getByRole("article", { name: "You" }).textContent).toContain("Sending…");

    // Once queued, the prompt shows in the queue instead of the conversation.
    await push({ busy: true, steeringSupported: true, queue: [{ id: first!.id, text: "First follow-up" }] });
    expect(screen.queryByRole("article", { name: "You" })).toBeNull();

    await fireEvent.input(composer(), { target: { value: "Second follow-up" } });
    await fireEvent.click(screen.getByRole("button", { name: /^Queue/ }));
    expect(sentCommands()[1]).toEqual({
      type: "prompt",
      mode: "queue",
      id: expect.any(String),
      text: "Second follow-up",
    });
  });

  it("empties the composer on Enter and shows the prompt until the agent takes the steer", async () => {
    await openChat({ busy: true, steeringSupported: true });
    await fireEvent.input(composer(), { target: { value: "Focus on the tests" } });
    await fireEvent.keyDown(composer(), { key: "Enter" });

    expect(composer().value).toBe("");
    const { id } = sentCommands()[0] as { id: string };
    const pending = () => screen.getByRole("article", { name: "You" });
    expect(pending().textContent).toContain("Focus on the tests");
    expect(pending().textContent).toContain("Sending…");

    // The next prompt never waits for the first.
    await fireEvent.input(composer(), { target: { value: "And the docs" } });
    expect((screen.getByRole("button", { name: "Steer reply" }) as HTMLButtonElement).disabled).toBe(false);
    await fireEvent.input(composer(), { target: { value: "" } });

    await push({ busy: true, steeringSupported: true, steering: true, steers: [{ id, text: "Focus on the tests" }] });
    expect(pending().textContent).toContain("Steering the reply…");

    await push({
      busy: true,
      steeringSupported: true,
      messages: [{ role: "user", text: "Focus on the tests", submissionId: id }],
    });
    expect(pending().textContent).not.toContain("Steering");
    expect(screen.getAllByRole("article", { name: "You" })).toHaveLength(1);
  });

  it("keeps a refused prompt in the conversation to retry or edit", async () => {
    await openChat({ busy: true });
    await fireEvent.input(composer(), { target: { value: "Keep this text" } });
    await fireEvent.keyDown(composer(), { key: "Enter" });
    expect(composer().value).toBe("");

    const { id } = sentCommands()[0] as { id: string };
    socket.options!.onMessage(
      JSON.stringify({ commandError: "The agent is not accepting prompts.", command: "prompt", id }),
    );
    await tick();

    const refused = screen.getByRole("article", { name: "You" });
    expect(refused.textContent).toContain("Keep this text");
    expect(refused.textContent).toContain("Not sent");
    expect(screen.getByText("The agent is not accepting prompts.")).toBeTruthy();
    expect(screen.queryByRole("alert")).toBeNull();
    await waitFor(() =>
      expect(screen.getAllByRole("status").map((status) => status.textContent)).toContain(
        "Not sent: The agent is not accepting prompts.",
      ),
    );

    await fireEvent.click(screen.getByRole("button", { name: "Retry" }));
    expect(sentCommands()).toEqual([
      { type: "prompt", mode: "queue", id, text: "Keep this text" },
      { type: "prompt", mode: "queue", id, text: "Keep this text" },
    ]);
    expect(screen.getByRole("article", { name: "You" }).textContent).toContain("Sending…");

    socket.options!.onMessage(
      JSON.stringify({ commandError: "The agent is not accepting prompts.", command: "prompt", id }),
    );
    await tick();
    await fireEvent.input(composer(), { target: { value: "Typed since" } });
    await fireEvent.click(screen.getByRole("button", { name: "Edit" }));
    expect(composer().value).toBe("Keep this text\n\nTyped since");
    expect(screen.queryByRole("article", { name: "You" })).toBeNull();
  });

  it("tells screen readers about each refused prompt, even for the same reason", async () => {
    await openChat({ busy: true });
    const refuse = async (text: string) => {
      await fireEvent.input(composer(), { target: { value: text } });
      await fireEvent.keyDown(composer(), { key: "Enter" });
      const { id } = sentCommands().at(-1) as { id: string };
      socket.options!.onMessage(
        JSON.stringify({ commandError: "The agent is not accepting prompts.", command: "prompt", id }),
      );
      await tick();
    };
    await refuse("First");
    const announcement = await waitFor(() => {
      const found = screen
        .getAllByRole("status")
        .find((status) => status.textContent === "Not sent: The agent is not accepting prompts.");
      expect(found).toBeTruthy();
      return found;
    });
    const texts: string[] = [];
    const observer = new MutationObserver(() => texts.push(announcement!.textContent ?? ""));
    observer.observe(announcement!, { childList: true, characterData: true, subtree: true });

    await refuse("Second");
    await waitFor(() => expect(announcement!.textContent).toBe("Not sent: The agent is not accepting prompts."));
    observer.disconnect();

    expect(texts).toContain("");
  });

  describe("a queued prompt the host could not send", () => {
    const state = {
      queuePaused: true,
      queue: [
        { id: "q1", text: "Describe this image", refused: "this agent does not accept image prompts" },
        { id: "q2", text: "Run the full suite" },
      ],
    };

    it("shows in the conversation as not sent, apart from the waiting queue", async () => {
      await openChat(state);

      const refused = screen.getByRole("article", { name: "You" });
      expect(refused.textContent).toContain("Describe this image");
      expect(refused.textContent).toContain("Not sent");
      expect(screen.getByText("this agent does not accept image prompts")).toBeTruthy();
      expect(screen.queryByRole("alert")).toBeNull();
      await waitFor(() =>
        expect(screen.getAllByRole("status").map((status) => status.textContent)).toContain(
          "Not sent: this agent does not accept image prompts",
        ),
      );
      expect(screen.getByRole("button", { name: /1 queued/ })).toBeTruthy();
    });

    it("tells screen readers again when a retry is refused for the same reason", async () => {
      await openChat(state);
      const announcement = await waitFor(() => {
        const found = screen
          .getAllByRole("status")
          .find((status) => status.textContent === "Not sent: this agent does not accept image prompts");
        expect(found).toBeTruthy();
        return found;
      });
      const texts: string[] = [];
      const observer = new MutationObserver(() => texts.push(announcement!.textContent ?? ""));
      observer.observe(announcement!, { childList: true, characterData: true, subtree: true });

      await fireEvent.click(screen.getByRole("button", { name: "Retry" }));
      // The host refused it again before this chat saw the refusal cleared.
      await push({ ...state, messages: [{ role: "assistant", text: "Ready" }] });
      await waitFor(() => expect(texts).toContain(""));
      await waitFor(() => expect(announcement!.textContent).toBe("Not sent: this agent does not accept image prompts"));
      observer.disconnect();

      expect(sentCommands()).toContainEqual({ type: "resume" });
    });

    it("reorders waiting prompts behind it by their place in the whole queue", async () => {
      await openChat({ ...state, queue: [...state.queue, { id: "q3", text: "Update the changelog" }] });
      await fireEvent.click(screen.getByRole("button", { name: /2 queued/ }));

      const moveUp = screen.getAllByRole("button", { name: "Move queued message up" });
      const moveDown = screen.getAllByRole("button", { name: "Move queued message down" });
      await fireEvent.click(moveUp[1]!);
      await fireEvent.click(moveDown[0]!);

      expect(sentCommands()).toEqual([
        { type: "move", id: "q3", index: 1 },
        { type: "move", id: "q2", index: 2 },
      ]);
    });

    it("retries by resuming the queue", async () => {
      await openChat(state);
      await fireEvent.click(screen.getByRole("button", { name: "Retry" }));
      expect(sentCommands()).toEqual([{ type: "resume" }]);
    });

    it("moves to the composer once, when the host takes it off the queue", async () => {
      await openChat(state);
      await fireEvent.input(composer(), { target: { value: "Typed since" } });
      const edit = screen.getByRole("button", { name: "Edit" }) as HTMLButtonElement;
      await fireEvent.click(edit);
      await fireEvent.click(edit);
      expect(composer().value).toBe("Typed since");
      expect(sentCommands()).toEqual([{ type: "unqueue", id: "q1" }]);

      await push({ ...state, queue: [{ id: "q2", text: "Run the full suite" }], withdrawn: ["q1"] });
      expect(composer().value).toBe("Describe this image\n\nTyped since");
    });

    it("asks the host to remove it once when edited while the chat reconnects", async () => {
      await openChat(state);
      socket.options!.onOpen?.();
      await fireEvent.click(screen.getByRole("button", { name: "Edit" }));
      expect(sentCommands()).toEqual([]);

      await push(state);
      expect(sentCommands()).toEqual([{ type: "unqueue", id: "q1" }]);
      await push({ ...state, queue: [{ id: "q2", text: "Run the full suite" }], withdrawn: ["q1"] });
      expect(composer().value).toBe("Describe this image");
    });

    it("keeps the chat held as a pending removal becomes a draft across a reconnect", async () => {
      const onHoldingChange = vi.fn();
      await openChat(state, { onHoldingChange });
      expect(onHoldingChange).toHaveBeenLastCalledWith(false);
      await fireEvent.click(screen.getByRole("button", { name: "Edit" }));
      expect(onHoldingChange).toHaveBeenLastCalledWith(true);

      socket.options!.onOpen?.();
      await push({ ...state, queue: [{ id: "q2", text: "Run the full suite" }], withdrawn: ["q1"] });
      expect(composer().value).toBe("Describe this image");
      expect(onHoldingChange).toHaveBeenLastCalledWith(true);
    });

    // Its message can be outside the transcript the chat loaded, so only the
    // owner's list of removed prompts says the removal worked.
    it("stays out of the composer when it leaves the queue without being removed", async () => {
      await openChat(state);
      await fireEvent.click(screen.getByRole("button", { name: "Edit" }));
      await push({ ...state, queue: [{ id: "q2", text: "Run the full suite" }] });

      expect(composer().value).toBe("");
    });

    it("stays out of the composer when the host refuses to remove it", async () => {
      await openChat(state);
      await fireEvent.click(screen.getByRole("button", { name: "Edit" }));
      socket.options!.onMessage(
        JSON.stringify({ commandError: "message is already being sent", command: "unqueue", id: "q1" }),
      );
      await tick();
      await push({ ...state, queue: [{ id: "q2", text: "Run the full suite" }] });

      expect(composer().value).toBe("");
      expect(screen.getByRole("alert").textContent).toContain("message is already being sent");
    });
  });

  it("keeps a prompt sending when an unrelated command fails", async () => {
    await openChat({ busy: true });
    await fireEvent.input(composer(), { target: { value: "Keep this text" } });
    await fireEvent.keyDown(composer(), { key: "Enter" });

    for (const failed of [
      { command: "history", id: "" },
      { command: "config", id: "" },
      { command: "prompt", id: "another-submission" },
    ]) {
      socket.options!.onMessage(JSON.stringify({ commandError: "Something else failed.", ...failed }));
      await tick();
    }

    expect(screen.getByRole("alert").textContent).toContain("Something else failed.");
    expect(screen.getByRole("article", { name: "You" }).textContent).toContain("Sending…");
    expect(sentCommands().filter((command) => (command as { type: string }).type === "prompt")).toHaveLength(1);
  });

  it("lists queued prompts and removes one with unqueue", async () => {
    await openChat({
      busy: true,
      queue: [
        { id: "q1", text: "Run the full suite" },
        { id: "q2", text: "Summarize the diff" },
      ],
    });

    // The queue is one quiet chip until opened.
    const chip = screen.getByRole("button", { name: /2 queued/ });
    expect(chip.getAttribute("aria-expanded")).toBe("false");
    expect(screen.queryByRole("list", { name: "Queued messages" })).toBeNull();
    expect(screen.queryByRole("button", { name: "Resume queue" })).toBeNull();

    await fireEvent.click(chip);
    const list = screen.getByRole("list", { name: "Queued messages" });
    expect(
      within(list)
        .getAllByRole("listitem")
        .map((item) => item.textContent?.trim()),
    ).toEqual(["Run the full suite", "Summarize the diff"]);
    expect(within(list).getByText("Run the full suite").getAttribute("title")).toBe("Run the full suite");

    await fireEvent.click(within(list).getAllByRole("button", { name: "Remove queued message" })[0]!);
    expect(sentCommands()).toEqual([{ type: "unqueue", id: "q1" }]);
  });

  it("names a coordinator's queued prompts and lets a person move theirs ahead", async () => {
    await openChat({
      busy: true,
      queue: [
        { id: "c1", text: "Refactor the parser", sender: { kind: "coordinator", name: "planner" } },
        { id: "u1", text: "Fix the typo first", sender: { kind: "user" } },
      ],
    });
    await fireEvent.click(screen.getByRole("button", { name: /2 queued/ }));
    const list = screen.getByRole("list", { name: "Queued messages" });
    const [coordinatorRow, personRow] = within(list).getAllByRole("listitem");
    expect(coordinatorRow!.textContent).toContain("Coordinator planner");
    expect(personRow!.textContent).not.toContain("Coordinator");

    const up = within(list).getAllByRole("button", { name: "Move queued message up" });
    const down = within(list).getAllByRole("button", { name: "Move queued message down" });
    expect((up[0] as HTMLButtonElement).disabled).toBe(true);
    expect((down[1] as HTMLButtonElement).disabled).toBe(true);
    await fireEvent.click(up[1]!);
    expect(sentCommands()).toEqual([{ type: "move", id: "u1", index: 0 }]);
  });

  it("shows a paused queue with Resume, and hides the section when the queue is empty", async () => {
    await openChat({ queuePaused: true, queue: [{ id: "q1", text: "Run the full suite" }] });

    expect(screen.getByRole("button", { name: /1 queued\s*·\s*paused/ })).toBeTruthy();
    await fireEvent.click(screen.getByRole("button", { name: "Resume queue" }));
    expect(sentCommands()).toEqual([{ type: "resume" }]);

    await push({ queue: [] });
    expect(screen.queryByRole("button", { name: /queued/ })).toBeNull();
    expect(screen.queryByRole("button", { name: "Resume queue" })).toBeNull();
  });
});

describe("ACPWorkspace sub-agents", () => {
  const tool = (fields: Record<string, unknown>) => ({ role: "tool", text: "", ...fields });
  const messages = [
    { role: "user", text: "Split the work" },
    tool({ text: "Explore repository", toolCallId: "s1", status: "in_progress", subagent: true }),
    tool({ text: "Read file", toolCallId: "c1", status: "completed", parentToolCallId: "s1" }),
    tool({ text: "Search code", toolCallId: "c2", status: "in_progress", parentToolCallId: "s1" }),
    tool({ text: "Write tests", toolCallId: "s2", status: "pending", subagent: true }),
    tool({ text: "Earlier helper", toolCallId: "s3", status: "completed", subagent: true }),
  ];

  it("shows running sub-agents with their child tool counts and hides once all finish", async () => {
    await openChat({ busy: true, messages });

    await fireEvent.click(screen.getByRole("button", { name: /2 sub-agents running/ }));
    const list = screen.getByRole("list", { name: "Running sub-agents" });
    expect(
      within(list)
        .getAllByRole("listitem")
        .map((item) => item.textContent),
    ).toEqual(["Explore repository 2 tool calls", "Write tests 0 tool calls"]);

    await push({
      messages: messages.map((message) => ("status" in message ? { ...message, status: "completed" } : message)),
    });
    expect(screen.queryByRole("button", { name: /sub-agents? running/ })).toBeNull();
    expect(screen.queryByRole("list", { name: "Running sub-agents" })).toBeNull();
  });

  it("marks sub-agent tool calls in the transcript", async () => {
    await openChat({ messages });

    const chip = screen.getByRole("button", { name: /5 tools · 3 sub-agents/ });
    await fireEvent.click(chip);
    const list = document.getElementById(chip.getAttribute("aria-controls")!)!;
    const explore = within(list)
      .getByText(/Explore repository/)
      .closest("li")!;
    expect(explore.textContent).toContain("Sub-agent · 2 tool calls");
    const readFile = within(list)
      .getByText(/Read file/)
      .closest("li")!;
    expect(readFile.textContent).not.toContain("Sub-agent");
  });
});

describe("ACPWorkspace chat status and transcript", () => {
  function statusText(): string {
    const composer = screen.getByRole("textbox", { name: "Message agent" }).closest("form")!;
    return within(composer).getByRole("status").textContent.trim();
  }

  it("reads Connecting agent until the socket opens", async () => {
    render(ACPWorkspace, {
      context: new Map([[STORES_KEY, { settings }]]),
      props: { websocketPath: "/ws/chat" },
    });
    await tick();
    expect(statusText()).toBe("Connecting agent…");
  });

  describe("before the chat's first state arrives", () => {
    const conversation = () => screen.getByRole("log", { name: "Conversation" });

    it("shows it loading in the conversation instead of a disconnected agent", async () => {
      render(ACPWorkspace, {
        context: new Map([[STORES_KEY, { settings }]]),
        props: { websocketPath: "/ws/chat", status: "running" },
      });
      await waitFor(() => expect(socket.options).toBeDefined());
      expect(conversation().textContent).toContain("Connecting agent…");

      socket.options!.onOpen?.();
      await tick();
      expect(statusText()).toBe("Loading chat…");
      expect(conversation().textContent).toContain("Loading chat…");
      expect(screen.queryByText("Agent disconnected")).toBeNull();

      await push({ messages: [{ role: "assistant", text: "Saved answer" }] });
      expect(conversation().textContent).not.toContain("Loading chat…");
      expect(screen.getByText("Saved answer")).toBeTruthy();
    });

    it("names the chat in its connection traces", async () => {
      render(ACPWorkspace, {
        context: new Map([[STORES_KEY, { settings }]]),
        props: { websocketPath: "/ws/chat", sessionKey: "ws-1//ws-1%3Achat/2026" },
      });
      await waitFor(() => expect(socket.options).toBeDefined());
      expect(socket.options!.ready?.attributes).toEqual({ "acp.session_key": "ws-1//ws-1%3Achat/2026" });
    });

    it("turns a socket that never sends it into an error with Retry", async () => {
      render(ACPWorkspace, {
        context: new Map([[STORES_KEY, { settings }]]),
        props: { websocketPath: "/ws/chat", status: "running" },
      });
      await waitFor(() => expect(socket.options).toBeDefined());
      socket.options!.onOpen?.();
      socket.options!.ready!.onTimeout();
      socket.options!.onDisconnected?.();
      await tick();

      expect(screen.getByRole("alert").textContent).toContain("The chat did not load.");
      expect(conversation().textContent).not.toContain("Loading chat…");
      const stale = socket.options;
      await fireEvent.click(screen.getByRole("button", { name: "Retry" }));
      await waitFor(() => expect(socket.options).not.toBe(stale));
      expect(screen.queryByRole("alert")).toBeNull();
      socket.options!.onOpen?.();
      await push({ messages: [{ role: "assistant", text: "Saved answer" }] });
      expect(screen.getByText("Saved answer")).toBeTruthy();
    });

    it("offers Retry beside the loaded transcript when a reconnect never sends it", async () => {
      await openChat({ messages: [{ role: "assistant", text: "Saved answer" }] });
      socket.options!.onDisconnected?.();
      socket.options!.onOpen?.();
      socket.options!.ready!.onTimeout();
      socket.options!.onDisconnected?.();
      await tick();

      expect(screen.getByRole("alert").textContent).toContain("The chat did not load.");
      expect(screen.getByRole("button", { name: "Retry" })).toBeTruthy();

      // Pasting clears composer errors; it must not take the way back with it.
      const input = screen.getByRole("textbox", { name: "Message agent" });
      const file = new File(["clipboard image"], "screenshot.png", { type: "image/png" });
      await fireEvent.paste(input, { clipboardData: { files: [file] } });
      await waitFor(() => expect(screen.getByRole("img", { name: "screenshot.png" })).toBeTruthy());
      expect(screen.getByRole("alert").textContent).toContain("The chat did not load.");
      expect(screen.getByRole("button", { name: "Retry" })).toBeTruthy();
    });

    it("waits for a state frame, not just any reply, before it counts as loaded", async () => {
      render(ACPWorkspace, {
        context: new Map([[STORES_KEY, { settings }]]),
        props: { websocketPath: "/ws/chat", status: "running" },
      });
      await waitFor(() => expect(socket.options).toBeDefined());
      socket.options!.onOpen?.();
      socket.options!.onMessage(JSON.stringify({ commandError: "nothing to stop", command: "cancel", id: "c1" }));
      expect(socket.options!.ready!.isReady()).toBe(false);
      await push({});
      expect(socket.options!.ready!.isReady()).toBe(true);
    });
  });

  it("loads a stopped chat's transcript without offering a fresh start", async () => {
    render(ACPWorkspace, {
      context: new Map([[STORES_KEY, { settings }]]),
      props: { websocketPath: "/ws/chat", status: "parked" },
    });
    await waitFor(() => expect(socket.options).toBeDefined());
    expect(statusText()).toBe("Loading chat…");
    expect(screen.queryByText("Send a message to start working in this workspace.")).toBeNull();

    socket.options!.onOpen?.();
    await tick();
    expect(statusText()).toBe("Loading chat…");
    expect(screen.queryByText("Send a message to start working in this workspace.")).toBeNull();

    await push({ connected: false, dormant: true, messages: [{ role: "assistant", text: "Saved answer" }] });
    expect(screen.getByText("Saved answer")).toBeTruthy();
    expect(screen.queryByText("Send a message to start working in this workspace.")).toBeNull();
  });

  it("offers a fresh start only once an empty chat has loaded", async () => {
    render(ACPWorkspace, {
      context: new Map([[STORES_KEY, { settings }]]),
      props: { websocketPath: "/ws/chat", status: "running" },
    });
    await waitFor(() => expect(socket.options).toBeDefined());
    socket.options!.onOpen?.();
    await tick();
    expect(screen.queryByText("Send a message to start working in this workspace.")).toBeNull();

    await push({});
    expect(screen.getByText("Send a message to start working in this workspace.")).toBeTruthy();
  });

  it("takes no input for an agent running in a terminal Forge cannot type into", async () => {
    await openChat(
      {
        connected: false,
        dormant: true,
        externalReadOnly: true,
        busy: true,
        messages: [{ role: "assistant", text: "Working on it" }],
      },
      { status: "parked" },
    );
    expect(screen.getByText("Working on it")).toBeTruthy();
    const composer = screen.getByRole("textbox", { name: "Message agent" }) as HTMLTextAreaElement;
    expect(composer.disabled).toBe(true);
    expect(composer.placeholder).toBe("Running in another terminal");
    expect(screen.queryByRole("button", { name: "Stop reply" })).toBeNull();
  });

  it("says when an agent running outside Forge waits for an answer in its terminal", async () => {
    await openChat(
      {
        connected: false,
        dormant: true,
        busy: true,
        externalAwaitingInput: true,
        messages: [{ role: "assistant", text: "May I run the tests?" }],
      },
      { status: "parked" },
    );
    expect(screen.getByText("Needs your answer in the terminal")).toBeTruthy();
    expect(screen.queryByText("Replying…")).toBeNull();
  });

  it("sends input and stops a replying agent mirrored from a Herdr pane", async () => {
    await openChat(
      { connected: false, dormant: true, busy: true, messages: [{ role: "assistant", text: "Working on it" }] },
      { status: "parked" },
    );
    expect(document.querySelector(".turn-spinner svg, .turn-spinner [role=status]")).toBeTruthy();
    const composer = screen.getByRole("textbox", { name: "Message agent" }) as HTMLTextAreaElement;
    expect(composer.disabled).toBe(false);
    await fireEvent.click(screen.getByRole("button", { name: "Stop reply" }));
    await fireEvent.input(composer, { target: { value: "Also check logout" } });
    await fireEvent.keyDown(composer, { key: "Enter" });
    expect(sentCommands()).toEqual([
      { type: "cancel" },
      { type: "prompt", mode: "queue", id: expect.any(String), text: "Also check logout" },
    ]);
  });

  it("opens a chat whose agent is not running and starts it with the next message", async () => {
    const onExit = vi.fn();
    await openChat(
      { connected: false, dormant: true, messages: [{ role: "assistant", text: "Saved answer" }] },
      { status: "parked", onExit },
    );
    expect(socket.options!.initialStatus).toBe("running");
    expect(statusText()).toBe("");
    expect(screen.getByText("Saved answer")).toBeTruthy();
    expect(onExit).not.toHaveBeenCalled();

    const composer = screen.getByRole("textbox", { name: "Message agent" }) as HTMLTextAreaElement;
    expect(composer.disabled).toBe(false);
    await fireEvent.input(composer, { target: { value: "Carry on" } });
    await fireEvent.keyDown(composer, { key: "Enter" });
    expect(sentCommands()).toEqual([{ type: "prompt", mode: "send", id: expect.any(String), text: "Carry on" }]);

    await push({
      connected: false,
      dormant: true,
      starting: true,
      messages: [{ role: "assistant", text: "Saved answer" }],
    });
    expect(statusText()).toBe("Starting Agent…");
    // The prompt waits in the conversation until the started agent takes it.
    expect(screen.getByText("Carry on")).toBeTruthy();
    expect(onExit).not.toHaveBeenCalled();
  });

  it("keeps the connection to a chat whose agent is not running", async () => {
    await openChat({}, { status: "parked" });
    const frame = JSON.stringify(
      fixtureState({ ...baseState, connected: false, dormant: true, messageOffset: 0, messageCount: 0 }),
    );
    expect(socket.options!.onMessage(frame)).toBe("continue");
    const exited = JSON.stringify(fixtureState({ ...baseState, connected: false, messageOffset: 0, messageCount: 0 }));
    expect(socket.options!.onMessage(exited)).toBe("stop");
  });

  it("hides Guardian assessment tool calls from the transcript", async () => {
    await openChat({
      messages: [
        { role: "tool", text: "Guardian review", toolCallId: "guardian_assessment:1", status: "completed" },
        { role: "tool", text: "Read file", toolCallId: "t1", status: "completed" },
      ],
    });

    await fireEvent.click(screen.getByRole("button", { name: /^1 tool/ }));
    expect(screen.getByText("Read file")).toBeTruthy();
    expect(screen.queryByText("Guardian review")).toBeNull();
  });

  it("treats a tool call without a status as pending", async () => {
    await openChat({ messages: [{ role: "tool", text: "Run tests", toolCallId: "t1" }] });

    const chip = screen.getByRole("button", { name: /1 tool · running/ });
    await fireEvent.click(chip);
    expect(screen.getByText("Run tests").closest("li")?.textContent).toContain("pending");
  });

  it("shows a shell command in code with its status on the icon", async () => {
    await openChat({
      messages: [
        {
          role: "tool",
          text: "git status --short",
          toolCallId: "t1",
          status: "failed",
          kind: "execute",
          createdAt: "2026-09-28T21:09:00Z",
        },
        { role: "tool", text: "Read parser.go", toolCallId: "t2", status: "completed", kind: "read" },
      ],
    });
    await fireEvent.click(screen.getByRole("button", { name: /^2 tools/ }));

    const command = screen.getByRole("button", { name: /^failed git status --short$/ });
    expect(command.querySelector("code")?.textContent).toBe("git status --short");
    expect(command.querySelector("[title]")?.getAttribute("title")).toMatch(/2026/);
    const read = screen.getByRole("button", { name: /^completed Read parser\.go$/ });
    expect(read.querySelector("code")?.textContent).toBe("parser.go");
  });

  it("reads Stopping and disables Stop until the turn ends", async () => {
    await openChat({ busy: true });
    expect(statusText()).toBe("Replying…");
    expect((screen.getByRole("button", { name: "Stop reply" }) as HTMLButtonElement).disabled).toBe(false);

    await push({ busy: true, stopping: true });
    expect(statusText()).toBe("Stopping…");
    expect((screen.getByRole("button", { name: "Stop reply" }) as HTMLButtonElement).disabled).toBe(true);

    await push({});
    expect(statusText()).toBe("");
    expect(screen.queryByRole("button", { name: "Stop reply" })).toBeNull();
  });

  it("announces work outside a turn without blocking the next prompt", async () => {
    await openChat({ background: true });
    expect(statusText()).toBe("Working in the background");
    expect(screen.queryByRole("button", { name: "Stop reply" })).toBeNull();
    expect(screen.getByRole("button", { name: "Send" })).toBeTruthy();

    // A turn the agent started itself can be stopped.
    await push({ background: true, agentTurn: true });
    expect(screen.getByRole("button", { name: "Send" })).toBeTruthy();
    await fireEvent.click(screen.getByRole("button", { name: "Stop reply" }));
    expect(sentCommands()).toEqual([{ type: "cancel" }]);

    await push({});
    expect(statusText()).toBe("");
    expect(screen.queryByRole("button", { name: "Stop reply" })).toBeNull();
  });

  it("reads Needs your answer while a permission or elicitation is pending", async () => {
    await openChat({
      busy: true,
      permissions: [
        { id: "p1", title: "Run a command", options: [{ optionId: "allow", name: "Allow", kind: "allow_once" }] },
      ],
    });
    expect(statusText()).toBe("Needs your answer");

    await push({
      busy: true,
      elicitations: [{ id: "e1", message: "Pick one", schema: { properties: {} } }],
    });
    expect(statusText()).toBe("Needs your answer");

    await push({ busy: true });
    expect(statusText()).toBe("Replying…");
  });

  it("asks the host to dismiss an error without sending a prompt", async () => {
    await openChat({ error: "Tool call interrupted", errorCode: -32603, errorData: "Details" });
    await fireEvent.click(screen.getByRole("button", { name: "Dismiss error" }));
    expect(sentCommands()).toEqual([{ type: "dismiss_error" }]);
    await push({});
    expect(screen.queryByRole("alert")).toBeNull();
    await push({ error: "Another tool call failed" });
    expect(screen.getByRole("alert").textContent).toContain("Another tool call failed");
  });

  it("offers to restart an agent that died, and hides the reason while it starts", async () => {
    const crash = {
      connected: false,
      dormant: true,
      agentExit: "The agent exited unexpectedly (exit status 134).",
      agentExitOutput: "fatal: out of memory",
    };
    await openChat(crash);
    expect(screen.getByRole("alert").textContent).toContain("exit status 134");
    expect(screen.getByRole("alert").textContent).toContain("fatal: out of memory");
    expect(screen.queryByRole("button", { name: "Dismiss error" })).toBeNull();
    await fireEvent.click(screen.getByRole("button", { name: "Restart agent" }));
    expect(sentCommands()).toEqual([{ type: "start" }]);
    socket.options!.onMessage(JSON.stringify({ commandError: "agent binary not found", command: "start", id: "" }));
    await waitFor(() => expect(screen.queryByText("agent binary not found")).not.toBeNull());

    await fireEvent.click(screen.getByRole("button", { name: "Restart agent" }));
    expect(screen.queryByText("agent binary not found")).toBeNull();

    await push({ ...crash, starting: true });
    expect(screen.queryByRole("alert")).toBeNull();
  });

  it("asks the host to reload a running agent, and settles on the next connection", async () => {
    await openChat({});
    await fireEvent.click(screen.getByRole("button", { name: "Reload agent" }));
    expect(sentCommands()).toEqual([{ type: "reload" }]);
    expect(statusText()).toBe("Reloading agent…");
    // A reconnect that finds the agent running, such as after a lost request, allows another.
    socket.options!.onOpen?.();
    await push({});
    expect(statusText()).toBe("");
    expect((screen.getByRole("button", { name: "Reload agent" }) as HTMLButtonElement).disabled).toBe(false);
  });

  it("asks the host to reload an agent that is not running", async () => {
    await openChat({ connected: false, dormant: true });
    await fireEvent.click(screen.getByRole("button", { name: "Reload agent" }));
    expect(sentCommands()).toEqual([{ type: "reload" }]);
    await push({ connected: false, dormant: true, starting: true });
    expect(statusText()).toContain("Starting");
  });

  it("does not reload over a message that was not sent, or take one while reloading", async () => {
    await openChat({});
    const reload = () => screen.getByRole("button", { name: "Reload agent" }) as HTMLButtonElement;
    await fireEvent.input(composerBox()!, { target: { value: "Keep me" } });
    await fireEvent.keyDown(composerBox()!, { key: "Enter" });
    const { id } = sentCommands()[0] as { id: string };
    socket.options!.onMessage(JSON.stringify({ commandError: "Images are not supported.", command: "prompt", id }));
    await waitFor(() => expect(screen.queryByText("Images are not supported.")).not.toBeNull());
    expect(reload().disabled).toBe(true);

    socket.options!.onMessage(JSON.stringify({ accepted: { command: "prompt", id } }));
    await waitFor(() => expect(reload().disabled).toBe(false));
    await fireEvent.click(reload());
    expect(composerBox()!.disabled).toBe(true);
  });

  it("shows why a reload was refused and allows another", async () => {
    await openChat({});
    await fireEvent.click(screen.getByRole("button", { name: "Reload agent" }));
    socket.options!.onMessage(
      JSON.stringify({ commandError: "the agent is still working", command: "reload", id: "" }),
    );
    await waitFor(() => expect(screen.queryByText("the agent is still working")).not.toBeNull());
    expect((screen.getByRole("button", { name: "Reload agent" }) as HTMLButtonElement).disabled).toBe(false);
    await push({ busy: true });
    expect(screen.queryByRole("button", { name: "Reload agent" })).toBeNull();
  });

  it("disables queue and retry actions on a chat that cannot restart", async () => {
    await openChat({ busy: true });
    await fireEvent.input(screen.getByRole("textbox"), { target: { value: "Never delivered" } });
    await fireEvent.keyDown(screen.getByRole("textbox"), { key: "Enter" });
    const { id } = sentCommands()[0] as { id: string };
    socket.options!.onMessage(
      JSON.stringify({ commandError: "The agent is not accepting prompts.", command: "prompt", id }),
    );
    await push({
      connected: false,
      dormant: true,
      agentExit: "The agent exited unexpectedly.",
      agentNoRestart: true,
      supervision: { supervisor: "coordinator", generation: 1, takenOver: false, changedAt: "2026-10-09T12:00:00Z" },
      queuePaused: true,
      queue: [
        { id: "q1", text: "Describe this image", refused: "this agent does not accept image prompts" },
        { id: "q2", text: "Run the full suite" },
      ],
    });
    const disabled = (button: HTMLElement) => (button as HTMLButtonElement).disabled;

    expect(screen.getByRole("alert").textContent).toContain("can't be restarted");
    expect(screen.queryByRole("button", { name: "Restart agent" })).toBeNull();
    expect(screen.getByRole<HTMLTextAreaElement>("textbox").disabled).toBe(true);
    expect(screen.getByRole<HTMLButtonElement>("button", { name: "End supervision" }).disabled).toBe(true);
    expect(screen.getAllByRole("button", { name: "Retry" }).map(disabled)).toEqual([true, true]);
    // The unsent prompt's Edit stays, so its text can still be copied out.
    expect(screen.getAllByRole("button", { name: "Edit" }).map(disabled)).toEqual([true, false]);
    expect(disabled(screen.getByRole("button", { name: "Resume queue" }))).toBe(true);
    await fireEvent.click(screen.getByRole("button", { name: /1 queued/ }));
    expect(disabled(screen.getByRole("button", { name: "Remove queued message" }))).toBe(true);
  });

  it("shows JSON-RPC error codes and data", async () => {
    await openChat({ error: "Internal error", errorCode: -32603, errorData: '{\n  "detail": "boom"\n}' });

    const alert = screen.getByRole("alert");
    expect(alert.querySelector("p")?.textContent).toBe("Internal error ACP -32603");
    expect(alert.querySelector("pre")?.textContent).toBe('{\n  "detail": "boom"\n}');

    await push({ error: "Agent exited" });
    expect(screen.getByRole("alert").querySelector("p")?.textContent).toBe("Agent exited");
    expect(screen.getByRole("alert").querySelector("pre")).toBeNull();
  });

  it("shows a degraded start as a composer icon, not an error", async () => {
    const notices = [
      "This agent does not accept HTTP MCP servers, so Forge tools are unavailable in its chats.",
      "This agent cannot reload its previous session, so it continues in a new session without that context.",
    ];
    await openChat({ notices });

    expect(screen.queryByRole("alert")).toBeNull();
    expect(screen.queryByText(notices[0]!)).toBeNull();
    expect(statusText()).toBe("");
    const icon = screen.getByRole("img", { name: notices.join(" ") });
    await fireEvent.focusIn(icon);
    const lines = [...screen.getByRole("tooltip").querySelectorAll("p")].map((line) => line.textContent);
    expect(lines).toEqual(notices);

    await push({});
    expect(screen.queryByRole("img", { name: notices.join(" ") })).toBeNull();
  });

  it("keeps the log quiet and announces only the finished reply", async () => {
    await openChat({
      busy: true,
      messages: [
        { role: "user", text: "Explain the change" },
        { role: "assistant", text: "The first paragraph" },
      ],
    });
    const log = screen.getByRole("log", { name: "Conversation" });
    expect(log.getAttribute("aria-live")).toBe("off");
    const announcer = document.querySelector('[aria-live="polite"][aria-atomic="true"]')!;
    expect(announcer.textContent).toBe("");

    await push({
      messages: [
        { role: "user", text: "Explain the change" },
        { role: "assistant", text: "The first paragraph" },
        { role: "assistant", text: "The final answer" },
      ],
    });
    expect(announcer.textContent).toBe("The final answer");
  });
});

describe("ACPWorkspace message links", () => {
  it("points pull request links on a configured host at Forge and keeps other links external", async () => {
    settings.setConfiguredRepos([
      {
        provider: "github",
        platform_host: "git.example.com",
        owner: "team",
        name: "app",
        repo_path: "team/app",
        is_glob: false,
        issue_pr_references: false,
        matched_repo_count: 1,
        hidden_from_ui: false,
      },
    ]);
    await openChat({
      messages: [
        {
          role: "assistant",
          text: "See [the fix](https://git.example.com/other/service/pull/5) and [the notes](https://example.com/notes).",
        },
      ],
    });

    const article = screen.getByRole("article", { name: "Assistant" });
    const fix = await within(article).findByRole("link", { name: "the fix" });
    expect(fix.getAttribute("href")).toBe("/host/git.example.com/pulls/github/other/service/5");
    expect(fix.hasAttribute("target")).toBe(false);
    expect(fix.getAttribute("title")).toBe("https://git.example.com/other/service/pull/5");
    const notes = within(article).getByRole("link", { name: "the notes" });
    expect(notes.getAttribute("href")).toBe("https://example.com/notes");
    expect(notes.getAttribute("target")).toBe("_blank");
  });
});

describe("ACPWorkspace message gutter", () => {
  const createdAt = "2026-09-28T21:10:00Z";

  it("drops the per-message footer for a time and copy gutter", async () => {
    const writeText = vi.fn(async () => undefined);
    vi.stubGlobal("navigator", { ...navigator, clipboard: { writeText } });
    await openChat({ messages: [{ role: "assistant", text: "The change is ready.", createdAt }] });

    const article = screen.getByRole("article", { name: "Assistant" });
    expect(within(article).queryByText("Agent")).toBeNull();
    const time = article.querySelector("time")!;
    expect(time.getAttribute("datetime")).toBe(createdAt);
    const { date, time: clock } = localChatTimestamp(new Date(createdAt));
    expect(date).toBeDefined();
    expect(time.textContent).toBe(`${date} ${clock}`);

    await fireEvent.click(within(article).getByRole("button", { name: "Copy message" }));
    await waitFor(() => expect(writeText).toHaveBeenCalledWith("The change is ready."));
  });

  it("shows only the time for a message sent today", async () => {
    const today = new Date().toISOString();
    await openChat({ messages: [{ role: "assistant", text: "Done.", createdAt: today }] });

    const time = screen.getByRole("article", { name: "Assistant" }).querySelector("time")!;
    expect(time.textContent).toBe(
      new Date(today).toLocaleTimeString(undefined, { hour: "numeric", minute: "2-digit" }),
    );
  });
});

describe("ACPWorkspace rich content", () => {
  const assistant = (content: Record<string, unknown>, text = "") => ({ role: "assistant", text, content });

  it("groups interleaved tools and thoughts while keeping replies outside", async () => {
    const messages = [
      { role: "user", text: "Pick one" },
      { role: "thought", text: "Weighing the two approaches" },
      {
        role: "tool",
        text: "Read options",
        toolCallId: "read",
        status: "completed",
        rawInput: JSON.stringify({ path: "options.txt" }),
      },
      { role: "thought", text: "Checking the result" },
      { role: "tool", text: "Check options", toolCallId: "check", status: "in_progress" },
    ];
    await openChat({ busy: true, messages });
    const group = screen.getByRole("button", { name: /2 tools · 2 thoughts · running/ });
    expect(group.getAttribute("aria-expanded")).toBe("false");
    expect(screen.queryByRole("button", { name: "Thinking" })).toBeNull();
    expect(screen.queryByText("Weighing the two approaches")).toBeNull();

    await fireEvent.click(group);
    const list = document.getElementById(group.getAttribute("aria-controls")!)!;
    expect([...list.children].map((row) => row.textContent)).toEqual([
      expect.stringContaining("Thinking"),
      expect.stringContaining("Read options"),
      expect.stringContaining("Thinking"),
      expect.stringContaining("Check options"),
    ]);
    await fireEvent.click(screen.getAllByRole("button", { name: "Thinking" })[0]!);
    expect(await screen.findByText("Weighing the two approaches")).toBeTruthy();
    await fireEvent.click(screen.getByRole("button", { name: /Read options/ }));
    expect(await screen.findByText(/options.txt/)).toBeTruthy();

    await push({ busy: false, messages: [...messages, { role: "assistant", text: "The first." }] });
    expect(group.getAttribute("aria-expanded")).toBe("true");
    expect(screen.getByRole("article", { name: "Assistant" })).toBeTruthy();
    await fireEvent.click(group);
    expect(screen.queryByText("Weighing the two approaches")).toBeNull();
    expect(screen.getByRole("article", { name: "Assistant" })).toBeTruthy();
  });

  it("offers copy on a grouped thought only once it stops streaming", async () => {
    const messages = [
      { role: "thought", text: "Settled plan" },
      { role: "tool", text: "Read options", toolCallId: "read", status: "completed" },
      { role: "thought", text: "Still weighing" },
    ];
    await openChat({ busy: true, messages });
    await fireEvent.click(screen.getByRole("button", { name: /1 tool · 2 thoughts/ }));
    const [settled, live] = screen.getAllByRole("button", { name: "Thinking" });
    await fireEvent.click(settled!);
    await fireEvent.click(live!);
    const [settledArticle, liveArticle] = screen.getAllByRole("article", { name: "Assistant thinking" });
    expect(within(settledArticle!).getByRole("button", { name: "Copy message" })).toBeTruthy();
    expect(within(liveArticle!).queryByRole("button", { name: "Copy message" })).toBeNull();

    await push({ busy: false, messages });
    expect(within(liveArticle!).getByRole("button", { name: "Copy message" })).toBeTruthy();
  });

  it("starts a thought-only group collapsed", async () => {
    await openChat({ messages: [{ role: "thought", text: "Done thinking" }] });
    expect(screen.getByRole("button", { name: "1 thought" }).getAttribute("aria-expanded")).toBe("false");
  });

  it("shows tool images without expanding tools and keeps one preview when details open", async () => {
    await openChat({
      messages: [
        {
          role: "tool",
          text: "Generate screenshots",
          toolCallId: "images",
          status: "completed",
          toolContent: [
            { type: "content", content: { type: "text", text: "Captured two panels" } },
            {
              type: "content",
              content: { type: "image", mimeType: "image/png", data: "iVBORw0KGgo=", title: "Settings" },
            },
            {
              type: "content",
              content: { type: "resource", mimeType: "image/png", data: "iVBORw0KGgo=", name: "Permissions" },
            },
          ],
        },
      ],
    });

    expect(screen.getAllByRole("img").map((image) => image.getAttribute("alt"))).toEqual(["Settings", "Permissions"]);
    expect(screen.queryByText("Captured two panels")).toBeNull();
    await fireEvent.click(screen.getByRole("button", { name: "1 tool" }));
    await fireEvent.click(screen.getByRole("button", { name: /Generate screenshots/ }));
    expect(screen.getByText("Captured two panels")).toBeTruthy();
    expect(screen.getAllByRole("img")).toHaveLength(2);
    await fireEvent.click(screen.getByRole("button", { name: /Open image in expanded view: Settings/ }));
    expect(await screen.findByRole("dialog", { name: "Settings" })).toBeTruthy();
  });

  it.each(["data:image/png;base64,iVBORw0KGgo=", "https://example.com/panel.png"])(
    "renders Markdown image %s in assistant messages",
    async (src) => {
      await openChat({
        messages: [{ role: "assistant", text: `![Panel screenshot](${src})` }],
      });
      const image = await screen.findByRole("img", { name: "Panel screenshot" });
      expect(image.getAttribute("src")).toBe(src);
    },
  );

  it("renders host-resolved local Markdown media while keeping copied text clean", async () => {
    const writeText = vi.fn(async () => undefined);
    Object.defineProperty(navigator, "clipboard", { configurable: true, value: { writeText } });
    const markdown = [
      "![Panel preview](/tmp/panel.png)",
      "![File URI preview](file:///tmp/panel.png)",
      "![Spaced preview](</tmp/my shot.png>)",
      "![Demo clip](/tmp/demo.mp4)",
      "![Voice note](/tmp/note.wav)",
      "![Unsafe media](/tmp/bad.html)",
    ].join("\n\n");
    await openChat({
      messages: [
        {
          role: "assistant",
          text: markdown,
          inlineMedia: {
            "/tmp/panel.png": { type: "image", mimeType: "image/png", data: "iVBORw0KGgo=" },
            "file:///tmp/panel.png": { type: "image", mimeType: "image/png", data: "iVBORw0KGgo=" },
            "/tmp/my shot.png": { type: "image", mimeType: "image/png", data: "iVBORw0KGgo=" },
            "/tmp/demo.mp4": { type: "resource", mimeType: "video/mp4", data: "AAAAIGZ0eXA=", name: "demo.mp4" },
            "/tmp/note.wav": { type: "audio", mimeType: "audio/wav", data: "UklGRg==", name: "note.wav" },
            "/tmp/bad.html": { type: "image", mimeType: "text/html", data: "PGI+" },
          },
        },
      ],
    });

    for (const alt of ["Panel preview", "File URI preview", "Spaced preview"]) {
      const image = await screen.findByRole("img", { name: alt });
      expect(image.getAttribute("src")).toBe("data:image/png;base64,iVBORw0KGgo=");
      expect(image.hasAttribute("data-local-media")).toBe(false);
    }

    const video = document.querySelector<HTMLVideoElement>(".markdown-video-frame > video.markdown-video");
    expect(video).toBeTruthy();
    expect(video?.getAttribute("src")).toBe("data:video/mp4;base64,AAAAIGZ0eXA=");
    expect(video?.getAttribute("aria-label")).toBe("Demo clip");
    expect(video?.hasAttribute("controls")).toBe(true);

    const audio = document.querySelector<HTMLAudioElement>("audio.chat-inline-audio");
    expect(audio).toBeTruthy();
    expect(audio?.getAttribute("src")).toBe("data:audio/wav;base64,UklGRg==");
    expect(audio?.getAttribute("aria-label")).toBe("Voice note");
    expect(audio?.hasAttribute("controls")).toBe(true);

    const unsafeImage = screen.getByRole("img", { name: "Unsafe media" });
    expect(unsafeImage.getAttribute("src")).not.toContain("data:text/html");

    await fireEvent.click(screen.getByRole("button", { name: "Copy message" }));
    expect(writeText).toHaveBeenCalledWith(markdown);
  });

  it("renders images from data and opens them in the image viewer", async () => {
    await openChat({
      messages: [assistant({ type: "image", mimeType: "image/png", data: "iVBORw0KGgo=", title: "Chart" })],
    });

    const image = screen.getByRole("img", { name: "Chart" }) as HTMLImageElement;
    expect(image.getAttribute("src")).toBe("data:image/png;base64,iVBORw0KGgo=");
    await fireEvent.click(screen.getByRole("button", { name: /Open image in expanded view: Chart/ }));
    // kit's MediaViewer loads on first open, so the dialog appears asynchronously.
    const viewer = await screen.findByRole("dialog", { name: "Chart" });
    expect(viewer.querySelector("img")?.getAttribute("src")).toBe("data:image/png;base64,iVBORw0KGgo=");
    await fireEvent.click(within(viewer).getByRole("button", { name: "Close expanded image" }));
    expect(screen.queryByRole("dialog")).toBeNull();
  });

  it("shows a placeholder for a payload that is not an image", async () => {
    await openChat({ messages: [assistant({ type: "image", mimeType: "text/html", data: "PGI+" })] });

    expect(screen.queryByRole("img")).toBeNull();
    expect(screen.getByText("Image unavailable")).toBeTruthy();
  });

  it("renders SVG images and SVG files inline", async () => {
    const svg = btoa('<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>');
    await openChat({
      messages: [
        assistant({ type: "image", mimeType: "image/svg+xml", data: svg }),
        assistant({ type: "resource", uri: "file:///work/logo.svg", mimeType: "image/svg+xml", data: svg }),
      ],
    });

    // An <img> renders SVG without running its scripts or loading resources.
    const sources = Array.from(document.querySelectorAll("img"), (image) => image.getAttribute("src"));
    expect(sources).toEqual([`data:image/svg+xml;base64,${svg}`, `data:image/svg+xml;base64,${svg}`]);
    expect(screen.queryByRole("button", { name: /Download/ })).toBeNull();
  });

  it("plays audio with native controls", async () => {
    await openChat({ messages: [assistant({ type: "audio", mimeType: "audio/wav", data: "UklGRg==" })] });

    const audio = document.querySelector("audio")!;
    expect(audio.getAttribute("src")).toBe("data:audio/wav;base64,UklGRg==");
    expect(audio.hasAttribute("controls")).toBe(true);

    await fireEvent.click(audio);
    expect(document.activeElement).not.toBe(screen.getByRole("textbox", { name: "Message agent" }));
  });

  it("plays agent videos instead of showing a download card", async () => {
    await openChat({
      messages: [
        assistant({
          type: "resource",
          uri: "/work/demo.mp4",
          mimeType: "video/mp4",
          data: "AAAAGGZ0eXA=",
          title: "Demo",
        }),
      ],
    });

    const video = screen.getByLabelText("Demo") as HTMLVideoElement;
    expect(video.tagName).toBe("VIDEO");
    expect(video.getAttribute("src")).toBe("data:video/mp4;base64,AAAAGGZ0eXA=");
    expect(screen.queryByRole("button", { name: /Download/ })).toBeNull();
  });

  it("suspends app shortcuts while an agent video is expanded", async () => {
    await openChat({
      messages: [assistant({ type: "resource", mimeType: "video/webm", data: "GkXfow==", title: "Demo" })],
    });

    await fireEvent.click(screen.getByRole("button", { name: "Open video in expanded view" }));
    const viewer = await screen.findByRole("dialog");
    expect(getTopFrame()?.frameId).toBe("media-viewer");

    await fireEvent.keyDown(viewer, { key: "Escape" });
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    expect(getStackDepth()).toBe(0);
  });

  it("shows tool videos and audio without expanding tools", async () => {
    await openChat({
      messages: [
        {
          role: "tool",
          text: "kenn_forge_show_media",
          toolCallId: "media",
          status: "completed",
          toolContent: [
            {
              type: "content",
              content: {
                type: "resource",
                uri: "/work/demo.webm",
                mimeType: "video/webm",
                data: "GkXfow==",
                title: "Recording",
              },
            },
            {
              type: "content",
              content: { type: "audio", mimeType: "audio/wav", data: "UklGRg==", title: "Narration" },
            },
          ],
        },
      ],
    });

    expect(screen.getByRole("button", { name: "1 tool" }).getAttribute("aria-expanded")).toBe("false");
    expect(screen.getByLabelText("Recording").tagName).toBe("VIDEO");
    expect(screen.getByLabelText("Narration").tagName).toBe("AUDIO");
  });

  it("links resource cards only for web addresses", async () => {
    await openChat({
      messages: [
        assistant({
          type: "resource_link",
          uri: "https://example.com/spec",
          title: "Spec",
          description: "The design notes",
          size: 2048,
        }),
        assistant({ type: "resource_link", uri: "file:///repo/README.md", name: "README.md" }),
        assistant({ type: "resource_link", uri: "javascript:alert(1)", name: "Script" }),
      ],
    });

    const link = screen.getByRole("link", { name: "Spec" });
    expect(link.getAttribute("href")).toBe("https://example.com/spec");
    expect(link.getAttribute("target")).toBe("_blank");
    expect(link.getAttribute("rel")).toBe("noopener noreferrer");
    expect(screen.getByText("The design notes")).toBeTruthy();
    expect(screen.getByText("2.0 KB")).toBeTruthy();
    expect(screen.getAllByRole("link")).toHaveLength(1);
    expect(screen.getByText("file:///repo/README.md").tagName).toBe("CODE");
    expect(screen.getByText("javascript:alert(1)").tagName).toBe("CODE");
  });

  it("shows embedded text resources as code without injecting markup", async () => {
    const html = "<b>bold</b><script>window.injected = true</script>";
    await openChat({
      messages: [assistant({ type: "resource", uri: "file:///repo/page.html", mimeType: "text/html", text: html })],
    });

    const article = screen.getByRole("article", { name: "Assistant" });
    expect(within(article).getByText("file:///repo/page.html", { selector: "summary span" })).toBeTruthy();
    expect(article.textContent).toContain(html);
    expect(article.querySelector("b, script")).toBeNull();
  });

  it("downloads binary resources through a blob URL named after the resource", async () => {
    const created: Blob[] = [];
    const createObjectURL = vi.fn((blob: Blob) => {
      created.push(blob);
      return "blob:report";
    });
    Object.assign(URL, { createObjectURL, revokeObjectURL: vi.fn() });
    const clicked: HTMLAnchorElement[] = [];
    const click = vi.spyOn(HTMLAnchorElement.prototype, "click").mockImplementation(function (this: HTMLAnchorElement) {
      clicked.push(this);
    });
    try {
      await openChat({
        messages: [
          assistant({
            type: "resource",
            uri: "file:///repo/build/report.pdf?v=2",
            mimeType: "application/pdf",
            data: "JVBERi0=",
            size: 5,
          }),
        ],
      });
      await fireEvent.click(screen.getByRole("button", { name: "Download" }));

      expect(created[0]?.type).toBe("application/pdf");
      expect(await created[0]?.text()).toBe("%PDF-");
      expect(clicked[0]?.download).toBe("report.pdf");
      expect(clicked[0]?.getAttribute("href")).toBe("blob:report");
    } finally {
      click.mockRestore();
    }
  });

  it("expands tool rows into the diff, output, and raw JSON without repeating the path", async () => {
    await openChat({
      messages: [
        {
          role: "tool",
          text: "Edit app.ts",
          toolCallId: "t1",
          status: "completed",
          kind: "edit",
          locations: [{ path: "src/app.ts", line: 12 }],
          toolContent: [
            { type: "diff", path: "src/app.ts", oldText: "one\ntwo\nthree", newText: "one\nTWO\nthree" },
            { type: "content", content: { type: "text", text: "Applied 1 change" } },
            { type: "terminal", terminalId: "term-1" },
          ],
          rawInput: '{\n  "path": "src/app.ts"\n}',
          rawOutput: '{\n  "ok": true\n}',
        },
        { role: "tool", text: "Plain step", toolCallId: "t2", status: "completed" },
      ],
    });
    await fireEvent.click(screen.getByRole("button", { name: /^2 tools/ }));
    expect(screen.queryByRole("button", { name: /Plain step/ })).toBeNull();

    const row = screen.getByRole("button", { name: /Edit app\.ts/ });
    expect(row.getAttribute("aria-expanded")).toBe("false");
    await fireEvent.click(row);
    const details = document.getElementById(row.getAttribute("aria-controls")!)!;

    // The diff caption carries the location; the path is not listed twice.
    expect(within(details).queryByRole("list", { name: "Locations" })).toBeNull();
    expect(details.querySelector("figcaption")?.textContent).toBe("src/app.ts:12");
    const diff = within(details).getByRole("list", { name: "Changes to src/app.ts" });
    const kinds = ["context", "removed", "added"];
    expect(
      Array.from(diff.querySelectorAll("li"), (line) => [
        kinds.find((kind) => line.classList.contains(kind)),
        line.textContent,
      ]),
    ).toEqual([
      ["context", " one"],
      ["removed", "-Removed: two"],
      ["added", "+Added: TWO"],
      ["context", " three"],
    ]);
    expect(within(details).getByText("Applied 1 change").tagName).toBe("PRE");
    // A terminal with neither output nor an exit code adds no row.
    expect(within(details).queryByText(/Terminal|No output/)).toBeNull();
    expect(within(details).getByText("Raw input").closest("details")?.querySelector("pre")?.textContent).toBe(
      '{\n  "path": "src/app.ts"\n}',
    );
    expect(within(details).getByText("Raw output").closest("details")?.hasAttribute("open")).toBe(false);
  });

  it("shortens Windows paths, and POSIX paths with a backslash in the filename, keeping the full path on hover", async () => {
    const edited = "C:\\Users\\dev\\shop\\src\\cart\\total.ts";
    const read = "C:\\Users\\dev\\shop\\src\\cart\\tax.ts";
    const posix = "/home/dev/shop/src/cart/odd\\name.ts";
    await openChat({
      messages: [
        {
          role: "tool",
          text: "Edit total.ts",
          toolCallId: "t1",
          status: "completed",
          kind: "edit",
          // The location path differs from the diff path because locations drop a path a diff already names.
          locations: [
            { path: read, line: 4 },
            { path: posix, line: 2 },
          ],
          toolContent: [{ type: "diff", path: edited, oldText: "a", newText: "b" }],
        },
      ],
    });
    await fireEvent.click(screen.getByRole("button", { name: /^1 tool/ }));
    const row = screen.getByRole("button", { name: /Edit total\.ts/ });
    await fireEvent.click(row);
    const details = document.getElementById(row.getAttribute("aria-controls")!)!;

    const location = within(within(details).getByRole("list", { name: "Locations" })).getByText(
      "…\\src\\cart\\tax.ts:4",
    );
    expect(location.getAttribute("title")).toBe(read);
    const posixLocation = within(within(details).getByRole("list", { name: "Locations" })).getByText(
      "…/src/cart/odd\\name.ts:2",
    );
    expect(posixLocation.getAttribute("title")).toBe(posix);
    const caption = details.querySelector("figcaption code");
    expect(caption?.textContent).toBe("…\\src\\cart\\total.ts");
    expect(caption?.getAttribute("title")).toBe(edited);
  });

  it("summarizes the plan and hides it when empty", async () => {
    await openChat({
      plan: [
        { content: "Read the code", priority: "medium", status: "completed" },
        { content: "Write the fix", priority: "high", status: "completed" },
        { content: "Add tests", priority: "high", status: "in_progress" },
        { content: "Update docs", priority: "low", status: "pending" },
        { content: "Open a pull request", priority: "low", status: "pending" },
      ],
    });

    // The plan is one chip with its progress until opened.
    const chip = screen.getByRole("button", { name: /Plan 2\/5/ });
    expect(screen.queryByRole("list", { name: "Plan" })).toBeNull();
    await fireEvent.click(chip);
    const plan = screen.getByRole("list", { name: "Plan" });
    expect(within(plan).getAllByRole("listitem")).toHaveLength(5);
    expect(within(plan).getAllByRole("listitem")[2]!.textContent).toContain("In progress: Add tests");
    await fireEvent.click(chip);
    expect(screen.queryByRole("list", { name: "Plan" })).toBeNull();

    await push({ plan: [] });
    expect(screen.queryByRole("button", { name: /Plan/ })).toBeNull();
  });
});

describe("ACPWorkspace terminal output", () => {
  it("shows terminal output as plain text with the exit code", async () => {
    const esc = String.fromCharCode(27);
    await openChat({
      messages: [
        {
          role: "tool",
          text: "Run tests",
          toolCallId: "t1",
          status: "completed",
          kind: "execute",
          toolContent: [
            {
              type: "terminal",
              terminalId: "term-1",
              output: `${esc}[32mok${esc}[0m 12 passed\n${esc}]0;title${String.fromCharCode(7)}done`,
              exitCode: 0,
            },
            { type: "terminal", terminalId: "term-2", output: "FAIL one test", exitCode: 1 },
            { type: "terminal", terminalId: "term-3" },
          ],
        },
      ],
    });
    await fireEvent.click(screen.getByRole("button", { name: /^1 tool/ }));
    await fireEvent.click(screen.getByRole("button", { name: /Run tests/ }));

    const [passed, failed] = screen.getAllByLabelText("Command output");
    expect(screen.getAllByLabelText("Command output")).toHaveLength(2);
    expect(passed!.tagName).toBe("PRE");
    expect(passed!.textContent).toBe("ok 12 passed\ndone");
    const passedBadge = passed!.closest("figure")!.querySelector(".exit")!;
    expect(passedBadge.textContent).toBe("exit 0");
    expect(passedBadge.classList.contains("exit--ok")).toBe(true);

    const failedBadge = failed!.closest("figure")!.querySelector(".exit")!;
    expect(failedBadge.textContent).toBe("exit 1");
    expect(failedBadge.classList.contains("exit--failed")).toBe(true);

    // Terminal IDs are internal; a terminal with nothing to show adds no row.
    expect(screen.queryByText(/term-3/)).toBeNull();
  });
});

describe("ACPWorkspace tool details on request", () => {
  const summary = { role: "tool", text: "Run tests", toolCallId: "t1", status: "completed", detailsOmitted: true };
  const details = {
    id: "entry-1",
    previousId: "entry-0",
    version: 1,
    role: "tool",
    text: "Run tests",
    toolCallId: "t1",
    status: "completed",
    toolContent: [{ type: "terminal", terminalId: "term-1", output: "ok 12 passed", exitCode: 0 }],
  };
  const detailRequests = () =>
    (sentCommands() as Array<{ type: string }>).filter((command) => command.type === "toolDetails");

  it("asks for a tool call's details when it is expanded and shows them", async () => {
    await openChat({ messages: [{ role: "user", text: "Check" }, summary, { role: "assistant", text: "Done" }] });
    await fireEvent.click(screen.getByRole("button", { name: /^1 tool/ }));
    expect(detailRequests()).toEqual([]);

    await fireEvent.click(screen.getByRole("button", { name: /Run tests/ }));
    await tick();
    expect(detailRequests()).toEqual([{ type: "toolDetails", id: "entry-1", beforeId: "entry-2" }]);
    expect(screen.getByText("Loading details…")).toBeDefined();

    socket.options!.onMessage(JSON.stringify({ toolDetails: details }));
    await tick();
    expect(screen.queryByText("Loading details…")).toBeNull();
    expect(screen.getByLabelText("Command output").textContent).toBe("ok 12 passed");

    // Loaded details stay; expanding again does not ask again.
    await fireEvent.click(screen.getByRole("button", { name: /Run tests/ }));
    await fireEvent.click(screen.getByRole("button", { name: /Run tests/ }));
    expect(detailRequests()).toHaveLength(1);
  });

  it("asks again after a failure only when the tool call is expanded again", async () => {
    await openChat({ messages: [{ role: "user", text: "Check" }, summary] });
    await fireEvent.click(screen.getByRole("button", { name: /^1 tool/ }));
    await fireEvent.click(screen.getByRole("button", { name: /Run tests/ }));
    await tick();
    expect(detailRequests()).toEqual([{ type: "toolDetails", id: "entry-1", beforeId: "" }]);

    socket.options!.onMessage(
      JSON.stringify({ commandError: "The chat changed. Try again.", command: "toolDetails", id: "entry-1" }),
    );
    await tick();
    expect(screen.getByRole("alert").textContent).toContain("The chat changed. Try again.");
    // A failed request closes the tool call instead of loading forever.
    expect(screen.getByRole("button", { name: /Run tests/ }).getAttribute("aria-expanded")).toBe("false");
    expect(screen.queryByText("Loading details…")).toBeNull();
    expect(detailRequests()).toHaveLength(1);

    await fireEvent.click(screen.getByRole("button", { name: /Run tests/ }));
    await tick();
    expect(detailRequests()).toHaveLength(2);
  });

  it("asks again when a new state on the same socket leaves the details out", async () => {
    // A dormant chat whose agent starts sends a full state without reconnecting.
    await openChat({ messages: [{ role: "user", text: "Check" }, summary] });
    await fireEvent.click(screen.getByRole("button", { name: /^1 tool/ }));
    await fireEvent.click(screen.getByRole("button", { name: /Run tests/ }));
    await tick();
    socket.options!.onMessage(JSON.stringify({ toolDetails: details }));
    await tick();

    await push({ messages: [{ role: "user", text: "Check" }, summary] });
    await tick();
    expect(detailRequests()).toHaveLength(2);
  });

  it("keeps a generated app running when the details arrive", async () => {
    let widgetStarts = 0;
    vi.stubGlobal("fetch", async (input: RequestInfo | URL) => {
      if (String(input instanceof Request ? input.url : input).endsWith("/mcp-apps/resource")) widgetStarts += 1;
      return new Promise<Response>(() => {});
    });
    const app = {
      type: "content",
      content: {
        type: "text",
        text: JSON.stringify({ kind: "kenn-forge://apps/generated", title: "Chart", html: "<p>chart</p>" }),
      },
    };
    await openChat({
      messages: [
        { role: "user", text: "Check" },
        { ...summary, toolContent: [app] },
      ],
    });
    await waitFor(() => expect(widgetStarts).toBe(1));
    await fireEvent.click(screen.getByRole("button", { name: /^1 tool/ }));
    await fireEvent.click(screen.getByRole("button", { name: /Run tests/ }));
    socket.options!.onMessage(
      JSON.stringify({ toolDetails: { ...details, toolContent: [...details.toolContent, structuredClone(app)] } }),
    );
    await tick();
    expect(screen.getByLabelText("Command output").textContent).toBe("ok 12 passed");
    await new Promise((resolve) => setTimeout(resolve, 50));
    expect(widgetStarts).toBe(1);
    vi.unstubAllGlobals();
  });

  it("keeps inline media mounted when the details arrive", async () => {
    const image = { type: "content", content: { type: "image", mimeType: "image/png", data: "iVBORw0KGgo=" } };
    await openChat({
      messages: [
        { role: "user", text: "Check" },
        { ...summary, toolContent: [image] },
      ],
    });
    const shown = screen.getByRole("img");
    await fireEvent.click(screen.getByRole("button", { name: /^1 tool/ }));
    await fireEvent.click(screen.getByRole("button", { name: /Run tests/ }));
    await tick();
    socket.options!.onMessage(
      JSON.stringify({ toolDetails: { ...details, toolContent: [...details.toolContent, image] } }),
    );
    await tick();
    expect(screen.getByLabelText("Command output").textContent).toBe("ok 12 passed");
    expect(screen.getByRole("img")).toBe(shown);
  });

  it("asks again for an expanded tool call after reconnecting", async () => {
    await openChat({ messages: [{ role: "user", text: "Check" }, summary] });
    await fireEvent.click(screen.getByRole("button", { name: /^1 tool/ }));
    await fireEvent.click(screen.getByRole("button", { name: /Run tests/ }));
    await tick();
    socket.options!.onMessage(JSON.stringify({ toolDetails: details }));
    await tick();

    socket.options!.onOpen?.();
    await push({ messages: [{ role: "user", text: "Check" }, summary] });
    await tick();
    expect(detailRequests()).toHaveLength(2);
    expect(screen.getByText("Loading details…")).toBeDefined();
  });
});

describe("ACPWorkspace transcript paging", () => {
  const user = (index: number) => ({
    id: `entry-${index}`,
    previousId: index === 0 ? "" : `entry-${index - 1}`,
    version: 1,
    role: "user",
    text: `Message ${index}`,
  });
  const range = (from: number, to: number) => Array.from({ length: to - from }, (_, offset) => user(from + offset));
  const texts = () => screen.queryAllByRole("article").map((article) => article.textContent?.trim());
  const historyRequests = () =>
    (sentCommands() as Array<{ type: string }>).filter((command) => command.type === "history");
  const conversation = () => document.querySelector<HTMLElement>(".conversation")!;

  it("renders a window at its offset and loads the page before it", async () => {
    await openChat({ messages: range(200, 202), messageOffset: 200, messageCount: 202 });
    expect(texts()).toEqual(["Message 200", "Message 201"]);

    await fireEvent.click(screen.getByRole("button", { name: "Load earlier messages" }));
    expect(historyRequests()).toEqual([{ type: "history", beforeId: "entry-200", limit: 100 }]);
    const loading = screen.getByRole("button", { name: "Loading earlier messages…" }) as HTMLButtonElement;
    expect(loading.disabled).toBe(true);

    // One request in flight: scrolling to the top does not ask again.
    await fireEvent.scroll(conversation());
    expect(historyRequests()).toHaveLength(1);

    socket.options!.onMessage(
      JSON.stringify({ history: { beforeId: "entry-200", offset: 100, messages: range(100, 200) } }),
    );
    await tick();
    expect(texts()).toHaveLength(102);
    expect(texts().slice(0, 2)).toEqual(["Message 100", "Message 101"]);
    expect(texts().slice(-3)).toEqual(["Message 199", "Message 200", "Message 201"]);

    await fireEvent.scroll(conversation());
    expect(historyRequests().at(-1)).toEqual({ type: "history", beforeId: "entry-100", limit: 100 });
  });

  it("keeps paging while earlier pages add only a few rows", async () => {
    // Ten tool calls, then a reply: one page adds two rows.
    const turn = (from: number) => [
      ...Array.from({ length: 10 }, (_, offset) => ({
        ...user(from + offset),
        role: "tool",
        toolCallId: `call-${from + offset}`,
        title: `Read file ${from + offset}`,
      })),
      user(from + 10),
    ];
    const page = (from: number) => ({
      history: { beforeId: `entry-${from + 11}`, offset: from, messages: turn(from) },
    });
    await openChat({ messages: range(1100, 1101), messageOffset: 1100, messageCount: 1101 });

    await fireEvent.click(screen.getByRole("button", { name: "Load earlier messages" }));
    for (let request = 0; request < 15; request += 1) {
      expect(historyRequests()).toHaveLength(request + 1);
      socket.options!.onMessage(JSON.stringify(page(1100 - 11 * (request + 1))));
    }
    await tick();

    // Thirty more rows arrived, so loading stops and the button returns.
    expect(historyRequests()).toHaveLength(15);
    expect(historyRequests().at(-1)).toEqual({ type: "history", beforeId: "entry-946", limit: 100 });
    expect(screen.getByRole("button", { name: "Load earlier messages" })).toBeDefined();
    expect(document.querySelectorAll("[data-activity-group]")).toHaveLength(15);
    expect(texts()).toHaveLength(16);
  });

  it("does not count live replies toward the earlier rows a click loads", async () => {
    await openChat({ messages: range(1000, 1001), messageOffset: 1000, messageCount: 1001 });
    await fireEvent.click(screen.getByRole("button", { name: "Load earlier messages" }));
    // The agent appends 40 replies while the first page is in flight.
    socket.options!.onMessage(
      JSON.stringify({
        updates: {
          ...baseState,
          messages: range(1001, 1041),
          messageOffset: 1001,
          messageCount: 1041,
          lastMessageId: "entry-1040",
          messageCursor: 2,
          more: false,
        },
      }),
    );
    socket.options!.onMessage(
      JSON.stringify({ history: { beforeId: "entry-1000", offset: 990, messages: range(990, 1000) } }),
    );
    await tick();
    expect(historyRequests().at(-1)).toEqual({ type: "history", beforeId: "entry-990", limit: 100 });
  });

  it("asks for earlier history when the conversation scrolls near the top", async () => {
    await openChat({ messages: range(50, 52), messageOffset: 50, messageCount: 52 });
    await fireEvent.scroll(conversation());
    expect(historyRequests()).toEqual([{ type: "history", beforeId: "entry-50", limit: 100 }]);
  });

  it("keeps loaded messages when the window slides forward", async () => {
    await openChat({ messages: range(0, 3), messageOffset: 0, messageCount: 3 });
    socket.options!.onMessage(
      JSON.stringify({
        updates: {
          ...baseState,
          messages: range(2, 5),
          messageOffset: 2,
          messageCount: 5,
          lastMessageId: "entry-4",
          messageCursor: 2,
          more: false,
        },
      }),
    );
    await tick();

    expect(texts()).toEqual(["Message 0", "Message 1", "Message 2", "Message 3", "Message 4"]);
    expect(screen.queryByRole("button", { name: "Load earlier messages" })).toBeNull();
  });

  it("does not request history once the transcript start is loaded", async () => {
    await openChat({ messages: range(0, 2), messageOffset: 0, messageCount: 2 });
    expect(screen.queryByRole("button", { name: /earlier messages/ })).toBeNull();
    await fireEvent.scroll(conversation());
    expect(historyRequests()).toEqual([]);
  });

  it("re-enables loading after a failed request", async () => {
    await openChat({ messages: range(10, 12), messageOffset: 10, messageCount: 12 });
    await fireEvent.click(screen.getByRole("button", { name: "Load earlier messages" }));
    socket.options!.onMessage(JSON.stringify({ commandError: "History is unavailable.", command: "history", id: "" }));
    await tick();

    expect(screen.getByRole("alert").textContent).toContain("History is unavailable.");
    await fireEvent.click(screen.getByRole("button", { name: "Load earlier messages" }));
    expect(historyRequests()).toHaveLength(2);
  });

  it("keeps live thoughts collapsed in a paged window", async () => {
    await openChat({
      busy: true,
      messageOffset: 500,
      messageCount: 502,
      messages: [user(500), { role: "thought", text: "Planning the edit" }],
    });
    expect(screen.getByRole("button", { name: "1 thought" }).getAttribute("aria-expanded")).toBe("false");
  });

  it("starts over from the new window after reconnecting", async () => {
    await openChat({ messages: range(200, 202), messageOffset: 200, messageCount: 202 });
    await fireEvent.click(screen.getByRole("button", { name: "Load earlier messages" }));
    socket.options!.onMessage(
      JSON.stringify({ history: { beforeId: "entry-200", offset: 100, messages: range(100, 200) } }),
    );
    await tick();
    expect(texts()).toHaveLength(102);

    socket.options!.onOpen?.();
    await push({ messages: range(201, 203), messageOffset: 201, messageCount: 203 });
    expect(texts()).toEqual(["Message 201", "Message 202"]);
  });

  it("settles a resent prompt the host acknowledges outside the visible window", async () => {
    const composer = () => screen.getByRole("textbox", { name: "Message agent" }) as HTMLTextAreaElement;
    await openChat({ messages: range(200, 202), messageOffset: 200, messageCount: 202 });
    await fireEvent.input(composer(), { target: { value: "Sent while offline" } });
    await fireEvent.keyDown(composer(), { key: "Enter" });
    const prompts = () => sentCommands().filter((command) => (command as { type: string }).type === "prompt");
    const { id } = prompts()[0] as { id: string };

    // The host took the prompt while this chat was away, and it has since
    // left the window, so the resync resends it.
    socket.options!.onOpen?.();
    await push({ messages: range(400, 402), messageOffset: 400, messageCount: 402 });
    expect(prompts()).toHaveLength(2);
    expect((prompts()[1] as { id: string }).id).toBe(id);

    expect(screen.getByText("Sent while offline").closest("article")!.textContent).toContain("Sending…");
    socket.options!.onMessage(JSON.stringify({ accepted: { command: "prompt", id } }));
    await tick();
    expect(screen.queryByText("Sent while offline")).toBeNull();
  });

  it("sends a prompt typed during a reconnect after the older ones", async () => {
    const composer = () => screen.getByRole("textbox", { name: "Message agent" }) as HTMLTextAreaElement;
    const prompts = () =>
      sentCommands()
        .filter((command) => (command as { type: string }).type === "prompt")
        .map((command) => (command as { text: string }).text);
    await openChat({});
    await fireEvent.input(composer(), { target: { value: "Older" } });
    await fireEvent.keyDown(composer(), { key: "Enter" });

    socket.options!.onOpen?.();
    await fireEvent.input(composer(), { target: { value: "Newer" } });
    await fireEvent.keyDown(composer(), { key: "Enter" });
    expect(prompts()).toEqual(["Older"]);

    await push({});
    expect(prompts()).toEqual(["Older", "Older", "Newer"]);
  });

  it("holds the chat until the unsent draft is cleared", async () => {
    const onHoldingChange = vi.fn();
    await openChat({}, { onHoldingChange });
    const input = screen.getByRole("textbox", { name: "Message agent" });
    await fireEvent.input(input, { target: { value: "Check the parser" } });
    expect(onHoldingChange).toHaveBeenLastCalledWith(true);
    await fireEvent.input(input, { target: { value: "" } });
    expect(onHoldingChange).toHaveBeenLastCalledWith(false);
  });

  it("marks unsent prompts not sent once the connection stops for good", async () => {
    const onHoldingChange = vi.fn();
    const composer = () => screen.getByRole("textbox", { name: "Message agent" }) as HTMLTextAreaElement;
    render(ACPWorkspace, {
      context: new Map([[STORES_KEY, { settings }]]),
      props: { websocketPath: "/ws/chat", onHoldingChange },
    });
    await waitFor(() => expect(socket.options).toBeDefined());
    socket.options!.onOpen?.();
    await push({});
    await fireEvent.input(composer(), { target: { value: "Never delivered" } });
    await fireEvent.keyDown(composer(), { key: "Enter" });
    expect(onHoldingChange).toHaveBeenLastCalledWith(true);

    socket.options!.onMessage(JSON.stringify({ commandError: "Owner needs recovery", command: "connect", id: "" }));
    await tick();
    const bubble = screen.getByText("Never delivered").closest(".outgoing") as HTMLElement;
    expect(bubble.textContent).toContain("Not sent");
    expect(bubble.textContent).toContain("The chat connection stopped before the agent got this.");
    expect((within(bubble).getByRole("button", { name: "Retry" }) as HTMLButtonElement).disabled).toBe(true);
    await fireEvent.input(composer(), { target: { value: "Another" } });
    expect((screen.getByRole("button", { name: "Send" }) as HTMLButtonElement).disabled).toBe(true);

    await fireEvent.click(within(bubble).getByRole("button", { name: "Edit" }));
    expect(composer().value).toBe("Never delivered\n\nAnother");
    expect(onHoldingChange).toHaveBeenLastCalledWith(true);
  });

  it("sends again once a replacement connection recovers the chat", async () => {
    const composer = () => screen.getByRole("textbox", { name: "Message agent" }) as HTMLTextAreaElement;
    const { rerender } = render(ACPWorkspace, {
      context: new Map([[STORES_KEY, { settings }]]),
      props: { websocketPath: "/ws/chat", status: "running" },
    });
    await waitFor(() => expect(socket.options).toBeDefined());
    socket.options!.onOpen?.();
    await push({});
    socket.options!.onMessage(JSON.stringify({ commandError: "Owner needs recovery", command: "connect", id: "" }));
    await tick();

    const stale = socket.options;
    await rerender({ status: "starting" });
    await waitFor(() => expect(socket.options).not.toBe(stale));
    socket.options!.onOpen?.();
    await push({});
    await fireEvent.input(composer(), { target: { value: "After recovery" } });
    expect((screen.getByRole("button", { name: "Send" }) as HTMLButtonElement).disabled).toBe(false);
  });
});

describe("ACPWorkspace composer size", () => {
  it("sends drafts of any size", async () => {
    await openChat({});
    const text = "x".repeat(70_000);
    await fireEvent.input(screen.getByRole("textbox", { name: "Message agent" }), { target: { value: text } });

    expect(screen.queryByRole("alert")).toBeNull();
    const send = screen.getByRole("button", { name: "Send" }) as HTMLButtonElement;
    expect(send.disabled).toBe(false);
    await fireEvent.click(send);
    expect(sentCommands()).toEqual([{ type: "prompt", mode: "send", id: expect.any(String), text }]);
  });
});

// jsdom has no text layout, so these click empty containers. Text versus
// empty space is covered in ACPWorkspace.browser.svelte.ts.
describe("ACPWorkspace click to focus composer", () => {
  const transcript = { messages: [{ role: "assistant", text: "The change is ready." }] };
  const composer = () => screen.getByRole("textbox", { name: "Message agent" });
  const emptySpace = () => screen.getByRole("log", { name: "Conversation" });

  it("focuses the composer when empty space is clicked", async () => {
    await openChat(transcript);

    await fireEvent.click(emptySpace());
    expect(document.activeElement).toBe(composer());
  });

  it("leaves focus with the control that was clicked", async () => {
    await openChat({
      elicitations: [
        {
          id: "elicit-1",
          message: "Name it",
          schema: { properties: { name: { type: "string", title: "Project name" } } },
        },
      ],
    });
    const field = screen.getByLabelText(/Project name/);
    field.focus();

    await fireEvent.click(field);
    expect(document.activeElement).toBe(field);
  });

  it("keeps a text selection in the transcript intact", async () => {
    await openChat(transcript);
    window.getSelection()!.selectAllChildren(screen.getByText("The change is ready."));

    // A drag that ends past the text fires its click on the shared container.
    await fireEvent.click(emptySpace());
    expect(document.activeElement).not.toBe(composer());
    expect(window.getSelection()!.toString()).toBe("The change is ready.");
  });

  it("does not raise the touch keyboard for taps", async () => {
    vi.stubGlobal(
      "matchMedia",
      vi.fn((query: string) => ({ matches: query === "(pointer: coarse)" })),
    );
    await openChat(transcript);

    await fireEvent.click(emptySpace());
    expect(document.activeElement).not.toBe(composer());
  });

  it("does nothing while the chat is disconnected", async () => {
    await openChat({ ...transcript, connected: false });

    await fireEvent.click(emptySpace());
    expect(document.activeElement).not.toBe(composer());
  });
});

describe("ACPWorkspace pasted images", () => {
  it("stages a removable image and sends an image-only prompt", async () => {
    const onHoldingChange = vi.fn();
    await openChat(baseState, { onHoldingChange });
    const input = screen.getByRole("textbox", { name: "Message agent" });
    const file = new File(["clipboard image"], "screenshot.png", { type: "image/png" });
    await fireEvent.paste(input, { clipboardData: { files: [file] } });
    await waitFor(() => expect(screen.getByRole("img", { name: "screenshot.png" })).toBeTruthy());
    expect(onHoldingChange).toHaveBeenLastCalledWith(true);
    await fireEvent.click(screen.getByRole("button", { name: "Remove screenshot.png" }));
    expect(onHoldingChange).toHaveBeenLastCalledWith(false);
    expect(screen.queryByRole("img", { name: "screenshot.png" })).toBeNull();
    await fireEvent.paste(input, { clipboardData: { files: [file] } });
    await waitFor(() => expect(screen.getByRole("button", { name: "Send" }).hasAttribute("disabled")).toBe(false));
    await fireEvent.click(screen.getByRole("button", { name: "Send" }));
    expect(sentCommands()).toContainEqual(
      expect.objectContaining({
        type: "prompt",
        text: "",
        images: [{ type: "image", mimeType: "image/png", data: btoa("clipboard image"), name: "screenshot.png" }],
      }),
    );
    socket.options!.onMessage(
      JSON.stringify({
        commandError: "Image rejected",
        command: "prompt",
        id: (sentCommands().at(-1) as { id: string }).id,
      }),
    );
    await tick();
    // The image stays with the refused prompt, and Edit returns it to the composer.
    expect(
      within(screen.getByRole("article", { name: "You" })).getByRole("img", { name: "screenshot.png" }),
    ).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Remove screenshot.png" })).toBeNull();
    await fireEvent.click(screen.getByRole("button", { name: "Edit" }));
    expect(screen.getByRole("button", { name: "Remove screenshot.png" })).toBeTruthy();
    expect(screen.getByRole("button", { name: "Send" }).hasAttribute("disabled")).toBe(false);
  });

  it("leaves ordinary text paste to the textarea", async () => {
    await openChat(baseState);
    const event = new Event("paste", { bubbles: true, cancelable: true });
    Object.defineProperty(event, "clipboardData", { value: { files: [] } });
    screen.getByRole("textbox", { name: "Message agent" }).dispatchEvent(event);
    expect(event.defaultPrevented).toBe(false);
  });
});

describe("ACPWorkspace supervision", () => {
  const supervised = { supervision: { supervisor: "coordinator", generation: 2, takenOver: false } };

  function composer(): HTMLTextAreaElement {
    return screen.getByRole("textbox", { name: "Message agent" }) as HTMLTextAreaElement;
  }

  it("lets a person chat and answer requests while the chat is supervised", async () => {
    await openChat({
      ...supervised,
      permissions: [
        { id: "g-p1", title: "Run tests", options: [{ optionId: "allow", name: "Allow", kind: "allow_once" }] },
      ],
    });

    expect(screen.getByText("Supervised by coordinator")).toBeTruthy();
    expect(composer().disabled).toBe(false);
    expect((screen.getByRole("button", { name: "Allow" }) as HTMLButtonElement).disabled).toBe(false);
  });

  it("keeps Stop available to a person while a supervised turn runs", async () => {
    await openChat({ ...supervised, busy: true });

    const stop = screen.getByRole("button", { name: "Stop reply" }) as HTMLButtonElement;
    expect(stop.disabled).toBe(false);
    await fireEvent.click(stop);
    expect(sentCommands()).toContainEqual({ type: "cancel" });
  });

  it("ends supervision from the End supervision button", async () => {
    await openChat(supervised);

    await fireEvent.click(screen.getByRole("button", { name: "End supervision" }));

    expect(sentCommands()).toContainEqual({ type: "takeover" });
  });

  it("says supervision ended once the snapshot shows it", async () => {
    await openChat(supervised);
    await push({ supervision: { supervisor: "coordinator", generation: 3, takenOver: true } });

    expect(screen.getByText("Supervision by coordinator ended")).toBeTruthy();
    expect(screen.queryByRole("button", { name: "End supervision" })).toBeNull();
  });

  it("shows a coordinator's prompt as the coordinator's, not the person's", async () => {
    await openChat({
      ...supervised,
      messages: [
        { role: "user", text: "Refactor the parser", sender: { kind: "coordinator", name: "planner" } },
        { role: "user", text: "Fix the typo", sender: { kind: "user" } },
        { role: "user", text: "Saved before senders" },
      ],
    });

    const coordinatorMessage = screen.getByRole("article", { name: "Coordinator planner" });
    expect(coordinatorMessage.textContent).toContain("Coordinator planner");
    expect(coordinatorMessage.textContent).toContain("Refactor the parser");
    const people = screen.getAllByRole("article", { name: "You" });
    expect(people.map((article) => article.textContent)).toEqual([
      expect.stringContaining("Fix the typo"),
      expect.stringContaining("Saved before senders"),
    ]);
  });

  it("shows nothing about supervision for an unsupervised chat", async () => {
    await openChat({});

    expect(screen.queryByText(/Supervised by/)).toBeNull();
    expect(composer().disabled).toBe(false);
  });
});

describe("ACPWorkspace permission cards", () => {
  const options = [{ optionId: "allow", name: "Allow once", kind: "allow_once" }];
  const rawInput = () => screen.getByText("Raw input").closest("details")!;

  it("shows the input of a command that asks for more access", async () => {
    const additionalPermissions = { fileSystem: { write: ["/etc"] } };
    await openChat({
      permissions: [
        {
          id: "p1",
          title: "",
          options,
          rawInput: JSON.stringify({ command: "make install", additionalPermissions }),
        },
      ],
    });

    expect(screen.getByText("Agent requests permission")).toBeTruthy();
    expect(rawInput().open).toBe(true);
    expect(rawInput().textContent).toContain('"write":["/etc"]');
  });

  it("shows an edit's full path and changed lines", async () => {
    const path = "/home/dev/projects/widgets/docs/index.md";
    await openChat({
      permissions: [
        {
          id: "p1",
          title: "Edit files",
          options,
          toolContent: [{ type: "diff", path, oldText: "old line", newText: "new line" }],
        },
      ],
    });

    expect(screen.getByText(path, { selector: "figcaption code" })).toBeTruthy();
    const diff = within(screen.getByRole("list", { name: `Changes to ${path}` }));
    expect(diff.getByText("old line")).toBeTruthy();
    expect(diff.getByText("new line")).toBeTruthy();
  });

  it("says an edit deletes its file, with no hidden lines", async () => {
    const path = "/home/dev/projects/widgets/docs/index.md";
    await openChat({
      permissions: [
        {
          id: "p1",
          title: "Edit files",
          options,
          toolContent: [{ type: "diff", path, oldText: "old line\n", newText: "", kind: "delete" }],
        },
      ],
    });

    expect(screen.getByText(path, { selector: "figcaption code" }).parentElement!.textContent).toBe(
      `${path} · deleted`,
    );
    expect(screen.queryByLabelText("Unchanged lines hidden")).toBeNull();
  });
});
