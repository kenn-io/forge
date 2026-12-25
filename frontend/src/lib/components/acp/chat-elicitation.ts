import type { Elicitation } from "./chat-types.js";

// Form model for the ACP/MCP restricted elicitation schema: a flat object of
// primitive properties. Anything outside that vocabulary degrades to a plain
// text field whose string value is sent as typed.

// An option's description and preview are secondary text shown with the
// choice; preview carries mockups or snippets from the Claude ACP adapter's
// AskUserQuestion bridge.
export type ElicitationChoice = { value: string; label: string; description: string; preview: string };
export type ElicitationTextFormat = "email" | "uri" | "date" | "date-time";
type FieldBase = {
  key: string;
  label: string;
  description: string;
  required: boolean;
  // Set on a Codex note box: the key of the question it adds to or answers.
  noteFor: string | undefined;
};
export type ElicitationField =
  | (FieldBase & {
      kind: "text";
      format: ElicitationTextFormat | undefined;
      minLength: number | undefined;
      maxLength: number | undefined;
      initial: string;
    })
  | (FieldBase & {
      kind: "number";
      integer: boolean;
      minimum: number | undefined;
      maximum: number | undefined;
      initial: string;
    })
  | (FieldBase & { kind: "boolean"; initial: boolean })
  | (FieldBase & { kind: "select"; choices: ElicitationChoice[]; initial: string })
  | (FieldBase & {
      kind: "multi";
      choices: ElicitationChoice[];
      minItems: number | undefined;
      maxItems: number | undefined;
      initial: string[];
    });
export type ElicitationValue = string | boolean | string[];
export type ElicitationValues = Record<string, ElicitationValue>;
export type ElicitationResponse =
  | { action: "accept"; content: Record<string, unknown> }
  | { action: "decline" | "cancel" };

type Json = Record<string, unknown>;

function record(value: unknown): Json | undefined {
  return typeof value === "object" && value !== null && !Array.isArray(value) ? (value as Json) : undefined;
}

function text(value: unknown): string | undefined {
  return typeof value === "string" ? value : undefined;
}

function finite(value: unknown): number | undefined {
  return typeof value === "number" && Number.isFinite(value) ? value : undefined;
}

function stringList(value: unknown): string[] {
  return Array.isArray(value) ? value.filter((item): item is string => typeof item === "string") : [];
}

const optionMetaKey = "_claude/askUserQuestionOption";

function optionPreview(option: Json | undefined): string {
  return text(record(record(option?._meta)?.[optionMetaKey])?.preview) ?? "";
}

// Single and multi-select schemas spell choices as `enum` (+ optional
// `enumNames`) or as `oneOf`/`anyOf` lists of `{const, title, description}`.
function choicesOf(schema: Json): ElicitationChoice[] | undefined {
  if (Array.isArray(schema.enum)) {
    const names: unknown[] = Array.isArray(schema.enumNames) ? schema.enumNames : [];
    return schema.enum.flatMap((value: unknown, index) => {
      if (typeof value !== "string") return [];
      return [{ value, label: text(names[index]) || value, description: "", preview: "" }];
    });
  }
  const titled = Array.isArray(schema.oneOf) ? schema.oneOf : Array.isArray(schema.anyOf) ? schema.anyOf : undefined;
  if (!titled) return undefined;
  return titled.flatMap((entry) => {
    const option = record(entry);
    const value = text(option?.const);
    if (value === undefined) return [];
    return [
      {
        value,
        label: text(option?.title) || value,
        description: text(option?.description) ?? "",
        preview: optionPreview(option),
      },
    ];
  });
}

// codex-acp marks the optional note box beside a question in its `_meta`.
function noteFor(property: Json): string | undefined {
  const codex = record(record(property._meta)?.codex);
  return codex?.role === "user_note" ? text(codex.questionId) : undefined;
}

function textFormat(value: unknown): ElicitationTextFormat | undefined {
  return value === "email" || value === "uri" || value === "date" || value === "date-time" ? value : undefined;
}

export function elicitationFields(schema: Elicitation["schema"]): ElicitationField[] {
  const required = new Set(schema.required ?? []);
  // The agent's property order does not survive the host (a decoded map), so
  // show what the agent needs first; the stable sort keeps the rest in order.
  const entries = Object.entries(schema.properties ?? {}).sort(
    ([left], [right]) => Number(required.has(right)) - Number(required.has(left)),
  );
  return entries.map(([key, raw]): ElicitationField => {
    const property = record(raw) ?? {};
    const base: FieldBase = {
      key,
      label: text(property.title) || key,
      description: text(property.description) ?? "",
      required: required.has(key),
      noteFor: noteFor(property),
    };
    const fallback = property.default;
    if (property.type === "boolean") {
      return { ...base, kind: "boolean", initial: fallback === true };
    }
    if (property.type === "number" || property.type === "integer") {
      const initial = finite(fallback);
      return {
        ...base,
        kind: "number",
        integer: property.type === "integer",
        minimum: finite(property.minimum),
        maximum: finite(property.maximum),
        initial: initial === undefined ? "" : String(initial),
      };
    }
    if (property.type === "array") {
      const choices = choicesOf(record(property.items) ?? {}) ?? [];
      const allowed = new Set(choices.map((choice) => choice.value));
      return {
        ...base,
        kind: "multi",
        choices,
        minItems: finite(property.minItems),
        maxItems: finite(property.maxItems),
        initial: [...new Set(stringList(fallback).filter((value) => allowed.has(value)))],
      };
    }
    const choices = property.type === "string" ? choicesOf(property) : undefined;
    if (choices) {
      const initial = text(fallback) ?? "";
      return {
        ...base,
        kind: "select",
        choices,
        initial: choices.some((choice) => choice.value === initial) ? initial : "",
      };
    }
    const isString = property.type === "string";
    return {
      ...base,
      kind: "text",
      format: isString ? textFormat(property.format) : undefined,
      minLength: isString ? finite(property.minLength) : undefined,
      maxLength: isString ? finite(property.maxLength) : undefined,
      initial: text(fallback) ?? "",
    };
  });
}

