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
  type DeclaredInput = NonNullable<Workflow["inputs"]>[number];
  interface Draft {
    readonly ref: string;
    readonly definitionKey: string;
    readonly values: Readonly<Record<string, unknown>>;
    // The definition's inputs and the names the user set, so a reload can carry them over.
    readonly inputs: readonly DeclaredInput[];
    readonly touched: readonly string[];
  }
  // One draft per workflow and ref; its definitionKey says which definition it was edited against.
  let drafts = $state<Record<string, Draft>>({});
  let submittedKeys = $state<Record<string, boolean>>({});
  let admissions = $state<Record<string, { blocked: boolean; ownerObserved: boolean }>>({});
  const draftKey = $derived(`${workflow.id}\u0000${workflow.definition_sha}\u0000${initialRef}`);
  const draftFamily = $derived(`${workflow.id}\u0000${initialRef}`);
  // A draft is current only for the definition and environment list it was checked against.
  const draftSourceKey = $derived(
    `${draftKey}\u0000${environments.map((environment) => environment.name).join("\u0000")}`,
  );

  // A choice or environment value fits while the live options still list it; blank always fits.
  function fits(input: DeclaredInput, value: unknown): boolean {
    if (input.type !== "choice" && input.type !== "environment") return true;
    if (typeof value !== "string") return false;
    if (value === "") return true;
    return input.type === "choice"
      ? (input.options ?? []).includes(value)
      : environments.some((environment) => environment.name === value);
  }

  // A choice or environment default the provider no longer lists is undefined, so the user must choose again.
  function defaultValue(input: DeclaredInput): unknown {
    if (!input.has_default) return input.type === "boolean" ? false : "";
    return fits(input, input.default) ? input.default : undefined;
  }

  // A value the user set carries over while it still fits the new input. One that no longer fits
  // becomes undefined, so the user must choose again and the old value can't return on a later reload.
  function carriedValue(
    before: DeclaredInput,
    input: DeclaredInput,
    value: unknown,
    touched: boolean,
  ): { carried: boolean; value: unknown } {
    if (!touched || before.type !== input.type) return { carried: false, value: defaultValue(input) };
    if (value === undefined) return { carried: true, value };
    return { carried: true, value: fits(input, value) ? value : undefined };
  }

  // A reloaded definition of the same workflow keeps the ref and every input the user
  // edited; other inputs take the new definition's defaults.
  const defaultDraft = $derived.by<Draft>(() => {
    const declared = workflow.inputs ?? [];
    const previous = drafts[draftFamily];
    const carriedNames: string[] = [];
    const values = Object.fromEntries(
      declared.map((input) => {
        const before = previous?.inputs.find((candidate) => candidate.name === input.name);
        const next =
          before === undefined
            ? { carried: false, value: defaultValue(input) }
            : carriedValue(
                before,
                input,
                previous?.values[input.name],
                previous?.touched.includes(input.name) === true,
              );
        if (next.carried) carriedNames.push(input.name);
        return [input.name, next.value];
      }),
    );
    return {
      definitionKey: draftSourceKey,
      ref: previous?.ref ?? initialRef,
      values,
      inputs: declared,
      touched: carriedNames,
    };
  });

  function edited(next: Draft, input?: string): Draft {
    return input === undefined || next.touched.includes(input) ? next : { ...next, touched: [...next.touched, input] };
  }
  const stored = $derived(drafts[draftFamily]);
  const draft = $derived(stored?.definitionKey === draftSourceKey ? stored : defaultDraft);
  // Store the carried-over draft once the definition changes, so a later reload starts from what was shown.
  $effect.pre(() => {
    if (stored !== undefined && stored.definitionKey !== draftSourceKey) drafts[draftFamily] = defaultDraft;
  });
  const submitted = $derived(submittedKeys[draftKey] === true);
  const admitted = $derived(admissions[draftKey]?.blocked === true);
  const pending = $derived(presentation.kind === "pending");
  const controlsDisabled = $derived(pending || admitted);
  const unavailableInputReason = $derived.by(() => {
    for (const input of workflow.inputs ?? []) {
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
    if (operation?.available === false)
      return operation.unavailable_reason?.trim() || "Workflow dispatch is unavailable.";
    if (workflow.available === false) return workflow.unavailable_reason?.trim() || "This workflow is unavailable.";
    return unavailableInputReason;
  });
  const refError = $derived(submitted && draft.ref.trim() === "" ? "Git ref is required." : undefined);
  const errors = $derived(submitted ? inputErrors() : {});

  function inputControlId(name: string, index: number): string {
    return `workflow-input-${
      name
        .toLowerCase()
        .replace(/[^a-z0-9]+/g, "-")
        .replace(/^-|-$/g, "") || "input"
    }-${index}`;
  }

  // A single-line field strips line breaks, so a string whose default has one needs a textarea.
  function lineCount(input: DeclaredInput): number {
    if (input.type !== "string" || typeof input.default !== "string") return 1;
    return input.default.split(/\r\n|\r|\n/).length;
  }

  function dropdownOptions(input: NonNullable<Workflow["inputs"]>[number]): SelectDropdownOption[] {
    const values =
      input.type === "choice" ? (input.options ?? []) : environments.map((environment) => environment.name);
    const placeholder =
      !input.required && input.has_default && draft.values[input.name] !== undefined
        ? "Use workflow default"
        : input.type === "environment"
          ? "Select an environment"
          : !input.required || draft.values[input.name] === "" || draft.values[input.name] === undefined
            ? "Select an option"
            : undefined;
    return [
      ...(placeholder === undefined ? [] : [{ value: "", label: placeholder }]),
      ...values
        .filter((value) => value !== "")
        .map((value) => ({
          value,
          label: placeholder !== undefined && values.includes(placeholder) ? `Value: ${value}` : value,
        })),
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

  function inputErrors(): Record<string, string> {
    const next: Record<string, string> = {};
    for (const input of workflow.inputs ?? []) {
      const value = draft.values[input.name];
      const missing =
        value === undefined ||
        value === null ||
        value === "" ||
        (input.type === "string" && String(value).trim() === "");
      if (input.required && missing) {
        next[input.name] = `${input.name} is required.`;
      } else if (value === undefined) {
        next[input.name] = "Choose a value or leave it blank to use the workflow's default.";
      } else if (!missing && input.type === "number" && (typeof value !== "number" || !Number.isFinite(value))) {
        next[input.name] = `${input.name} must be a finite number.`;
      }
    }
    return next;
  }

  function submit(): void {
    if (pending || admitted || explicitlyUnavailable || presentation.kind !== "idle") return;
    submittedKeys[draftKey] = true;
    if (refError || Object.keys(errors).length > 0) return;
    const normalized: Record<string, unknown> = {};
    for (const input of workflow.inputs ?? []) {
      const value = draft.values[input.name];
      if (!input.required && value === "") continue;
      normalized[input.name] = input.type === "string" ? String(value).trim() : value;
    }
    admissions[draftKey] = { blocked: true, ownerObserved: false };
    onsubmit({ ref: draft.ref.trim(), inputs: normalized });
  }
</script>

<div class="dispatch-root" {@attach observePresentation(draftKey, presentation.kind)}>
  {#if presentation.kind === "conflict"}
    <div class="dispatch-outcome">
      <p class="notice notice--error" role="alert">
        Workflow definition changed. Reload workflows before running it.
        {#if presentation.reloadError}{presentation.reloadError}{/if}
      </p>
      {#if onreload}
        <Button type="button" size="sm" tone="workflow" surface="soft" disabled={reloading} onclick={onreload}>
          {reloading ? "Reloading workflows…" : "Reload workflows"}
        </Button>
      {/if}
    </div>
  {:else if presentation.kind === "succeeded" || presentation.kind === "timed_out"}
    <div class="dispatch-outcome">
      <h2>{workflow.name}</h2>
      <p
        class:notice--error={presentation.kind === "timed_out"}
        class:notice--success={presentation.kind === "succeeded"}
        class="notice"
        role={presentation.kind === "timed_out" ? "alert" : "status"}
      >
        {presentation.message ?? "Workflow accepted."}
      </p>
      {#if presentation.run}
        <dl class="run-details">
          <div>
            <dt>Run ID</dt>
            <dd>{presentation.run.id}</dd>
          </div>
          {#if presentation.kind === "timed_out" && presentation.run.status}
            <div>
              <dt>Last known status</dt>
              <dd>{presentation.run.status}</dd>
            </div>
          {/if}
          {#if presentation.run.head_sha}
            <div>
              <dt>Head SHA</dt>
              <dd><code>{presentation.run.head_sha}</code></dd>
            </div>
          {/if}
        </dl>
        {#if presentation.run.web_url && isSafeExternalHTTPURL(presentation.run.web_url)}
          <a href={presentation.run.web_url} target="_blank" rel="noopener" aria-label="Open accepted run on provider">
            Open on provider
          </a>
        {/if}
      {/if}
      {#if onnewcycle}
        <Button type="button" size="sm" tone="workflow" surface="soft" onclick={onnewcycle}>Run again</Button>
      {/if}
    </div>
  {:else if presentation.kind === "failed"}
    <div class="dispatch-outcome">
      <h2>{workflow.name}</h2>
      <p class="notice notice--error" role="alert">{presentation.message}</p>
      {#if onnewcycle}
        <Button type="button" size="sm" tone="workflow" surface="soft" onclick={onnewcycle}>Run again</Button>
      {/if}
    </div>
  {:else if presentation.kind === "uncertain"}
    <div class="dispatch-outcome">
      <h2>{workflow.name}</h2>
      <p class="notice notice--error" role="alert">{presentation.message}</p>
      {#if onnewcycle}
        <Button type="button" size="sm" tone="workflow" surface="soft" onclick={onnewcycle}>Dispatch again</Button>
      {/if}
    </div>
  {:else}
    <form
      class="dispatch-form"
      novalidate
      onsubmit={(event) => {
        event.preventDefault();
        submit();
      }}
    >
      <h2>{workflow.name}</h2>
      <label class="field">
        <span>Git ref <span aria-hidden="true">*</span></span>
        <input
          aria-label="Git ref"
          value={draft.ref}
          oninput={(event) => {
            drafts[draftFamily] = edited({ ...draft, ref: event.currentTarget.value });
          }}
          disabled={controlsDisabled}
          required
          aria-required="true"
          aria-invalid={refError ? "true" : undefined}
          aria-describedby={refError ? "workflow-ref-error" : undefined}
        />
      </label>
      {#if refError}<p id="workflow-ref-error" class="field-error" role="alert">{refError}</p>{/if}

      {#each workflow.inputs ?? [] as input, index (input.name)}
        <div class="field">
          {#if input.type === "boolean"}
            {@const requiredDescriptionId = `${inputControlId(input.name, index)}-required`}
            <Checkbox
              checked={draft.values[input.name] === true}
              disabled={controlsDisabled}
              {...input.required ? { ariaDescribedby: requiredDescriptionId } : {}}
              onchange={(checked) => {
                drafts[draftFamily] = edited(
                  { ...draft, values: { ...draft.values, [input.name]: checked } },
                  input.name,
                );
              }}
            >
              {input.name}{#if input.required}<span aria-hidden="true">*</span>{/if}
            </Checkbox>
            {#if input.required}
              <span id={requiredDescriptionId} class="kit-sr-only">
                Required input. Checked and unchecked are both valid values.
              </span>
            {/if}
          {:else}
            <label for={inputControlId(input.name, index)}>
              {input.name}{#if input.required}<span aria-hidden="true">*</span>{/if}
            </label>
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
                    drafts[draftFamily] = edited(
                      {
                        ...draft,
                        values: { ...draft.values, [input.name]: value },
                      },
                      input.name,
                    );
                  }}
                />
              </div>
            {:else if lineCount(input) > 1}
              <textarea
                id={inputControlId(input.name, index)}
                aria-label={input.name}
                rows={lineCount(input)}
                disabled={controlsDisabled}
                required={input.required}
                aria-required={input.required ? "true" : undefined}
                value={String(draft.values[input.name] ?? "")}
                oninput={(event) => {
                  drafts[draftFamily] = edited(
                    { ...draft, values: { ...draft.values, [input.name]: event.currentTarget.value } },
                    input.name,
                  );
                }}
                aria-invalid={errors[input.name] ? "true" : undefined}
                aria-describedby={errors[input.name] ? `${inputControlId(input.name, index)}-error` : undefined}
              ></textarea>
            {:else}
              <input
                id={inputControlId(input.name, index)}
                aria-label={input.name}
                type={input.type === "number" ? "number" : "text"}
                disabled={controlsDisabled}
                required={input.required}
                aria-required={input.required ? "true" : undefined}
                value={String(draft.values[input.name] ?? "")}
                oninput={(event) => {
                  const raw = event.currentTarget.value;
                  drafts[draftFamily] = edited(
                    {
                      ...draft,
                      values: {
                        ...draft.values,
                        [input.name]: input.type === "number" ? (raw === "" ? "" : Number(raw)) : raw,
                      },
                    },
                    input.name,
                  );
                }}
                aria-invalid={errors[input.name] ? "true" : undefined}
                aria-describedby={errors[input.name] ? `${inputControlId(input.name, index)}-error` : undefined}
              />
            {/if}
          {/if}
          {#if input.description}<small>{input.description}</small>{/if}
          {#if errors[input.name]}
            <p id={`${inputControlId(input.name, index)}-error`} class="field-error" role="alert">
              {errors[input.name]}
            </p>
          {/if}
        </div>
      {/each}

      {#if unavailableReason}
        <p class="notice notice--error notice--boxed" role="alert" {@attach overlayScrollbars({ axis: "both" })}>
          {unavailableReason}{#if presentation.kind === "idle" && presentation.reloadError}
            {" "}{presentation.reloadError}
          {/if}
        </p>
      {/if}
      <div class="form-actions">
        <Button
          type="submit"
          size="sm"
          tone="workflow"
          surface="solid"
          disabled={controlsDisabled || explicitlyUnavailable || presentation.kind !== "idle"}
        >
          {pending || admitted ? "Running workflow…" : "Run workflow"}
        </Button>
        {#if onreload && (unavailableInputReason || workflow.available === false)}
          <Button type="button" size="sm" disabled={reloading} onclick={onreload}>
            {reloading ? "Reloading workflows…" : "Reload workflows"}
          </Button>
        {/if}
      </div>
    </form>
  {/if}
</div>

<style>
  .dispatch-root {
    display: contents;
  }
  .dispatch-form,
  .field,
  .dispatch-outcome {
    display: grid;
    gap: var(--space-2);
  }
  .dispatch-form,
  .dispatch-outcome {
    gap: var(--space-5);
    justify-items: start;
  }
  .dispatch-form > :global(*),
  .dispatch-outcome > :global(*) {
    max-width: 100%;
  }
  .form-actions {
    display: flex;
    flex-wrap: wrap;
    gap: var(--space-3);
  }
  .field,
  .notice,
  .run-details {
    justify-self: stretch;
    min-width: 0;
  }
  h2,
  .notice,
  .run-details {
    margin: 0;
  }
  h2 {
    font-size: var(--font-size-md);
    font-weight: 650;
    color: var(--text-primary);
    overflow-wrap: anywhere;
  }
  label,
  small,
  dt {
    font-size: var(--font-size-xs);
    color: var(--text-secondary);
  }
  label {
    font-weight: 550;
  }
  input,
  textarea {
    box-sizing: border-box;
    width: 100%;
    min-height: 28px;
    border: 1px solid var(--border-default);
    border-radius: var(--radius-sm);
    background: var(--bg-inset);
    color: var(--text-primary);
    padding: 0 var(--space-3);
    font: inherit;
    font-size: var(--font-size-sm);
    font-weight: 400;
  }
  textarea {
    padding-block: var(--space-2);
    resize: vertical;
  }
  input:focus,
  textarea:focus {
    outline: 0;
    border-color: var(--accent-blue);
  }
  input[aria-invalid="true"],
  textarea[aria-invalid="true"] {
    border-color: var(--accent-red);
  }
  .workflow-input-dropdown {
    min-width: 0;
    --kit-select-dropdown-max-width: none;
  }
  .workflow-input-dropdown :global(.kit-select-dropdown),
  .workflow-input-dropdown :global(.kit-select-dropdown__trigger) {
    width: 100%;
    min-width: 0;
  }
  .field-error,
  .notice,
  .run-details {
    font-size: var(--font-size-sm);
  }
  .field-error {
    margin: 0;
  }
  .field-error,
  .notice--error {
    color: var(--accent-red);
  }
  .notice--success {
    color: var(--accent-green);
  }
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
  .run-details {
    display: grid;
    gap: var(--space-2);
  }
  .run-details > div {
    display: grid;
    grid-template-columns: auto minmax(0, 1fr);
    gap: var(--space-3);
  }
  .run-details dd {
    margin: 0;
    min-width: 0;
    overflow-wrap: anywhere;
  }
  a {
    color: var(--accent-blue);
    font-size: var(--font-size-sm);
  }
</style>
