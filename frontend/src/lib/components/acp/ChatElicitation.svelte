<script lang="ts">
  import { tick, untrack } from "svelte";
  import { Button, Checkbox, overlayScrollbars, TextInput, isComposingKey } from "@kenn-io/kit-ui";
  import type { Elicitation } from "./chat-types.js";
  import {
    canSubmit,
    elicitationContent,
    elicitationFields,
    fieldProblem,
    initialValues,
    unansweredFields,
    type ElicitationChoice,
    type ElicitationField,
    type ElicitationResponse,
    type ElicitationValues,
  } from "./chat-elicitation.js";

  let {
    elicitation,
    disabled,
    onDraft,
    onrespond,
  }: {
    elicitation: Elicitation;
    disabled: boolean;
    onDraft: (id: string) => () => void;
    onrespond: (response: ElicitationResponse) => void;
  } = $props();

  const uid = $props.id();
  const fields = $derived(elicitationFields(elicitation.schema));
  // The parent keys this component by elicitation id, and a pending
  // elicitation's schema never changes, so defaults seed the draft once.
  let values = $state<ElicitationValues>(untrack(() => initialValues(fields)));
  const edited = $derived(
    fields.some(({ key, initial }) => {
      const value = values[key];
      if (!Array.isArray(initial)) return value !== initial;
      return !Array.isArray(value) || value.length !== initial.length || initial.some((item) => !value.includes(item));
    }),
  );
  $effect(() => {
    return edited ? onDraft(elicitation.id) : undefined;
  });

  // After a failed submit every problem shows, including missing answers.
  let attempted = $state(false);
  // One answer per request: the form locks once sent until the agent's next
  // state drops it. A change in `disabled` (a dropped connection) unlocks it
  // so an answer that never arrived can be resent.
  let sent = $derived.by(() => {
    void disabled;
    return false;
  });
  const placeholders: Record<string, string> = { date: "YYYY-MM-DD", "date-time": "YYYY-MM-DDTHH:MM:SSZ" };

  function textOf(key: string): string {
    const value = values[key];
    return typeof value === "string" ? value : "";
  }
  function picksOf(key: string): string[] {
    const value = values[key];
    return Array.isArray(value) ? value : [];
  }
  function toggle(field: ElicitationField & { choices: ElicitationChoice[] }, value: string, checked: boolean) {
    const current = picksOf(field.key);
    values[field.key] = field.choices
      .map((choice) => choice.value)
      .filter((choice) => (choice === value ? checked : current.includes(choice)));
  }
  // Activating the picked option of an optional question clears it in place,
  // so the form never grows a separate clear control. A click on an already
  // checked radio fires no change event, so this listens to clicks (arrow keys
  // also click the radio they move to). Space on a checked radio fires nothing,
  // so its keydown clears instead.
  function clears(field: ElicitationField, value: string): boolean {
    return !field.required && textOf(field.key) === value;
  }
  function pick(field: ElicitationField, value: string) {
    values[field.key] = clears(field, value) ? "" : value;
  }
  function clearOnSpace(event: KeyboardEvent, field: ElicitationField, value: string) {
    if (event.key !== " " || !clears(field, value)) return;
    event.preventDefault();
    values[field.key] = "";
  }
  function respond(response: ElicitationResponse) {
    if (disabled || sent) return;
    sent = true;
    onrespond(response);
  }
  // Enter in an input submits a form. While a question is unanswered it moves
  // on instead, so only Submit sends a partial form. An invalid form still
  // submits, which sends nothing and shows what's wrong.
  function holdOnEnter(event: KeyboardEvent) {
    if (event.key !== "Enter" || isComposingKey(event)) return;
    if (!(event.target instanceof HTMLInputElement)) return;
    const unanswered = unansweredFields(fields, values);
    if (unanswered.length === 0 || !canSubmit(fields, values)) return;
    event.preventDefault();
    const rows = [...(event.currentTarget as HTMLFormElement).querySelectorAll(".field")];
    const current = rows.findIndex((row) => row.contains(event.target as Node));
    const next = unanswered.find((index) => index > current) ?? unanswered[0]!;
    rows[next]?.querySelector("input")?.focus();
  }
  async function submit(event: SubmitEvent) {
    event.preventDefault();
    if (disabled || sent) return;
    const form = event.currentTarget as HTMLFormElement;
    if (!canSubmit(fields, values)) {
      attempted = true;
      await tick();
      form.querySelector<HTMLElement>('[aria-invalid="true"] input, input[aria-invalid="true"]')?.focus();
      return;
    }
    respond({ action: "accept", content: elicitationContent(fields, values) });
  }
</script>

