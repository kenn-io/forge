<script module lang="ts">
  import { Drafts } from "@kenn-io/kit-ui";

  const drafts = new Drafts("forge-chat");
</script>

<script lang="ts">
  import { Data, Effect } from "effect";
  import { onDestroy, tick, untrack } from "svelte";
  import { SvelteSet } from "svelte/reactivity";
  import ArrowUp from "@lucide/svelte/icons/arrow-up";
  import Square from "@lucide/svelte/icons/square";
  import Settings from "@lucide/svelte/icons/settings-2";
  import CornerDownLeft from "@lucide/svelte/icons/corner-down-left";
  import X from "@lucide/svelte/icons/x";
  import ListPlus from "@lucide/svelte/icons/list-plus";
  import RefreshCw from "@lucide/svelte/icons/refresh-cw";
  import ChatOptionMenu from "./ChatOptionMenu.svelte";
  import ChatSessionOptions from "./ChatSessionOptions.svelte";
  import { Button, Card, overlayScrollbars, Spinner, Tooltip, isComposingKey } from "@kenn-io/kit-ui";
  import { AlertIcon } from "../../icons.js";
  import { kbdGlyph } from "../keyboard/useKbdLabel.js";
  import { getAppRuntime } from "../../app/runtime-context.js";
  import { getStores } from "../../context.js";
  import ChatMessageView from "./ChatMessageView.svelte";
  import ChatToolGroup from "./ChatToolGroup.svelte";
  import ChatToolDetails from "./ChatToolDetails.svelte";
  import ChatElicitation from "./ChatElicitation.svelte";
  import ChatCommandMenu from "./ChatCommandMenu.svelte";
  import ChatDockRail from "./ChatDockRail.svelte";
  import { insertCommand, matchCommands, pendingInputHint, slashToken } from "./chat-commands.js";
  import { chatRows, type ChatRow } from "./chat-timeline.js";
  import { caretOnEdgeLine, sentPrompts } from "./prompt-recall.js";
  import { runningSubagents, subagentChildCounts } from "./chat-subagents.js";
  import { chatConnects, makeChatSession } from "./chat-session.js";
  import type { ContentScrollPositions } from "./chat-content-scroll.js";
  import { mediaDataURL } from "./chat-content.js";
  import { AGENT_PROMPT_DRAG_MIME } from "../../utils/ci-fix-prompt.js";
  import { nextChatFocus, registerChatComposer } from "../../stores/chat-composer.svelte.js";
  import type { AgentCommand, ChatCommand, ChatContent, ChatMessage, ChatState, PromptMode } from "./chat-types.js";

  let {
    websocketPath,
    sessionKey = "",
    label = "Agent",
    status = "running",
    active = true,
    disabled = false,
    onConnectionChange,
    onHoldingChange,
    onExit,
  }: {
    websocketPath: string;
    /** Names the chat in traces, and keeps its unsent text across reloads. */
    sessionKey?: string;
    label?: string;
    status?: string;
    active?: boolean;
    disabled?: boolean;
    onConnectionChange?: (connected: boolean) => void;
    /** Whether the chat holds a draft, an unsent prompt, or an edited answer that would be lost on unmount. */
    onHoldingChange?: (holding: boolean) => void;
    onExit?: (code: number) => void;
  } = $props();
  const runtime = getAppRuntime();
  const { settings } = getStores();
  const appearance = $derived(settings.getACPSettings());
  let chatState = $state.raw<ChatState | null>(null);
  let connection = $state<ReturnType<typeof makeChatSession> | null>(null);
  let connected = $state(false);
  let error = $state("");
  let draft = $state(untrack(() => (sessionKey && drafts.get(sessionKey)) || ""));
  let images = $state.raw<{ id: number; name: string; content: ChatContent | null }[]>([]);
  let imageSequence = 0;
  const imageReads = new Map<number, () => void>();
  // Prompts sent from this composer that the host has not accepted yet,
  // oldest first. Enter moves the draft here at once; an entry leaves when the
  // host accepts it, and one the host refused stays until a retry or edit.
  type Outgoing = {
    id: string;
    text: string;
    mode: PromptMode;
    images?: readonly ChatContent[];
    refused?: string | undefined;
  };
  let outbox = $state.raw<Outgoing[]>([]);
  // Queued prompts Edit asked the host to remove. Each reaches the composer
  // once, when the owner lists it as withdrawn; one that left the queue any
  // other way was sent, and a refused removal copies nothing. Once the owner
  // removes one, the owner keeps only its ID, so this holds its only copy.
  type Editing = { id: string; text: string; images?: readonly ChatContent[] | undefined };
  let editing = $state.raw<Editing[]>([]);
  // The connection stopped for good, so nothing more can be sent.
  let stopped = $state(false);
  // The host opened the socket but never sent the chat's state. This is its own
  // state, not an error, so clearing composer errors never hides its Retry.
  let stalled = $state(false);
  class ImagePasteError extends Data.TaggedError("ImagePasteError")<{ name: string }> {}
  onDestroy(() => {
    for (const interrupt of imageReads.values()) interrupt();
  });
  let scroll = $state<HTMLDivElement | null>(null);
  let follow = $state(true);
  let settingsOpen = $state(false);
  let settingPending = $state(false);
  // The running agent was asked to reload. The host restarts it, and the chat
  // reconnects to the new one.
  let reloading = $state(false);
  let textarea = $state<HTMLTextAreaElement | null>(null);
  let section = $state<HTMLElement | null>(null);
  let caret = $state(0);
  let commandMenuDismissed = $state(false);
  let promptDropActive = $state(false);
  let commandHighlight = $state(0);
  const uid = $props.id();
  const commandMenuId = `${uid}-commands`;
  const elicitations = $derived(chatState?.elicitations ?? []);
  const supervision = $derived(chatState?.supervision ?? null);
  // People chat in a supervised chat as in any other; their prompts queue
  // with the coordinator's, and ending supervision only stops the coordinator.
  const supervised = $derived(!!supervision && !supervision.takenOver);
  const notices = $derived(chatState?.notices ?? []);
  const commands = $derived(chatState?.commands ?? []);
  const slash = $derived(slashToken(draft, caret));
  // A chat whose agent is not running takes input too: the host starts the
  // agent for the first command that needs it.
  const accepting = $derived(
    (!!chatState?.connected || !!chatState?.dormant) &&
      !chatState?.externalReadOnly &&
      !chatState?.agentNoRestart &&
      !reloading,
  );
  const commandMatches = $derived(
    slash && !commandMenuDismissed && !disabled && accepting ? matchCommands(commands, slash.query) : [],
  );
  const activeCommand = $derived(Math.min(commandHighlight, commandMatches.length - 1));
  const inputHint = $derived(pendingInputHint(commands, draft));
  const primaryOptions = $derived(
    chatState?.configOptions.filter(
      (option) => !option.category || option.category === "model" || option.category === "thought_level",
    ) ?? [],
  );
  const otherOptions = $derived(
    chatState?.configOptions.filter(
      (option) => option.category && option.category !== "model" && option.category !== "thought_level",
    ) ?? [],
  );
  const optionsDisabled = $derived(!connected || !accepting || !!chatState?.configuring || settingPending || disabled);
  // A reload mounts the chat again, which keeps the draft but nothing else unsent.
  const reloadDisabled = $derived(
    optionsDisabled ||
      images.length > 0 ||
      outbox.length > 0 ||
      editing.length > 0 ||
      !!chatState?.starting ||
      !!chatState?.permissions.length ||
      elicitations.length > 0,
  );
  let resyncPending = false;
  let historyLoading = $state(false);
  // Transcript index of the first loaded message; earlier pages load on demand.
  const firstLoaded = $derived(chatState?.messageOffset ?? 0);
  const lastIndex = $derived(firstLoaded + (chatState?.messages.length ?? 0) - 1);
  let rows = $state.raw<ChatRow[]>([]);
  let activityOpen = $state<Record<string, boolean>>({});
  let expandedTools = $state<Record<string, boolean>>({});
  let expandedThoughts = $state<Record<string, boolean>>({});
  const contentScroll: ContentScrollPositions = new Map();
  let rawOpen = $state<Record<string, { input?: boolean; output?: boolean }>>({});
  function setRawOpen(id: string, field: "input" | "output", open: boolean) {
    rawOpen[id] = { ...rawOpen[id], [field]: open };
  }
  function setActivityOpen(messages: readonly ChatMessage[], open: boolean) {
    for (const message of messages) activityOpen[message.id] = open;
  }
  // Set from a reader opening or closing something, or interacting inside a
  // widget, until the chat next changes or they ask for the end. What grows in
  // between is theirs, so the view does not follow it.
  let readerToggled = false;
  function followAgain() {
    readerToggled = false;
    follow = true;
  }
  function noteToggle(event: MouseEvent) {
    readerToggled ||= !!(event.target as Element).closest("summary, [aria-expanded]");
  }
  // Nothing in flight blocks the composer: prompts sent while busy steer the
  // turn or queue behind it on the host, and a prompt sent while the socket is
  // away waits in the outbox until it reconnects.
  const canSend = $derived(
    accepting &&
      !stopped &&
      !disabled &&
      (draft.trim().length > 0 || images.length > 0) &&
      images.every((image) => image.content),
  );
  const running = $derived(!!chatState?.busy || !!chatState?.steering);
  const stopping = $derived(!!chatState?.stopping);
  const working = $derived(running || stopping || !!chatState?.background || !!chatState?.agentTurn);
  const steeringSupported = $derived(!!chatState?.steeringSupported);
  const busyMode = $derived<PromptMode>(steeringSupported ? "steer" : "queue");
  const queue = $derived(chatState?.queue ?? []);
  // A queued prompt the host could not send reads like any refused prompt; the
  // rest wait behind it in the queue.
  const refusedQueue = $derived(queue.filter((queued) => queued.refused));
  const waitingQueue = $derived(queue.filter((queued) => !queued.refused));
  // The newest refusal, for screen readers: the note beside a refused prompt is
  // not announced, and the person may otherwise keep waiting on it. Each
  // refusal empties the region first, so one that repeats the last reason is
  // read again.
  let refusalAnnouncement = $state("");
  async function announceRefusal(reason: string) {
    refusalAnnouncement = "";
    await tick();
    refusalAnnouncement = `Not sent: ${reason}`;
  }
  const announcedQueueRefusals = new Set<string>();
  // The host clears a retried prompt's refusal and may refuse it again before
  // this chat sees it cleared, so a retry forgets what was read out at once.
  function resumeQueue() {
    announcedQueueRefusals.clear();
    connection?.send({ type: "resume" });
  }
  $effect(() => {
    // A prompt that leaves the refused list and is refused again is read again.
    for (const id of announcedQueueRefusals)
      if (!refusedQueue.some((queued) => queued.id === id)) announcedQueueRefusals.delete(id);
    for (const queued of refusedQueue) {
      if (announcedQueueRefusals.has(queued.id) || !queued.refused) continue;
      announcedQueueRefusals.add(queued.id);
      void announceRefusal(queued.refused);
    }
  });
  // A chat that failed before it ever loaded has nothing to send to.
  const composerDead = $derived(!chatState && stopped && (!!error || stalled));
  // Waiting for the chat's first state. The conversation shows it, since it
  // has nothing else to show yet.
  const loading = $derived(!chatState && !error && !stopped && chatConnects(status));
  let connectionAttempt = $state(0);
  const steers = $derived(chatState?.steers ?? []);
  const queuePaused = $derived(!!chatState?.queuePaused);
  const childCounts = $derived(subagentChildCounts(chatState?.messages ?? []));
  const subagents = $derived(runningSubagents(chatState?.messages ?? [], childCounts));
  const composerPlaceholder = $derived(
    chatState?.externalReadOnly
      ? "Running in another terminal"
      : !running
        ? `Ask ${label}…`
        : steeringSupported
          ? "Steer the reply, or queue a follow-up…"
          : "Queue a follow-up…",
  );
  const queueShortcutLabel = kbdGlyph({ key: "Enter", alt: true });
  // An idle chat reports nothing. Replying and background work are announced
  // but not shown: their spinner is the only thing on screen.
  const turnStatus = $derived.by((): { text: string; spinner?: boolean; hidden?: boolean } => {
    if (chatState?.starting) return { text: `Starting ${label}…`, spinner: true };
    // Before the first state the conversation carries the indicator. A chat
    // whose agent is not running opens from its saved transcript.
    if (loading)
      return { text: connected || status === "parked" ? "Loading chat…" : "Connecting agent…", hidden: true };
    if (!connected && (status === "running" || status === "parked") && !error && !chatState?.error)
      return { text: "Connecting agent…", spinner: true };
    // A mirrored agent running outside Forge reads as dormant while it replies.
    if (chatState?.dormant && chatState.externalAwaitingInput) return { text: "Needs your answer in the terminal" };
    if (chatState?.dormant)
      return running ? { text: "Replying…", spinner: true, hidden: true } : { text: "", hidden: true };
    if (reloading) return { text: "Reloading agent…" };
    if (!chatState?.connected) return { text: "Agent disconnected" };
    if (stopping) return { text: "Stopping…" };
    if (chatState.permissions.length || elicitations.length) return { text: "Needs your answer" };
    if (running) return { text: "Replying…", spinner: true, hidden: true };
    if (chatState.background) return { text: "Working in the background", spinner: true, hidden: true };
    return { text: "", hidden: true };
  });

  function pendingMessage(prompt: {
    id: string;
    text: string;
    images?: readonly ChatContent[] | undefined;
    sender?: ChatMessage["sender"];
  }): ChatMessage {
    return {
      id: `pending-${prompt.id}`,
      previousId: "",
      version: 0,
      role: "user",
      sender: prompt.sender ?? { kind: "user" },
      text: prompt.text,
      ...(prompt.images ? { images: prompt.images } : {}),
    };
  }
  $effect(() => {
    const path = websocketPath;
    const initialStatus = status;
    void connectionAttempt;
    return untrack(() => {
      // A new connection replaces one that stopped, and any failure it reported.
      stopped = false;
      stalled = false;
      error = "";
      const session = makeChatSession({
        path,
        initialStatus,
        sessionKey: untrack(() => sessionKey),
        onState: (next) => {
          if (scroll && chatState && (!follow || (next.messageOffset ?? 0) < firstLoaded)) keepReadingPosition(scroll);
          // Carry an open group's choice to newly appended entries before a
          // later update can split them into another component.
          for (const row of rows) {
            if (row.kind === "tools" && row.messages.some((message) => activityOpen[message.id])) {
              setActivityOpen(row.messages, true);
            }
          }
          rows = chatRows(next.messages, next.messageOffset, rows);
          // Details loading or arriving for an opened tool call are part of what was opened.
          readerToggled &&= detailsRequested.size > 0;
          const exited = !next.connected && !next.dormant && (!chatState || chatState.connected || !!chatState.dormant);
          chatState = next;
          settingPending = false;
          if (exited) onExit?.(-1);
          const accepted = (id: string) =>
            next.messages.some((message) => message.submissionId === id) ||
            !!next.queue?.some((queued) => queued.id === id) ||
            !!next.steers?.some((steer) => steer.id === id);
          outbox = outbox.filter((prompt) => !accepted(prompt.id));
          const settled = editing.filter((prompt) => !next.queue?.some((queued) => queued.id === prompt.id));
          editing = editing.filter((prompt) => !settled.includes(prompt));
          for (const prompt of settled) if (next.withdrawn?.includes(prompt.id)) restoreToComposer(prompt);
          if (resyncPending) {
            resyncPending = false;
            // Resending is safe: the host treats a known submission ID as the
            // same prompt.
            for (const prompt of outbox) if (!prompt.refused) session.send(promptCommand(prompt));
            // A removal the old connection lost; prompts still editing are still queued.
            for (const prompt of editing) session.send({ type: "unqueue", id: prompt.id });
          }
        },
        // Covers a retried prompt the host already had, which may sit outside
        // the transcript window this chat can see.
        onAccepted: ({ command, id }) => {
          if (command === "prompt") outbox = outbox.filter((prompt) => prompt.id !== id);
        },
        onError: (message, failed) => {
          // A refused prompt keeps its text in the conversation, marked as
          // not sent, rather than raising a chat-wide error.
          if (failed?.command === "unqueue") editing = editing.filter((prompt) => prompt.id !== failed.id);
          // Close the tool call so it does not show as loading; opening it again retries.
          if (failed?.command === "toolDetails") {
            expandedTools[failed.id] = false;
            detailsRequested.delete(failed.id);
          }
          if (failed?.command === "prompt" && outbox.some((prompt) => prompt.id === failed.id)) {
            outbox = outbox.map((prompt) => (prompt.id === failed.id ? { ...prompt, refused: message } : prompt));
            void announceRefusal(message);
            return;
          }
          error = message;
          if (failed?.command === "config") settingPending = false;
          if (failed?.command === "reload") reloading = false;
        },
        onConnection: (value) => {
          connected = value;
          if (value) {
            resyncPending = true;
            reloading = false;
            // A new socket starts without details; open tool calls ask again.
            detailsRequested.clear();
          }
          onConnectionChange?.(value);
        },
        onStopped: () => {
          stopped = true;
          const lost = "The chat connection stopped before the agent got this.";
          if (outbox.some((prompt) => !prompt.refused)) void announceRefusal(lost);
          outbox = outbox.map((prompt) => (prompt.refused ? prompt : { ...prompt, refused: lost }));
        },
        onHistoryLoading: (value) => {
          historyLoading = value;
        },
        onStalled: () => {
          stalled = true;
        },
      });
      connection = session;
      const execution = runtime.runCommand(Effect.scoped(session.program), {
        operation: "connect workspace chat",
        safeContext: {},
        onFailure: () => {
          error = "Could not connect to the agent.";
        },
      });
      return execution.interrupt;
    });
  });
  $effect(() => {
    // Pending prompts render after the transcript, so they move it too.
    void outbox;
    if (!chatState) return;
    followEnd();
  });
  // Where the conversation last was, to tell a reader scrolling up from growth.
  let lastTop = 0;
  function followEnd() {
    if (!scroll || !active || !follow) return;
    if (readerToggled) {
      follow = atEnd(scroll);
      return;
    }
    scroll.scrollTop = scroll.scrollHeight;
    lastTop = scroll.scrollTop;
  }
  // Markdown, highlighted code, tables, and images grow the conversation after
  // the state that added them.
  function followGrowth(messages: HTMLElement) {
    const observer = new ResizeObserver(followEnd);
    observer.observe(messages);
    const noteWidget = () => {
      readerToggled = true;
    };
    messages.addEventListener("widget-interaction", noteWidget);
    return () => {
      observer.disconnect();
      messages.removeEventListener("widget-interaction", noteWidget);
    };
  }
  const atEnd = (element: HTMLDivElement) => element.scrollHeight - element.scrollTop - element.clientHeight < 80;
  const answerDrafts = new SvelteSet<string>();
  function holdAnswer(id: string) {
    answerDrafts.add(id);
    return () => answerDrafts.delete(id);
  }
  const holding = $derived(
    answerDrafts.size > 0 || draft.length > 0 || images.length > 0 || outbox.length > 0 || editing.length > 0,
  );
  $effect(() => {
    const value = holding;
    untrack(() => onHoldingChange?.(value));
  });
  $effect(() => {
    const value = draft;
    untrack(() => {
      if (sessionKey) drafts.set(sessionKey, value);
    });
  });
  // Older messages are inserted above what the reader is looking at. Pin the
  // first row still in view to its on-screen position once they render (and
  // for the next frames, while inserted rows settle). This is explicit because
  // Safari has no scroll anchoring.
  function keepReadingPosition(element: HTMLDivElement) {
    const top = element.getBoundingClientRect().top;
    const row = [...element.querySelectorAll<HTMLElement>(".messages > :not(.earlier)")].find(
      (row) => row.getBoundingClientRect().bottom > top,
    );
    if (!row) return;
    const chip = row.querySelector<HTMLElement>(".chip");
    const anchor =
      chip && chip.getBoundingClientRect().bottom <= top
        ? ([...row.querySelectorAll<HTMLElement>("li[data-message-id]")].find(
            (entry) => entry.getBoundingClientRect().bottom > top,
          ) ?? row)
        : row;
    const messageId = anchor.dataset.messageId;
    const groupId = anchor.dataset.activityGroup;
    const offset = anchor.getBoundingClientRect().top;
    const restore = () => {
      // A steering prompt may move this entry into a new activity component.
      const current = messageId
        ? element.querySelector<HTMLElement>(`[data-message-id="${CSS.escape(messageId)}"]`)
        : groupId
          ? element.querySelector<HTMLElement>(`[data-activity-group="${CSS.escape(groupId)}"]`)
          : anchor;
      if (current?.isConnected) element.scrollTop += current.getBoundingClientRect().top - offset;
    };
    void tick().then(() => {
      restore();
      requestAnimationFrame(() => {
        restore();
        requestAnimationFrame(restore);
      });
    });
  }
  // Tool details stay on the host until a person expands the tool call. Ask
  // once per version; a new state that leaves loaded details out asks again.
  const detailsRequested = new Map<string, number>();
  $effect(() => {
    if (!connected || !chatState) return;
    for (const message of chatState.messages) {
      if (!message.detailsOmitted) {
        detailsRequested.delete(message.id);
        continue;
      }
      if (!expandedTools[message.id] || detailsRequested.get(message.id) === message.version) continue;
      if (connection?.loadToolDetails(message.id)) detailsRequested.set(message.id, message.version);
    }
  });
  // A page of messages can collapse into a single activity row, so keep
  // paging until the reader gets this many more rows or the transcript start.
  const EARLIER_ROWS = 30;
  function loadEarlier() {
    if (firstLoaded <= 0) return;
    // Count only rows above the loaded range; live replies arrive below it.
    const start = firstLoaded;
    connection?.loadEarlier(100, () => rows.filter((row) => row.id < start).length < EARLIER_ROWS);
  }
  function onConversationScroll() {
    if (!scroll) return;
    // The conversation can grow before a scroll event arrives, so only a move
    // up stops following.
    follow = atEnd(scroll) || (follow && scroll.scrollTop >= lastTop);
    lastTop = scroll.scrollTop;
    if (scroll.scrollTop < 200) loadEarlier();
  }
  function promptCommand({ id, text, mode, images }: Outgoing): ChatCommand {
    return { type: "prompt", id, text, mode, ...(images ? { images } : {}) };
  }
  // Enter empties the composer at once. The prompt waits in the conversation
  // until the host accepts it; a socket that is away gets it on reconnect.
  function send(mode: PromptMode) {
    if (!canSend) return;
    const content = images.flatMap((image) => (image.content ? [image.content] : []));
    enqueue({ text: draft, mode, ...(content.length ? { images: content } : {}) });
    draft = "";
    // Edit can bring the sent text back without typing; it is a draft then.
    recalled = null;
    images = [];
  }
  function enqueue(outgoing: Omit<Outgoing, "id">) {
    // getRandomValues is available on plain HTTP origins as well as HTTPS.
    const id = Array.from(crypto.getRandomValues(new Uint8Array(16)), (byte) =>
      byte.toString(16).padStart(2, "0"),
    ).join("");
    const prompt: Outgoing = { id, ...outgoing };
    outbox = [...outbox, prompt];
    error = "";
    followAgain();
    // After a reconnect, the first snapshot resends the outbox oldest first;
    // sending before it could overtake an older prompt.
    if (!resyncPending) connection?.send(promptCommand(prompt));
  }
  /**
   * Sends a prompt written outside the composer, the way Enter would. The
   * draft stays, and the composer takes focus so typing continues it. False
   * when the chat is not taking prompts.
   */
  export function sendPrompt(text: string): boolean {
    if (!accepting || stopped || disabled || !text.trim()) return false;
    enqueue({ text, mode: running ? busyMode : "send" });
    textarea?.focus();
    return true;
  }
  function retry(id: string) {
    const prompt = outbox.find((entry) => entry.id === id);
    if (!prompt) return;
    outbox = outbox.map((entry) => (entry.id === id ? { ...entry, refused: undefined } : entry));
    if (!resyncPending) connection?.send(promptCommand(prompt));
  }
  function edit(id: string) {
    const prompt = outbox.find((entry) => entry.id === id);
    if (!prompt) return;
    outbox = outbox.filter((entry) => entry.id !== id);
    restoreToComposer(prompt);
  }
  function editQueued(prompt: Editing) {
    if (editing.some((entry) => entry.id === prompt.id)) return;
    editing = [...editing, prompt];
    // A reconnecting chat sends it with the resync, once the host's state shows it still queued.
    if (!resyncPending) connection?.send({ type: "unqueue", id: prompt.id });
  }
  // Puts a refused prompt back in the composer, ahead of anything typed since.
  function restoreToComposer(prompt: { text: string; images?: readonly ChatContent[] | undefined }) {
    draft = draft.trim() ? `${prompt.text}\n\n${draft}` : prompt.text;
    images = [
      ...(prompt.images ?? []).map((content) => ({
        id: ++imageSequence,
        name: content.name ?? "Pasted image",
        content,
      })),
      ...images,
    ];
    textarea?.focus();
  }
  function removeImage(id: number) {
    imageReads.get(id)?.();
    imageReads.delete(id);
    images = images.filter((image) => image.id !== id);
  }
  function paste(event: ClipboardEvent) {
    const files = Array.from(event.clipboardData?.files ?? []).filter((file) => file.type.startsWith("image/"));
    if (!files.length) return;
    event.preventDefault();
    event.stopPropagation();
    error = "";
    for (const file of files) {
      const id = ++imageSequence;
      const name = file.name || `Pasted image ${id}`;
      images = [...images, { id, name, content: null }];
      const read = Effect.callback<ChatContent, ImagePasteError>((resume) => {
        const reader = new FileReader();
        reader.onload = () => {
          const dataURL = reader.result as string;
          resume(
            Effect.succeed({ type: "image", mimeType: file.type, data: dataURL.slice(dataURL.indexOf(",") + 1), name }),
          );
        };
        reader.onerror = () => resume(Effect.fail(new ImagePasteError({ name })));
        reader.readAsDataURL(file);
        return Effect.sync(() => {
          reader.onload = null;
          reader.onerror = null;
          if (reader.readyState === FileReader.LOADING) reader.abort();
        });
      });
      const execution = runtime.runCommand(
        read.pipe(
          Effect.tap((content) =>
            Effect.sync(() => {
              imageReads.delete(id);
              images = images.map((image) => (image.id === id ? { ...image, content } : image));
            }),
          ),
        ),
        {
          operation: "read pasted image",
          safeContext: {},
          onFailure: () => {
            imageReads.delete(id);
            images = images.filter((image) => image.id !== id);
            error = `Could not read ${name}. Try pasting it again.`;
          },
        },
      );
      imageReads.set(id, execution.interrupt);
    }
  }
  function configure(id: string, value: string) {
    error = "";
    settingPending = connection?.send({ type: "config", id, value }) ?? false;
  }
  function reloadAgent() {
    error = "";
    const sent = connection?.send({ type: "reload" }) ?? false;
    // A chat with no running agent shows it starting instead.
    reloading = sent && !chatState?.dormant;
  }
  function syncCaret() {
    caret = textarea?.selectionStart ?? draft.length;
  }
  async function pickCommand(command: AgentCommand) {
    if (!slash) return;
    const next = insertCommand(draft, slash, command.name);
    draft = next.text;
    caret = next.caret;
    await tick();
    textarea?.focus();
    textarea?.setSelectionRange(next.caret, next.caret);
  }
  async function highlightCommand(index: number) {
    commandHighlight = index;
    await tick();
    document.getElementById(`${commandMenuId}-${index}`)?.scrollIntoView({ block: "nearest" });
  }
  function commandKeydown(event: KeyboardEvent): boolean {
    const count = commandMatches.length;
    const command = commandMatches[activeCommand];
    if (!command || isComposingKey(event)) return false;
    if (event.key === "ArrowDown" || event.key === "ArrowUp") {
      void highlightCommand((activeCommand + (event.key === "ArrowDown" ? 1 : count - 1)) % count);
    } else if ((event.key === "Enter" || event.key === "Tab") && !event.shiftKey) {
      void pickCommand(command);
    } else if (event.key === "Escape") {
      event.stopPropagation();
      commandMenuDismissed = true;
    } else {
      return false;
    }
    event.preventDefault();
    return true;
  }
  // A click on empty space in the pane (gaps between messages, margins beside
  // short lines, padding) sends focus to the composer. Clicks on text, media,
  // or controls keep their normal behavior, a drag-selection stays intact for
  // copying, and touch input skips it so a tap does not raise the on-screen
  // keyboard. The click's own pointer type decides, since touchscreen laptops
  // report a fine primary pointer; the media query is the fallback for
  // browsers whose clicks carry no pointer type.
  const interactiveTarget =
    "a[href], audio[controls], video[controls], button, input, select, textarea, summary, label, iframe, [contenteditable]:not([contenteditable='false']), [tabindex], [role='button'], [role='link'], [role='menuitem'], [role='option'], [role='radio'], [role='checkbox'], [role='tab']";
  const mediaTarget = "img, svg, canvas, audio, video";
  // The click target is the deepest element under the pointer, so text in a
  // nested element would have made that element the target: only the target's
  // own text nodes can sit under the pointer.
  function overText(target: Element, x: number, y: number) {
    const range = document.createRange();
    return [...target.childNodes].some((node) => {
      if (node.nodeType !== Node.TEXT_NODE || !node.textContent?.trim()) return false;
      range.selectNodeContents(node);
      return [...range.getClientRects()].some(
        (rect) => x >= rect.left && x <= rect.right && y >= rect.top && y <= rect.bottom,
      );
    });
  }
  function focusComposerFromClick(event: MouseEvent & { currentTarget: HTMLElement }) {
    if (event.defaultPrevented || event.button !== 0 || !textarea || textarea.disabled) return;
    if (!(event.target instanceof Element)) return;
    const control = event.target.closest(interactiveTarget);
    if (control && event.currentTarget.contains(control)) return;
    if (event.target.closest(mediaTarget) || overText(event.target, event.clientX, event.clientY)) return;
    if (window.getSelection()?.isCollapsed === false) return;
    const touch =
      event instanceof PointerEvent && event.pointerType
        ? event.pointerType === "touch"
        : window.matchMedia("(pointer: coarse)").matches;
    if (touch) return;
    textarea.focus({ preventScroll: true });
  }
  // A prompt dragged from elsewhere in Forge (such as a failed CI check) can
  // land anywhere in the chat; it joins the draft for review, not sent.
  function acceptsPromptDrop(event: DragEvent): boolean {
    return !!textarea && !textarea.disabled && !!event.dataTransfer?.types.includes(AGENT_PROMPT_DRAG_MIME);
  }
  function promptDragOver(event: DragEvent) {
    if (!acceptsPromptDrop(event)) return;
    event.preventDefault();
    promptDropActive = true;
  }
  function promptDragLeave(event: DragEvent & { currentTarget: HTMLElement }) {
    if (event.relatedTarget instanceof Node && event.currentTarget.contains(event.relatedTarget)) return;
    promptDropActive = false;
  }
  async function promptDrop(event: DragEvent) {
    promptDropActive = false;
    if (!acceptsPromptDrop(event)) return;
    event.preventDefault();
    await appendToComposer(event.dataTransfer?.getData(AGENT_PROMPT_DRAG_MIME) ?? "");
  }
  // Text from elsewhere on the page goes after anything already typed and is
  // left for the user to send.
  async function appendToComposer(prompt: string) {
    if (!prompt.trim()) return;
    draft = draft.trim() ? `${draft.trimEnd()}\n\n${prompt}` : prompt;
    await tick();
    textarea?.focus();
    textarea?.setSelectionRange(draft.length, draft.length);
    syncCaret();
  }
  // Recorded even while this chat cannot take text, so Add to chat still
  // prefers it once it is ready or shown again.
  let lastFocused = 0;
  const composer = { insert: (text: string) => void appendToComposer(text), lastFocused: () => lastFocused };
  $effect(() => {
    return active && !disabled && accepting && !stopped ? registerChatComposer(composer) : undefined;
  });
  // Focus Terminal focuses the pooled session wrapper around this chat, not
  // anything inside it, so focus there counts as using this chat too.
  function noteFocus(event: FocusEvent) {
    const target = event.target;
    if (!section || !(target instanceof Node)) return;
    if (section.contains(target) || section.closest("[data-session-host]") === target) lastFocused = nextChatFocus();
  }
  // ArrowUp in an empty composer brings back the last prompt sent in this
  // chat; while that text stays unedited, ArrowUp on its first visual line
  // goes further back and ArrowDown on its last comes forward, clearing the
  // composer past the newest. Only the text returns, not attached images.
  let recalled: { id: string; text: string } | null = null;
  function recallKeydown(event: KeyboardEvent): boolean {
    const up = event.key === "ArrowUp";
    if (
      (!up && event.key !== "ArrowDown") ||
      isComposingKey(event) ||
      event.altKey ||
      event.ctrlKey ||
      event.metaKey ||
      event.shiftKey
    )
      return false;
    if (!textarea || images.length) return false;
    const prompts = sentPrompts(chatState?.messages ?? []);
    const current = recalled?.text === draft ? prompts.findIndex((prompt) => prompt.id === recalled?.id) : -1;
    let target: number;
    if (current < 0) {
      if (!up || draft || !prompts.length) return false;
      target = prompts.length - 1;
    } else {
      if (!caretOnEdgeLine(textarea, up ? "first" : "last")) return false;
      target = current + (up ? -1 : 1);
      if (target < 0) return false;
    }
    event.preventDefault();
    const prompt = prompts[target];
    recalled = prompt ? { id: prompt.id, text: prompt.text } : null;
    draft = prompt?.text ?? "";
    // A recalled slash command would open the menu, which takes the arrows.
    commandMenuDismissed = true;
    caret = draft.length;
    void tick().then(() => textarea?.setSelectionRange(draft.length, draft.length));
    return true;
  }
  function keydown(event: KeyboardEvent) {
    if (commandKeydown(event) || recallKeydown(event)) return;
    if (
      event.key === "Enter" &&
      !event.shiftKey &&
      !isComposingKey(event) &&
      !window.matchMedia("(pointer: coarse)").matches
    ) {
      event.preventDefault();
      send(!running ? "send" : event.altKey ? "queue" : busyMode);
    }
  }