export function initialValues(fields: readonly ElicitationField[]): ElicitationValues {
  return Object.fromEntries(fields.map((field) => [field.key, field.initial]));
}

function textValue(values: ElicitationValues, key: string): string {
  const value = values[key];
  return typeof value === "string" ? value : "";
}

function listValue(values: ElicitationValues, key: string): string[] {
  const value = values[key];
  return Array.isArray(value) ? value : [];
}

function isEmpty(field: ElicitationField, values: ElicitationValues): boolean {
  if (field.kind === "boolean") return false;
  if (field.kind === "multi") return listValue(values, field.key).length === 0;
  return textValue(values, field.key).trim() === "";
}

// The question an extra box belongs to. Codex names it on its note box. Claude
// pairs a choice keyed `question_<n>` with an "Other" box keyed
// `question_<n>_custom`.
function questionOf(field: ElicitationField, fields: readonly ElicitationField[]): ElicitationField | undefined {
  if (field.noteFor !== undefined) return fields.find((candidate) => candidate.key === field.noteFor);
  const choiceKey = field.kind === "text" ? /^(question_\d+)_custom$/.exec(field.key)?.[1] : undefined;
  return fields.find(
    (candidate) => candidate.key === choiceKey && (candidate.kind === "select" || candidate.kind === "multi"),
  );
}

// The index of each question with no answer yet. An answer in either the
// question or its extra box counts.
export function unansweredFields(fields: readonly ElicitationField[], values: ElicitationValues): number[] {
  const questions = fields.map((field) => questionOf(field, fields) ?? field);
  return fields.flatMap((field, index) => {
    if (questions[index] !== field) return [];
    const answered = fields.some((box, other) => questions[other] === field && !isEmpty(box, values));
    return answered ? [] : [index];
  });
}

const emailPattern = /^[^\s@]+@[^\s@]+\.[^\s@]+$/;
const datePattern = /^\d{4}-\d{2}-\d{2}$/;
const dateTimePattern = /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}(:\d{2}(\.\d+)?)?(Z|[+-]\d{2}:\d{2})$/i;

function isURL(value: string): boolean {
  try {
    new URL(value);
    return true;
  } catch {
    return false;
  }
}

function formatProblem(format: ElicitationTextFormat | undefined, value: string): string {
  switch (format) {
    case "email":
      return emailPattern.test(value) ? "" : "Enter an email address.";
    case "uri":
      return isURL(value) ? "" : "Enter a full URL.";
    case "date":
      return datePattern.test(value) && !Number.isNaN(Date.parse(value)) ? "" : "Enter a date as YYYY-MM-DD.";
    case "date-time":
      return dateTimePattern.test(value) && !Number.isNaN(Date.parse(value))
        ? ""
        : "Enter a date and time such as 2026-01-31T09:00:00Z.";
    default:
      return "";
  }
}

// Problem with a field's value. An empty required field only reports once
// the user has tried to submit, so untouched fields are not flagged early.
export function fieldProblem(field: ElicitationField, values: ElicitationValues, attempted = false): string {
  if (isEmpty(field, values)) {
    if (!attempted || !field.required) return "";
    return field.kind === "select" || field.kind === "multi" ? "Choose an answer." : "Enter a value.";
  }
  if (field.kind === "text") {
    const value = textValue(values, field.key);
    const length = Array.from(value).length;
    if (field.minLength !== undefined && length < field.minLength)
      return `Enter at least ${field.minLength} characters.`;
    if (field.maxLength !== undefined && length > field.maxLength)
      return `Enter at most ${field.maxLength} characters.`;
    return formatProblem(field.format, value);
  }
  if (field.kind === "number") {
    const value = Number(textValue(values, field.key).trim());
    if (!Number.isFinite(value)) return "Enter a number.";
    if (field.integer && !Number.isInteger(value)) return "Enter a whole number.";
    if (field.minimum !== undefined && value < field.minimum) return `Enter ${field.minimum} or more.`;
    if (field.maximum !== undefined && value > field.maximum) return `Enter ${field.maximum} or less.`;
    return "";
  }
  if (field.kind === "multi") {
    const count = listValue(values, field.key).length;
    if (field.minItems !== undefined && count < field.minItems) return `Choose at least ${field.minItems}.`;
    if (field.maxItems !== undefined && count > field.maxItems) return `Choose at most ${field.maxItems}.`;
  }
  return "";
}

export function canSubmit(fields: readonly ElicitationField[], values: ElicitationValues): boolean {
  return fields.every((field) => fieldProblem(field, values, true) === "");
}

// Accepted content: numbers coerced, booleans always present (a checkbox has
// no unset state), and empty optional fields omitted.
export function elicitationContent(
  fields: readonly ElicitationField[],
  values: ElicitationValues,
): Record<string, unknown> {
  const content: Record<string, unknown> = {};
  for (const field of fields) {
    if (field.kind === "boolean") {
      content[field.key] = values[field.key] === true;
      continue;
    }
    if (isEmpty(field, values)) continue;
    if (field.kind === "multi") content[field.key] = listValue(values, field.key);
    else if (field.kind === "number") content[field.key] = Number(textValue(values, field.key).trim());
    else content[field.key] = textValue(values, field.key);
  }
  return content;
}
