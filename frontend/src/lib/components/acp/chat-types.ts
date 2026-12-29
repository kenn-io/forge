import { Schema } from "effect";

const optionalText = Schema.optional(Schema.NullOr(Schema.String));
// A non-text ACP content block. `type` stays open so a block kind this UI does
// not know yet degrades instead of failing the whole frame.
export const ChatContentSchema = Schema.Struct({
  type: Schema.String,
  text: optionalText,
  mimeType: optionalText,
  data: optionalText,
  uri: optionalText,
  name: optionalText,
  title: optionalText,
  description: optionalText,
  size: Schema.optional(Schema.NullOr(Schema.Number)),
});
export type ChatContent = typeof ChatContentSchema.Type;
export const ToolContentSchema = Schema.Struct({
  type: Schema.String,
  content: Schema.optional(Schema.NullOr(ChatContentSchema)),
  path: optionalText,
  oldText: optionalText,
  newText: optionalText,
  // Diff items: "delete" when the change removes the file.
  kind: optionalText,
  terminalId: optionalText,
  // Terminal items: the command's latest output (up to 64 KiB) and exit code.
  output: optionalText,
  exitCode: Schema.optional(Schema.NullOr(Schema.Number)),
});
export type ToolContent = typeof ToolContentSchema.Type;
// Who submitted a prompt: a person in Forge, or a coordinator agent.
// Absent from transcripts saved before senders were recorded.
const ChatSenderSchema = Schema.Struct({
  kind: Schema.Literals(["user", "coordinator"]),
  name: optionalText,
});
export type ChatSender = typeof ChatSenderSchema.Type;
/** Names a prompt's sender; people see their own prompts as "You". */
export function senderLabel(sender: ChatSender | null | undefined): string {
  if (sender?.kind !== "coordinator") return "You";
  return sender.name ? `Coordinator ${sender.name}` : "Coordinator";
}
export const ChatMessageSchema = Schema.Struct({
  id: Schema.String,
  previousId: Schema.String,
  version: Schema.Number,
  role: Schema.Literals(["user", "assistant", "thought", "tool"]),
  sender: Schema.optional(Schema.NullOr(ChatSenderSchema)),
  text: Schema.String,
  images: Schema.optional(Schema.Array(ChatContentSchema)),
  createdAt: Schema.optional(Schema.String),
  submissionId: Schema.optional(Schema.String),
  toolCallId: Schema.optional(Schema.String),
  status: Schema.optional(Schema.String),
  // A tool call that runs a delegated sub-agent, and the sub-agent tool call
  // that a nested tool call was made inside.
  subagent: Schema.optional(Schema.NullOr(Schema.Boolean)),
  parentToolCallId: Schema.optional(Schema.NullOr(Schema.String)),
  messageId: optionalText,
  content: Schema.optional(Schema.NullOr(ChatContentSchema)),
  kind: optionalText,
  toolContent: Schema.optional(Schema.NullOr(Schema.Array(ToolContentSchema))),
  locations: Schema.optional(
    Schema.NullOr(
      Schema.Array(Schema.Struct({ path: Schema.String, line: Schema.optional(Schema.NullOr(Schema.Number)) })),
    ),
  ),
  // Pretty-printed JSON of the tool call's raw input and output.
  rawInput: optionalText,
  rawOutput: optionalText,
  // The host left out this tool call's input, output, and non-inline content;
  // a toolDetails command returns them.
  detailsOmitted: Schema.optional(Schema.NullOr(Schema.Boolean)),
  // Local media files referenced from Markdown in text, resolved by the chat
  // socket on the execution host, keyed by their Markdown destination.
  inlineMedia: Schema.optional(Schema.NullOr(Schema.Record(Schema.String, ChatContentSchema))),
});
export type ChatMessage = typeof ChatMessageSchema.Type;
// ACP tool calls without a reported status have not started yet.
export function toolStatus(message: ChatMessage): string {
  return message.status ?? "pending";
}
const ConfigChoiceSchema = Schema.Struct({ value: Schema.String, name: Schema.String });
export const SessionConfigOptionSchema = Schema.Struct({
  id: Schema.String,
  name: Schema.String,
  description: Schema.optional(Schema.String),
  category: Schema.optional(Schema.String),
  type: Schema.String,
  currentValue: Schema.String,
  options: Schema.Array(
    Schema.Union([
      ConfigChoiceSchema,
      Schema.Struct({ group: Schema.String, name: Schema.String, options: Schema.Array(ConfigChoiceSchema) }),
    ]),
  ),
});
export type SessionConfigOption = typeof SessionConfigOptionSchema.Type;
// Go encodes nil maps and slices as null, so optional collections accept it.
export const ElicitationSchema = Schema.Struct({
  id: Schema.String,
  message: Schema.String,
  schema: Schema.Struct({
    title: Schema.optional(Schema.NullOr(Schema.String)),
    description: Schema.optional(Schema.NullOr(Schema.String)),
    properties: Schema.NullOr(Schema.Record(Schema.String, Schema.Unknown)),
    required: Schema.optional(Schema.NullOr(Schema.Array(Schema.String))),
  }),
});
export type Elicitation = typeof ElicitationSchema.Type;
// A prompt the host accepted that is not in the transcript yet.
const PendingPromptSchema = Schema.Struct({
  id: Schema.String,
  text: Schema.String,
  images: Schema.optional(Schema.Array(ChatContentSchema)),
  sender: Schema.optional(Schema.NullOr(ChatSenderSchema)),
  // Why the host could not send this queued prompt.
  refused: Schema.optional(Schema.NullOr(Schema.String)),
});
export const AgentCommandSchema = Schema.Struct({
  name: Schema.String,
  description: Schema.String,
  inputHint: Schema.optional(Schema.NullOr(Schema.String)),
});
export type AgentCommand = typeof AgentCommandSchema.Type;
export const ChatStateSchema = Schema.Struct({
  messages: Schema.Array(ChatMessageSchema),
  configOptions: Schema.Array(SessionConfigOptionSchema),
  configuring: Schema.Boolean,
  // Transcript index of messages[0] and the transcript's total length.
  // Snapshots carry only the latest window of the transcript.
  messageOffset: Schema.Number,
  messageCount: Schema.Number,
  messageCursor: Schema.Number,
  lastMessageId: Schema.String,
  permissions: Schema.Array(
    Schema.Struct({
      id: Schema.String,
      title: Schema.String,
      options: Schema.Array(Schema.Struct({ optionId: Schema.String, name: Schema.String, kind: Schema.String })),
      // Details of the tool call the agent asks to run.
      toolContent: ChatMessageSchema.fields.toolContent,
      locations: ChatMessageSchema.fields.locations,
      rawInput: ChatMessageSchema.fields.rawInput,
    }),
  ),
  // Absent or null from daemons that predate elicitation, slash commands,
  // and prompt queueing/steering.
  elicitations: Schema.optional(Schema.NullOr(Schema.Array(ElicitationSchema))),
  commands: Schema.optional(Schema.NullOr(Schema.Array(AgentCommandSchema))),
  queue: Schema.optional(Schema.NullOr(Schema.Array(PendingPromptSchema))),
  queuePaused: Schema.optional(Schema.NullOr(Schema.Boolean)),
  steeringSupported: Schema.optional(Schema.NullOr(Schema.Boolean)),
  steering: Schema.optional(Schema.NullOr(Schema.Boolean)),
  // Steers the host accepted that the agent has not taken yet, oldest first.
  steers: Schema.optional(Schema.NullOr(Schema.Array(PendingPromptSchema))),
  // Submission IDs people removed from the queue; a removal is confirmed here.
  withdrawn: Schema.optional(Schema.NullOr(Schema.Array(Schema.String))),
  stopping: Schema.optional(Schema.NullOr(Schema.Boolean)),
  plan: Schema.optional(
    Schema.NullOr(
      Schema.Array(Schema.Struct({ content: Schema.String, priority: Schema.String, status: Schema.String })),
    ),
  ),
  // Present while a coordinator supervises the chat, or after a person ended
  // its supervision.
  supervision: Schema.optional(
    Schema.NullOr(Schema.Struct({ supervisor: Schema.String, generation: Schema.Number, takenOver: Schema.Boolean })),
  ),
  busy: Schema.Boolean,
  // The agent works outside a prompt turn: a command it sent to the
  // background runs, or it replies in a turn it started itself.
  background: Schema.optional(Schema.NullOr(Schema.Boolean)),
  // A turn the agent started itself runs, which a stop request can interrupt.
  agentTurn: Schema.optional(Schema.NullOr(Schema.Boolean)),
  connected: Schema.Boolean,
  // The agent is not running and the state is the saved session's; the next
  // message starts it. Starting is true while that start runs.
  dormant: Schema.optional(Schema.NullOr(Schema.Boolean)),
  starting: Schema.optional(Schema.NullOr(Schema.Boolean)),
  // The chat mirrors an agent running outside Forge in a terminal Forge cannot
  // type into, so it takes no input until that agent exits.
  externalReadOnly: Schema.optional(Schema.NullOr(Schema.Boolean)),
  // The mirrored agent's turn waits for an approval or an answer given where
  // that agent runs.
  externalAwaitingInput: Schema.optional(Schema.NullOr(Schema.Boolean)),
  // Degraded but usable session start, such as Forge tools being unavailable.
  notices: Schema.optional(Schema.NullOr(Schema.Array(Schema.String))),
  agentExit: Schema.optional(Schema.String),
  agentExitOutput: Schema.optional(Schema.String),
  agentNoRestart: Schema.optional(Schema.Boolean),
  error: Schema.String,
  // Present when the agent answered with a JSON-RPC error; data is pretty JSON.
  errorCode: Schema.optional(Schema.NullOr(Schema.Number)),
  errorData: Schema.optional(Schema.NullOr(Schema.String)),
});
export type ChatState = typeof ChatStateSchema.Type;
export type PromptMode = "send" | "queue" | "steer";
export type ChatCommand =
  | { type: "prompt"; mode: PromptMode; text: string; id: string; images?: readonly ChatContent[] }
  | { type: "unqueue"; id: string }
  | { type: "move"; id: string; index: number }
  | { type: "start" }
  // Stops an idle running agent and keeps its session; the chat then reads as
  // dormant, and a start runs the installed agent version.
  | { type: "reload" }
  | { type: "resume" }
  | { type: "dismiss_error" }
  | { type: "history"; beforeId: string; limit: number }
  // beforeId names the entry after the tool call, or none for the last entry.
  | { type: "toolDetails"; id: string; beforeId: string }
  | { type: "cancel" }
  | { type: "takeover" }
  | { type: "config"; id: string; value: string }
  | { type: "permission"; id: string; optionId: string }
  | { type: "elicitation"; id: string; action: "accept"; content: Record<string, unknown> }
  | { type: "elicitation"; id: string; action: "decline" | "cancel" };
