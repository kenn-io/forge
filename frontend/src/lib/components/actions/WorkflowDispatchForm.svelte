<script module lang="ts">
  import type { WorkflowDispatchPresentationState as PresentationState } from "./workflow-dispatch-presentation.js";

  export type WorkflowDispatchPresentationState = PresentationState;

  export interface WorkflowDispatchRequest {
    readonly ref: string;
    readonly inputs: Readonly<Record<string, unknown>>;
  }
</script>

<script lang="ts">
  import { Button, Checkbox, overlayScrollbars, SelectDropdown, type SelectDropdownOption } from "@kenn-io/kit-ui";
  import type { WorkflowDefinitionResponse } from "../../api/generated/models/workflowDefinitionResponse.js";
  import type { WorkflowEnvironmentResponse } from "../../api/generated/models/workflowEnvironmentResponse.js";
  import type { OperationAvailability } from "../../api/types.js";
  import { isSafeExternalHTTPURL } from "../../utils/safe-external-url.js";
  import { untrack } from "svelte";
  import type { Attachment } from "svelte/attachments";
  type Workflow = WorkflowDefinitionResponse;
  type Environment = WorkflowEnvironmentResponse;

  interface Props {
    workflow: Workflow;
    environments: readonly Environment[];
    initialRef: string;
    operation: OperationAvailability | undefined;
    state: WorkflowDispatchPresentationState;
    onsubmit: (request: WorkflowDispatchRequest) => void;
    reloading?: boolean;
    onreload?: (() => void) | undefined;
    onnewcycle?: (() => void) | undefined;
  }

  let {
    workflow,
    environments,
    initialRef,
    operation,
    state: presentation,
    onsubmit,
    reloading = false,
    onreload,
    onnewcycle,
  }: Props = $props();
  interface Draft {
    readonly ref: string;
    readonly values: Readonly<Record<string, unknown>>;
    // Input types when the values were stored, so a reload can tell a changed input from an unchanged one.
    readonly types: Readonly<Record<string, string>>;
  }
  let drafts = $state<Record<string, Draft>>({});
  let submittedKeys = $state<Record<string, boolean>>({});
  let admissions = $state<Record<string, { blocked: boolean; ownerObserved: boolean }>>({});
  // A reload gives the workflow a new definition SHA but keeps what the user typed, so drafts
  // key on workflow and ref alone; the SHA stays in the keys that guard a pending dispatch.
  const draftKey = $derived(`${workflow.id}\u0000${initialRef}`);
  const dispatchKey = $derived(`${workflow.id}\u0000${workflow.definition_sha}\u0000${initialRef}`);
  const inputs = $derived(workflow.inputs ?? []);
  const defaultDraft = $derived.by<Draft>(() => ({
    ref: initialRef,
    values: Object.fromEntries(inputs.map((input) => [input.name, defaultValue(input)])),
    types: Object.fromEntries(inputs.map((input) => [input.name, input.type])),
  }));
  // A stored draft holds only what the user edited. A stored value stays only while its input
  // still exists with the same type and, for a choice or environment, is still an option;
  // otherwise the new definition's default applies.
  const draft = $derived.by<Draft>(() => {
    const stored = drafts[draftKey];
    if (stored === undefined) return defaultDraft;
    return {
      ...defaultDraft,
      ref: stored.ref,
      values: Object.fromEntries(
        inputs.map((input) => [
          input.name,
          input.name in stored.values && stored.types[input.name] === input.type && storedValueFits(input, stored.values[input.name])
            ? stored.values[input.name]
            : defaultValue(input),
        ]),
      ),
    };
  });
  const emptyDraft = $derived<Draft>({ ref: initialRef, values: {}, types: {} });
  function edit(input: (typeof inputs)[number], value: unknown): void {
    const stored = drafts[draftKey] ?? { ...emptyDraft, ref: draft.ref };
    drafts[draftKey] = {
      ...stored,
      values: { ...stored.values, [input.name]: value },
      types: { ...stored.types, [input.name]: input.type },
    };
  }
  const submitted = $derived(submittedKeys[dispatchKey] === true);
  const admitted = $derived(admissions[dispatchKey]?.blocked === true);
  const pending = $derived(presentation.kind === "pending");
  const controlsDisabled = $derived(pending || admitted);
  const unavailableInputReason = $derived.by(() => {
    for (const input of inputs) {
      if (input.required && input.type === "choice" && (input.options?.length ?? 0) === 0) {
        return `No choices are available for ${input.name}. Reload workflows or choose another workflow.`;
      }
      if (input.required && input.type === "environment" && environments.length === 0) {
        return `No environments are available for ${input.name}. Configure a provider environment before running this workflow.`;
      }
    }
    return "";
  });
  const explicitlyUnavailable = $derived(
    operation?.available === false || workflow.available === false || unavailableInputReason !== "",
  );
  const unavailableReason = $derived.by(() => {
    const reason = operation?.available === false
      ? operation.unavailable_reason?.trim() || "Workflow dispatch is unavailable."
      : workflow.available === false
        ? workflow.unavailable_reason?.trim() || "This workflow is unavailable."
        : unavailableInputReason;
    // A failed Reload workflows says why beside the reason that offered it.
    return presentation.kind === "idle" && presentation.reloadError && reason ? `${reason} ${presentation.reloadError}` : reason;
  });
  const errors = $derived(submitted ? validationErrors() : {});

  function defaultValue(input: NonNullable<Workflow["inputs"]>[number]): unknown {
    return input.has_default ? input.default : input.type === "boolean" ? false : "";
  }

  function storedValueFits(input: NonNullable<Workflow["inputs"]>[number], value: unknown): boolean {
    if (input.type === "choice") return typeof value === "string" && (value === "" || (input.options ?? []).includes(value));
    if (input.type === "environment") {
      return typeof value === "string" && (value === "" || environments.some((environment) => environment.name === value));
    }
    return true;
  }

  function inputControlId(name: string, index: number): string {
    return `workflow-input-${name.toLowerCase().replace(/[^a-z0-9]+/g, "-").replace(/^-|-$/g, "") || "input"}-${index}`;
  }

  function dropdownOptions(input: NonNullable<Workflow["inputs"]>[number]): SelectDropdownOption[] {
    const values = input.type === "choice"
      ? (input.options ?? [])
      : environments.map((environment) => environment.name);
    const placeholder = input.type === "environment"
      ? "Select an environment"
      : draft.values[input.name] === ""
        ? "Select an option"
        : undefined;
    return [
      ...(placeholder === undefined ? [] : [{ value: "", label: placeholder }]),
      ...values.map((value) => ({ value, label: value })),
    ];
  }

  function dropdownAccessibility(
    controlID: string,
    label: string,
    selectedValue: string,
    required: boolean,
    error: string | undefined,
  ): Attachment<HTMLDivElement> {
    return (container) => {
      const control = container.querySelector<HTMLButtonElement>("[role='combobox']");
      if (control === null) return;
      control.id = controlID;
      control.setAttribute("aria-label", label);
      control.title = selectedValue ? `${label}: ${selectedValue}` : label;
      if (required) control.setAttribute("aria-required", "true");
      else control.removeAttribute("aria-required");
      if (error) {
        control.setAttribute("aria-invalid", "true");
        control.setAttribute("aria-describedby", `${controlID}-error`);
      } else {
        control.removeAttribute("aria-invalid");
        control.removeAttribute("aria-describedby");
      }
    };
  }

  function observePresentation(key: string, kind: WorkflowDispatchPresentationState["kind"]): Attachment {
    return () => {
      untrack(() => {
        const admission = admissions[key];
        if (!admission?.blocked) return;
        if (kind !== "idle") {
          admissions[key] = { blocked: true, ownerObserved: true };
        } else if (admission.ownerObserved) {
          delete admissions[key];
        }
      });
    };
  }

  function validationErrors(): Record<string, string> {
    const next: Record<string, string> = {};
    if (draft.ref.trim() === "") next.ref = "Git ref is required.";
    for (const input of workflow.inputs ?? []) {
      const value = draft.values[input.name];
      const missing = value === undefined || value === null || value === "" || (input.type === "string" && String(value).trim() === "");
      if (input.required && missing) {
        next[input.name] = `${input.name} is required.`;
      } else if (!missing && input.type === "number" && (typeof value !== "number" || !Number.isFinite(value))) {
        next[input.name] = `${input.name} must be a finite number.`;
      }
    }
    return next;
  }

  function submit(): void {
    if (pending || admitted || explicitlyUnavailable || presentation.kind !== "idle") return;
    submittedKeys[dispatchKey] = true;
    const currentErrors = validationErrors();
    if (Object.keys(currentErrors).length > 0) return;
    const normalized: Record<string, unknown> = {};
    for (const input of workflow.inputs ?? []) {
      const value = draft.values[input.name];
      if (!input.required && value === "") continue;
      normalized[input.name] = input.type === "string" ? String(value).trim() : value;
    }
    admissions[dispatchKey] = { blocked: true, ownerObserved: false };
    onsubmit({ ref: draft.ref.trim(), inputs: normalized });
  }