{#snippet labelText(field: ElicitationField)}
  {field.label}{#if field.required}<span class="required" aria-hidden="true">*</span>{/if}
{/snippet}

{#snippet choiceText(choice: ElicitationChoice)}
  <span class="choice-text">
    <span class="choice-title">{choice.label}</span>
    {#if choice.description}<span class="choice-description">{choice.description}</span>{/if}
  </span>
{/snippet}

<!-- svelte-ignore a11y_no_noninteractive_element_interactions (it only holds back the inputs' own Enter) -->
<form class="elicitation" aria-labelledby={`${uid}-message`} novalidate onsubmit={submit} onkeydown={holdOnEnter}>
  <p class="message" id={`${uid}-message`}>
    {elicitation.message || elicitation.schema.title || "The agent needs more information."}
  </p>
  {#if elicitation.message && elicitation.schema.title}<p class="schema-title">{elicitation.schema.title}</p>{/if}
  {#if elicitation.schema.description}<p class="schema-description">{elicitation.schema.description}</p>{/if}
  {#each fields as field, index (field.key)}
    {@const id = `${uid}-${index}`}
    {@const problem = fieldProblem(field, values, attempted)}
    {@const describedBy = [field.description ? `${id}-hint` : "", problem ? `${id}-error` : ""]
      .filter(Boolean)
      .join(" ")}
    {@const described = describedBy ? { ariaDescribedby: describedBy } : {}}
    <div class="field">
      {#if field.kind === "boolean"}
        <Checkbox
          checked={values[field.key] === true}
          {disabled}
          {...described}
          onchange={(checked) => {
            values[field.key] = checked;
          }}
        >
          {@render labelText(field)}
        </Checkbox>
      {:else if field.kind === "multi" || field.kind === "select"}
        {@const picked = field.kind === "multi" ? picksOf(field.key) : [textOf(field.key)]}
        {@const previews = field.kind === "select" ? field.choices.filter((choice) => choice.preview) : []}
        <fieldset
          aria-describedby={describedBy || undefined}
          role={field.kind === "select" ? "radiogroup" : undefined}
          aria-required={field.kind === "select" && field.required ? "true" : undefined}
          aria-invalid={problem ? "true" : undefined}
        >
          <legend>{@render labelText(field)}</legend>
          <!-- A choice field's description is usually the question itself, so
               it reads before the options rather than after them. -->
          {#if field.description}<small class="question" id={`${id}-hint`}>{field.description}</small>{/if}
          <div class="choices">
            {#each field.choices as choice (choice.value)}
              {@const checked = picked.includes(choice.value)}
              {@const row = ["choice", checked && "choice--selected", disabled && "choice--disabled"]
                .filter(Boolean)
                .join(" ")}
              {#if field.kind === "multi"}
                <Checkbox class={row} {checked} {disabled} onchange={(next) => toggle(field, choice.value, next)}>
                  {@render choiceText(choice)}
                </Checkbox>
              {:else}
                <label class={row}>
                  <!-- kit-ui-check-ignore: a choice has a title, description, and preview, which RadioGroup cannot show -->
                  <input
                    type="radio"
                    name={id}
                    value={choice.value}
                    {checked}
                    {disabled}
                    onclick={() => pick(field, choice.value)}
                    onkeydown={(event) => clearOnSpace(event, field, choice.value)}
                  />
                  {@render choiceText(choice)}
                </label>
              {/if}
            {/each}
          </div>
          <!-- Every preview sits in one grid cell from the first render, so the
               slot is as tall as the tallest one and picking an option only
               changes which preview is visible; the form below never moves. -->
          {#if previews.length}
            <div class="preview" {@attach overlayScrollbars({ axis: "both" })}>
              {#each previews as choice (choice.value)}
                {@const shown = picked[0] === choice.value}
                <pre
                  class={["preview-text", !shown && "preview-text--hidden"]}
                  aria-hidden={shown ? undefined : "true"}
                  aria-label={shown ? `${field.label} preview` : undefined}
                  >{choice.preview}</pre>
              {/each}
            </div>
          {/if}
        </fieldset>
      {:else}
        <label class="label" for={id}>{@render labelText(field)}</label>
        <TextInput
          {id}
          block
          type={
            field.kind === "text" && field.format === "email"
              ? "email"
              : field.kind === "text" && field.format === "uri"
                ? "url"
                : "text"
          }
          value={textOf(field.key)}
          placeholder={field.kind === "text" && field.format ? (placeholders[field.format] ?? "") : ""}
          required={field.required}
          invalid={!!problem}
          {disabled}
          {...described}
          oninput={(value) => {
            values[field.key] = value;
          }}
        />
      {/if}
      {#if field.description && field.kind !== "multi" && field.kind !== "select"}
        <small id={`${id}-hint`}>{field.description}</small>
      {/if}
      {#if problem}<small class="problem" id={`${id}-error`}>{problem}</small>{/if}
    </div>
  {/each}
  <div class="actions">
    <Button type="submit" size="sm" tone="info" surface="solid" disabled={disabled || sent}>Submit</Button>
    <Button size="sm" disabled={disabled || sent} onclick={() => respond({ action: "decline" })}>Decline</Button>
    <Button size="sm" disabled={disabled || sent} onclick={() => respond({ action: "cancel" })}>Cancel</Button>
  </div>
</form>

<style>
  .elicitation {
    display: flex;
    flex-direction: column;
    gap: var(--space-4);
    min-width: 0;
  }
  .message {
    margin: 0;
    white-space: pre-wrap;
    overflow-wrap: anywhere;
    color: var(--text-primary);
  }
  .schema-title {
    margin: 0;
    font-weight: var(--font-weight-medium);
    color: var(--text-primary);
    overflow-wrap: anywhere;
  }
  .schema-description {
    margin: 0;
    font-size: var(--font-size-sm);
    color: var(--text-secondary);
    white-space: pre-wrap;
    overflow-wrap: anywhere;
  }
  .field {
    display: flex;
    flex-direction: column;
    gap: var(--space-2);
    min-width: 0;
  }
  .label,
  legend {
    font-size: var(--font-size-xs);
    font-weight: var(--font-weight-medium);
    color: var(--text-secondary);
  }
  fieldset {
    margin: 0;
    padding: 0;
    border: 0;
    min-width: 0;
  }
  legend {
    padding: 0;
    margin-bottom: var(--space-2);
  }
  .question {
    display: block;
    margin-bottom: var(--space-2);
    white-space: pre-wrap;
  }
  .choices {
    display: flex;
    flex-direction: column;
    border: 1px solid var(--border-muted);
    border-radius: var(--radius-md);
    overflow: hidden;
  }
  fieldset[aria-invalid="true"] .choices {
    border-color: var(--accent-red);
  }
  .choices :global(.choice) {
    display: flex;
    align-items: flex-start;
    gap: var(--space-3);
    padding: var(--space-2) var(--space-3);
    border-bottom: 1px solid var(--border-muted);
    cursor: pointer;
  }
  .choices :global(.choice:last-child) {
    border-bottom: 0;
  }
  .choices :global(.choice:hover) {
    background: var(--bg-surface-hover);
  }
  .choices :global(.choice--selected) {
    background: color-mix(in srgb, var(--accent-blue) 8%, transparent);
  }
  .choices :global(.choice--disabled) {
    cursor: not-allowed;
    opacity: 0.62;
  }
  .choices :global(.kit-checkbox__box) {
    margin-top: 2px;
  }
  .choice input {
    margin: 3px 0 0;
    flex-shrink: 0;
    accent-color: var(--accent-blue);
  }
  .choice-text {
    display: flex;
    flex-direction: column;
    gap: 2px;
    min-width: 0;
  }
  .choice-title {
    font-size: var(--font-size-sm);
    font-weight: var(--font-weight-medium);
    color: var(--text-primary);
    overflow-wrap: anywhere;
  }
  .choice-description {
    font-size: var(--font-size-xs);
    color: var(--text-secondary);
    overflow-wrap: anywhere;
    white-space: pre-wrap;
  }
  .preview {
    display: grid;
    margin: var(--space-2) 0 0;
    padding: var(--space-2) var(--space-3);
    max-height: 16rem;
    overflow: auto;
    border: 1px solid var(--border-muted);
    border-radius: var(--radius-md);
    background: var(--bg-inset);
  }
  .preview-text {
    grid-area: 1 / 1;
    margin: 0;
    font-family: var(--font-mono);
    font-size: var(--font-size-xs);
    color: var(--text-primary);
    white-space: pre;
  }
  .preview-text--hidden {
    visibility: hidden;
  }
  .required {
    color: var(--accent-red);
  }
  small {
    font-size: var(--font-size-xs);
    color: var(--text-secondary);
    overflow-wrap: anywhere;
  }
  .problem {
    color: var(--accent-red);
  }
  .actions {
    display: flex;
    flex-wrap: wrap;
    gap: var(--space-2);
    margin-top: var(--space-1);
  }
  @media (pointer: coarse) {
    .actions :global(button),
    .choices :global(.choice),
    .field :global(.kit-text-input),
    .field :global(.kit-checkbox) {
      min-height: var(--mobile-chrome-hit-target);
    }
    .actions :global(button) {
      min-width: var(--mobile-chrome-hit-target);
    }
    .field :global(.kit-text-input__control) {
      font-size: var(--font-size-touch-field);
    }
    .label,
    legend,
    small {
      font-size: var(--font-size-sm);
    }
  }
</style>