</script>

<svelte:document onfocusin={noteFocus} />

<!-- svelte-ignore a11y_click_events_have_key_events, a11y_no_noninteractive_element_interactions -->
<section
  class="acp-workspace"
  class:prompt-drop={promptDropActive}
  aria-label={`${label} chat`}
  onclick={focusComposerFromClick}
  bind:this={section}
  ondragenter={promptDragOver}
  ondragover={promptDragOver}
  ondragleave={promptDragLeave}
  ondrop={promptDrop}
  style:--font-size-acp={`${appearance.font_size}px`}
  style:--acp-font-family={appearance.font_family || undefined}
  style:--font-mono={appearance.font_family || undefined}
>
  <div
    class="conversation"
    bind:this={scroll}
    onscroll={onConversationScroll}
    {@attach overlayScrollbars({ axis: "both", host: section })}
  >
    <!-- The log is not live: streamed blocks would be read piecemeal. The
         region below announces the finished reply once the turn ends. -->
    <div
      class="messages"
      {@attach followGrowth}
      onclickcapture={noteToggle}
      role="log"
      aria-label="Conversation"
      aria-live="off"
      aria-busy={chatState?.busy ?? false}
    >
      {#if firstLoaded > 0}
        <div class="earlier">
          <Button
            size="sm"
            surface="soft"
            disabled={historyLoading || !connected}
            onclick={loadEarlier}
            label={historyLoading ? "Loading earlier messages…" : "Load earlier messages"}
          >
            {#if historyLoading}<Spinner size={12} label="" />{/if}
          </Button>
        </div>
      {/if}
      {#if loading}
        <!-- The composer's status announces it; this only shows it. -->
        <div class="loading" aria-hidden="true"><Spinner size={18} label="" /><span>{turnStatus.text}</span></div>
      {/if}
      {#if chatState && rows.length === 0}<p class="empty">Send a message to start working in this workspace.</p>{/if}
      {#each rows as row (row.key)}
        {#if row.kind === "tools"}
          <ChatToolGroup
            messages={row.messages}
            anchorId={row.key}
            openEntries={activityOpen}
            expanded={expandedTools}
            {expandedThoughts}
            {rawOpen}
            {contentScroll}
            onToggleThought={(id) => {
              expandedThoughts[id] = !expandedThoughts[id];
            }}
            onRawToggle={setRawOpen}
            onToggleGroup={setActivityOpen}
            onToggleTool={(id) => {
              expandedTools[id] = !expandedTools[id];
            }}
            {childCounts}
            streaming={!!chatState?.busy && row.messages.at(-1) === chatState.messages.at(-1)}
          />
        {:else}
          <ChatMessageView
            message={row.message}
            thoughtOpen={!!expandedThoughts[row.message.id]}
            onThoughtToggle={() => {
              expandedThoughts[row.message.id] = !expandedThoughts[row.message.id];
            }}
            streaming={!!chatState?.busy && row.id === lastIndex}
          />
        {/if}
      {/each}
      <!-- Prompts the agent has not received yet follow the transcript. -->
      {#each steers as steer (steer.id)}
        <ChatMessageView
          message={pendingMessage(steer)}
          thoughtOpen={false}
          onThoughtToggle={() => {}}
          delivery="steering"
        />
      {/each}
      {#each refusedQueue as prompt (prompt.id)}
        <div class="outgoing">
          <ChatMessageView
            message={pendingMessage(prompt)}
            thoughtOpen={false}
            onThoughtToggle={() => {}}
            delivery="refused"
          />
          <div class="outgoing__refused">
            <p>{prompt.refused}</p>
            <Button
              size="sm"
              surface="soft"
              disabled={!connected || stopped || disabled || !!chatState?.agentNoRestart}
              onclick={resumeQueue}
            >
              Retry
            </Button>
            <Button
              size="sm"
              surface="soft"
              disabled={
                !connected ||
                stopped ||
                disabled ||
                !!chatState?.agentNoRestart ||
                editing.some((entry) => entry.id === prompt.id)
              }
              onclick={() => editQueued(prompt)}
            >
              Edit
            </Button>
          </div>
        </div>
      {/each}
      {#each outbox as prompt (prompt.id)}
        <div class="outgoing">
          <ChatMessageView
            message={pendingMessage(prompt)}
            thoughtOpen={false}
            onThoughtToggle={() => {}}
            delivery={prompt.refused ? "refused" : "sending"}
          />
          {#if prompt.refused}
            <div class="outgoing__refused">
              <p>{prompt.refused}</p>
              <Button
                size="sm"
                surface="soft"
                disabled={!connected || stopped || disabled || !!chatState?.agentNoRestart}
                onclick={() => retry(prompt.id)}
              >
                Retry
              </Button>
              <Button size="sm" surface="soft" onclick={() => edit(prompt.id)}>Edit</Button>
            </div>
          {/if}
        </div>
      {/each}
      <!-- Questions read as part of the conversation, in the reply column,
           right after the message that asked them. -->
      {#each elicitations as elicitation (elicitation.id)}
        <Card level="default" padding="md" class="request request--question">
          <ChatElicitation
            {elicitation}
            onDraft={holdAnswer}
            disabled={!connected || disabled}
            onrespond={(response) => connection?.send({ type: "elicitation", id: elicitation.id, ...response })}
          />
        </Card>
      {/each}
      {#each chatState?.permissions ?? [] as permission (permission.id)}
        {@const detailed = !!(permission.toolContent?.length || permission.locations?.length || permission.rawInput)}
        <Card level="default" padding="md" class={detailed ? "request request--details" : "request"}>
          <div class="permission">
            <p class="permission-title">{permission.title || "Agent requests permission"}</p>
            {#if detailed}
              <ChatToolDetails
                message={{ ...permission, previousId: "", version: 0, role: "tool", text: permission.title }}
                id={`${uid}-${permission.id}`}
                fullPaths
                {contentScroll}
                rawInputOpen={rawOpen[permission.id]?.input ?? true}
                rawOutputOpen={false}
                onRawToggle={(field, open) => setRawOpen(permission.id, field, open)}
              />
            {/if}
            <div class="permission-actions">
              {#each permission.options as option (option.optionId)}
                <Button
                  size="sm"
                  disabled={!connected || disabled}
                  onclick={() => connection?.send({ type: "permission", id: permission.id, optionId: option.optionId })}
                >
                  {option.name}
                </Button>
              {/each}
            </div>
          </div>
        </Card>
      {/each}
    </div>
  </div>
  <div class="kit-sr-only" role="status" aria-atomic="true">{refusalAnnouncement}</div>
  <div class="kit-sr-only" aria-live="polite" aria-atomic="true">
    {#if chatState && !chatState.busy}
      {chatState.messages.at(-1)?.role === "assistant" ? chatState.messages.at(-1)?.text : ""}
    {/if}
  </div>
  {#if !follow}<button class="latest" type="button" onclick={followAgain}>Latest messages</button>{/if}
  {#if chatState?.agentExit && !chatState.starting}
    <div class="error agent-exit" role="alert">
      <p>{chatState.agentExit}{#if chatState.agentNoRestart}{" "}It can't be restarted.{/if}</p>
      {#if chatState.agentExitOutput}
        <pre {@attach overlayScrollbars({ axis: "both" })}>{chatState.agentExitOutput}</pre>
      {/if}
      {#if !chatState.agentNoRestart}
        <Button
          size="sm"
          surface="soft"
          disabled={!connected || disabled}
          onclick={() => {
            error = "";
            connection?.send({ type: "start" });
          }}
        >
          Restart agent
        </Button>
      {/if}
    </div>
  {/if}
  {#if chatState?.error}
    <div class="error" role="alert">
      <p>
        {chatState.error}{#if chatState.errorCode != null}
          {" "}<span class="error-code">ACP {chatState.errorCode}</span>
        {/if}
      </p>
      {#if chatState.errorData}<pre {@attach overlayScrollbars({ axis: "both" })}>{chatState.errorData}</pre>{/if}
      <Button
        size="sm"
        surface="soft"
        disabled={!connected || disabled}
        onclick={() => connection?.send({ type: "dismiss_error" })}
      >
        Dismiss error
      </Button>
    </div>
  {/if}
  {#if stalled}
    <div class="error" role="alert">
      <p>The chat did not load. The host accepted the connection but sent nothing.</p>
      <Button size="sm" surface="soft" {disabled} onclick={() => (connectionAttempt += 1)}>Retry</Button>
    </div>
  {/if}
  {#if error}
    <div class="error" role="alert">
      <p>{error}</p>
      {#if composerDead && !stalled}
        <Button size="sm" surface="soft" {disabled} onclick={() => (connectionAttempt += 1)}>Retry</Button>
      {/if}
    </div>
  {/if}
  <div class="dock">
    {#if chatState?.plan?.length || subagents.length || waitingQueue.length}
      <ChatDockRail
        plan={chatState?.plan ?? []}
        {subagents}
        queue={waitingQueue}
        {queuePaused}
        disabled={!connected || disabled || !!chatState?.agentNoRestart}
        suppressed={commandMatches.length > 0}
        onresume={resumeQueue}
        onunqueue={(id) => connection?.send({ type: "unqueue", id })}
        onmove={(id, index) =>
          connection?.send({
            type: "move",
            id,
            index: queue.findIndex((queued) => queued.id === waitingQueue[index]?.id),
          })
        }
      />
    {/if}
    {#if supervision}
      <div class="supervision" role="status">
        {#if supervised}
          <span>Supervised by {supervision.supervisor}</span>
          <Button
            size="sm"
            surface="soft"
            disabled={!connected || disabled || !!chatState?.agentNoRestart}
            onclick={() => connection?.send({ type: "takeover" })}
          >
            End supervision
          </Button>
        {:else}
          <span>Supervision by {supervision.supervisor} ended</span>
        {/if}
      </div>
    {/if}
    {#if !composerDead}
      <form
        class="composer"
        onsubmit={(event) => {
          event.preventDefault();
          send(running ? busyMode : "send");
        }}
      >
        {#if commandMatches.length}
          <ChatCommandMenu id={commandMenuId} commands={commandMatches} active={activeCommand} onpick={pickCommand} />
        {/if}
        {#if settingsOpen}
          <div class="settings-sheet">
            <strong>Agent settings</strong>
            <p>Remembered for this client on this host across workspaces.</p>
            <ChatSessionOptions
              options={otherOptions}
              disabled={optionsDisabled || !!chatState?.busy}
              onchange={configure}
            />
          </div>
        {/if}
        {#if images.length}
          <div class="attachments" aria-label="Attached images">
            {#each images as image (image.id)}
              <div class="attachment">
                {#if image.content}
                  <img src={mediaDataURL(image.content, "image")} alt={image.name} />
                {:else}
                  <Spinner size={18} />
                {/if}
                <button
                  type="button"
                  aria-label={`Remove ${image.name}`}
                  title={`Remove ${image.name}`}
                  onclick={() => removeImage(image.id)}
                >
                  <X size={14} aria-hidden="true" />
                </button>
              </div>
            {/each}
          </div>
        {/if}
        <div class="input">
          <textarea
            bind:this={textarea}
            aria-label="Message agent"
            aria-autocomplete="list"
            aria-controls={commandMatches.length ? commandMenuId : undefined}
            aria-activedescendant={commandMatches.length ? `${commandMenuId}-${activeCommand}` : undefined}
            aria-describedby={inputHint ? `${uid}-input-hint` : undefined}
            placeholder={composerPlaceholder}
            bind:value={draft}
            onpaste={paste}
            onkeydown={keydown}
            oninput={() => {
              recalled = null;
              commandMenuDismissed = false;
              commandHighlight = 0;
              syncCaret();
            }}
            onkeyup={syncCaret}
            onclick={syncCaret}
            rows="2"
            disabled={disabled || !accepting}
          ></textarea>
          <!-- Placeholder-style hint after an inserted command, which a native
             placeholder cannot show once the field holds text. -->
          {#if inputHint}
            <div class="input-hint" id={`${uid}-input-hint`}>
              <span class="input-hint__typed" aria-hidden="true">{draft}</span>{inputHint}
            </div>
          {/if}
        </div>
        <div class="toolbar">
          <div class="chips">
            {#each primaryOptions as option (option.id)}
              <ChatOptionMenu {option} disabled={optionsDisabled} onchange={(value) => configure(option.id, value)} />
            {/each}
            {#if otherOptions.length}
              <button
                type="button"
                class="tb-chip"
                aria-label="Agent settings"
                aria-expanded={settingsOpen}
                title="Agent settings"
                onclick={() => (settingsOpen = !settingsOpen)}
              >
                <Settings size={14} />
              </button>
            {/if}
            <!-- Hidden while the agent works: it cannot reload then, and the turn
               controls need the room on a phone. -->
            {#if !working}
              <button
                type="button"
                class="tb-chip"
                aria-label="Reload agent"
                title="Reload agent"
                disabled={reloadDisabled}
                onclick={reloadAgent}
              >
                <RefreshCw size={14} aria-hidden="true" />
              </button>
            {/if}
          </div>
          <span class={turnStatus.hidden ? "kit-sr-only" : "turn-status"} role="status">{turnStatus.text}</span>
          <!-- A degraded start stays quiet here: the chat works, so it is not an
             error and never takes space from the conversation. -->
          {#if notices.length}
            <span class="chat-notice">
              <Tooltip align="end" focusable openDelayMs={0}>
                <AlertIcon size={14} role="img" aria-label={notices.join(" ")} />
                {#snippet content()}
                  {#each notices as notice, index (index)}<p class="chat-notice__text">{notice}</p>{/each}
                {/snippet}
              </Tooltip>
            </span>
          {/if}
          <div class="send-cluster">
            {#if running && steeringSupported}
              <button
                type="button"
                class="tb-chip tb-chip--queue"
                aria-label="Queue"
                aria-keyshortcuts="Alt+Enter"
                title={`Queue for after this reply (${queueShortcutLabel})`}
                disabled={!canSend}
                onclick={() => send("queue")}
              >
                <ListPlus size={14} aria-hidden="true" /><span>Queue</span>
              </button>
            {/if}
            <!-- The slot keeps its width while empty, so the spinner appearing
               never takes room from the chips and wraps the row. A status shown
               as text takes its place, next to the buttons it describes. -->
            {#if turnStatus.spinner || turnStatus.hidden}
              <span class="turn-spinner" aria-hidden="true">
                {#if turnStatus.spinner}<Spinner size={14} label="" />{/if}
              </span>
            {/if}
            {#if (running || stopping || chatState?.agentTurn) && !chatState?.externalReadOnly}
              <button
                type="button"
                class="round stop"
                aria-label="Stop reply"
                title={stopping ? "Stopping…" : "Stop reply"}
                disabled={stopping || !connected || disabled}
                onclick={() => connection?.send({ type: "cancel" })}
              >
                <Square size={13} fill="currentColor" strokeWidth={0} />
              </button>
            {/if}
            {#if !running}
              <button
                type="submit"
                class="round send"
                aria-label="Send"
                title="Send (Enter) · new line (Shift+Enter)"
                disabled={!canSend}
              >
                <ArrowUp size={16} />
              </button>
            {:else if steeringSupported}
              <button
                type="submit"
                class="round send"
                aria-label="Steer reply"
                title="Steer reply (Enter) · new line (Shift+Enter)"
                disabled={!canSend}
              >
                <CornerDownLeft size={16} />
              </button>
            {:else}
              <button
                type="submit"
                class="round send"
                aria-label="Queue message"
                title="Queue message (Enter) · new line (Shift+Enter)"
                disabled={!canSend}
              >
                <ListPlus size={16} />
              </button>
            {/if}
          </div>
        </div>
      </form>
    {/if}
  </div>
</section>

<style>
  /* One reading column for everything in the pane: the conversation, notices,
     requests, and the composer share its width and edges. */
  .acp-workspace {
    --acp-column: 64rem;
    --acp-gutter: 5.5rem;
    container: acp-pane / inline-size;
    display: flex;
    flex-direction: column;
    min-width: 0;
    min-height: 0;
    height: 100%;
    background: var(--bg-primary);
    color: var(--text-primary);
  }
  .acp-workspace {
    --font-size-xs: calc(var(--font-size-acp) * 11 / 13);
    --font-size-sm: calc(var(--font-size-acp) * 12 / 13);
    --font-size-md: var(--font-size-acp);
    --font-size-lg: calc(var(--font-size-acp) * 14 / 13);
    --font-size-xl: calc(var(--font-size-acp) * 18 / 13);
    --font-size-2xl: calc(var(--font-size-acp) * 24 / 13);
    font-family: var(--acp-font-family, var(--font-sans));
    font-size: var(--font-size-acp);
  }
  /* Wraps before the option chips give up any width, but keeps a short status
     to two lines, which fit the control row's height on touch. At large chat
     fonts the floor stops at a quarter of the composer and words break, so the
     status never pushes the send controls out of the composer. */
  .turn-status {
    flex: 0 1000 auto;
    min-width: min(10ch, 25cqi);
    overflow-wrap: anywhere;
    align-self: center;
    font-size: var(--font-size-sm);
    color: var(--text-secondary);
    text-align: end;
  }
  .turn-spinner {
    display: inline-flex;
    flex: none;
    width: 14px;
  }
  .chat-notice {
    display: flex;
    flex: none;
    align-self: center;
    color: var(--accent-amber);
  }
  .chat-notice :global(.kit-tooltip-trigger) {
    align-items: center;
    justify-content: center;
  }
  .chat-notice__text {
    margin: 0;
  }
  .chat-notice__text + .chat-notice__text {
    margin-top: var(--space-3);
  }
  .conversation {
    flex: 1;
    min-height: 0;
    overflow: auto;
    overscroll-behavior: contain;
    container: acp-conversation / inline-size;
  }
  .messages {
    display: flex;
    flex-direction: column;
    gap: var(--space-6);
    max-width: var(--acp-column);
    margin: 0 auto;
    padding: var(--space-6);
    overflow-wrap: anywhere;
  }
  .empty {
    color: var(--text-secondary);
  }
  /* Appears only once a load takes long enough to notice, so a fast one does
     not flash. */
  .loading {
    display: flex;
    align-items: center;
    justify-content: center;
    gap: var(--space-3);
    padding-block: var(--space-8);
    color: var(--text-secondary);
    animation: chat-loading-appear 150ms ease-out 400ms both;
  }
  @keyframes chat-loading-appear {
    from {
      opacity: 0;
    }
    to {
      opacity: 1;
    }
  }
  @media (prefers-reduced-motion: reduce) {
    .loading {
      animation-duration: 0s;
    }
  }
  .dock,
  .error {
    width: 100%;
    max-width: var(--acp-column);
    margin-inline: auto;
    padding-inline: var(--space-6);
  }
  .messages > :global(.request) {
    align-self: flex-start;
    width: 100%;
    max-width: 36rem;
  }
  .messages > :global(.request--question),
  .messages > :global(.request--details) {
    max-width: none;
  }
  .permission {
    display: flex;
    flex-direction: column;
    gap: var(--space-4);
    min-width: 0;
  }
  /* The card supplies the spacing that a tool row's details bring along. */
  .permission :global(.details) {
    padding: 0;
  }
  .permission :global(.details .kit-disclosure--plain > .kit-disclosure__content) {
    padding-bottom: 0;
  }
  .permission-title {
    margin: 0;
    color: var(--text-primary);
    white-space: pre-wrap;
    overflow-wrap: anywhere;
  }
  .permission-actions {
    display: flex;
    flex-wrap: wrap;
    gap: var(--space-2);
  }
  /* Block axis only: the shared column rule above centers errors with
     margin-inline and owns their inline padding. */
  .error {
    color: var(--accent-red);
    margin-block: 0;
    padding-block: var(--space-4);
    overflow-wrap: anywhere;
  }
  .error p {
    margin: 0;
  }
  .agent-exit > :global(button) {
    margin-top: var(--space-3);
  }
  .error-code {
    font-family: var(--font-mono);
    font-size: var(--font-size-xs);
    color: var(--text-secondary);
  }
  .error pre {
    max-height: 10rem;
    overflow: auto;
    margin: var(--space-3) 0 0;
    color: var(--text-primary);
    font-size: var(--font-size-xs);
    white-space: pre-wrap;
  }
  .earlier {
    display: flex;
    justify-content: center;
  }
  .outgoing {
    display: flex;
    flex-direction: column;
    gap: var(--space-2);
  }
  .outgoing__refused {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    justify-content: flex-end;
    gap: var(--space-2);
  }
  .outgoing__refused p {
    margin: 0;
    color: var(--accent-red);
    font-size: var(--font-size-xs);
    overflow-wrap: anywhere;
  }
  .latest {
    align-self: center;
    padding: var(--space-3) var(--space-5);
    color: var(--text-primary);
    border: 1px solid var(--border-default);
    background: var(--bg-surface);
    border-radius: var(--radius-md);
    font: inherit;
  }
  @media (pointer: coarse) {
    .messages,
    .dock,
    .error {
      padding-inline: var(--space-4);
    }
    .earlier :global(button) {
      min-height: var(--mobile-chrome-hit-target);
    }
    .chat-notice :global(.kit-tooltip-trigger) {
      min-width: 24px;
      min-height: 24px;
    }
  }
  /* Reserve the message time/copy gutter (ChatMessageView .gutter) only when
     the pane is wide enough; narrow panes go without it. Declared after the
     touch padding so a wide touch pane still reserves the gutter. */
  @container acp-conversation (min-width: 40rem) {
    .messages {
      padding-left: calc(var(--space-4) + var(--acp-gutter));
    }
  }
  @container acp-pane (min-width: 40rem) {
    .dock,
    .error {
      padding-left: calc(var(--space-4) + var(--acp-gutter));
    }
  }
  .attachments {
    display: flex;
    flex-wrap: wrap;
    gap: var(--space-3);
    padding: var(--space-3);
  }
  .attachment {
    position: relative;
    display: flex;
    align-items: center;
    justify-content: center;
    width: 5rem;
    height: 5rem;
    border: 1px solid var(--border-default);
    border-radius: var(--radius-md);
  }
  .attachment img {
    width: 100%;
    height: 100%;
    object-fit: contain;
    border-radius: inherit;
  }
  .attachment button {
    position: absolute;
    top: 0;
    right: 0;
    display: flex;
    align-items: center;
    justify-content: center;
    width: 1.5rem;
    height: 1.5rem;
    padding: 0;
    border: 1px solid var(--border-default);
    border-radius: var(--radius-sm);
    background: var(--bg-surface);
    color: var(--text-primary);
    cursor: pointer;
  }
  .attachment button:focus-visible {
    outline: 2px solid var(--accent-blue);
    outline-offset: 2px;
  }
  @media (pointer: coarse) {
    .attachment button {
      width: var(--mobile-chrome-hit-target);
      height: var(--mobile-chrome-hit-target);
    }
  }
  .dock {
    position: relative;
    flex: none;
    display: flex;
    flex-direction: column;
    gap: var(--space-4);
    padding-block: var(--space-2) var(--space-5);
  }
  .supervision {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    justify-content: space-between;
    gap: var(--space-3);
    padding-block: var(--space-2);
    font-size: var(--font-size-sm);
    color: var(--text-secondary);
  }
  .supervision > span {
    min-width: 0;
    overflow-wrap: anywhere;
  }
  .composer {
    position: relative;
    container-type: inline-size;
    display: flex;
    flex-direction: column;
    background: var(--bg-surface);
    border: 1px solid var(--border-default);
    border-radius: var(--radius-md);
    transition: border-color var(--transition-fast) ease-out;
  }
  .composer:hover {
    border-color: color-mix(in srgb, var(--text-muted) 60%, var(--border-default));
  }
  .composer:focus-within,
  .prompt-drop .composer {
    border-color: var(--accent-blue);
  }
  .prompt-drop .composer {
    box-shadow: 0 0 0 2px color-mix(in srgb, var(--accent-blue) 35%, transparent);
  }
  textarea {
    box-sizing: border-box;
    width: 100%;
    min-height: 56px;
    max-height: 40vh;
    padding: var(--space-5) var(--space-5) var(--space-3);
    border: 0;
    background: transparent;
    color: var(--text-primary);
    font: inherit;
    line-height: 1.5;
    resize: none;
    field-sizing: content;
  }
  .input {
    position: relative;
  }
  .input-hint {
    position: absolute;
    inset: 0;
    overflow: hidden;
    padding: var(--space-5) var(--space-5) var(--space-3);
    color: var(--text-secondary);
    line-height: 1.5;
    white-space: pre-wrap;
    overflow-wrap: break-word;
    pointer-events: none;
  }
  .input-hint__typed {
    visibility: hidden;
  }
  textarea::placeholder {
    color: var(--text-secondary);
  }
  textarea:focus-visible {
    outline: none;
  }
  textarea:disabled {
    cursor: not-allowed;
  }
  .toolbar {
    display: flex;
    align-items: flex-end;
    gap: var(--space-3);
    padding: var(--space-3) var(--space-3) var(--space-3) var(--space-4);
  }
  /* Effort and app tools keep their width. The agent and model menus start
     from zero and grow only to their own content, so their names truncate
     before any control leaves the row; the row wraps only when even their
     minimum widths cannot fit. Full names are in the tooltips. */
  .chips {
    flex: 1 1 auto;
    min-width: 0;
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: var(--space-1);
  }
  .chips > :global(.opt) {
    display: flex;
    flex: 1 1 0;
    min-width: 0;
    max-width: max-content;
  }
  .chips > :global(.opt--fixed) {
    flex: none;
  }
  /* Shrinking stops before the agent mark and its caret, or the model's
     first letters, are cut. The menu wrapper holds the floor so the chip
     inside cannot spill into its neighbour. */
  .chips > :global(.opt:first-child) {
    min-width: 44px;
  }
  .chips > :global(.opt--model) {
    min-width: 40px;
  }
  .chips > :global(.opt--model) > :global(.kit-typeahead) {
    flex: 1 1 auto;
    min-width: 0;
  }
  .chips > :global(.opt) :global(.tb-chip) {
    flex: 1 1 auto;
  }

  /* Toolbar chips: quiet ghost controls that gain a surface on hover. */
  .acp-workspace :global(.tb-chip) {
    flex: 0 1 auto;
    min-width: 0;
    overflow: hidden;
    display: inline-flex;
    align-items: center;
    justify-content: flex-start;
    gap: var(--space-2);
    min-height: 26px;
    padding: 0 var(--space-3);
    border: 1px solid transparent;
    border-radius: var(--radius-sm);
    background: transparent;
    color: var(--text-secondary);
    font: inherit;
    font-size: var(--font-size-sm);
    cursor: pointer;
    transition:
      background var(--transition-fast) ease-out,
      border-color var(--transition-fast) ease-out,
      color var(--transition-fast) ease-out;
  }
  .acp-workspace :global(.tb-chip:hover:not(:disabled)) {
    background: var(--bg-surface-hover);
    border-color: transparent;
    color: var(--text-primary);
  }
  .acp-workspace :global(.tb-chip[aria-expanded="true"]) {
    background: var(--bg-inset);
    border-color: var(--border-default);
    color: var(--text-primary);
  }
  .acp-workspace :global(.tb-chip:focus-visible) {
    outline: var(--focus-ring);
    outline-offset: 1px;
  }
  .acp-workspace :global(.tb-chip.tb-chip--tools) {
    flex: none;
  }
  .acp-workspace :global(.tb-chip--agent) {
    color: var(--text-primary);
    font-weight: var(--font-weight-medium);
  }
  .acp-workspace :global(.tb-chip--large) {
    height: 28px;
    padding: 0 var(--space-4);
    border-color: var(--border-default);
    background: var(--bg-surface);
  }
  .acp-workspace :global(.tb-chip__label) {
    min-width: 0;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }
  .acp-workspace :global(.tb-chip--agent .tb-chip__label) {
    max-width: 12ch;
  }

  /* In a narrow composer the effort bars, the agent mark, and the queue icon
     carry their meaning on their own; names stay in the tooltips and accessible
     labels. The queue label goes first because stop and a status share its row. */
  @container (max-width: 420px) {
    .tb-chip--queue span {
      display: none;
    }
  }
  @container (max-width: 320px) {
    .acp-workspace :global(.opt--effort .tb-chip__label) {
      display: none;
    }
  }
  @container (max-width: 260px) {
    .acp-workspace :global(.tb-chip--agent:not(.tb-chip--large) .tb-chip__label),
    .acp-workspace :global(.tb-chip--tools .tb-chip__label) {
      display: none;
    }
  }
  .acp-workspace :global(.tb-chip--large .tb-chip__label) {
    max-width: none;
  }
  .acp-workspace :global(.opt--model .tb-chip__label) {
    max-width: 16ch;
  }
  .acp-workspace :global(.tb-chip__caret) {
    flex: none;
    color: var(--text-secondary);
  }

  .settings-sheet {
    padding: var(--space-5);
    border-bottom: 1px solid var(--border-muted);
  }
  .settings-sheet p {
    margin: var(--space-2) 0 var(--space-4);
    font-size: var(--font-size-xs);
    color: var(--text-secondary);
  }
  .send-cluster {
    flex: none;
    display: flex;
    align-items: center;
    gap: var(--space-2);
  }
  /* The one round control in the panel: send and stop read as the verbs. */
  .round {
    display: inline-grid;
    place-items: center;
    width: 30px;
    height: 30px;
    padding: 0;
    border-radius: 50%;
    font: inherit;
    cursor: pointer;
    transition:
      background var(--transition-fast) ease-out,
      color var(--transition-fast) ease-out;
  }
  .send {
    border: 1px solid var(--accent-blue);
    background: var(--accent-blue);
    color: var(--bg-surface);
  }
  .send:hover:not(:disabled) {
    background: color-mix(in srgb, var(--accent-blue) 86%, var(--text-primary));
  }
  .send:disabled {
    border-color: var(--border-default);
    background: var(--bg-inset);
    color: var(--text-secondary);
  }
  .stop {
    border: 1px solid transparent;
    background: transparent;
    color: var(--text-primary);
  }
  .stop:hover:not(:disabled) {
    background: color-mix(in srgb, var(--accent-red) 10%, var(--bg-surface));
    color: color-mix(in srgb, var(--accent-red) 80%, var(--text-primary));
  }
  .stop:disabled {
    color: var(--text-muted);
    cursor: default;
  }
  .round:focus-visible {
    outline: var(--focus-ring);
    outline-offset: 2px;
  }

  @media (pointer: coarse) {
    .acp-workspace :global(.tb-chip),
    .round,
    .permission-actions :global(button) {
      min-width: var(--mobile-chrome-hit-target);
      min-height: var(--mobile-chrome-hit-target);
    }
    /* Enter inserts a newline on touch keyboards, so the key hints do not apply. */
    .acp-workspace {
      --font-size-xs: calc(var(--font-size-acp) * 12 / 13);
      --font-size-sm: var(--font-size-acp);
      --font-size-md: calc(var(--font-size-acp) * 15 / 13);
      --font-size-lg: calc(var(--font-size-acp) * 16 / 13);
      --font-size-xl: calc(var(--font-size-acp) * 17 / 13);
      --font-size-2xl: calc(var(--font-size-acp) * 22 / 13);
    }
    .messages {
      gap: var(--space-4);
      padding-block: var(--space-4);
      font-size: max(var(--font-size-acp), var(--font-size-phone-prose));
    }
    .messages :global(.markdown) {
      font-size: inherit;
    }
    .permission-title {
      font-size: var(--font-size-sm);
    }
    textarea,
    .input-hint {
      padding-block: var(--space-3);
      font-size: max(var(--font-size-acp), var(--font-size-touch-field));
    }
    textarea {
      min-height: var(--mobile-chrome-hit-target);
    }
    .toolbar {
      padding-block: var(--space-2);
    }
    /* The workspace layout owns the device safe area, not each chat pane. */
    .dock {
      padding: var(--space-2) var(--space-4) var(--space-4);
    }
  }
</style>