</script>

<div class="dispatch-root" {@attach observePresentation(dispatchKey, presentation.kind)}>
  {#if presentation.kind === "conflict"}
    <div class="dispatch-outcome">
      <p class="notice notice--error" role="alert">
        Workflow definition changed. Reload workflows before running it.
        {#if presentation.reloadError} {presentation.reloadError}{/if}
      </p>
      {#if onreload}<Button type="button" size="sm" tone="workflow" surface="soft" disabled={reloading} onclick={onreload}>{reloading ? "Reloading workflows…" : "Reload workflows"}</Button>{/if}
    </div>
  {:else if presentation.kind === "locating"}
    <div class="dispatch-outcome">
      <h2>{workflow.name}</h2>
      <p class="notice" role="status" aria-live="polite">Locating run…</p>
    </div>
  {:else if presentation.kind === "succeeded" || presentation.kind === "timed_out"}
    <div class="dispatch-outcome">
      <h2>{workflow.name}</h2>
      <p class:notice--error={presentation.kind === "timed_out"} class:notice--success={presentation.kind === "succeeded"} class="notice" role={presentation.kind === "timed_out" ? "alert" : "status"}>
        {presentation.message ?? "Workflow accepted."}
      </p>
      {#if presentation.run}
        <dl class="run-details">
          <div><dt>Run ID</dt><dd>{presentation.run.id}</dd></div>
          {#if presentation.kind === "timed_out" && presentation.run.status}<div><dt>Last known status</dt><dd>{presentation.run.status}</dd></div>{/if}
          {#if presentation.run.head_sha}<div><dt>Head SHA</dt><dd><code>{presentation.run.head_sha}</code></dd></div>{/if}
        </dl>
        {#if presentation.run.web_url && isSafeExternalHTTPURL(presentation.run.web_url)}
          <a href={presentation.run.web_url} target="_blank" rel="noopener" aria-label="Open accepted run on provider">
            Open on provider
          </a>
        {/if}
      {/if}
      {#if onnewcycle}<Button type="button" size="sm" tone="workflow" surface="soft" onclick={onnewcycle}>Run again</Button>{/if}
    </div>
  {:else if presentation.kind === "failed"}
    <div class="dispatch-outcome">
      <h2>{workflow.name}</h2>
      <p class="notice notice--error" role="alert">{presentation.message}</p>
      {#if onnewcycle}<Button type="button" size="sm" tone="workflow" surface="soft" onclick={onnewcycle}>Run again</Button>{/if}
    </div>
  {:else if presentation.kind === "uncertain"}
    <div class="dispatch-outcome">
      <h2>{workflow.name}</h2>
      <p class="notice notice--error" role="alert">{presentation.message}</p>
      {#if onnewcycle}<Button type="button" size="sm" tone="workflow" surface="soft" onclick={onnewcycle}>Dispatch again</Button>{/if}
    </div>
  {:else}
    <form class="dispatch-form" novalidate onsubmit={(event) => { event.preventDefault(); submit(); }}>
      <h2>{workflow.name}</h2>
      <label class="field">
        <span>Git ref <span aria-hidden="true">*</span></span>
        <input
          aria-label="Git ref"
          value={draft.ref}
          oninput={(event) => { drafts[draftKey] = { ...(drafts[draftKey] ?? emptyDraft), ref: event.currentTarget.value }; }}
          disabled={controlsDisabled}
          required
          aria-required="true"
          aria-invalid={errors.ref ? "true" : undefined}
          aria-describedby={errors.ref ? "workflow-ref-error" : undefined}
        />
      </label>
      {#if errors.ref}<p id="workflow-ref-error" class="field-error" role="alert">{errors.ref}</p>{/if}

      {#each workflow.inputs ?? [] as input, index (input.name)}
        <div class="field">
          {#if input.type === "boolean"}
            {@const requiredDescriptionId = `${inputControlId(input.name, index)}-required`}
            <Checkbox
              checked={draft.values[input.name] === true}
              disabled={controlsDisabled}
              {...(input.required ? { ariaDescribedby: requiredDescriptionId } : {})}
              onchange={(checked) => { edit(input, checked); }}
            >
              {input.name}{#if input.required} <span aria-hidden="true">*</span>{/if}
            </Checkbox>
            {#if input.required}
              <span id={requiredDescriptionId} class="kit-sr-only">Required input. Checked and unchecked are both valid values.</span>
            {/if}
          {:else}
            <label for={inputControlId(input.name, index)}>{input.name}{#if input.required} <span aria-hidden="true">*</span>{/if}</label>
            {#if input.type === "choice" || input.type === "environment"}
              <div
                class="workflow-input-dropdown"
                {@attach dropdownAccessibility(
                  inputControlId(input.name, index),
                  input.name,
                  String(draft.values[input.name] ?? ""),
                  input.required,
                  errors[input.name],
                )}
              >
                <SelectDropdown
                  title={input.name}
                  value={String(draft.values[input.name] ?? "")}
                  options={dropdownOptions(input)}
                  disabled={controlsDisabled}
                  onchange={(value) => {
                    edit(input, value);
                  }}
                />
              </div>
            {:else}
              <input
                id={inputControlId(input.name, index)}
                aria-label={input.name}
                type={input.type === "number" ? "number" : "text"}
                disabled={controlsDisabled}
                required={input.required}
                aria-required={input.required ? "true" : undefined}
                value={String(draft.values[input.name] ?? "")}
                oninput={(event) => { const raw = event.currentTarget.value; edit(input, input.type === "number" ? (raw === "" ? "" : Number(raw)) : raw); }}
                aria-invalid={errors[input.name] ? "true" : undefined}
                aria-describedby={errors[input.name] ? `${inputControlId(input.name, index)}-error` : undefined}
              />
            {/if}
          {/if}
          {#if input.description}<small>{input.description}</small>{/if}
          {#if errors[input.name]}<p id={`${inputControlId(input.name, index)}-error`} class="field-error" role="alert">{errors[input.name]}</p>{/if}
        </div>
      {/each}

      {#if unavailableReason}<p class="notice notice--error notice--boxed" role="alert" {@attach overlayScrollbars({ axis: "both" })}>{unavailableReason}</p>{/if}
      <div class="form-actions">
        <Button type="submit" size="sm" tone="workflow" surface="solid" disabled={controlsDisabled || explicitlyUnavailable || presentation.kind !== "idle"}>{pending || admitted ? "Running workflow…" : "Run workflow"}</Button>
        {#if onreload && explicitlyUnavailable}<Button type="button" size="sm" disabled={reloading} onclick={onreload}>{reloading ? "Reloading workflows…" : "Reload workflows"}</Button>{/if}
      </div>
    </form>
  {/if}
</div>

<style>
  .dispatch-root { display: contents; }
  .dispatch-form, .field, .dispatch-outcome { display: grid; gap: var(--space-2); }
  .dispatch-form, .dispatch-outcome { gap: var(--space-5); justify-items: start; }
  .dispatch-form > :global(*), .dispatch-outcome > :global(*) { max-width: 100%; }
  .form-actions { display: flex; flex-wrap: wrap; gap: var(--space-3); }
  .field, .notice, .run-details { justify-self: stretch; min-width: 0; }
  h2, .notice, .run-details { margin: 0; }
  h2 { font-size: var(--font-size-md); font-weight: 650; color: var(--text-primary); overflow-wrap: anywhere; }
  label, small, dt { font-size: var(--font-size-xs); color: var(--text-secondary); }
  label { font-weight: 550; }
  input { box-sizing: border-box; width: 100%; min-height: 28px; border: 1px solid var(--border-default); border-radius: var(--radius-sm); background: var(--bg-inset); color: var(--text-primary); padding: 0 var(--space-3); font: inherit; font-size: var(--font-size-sm); font-weight: 400; }
  input:focus { outline: 0; border-color: var(--accent-blue); }
  input[aria-invalid="true"] { border-color: var(--accent-red); }
  .workflow-input-dropdown { min-width: 0; }
  .workflow-input-dropdown :global(.kit-select-dropdown),
  .workflow-input-dropdown :global(.kit-select-dropdown__trigger) { width: 100%; min-width: 0; }
  .field-error, .notice, .run-details { font-size: var(--font-size-sm); }
  .field-error { margin: 0; }
  .field-error, .notice--error { color: var(--status-danger-text, var(--text-danger)); }
  .notice--success { color: var(--status-success-text, var(--text-success)); }
  /* Provider failure text is long and unbroken; box it so it reads as one
   * message instead of spilling across the pane. */
  .notice--boxed {
    box-sizing: border-box;
    max-height: 9em;
    overflow: auto;
    padding: var(--space-3) var(--space-4);
    border: 1px solid color-mix(in srgb, var(--accent-red) 40%, var(--border-default));
    border-radius: var(--radius-sm);
    background: color-mix(in srgb, var(--accent-red) 7%, var(--bg-surface));
    font-size: var(--font-size-xs);
    overflow-wrap: anywhere;
  }
  .run-details { display: grid; gap: var(--space-2); }
  .run-details > div { display: grid; grid-template-columns: auto minmax(0, 1fr); gap: var(--space-3); }
  .run-details dd { margin: 0; min-width: 0; overflow-wrap: anywhere; }
  a { color: var(--accent-blue); font-size: var(--font-size-sm); }
</style>
