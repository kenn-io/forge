import { fireEvent, render, screen, within } from "@testing-library/svelte";
import { describe, expect, it, vi } from "vitest";
import type { WorkflowDefinitionResponse } from "../../api/generated/models/workflowDefinitionResponse.js";
import type { WorkflowEnvironmentResponse } from "../../api/generated/models/workflowEnvironmentResponse.js";
import type { OperationAvailability } from "../../api/types.js";
import WorkflowDispatchForm from "./WorkflowDispatchForm.svelte";

type Workflow = WorkflowDefinitionResponse;
type Environment = WorkflowEnvironmentResponse;

const environments: Environment[] = [{ name: "staging" }, { name: "production" }];
const available: OperationAvailability = { available: true };

function dropdown(name: string): HTMLElement {
  return screen.getByRole("combobox", { name });
}

async function chooseDropdownOption(name: string, option: string): Promise<void> {
  await fireEvent.click(dropdown(name));
  await fireEvent.click(within(screen.getByRole("listbox")).getByRole("option", { name: option }));
  expect(dropdown(name).textContent).toContain(option);
}

function workflow(inputs: NonNullable<Workflow["inputs"]> = []): Workflow {
  return {
    available: true,
    definition_sha: "definition-1",
    id: "deploy.yml",
    inputs,
    name: "Deploy",
    path: ".github/workflows/deploy.yml",
    state: "active",
    web_url: "https://github.com/acme/app/actions/workflows/deploy.yml",
  };
}

describe("WorkflowDispatchForm", () => {
  it.each(["choice", "environment"] as const)(
    "distinguishes the default action from a %s value with the same name",
    async (type) => {
      const onsubmit = vi.fn();
      render(WorkflowDispatchForm, {
        workflow: workflow([
          {
            name: "target",
            type,
            required: false,
            has_default: true,
            default: "",
            ...(type === "choice" ? { options: ["Use workflow default"] } : {}),
          },
        ]),
        environments: [{ name: "Use workflow default" }],
        initialRef: "main",
        operation: available,
        state: { kind: "idle" },
        onsubmit,
      });

      expect(dropdown("target").textContent).toContain("Use workflow default");
      await chooseDropdownOption("target", "Value: Use workflow default");
      await chooseDropdownOption("target", "Use workflow default");
      await chooseDropdownOption("target", "Value: Use workflow default");
      await fireEvent.click(screen.getByRole("button", { name: "Run workflow" }));
      expect(onsubmit).toHaveBeenCalledWith({ ref: "main", inputs: { target: "Use workflow default" } });
    },
  );
  it("renders and submits typed defaults in declared control order", async () => {
    const onsubmit = vi.fn();
    const { container } = render(WorkflowDispatchForm, {
      workflow: workflow([
        { name: "message", type: "string", required: false, has_default: true, default: "hello" },
        { name: "retries", type: "number", required: false, has_default: true, default: 3 },
        { name: "dry_run", type: "boolean", required: false, has_default: true, default: true },
        { name: "region", type: "choice", required: false, has_default: true, default: "eu", options: ["eu", "us"] },
        { name: "target", type: "environment", required: false, has_default: true, default: "staging" },
      ]),
      environments,
      initialRef: "main",
      operation: available,
      state: { kind: "idle" },
      onsubmit,
    });

    expect(
      [...container.querySelectorAll(".field")].map((field) =>
        (field.matches("label") ? field : field.querySelector("label"))?.textContent?.trim(),
      ),
    ).toEqual(["Git ref *", "message", "retries", "dry_run", "region", "target"]);
    expect((screen.getByRole("textbox", { name: "message" }) as HTMLInputElement).value).toBe("hello");
    expect((screen.getByRole("spinbutton", { name: "retries" }) as HTMLInputElement).valueAsNumber).toBe(3);
    expect((screen.getByRole("checkbox", { name: "dry_run" }) as HTMLInputElement).checked).toBe(true);
    await fireEvent.click(dropdown("region"));
    expect(
      within(screen.getByRole("listbox"))
        .getAllByRole("option")
        .map((option) => option.textContent?.trim()),
    ).toEqual(["Use workflow default", "eu", "us"]);
    await fireEvent.click(within(screen.getByRole("listbox")).getByRole("option", { name: "eu" }));
    await fireEvent.click(dropdown("target"));
    expect(
      within(screen.getByRole("listbox"))
        .getAllByRole("option")
        .map((option) => option.textContent?.trim()),
    ).toEqual(["Use workflow default", "staging", "production"]);
    await fireEvent.click(within(screen.getByRole("listbox")).getByRole("option", { name: "staging" }));
    expect(container.querySelector("select")).toBeNull();
    await fireEvent.click(screen.getByRole("button", { name: "Run workflow" }));
    expect(onsubmit).toHaveBeenCalledWith({
      ref: "main",
      inputs: { message: "hello", retries: 3, dry_run: true, region: "eu", target: "staging" },
    });
  });

  it("keeps the line break of a multi-line string default when it is edited", async () => {
    const onsubmit = vi.fn();
    render(WorkflowDispatchForm, {
      workflow: workflow([
        { name: "services", type: "string", required: false, has_default: true, default: "api\nworker" },
      ]),
      environments,
      initialRef: "main",
      operation: available,
      state: { kind: "idle" },
      onsubmit,
    });

    const field = screen.getByRole("textbox", { name: "services" }) as HTMLTextAreaElement;
    expect(field.value).toBe("api\nworker");
    await fireEvent.input(field, { target: { value: `${field.value}\ncanary` } });
    expect(field.rows).toBe(2);
    await fireEvent.click(screen.getByRole("button", { name: "Run workflow" }));
    expect(onsubmit).toHaveBeenCalledWith({ ref: "main", inputs: { services: "api\nworker\ncanary" } });
  });

  it("validates the Git ref independently of a required input named ref", async () => {
    const onsubmit = vi.fn();
    render(WorkflowDispatchForm, {
      workflow: workflow([{ name: "ref", type: "string", required: true, has_default: false }]),
      environments,
      initialRef: "main",
      operation: available,
      state: { kind: "idle" },
      onsubmit,
    });

    const gitRef = screen.getByRole("textbox", { name: "Git ref" });
    const input = screen.getByRole("textbox", { name: "ref" });
    const run = screen.getByRole("button", { name: "Run workflow" });
    await fireEvent.click(run);
    expect(gitRef.getAttribute("aria-invalid")).toBeNull();
    expect(input.getAttribute("aria-invalid")).toBe("true");
    expect(screen.getByRole("alert").textContent).toBe("ref is required.");

    await fireEvent.input(input, { target: { value: "v1" } });
    await fireEvent.input(gitRef, { target: { value: "" } });
    await fireEvent.click(run);
    expect(gitRef.getAttribute("aria-invalid")).toBe("true");
    expect(input.getAttribute("aria-invalid")).toBeNull();
    expect(screen.getByRole("alert").textContent).toBe("Git ref is required.");
    expect(onsubmit).not.toHaveBeenCalled();
  });

  it("validates required inputs and editable ref, then submits one normalized request", async () => {
    const onsubmit = vi.fn();
    render(WorkflowDispatchForm, {
      workflow: workflow([
        { name: "version", type: "string", required: true, has_default: false },
        { name: "count", type: "number", required: true, has_default: false },
        { name: "approved", type: "boolean", required: false, has_default: false },
      ]),
      environments,
      initialRef: "main",
      operation: available,
      state: { kind: "idle" },
      onsubmit,
    });

    const ref = screen.getByRole("textbox", { name: "Git ref" });
    expect((ref as HTMLInputElement).value).toBe("main");
    await fireEvent.input(ref, { target: { value: "" } });
    await fireEvent.click(screen.getByRole("button", { name: "Run workflow" }));
    expect((await screen.findByText("Git ref is required.")).getAttribute("role")).toBe("alert");
    expect(screen.getByText("version is required.")).toBeTruthy();
    expect(screen.getByText("count is required.")).toBeTruthy();
    expect(onsubmit).not.toHaveBeenCalled();

    await fireEvent.input(ref, { target: { value: " feature/test " } });
    await fireEvent.input(screen.getByRole("textbox", { name: "version" }), { target: { value: " v2 " } });
    await fireEvent.input(screen.getByRole("spinbutton", { name: "count" }), { target: { value: "4" } });
    await fireEvent.click(screen.getByRole("checkbox", { name: "approved" }));
    await fireEvent.click(screen.getByRole("button", { name: "Run workflow" }));
    expect(onsubmit).toHaveBeenCalledTimes(1);
    expect(onsubmit).toHaveBeenCalledWith({ ref: "feature/test", inputs: { version: "v2", count: 4, approved: true } });
  });

  it("rejects whitespace-only required strings and wires stable inline errors", async () => {
    render(WorkflowDispatchForm, {
      workflow: workflow([{ name: "release name", type: "string", required: true, has_default: false }]),
      environments,
      initialRef: "main",
      operation: available,
      state: { kind: "idle" },
      onsubmit: vi.fn(),
    });
    const input = screen.getByRole("textbox", { name: "release name" });
    await fireEvent.input(input, { target: { value: "   " } });
    await fireEvent.click(screen.getByRole("button", { name: "Run workflow" }));
    const error = screen.getByText("release name is required.");
    expect(error.id).toBe("workflow-input-release-name-0-error");
    expect(input.getAttribute("aria-describedby")).toBe(error.id);
  });

  it("preserves edits across presentation updates, resets on a ref change, and latches rapid admission", async () => {
    const onsubmit = vi.fn();
    const definition = workflow([
      { name: "version", type: "string", required: false, has_default: true, default: "v1" },
    ]);
    const props = {
      workflow: definition,
      environments,
      initialRef: "main",
      operation: available,
      state: { kind: "idle" } as const,
      onsubmit,
    };
    const view = render(WorkflowDispatchForm, props);
    await fireEvent.input(screen.getByRole("textbox", { name: "Git ref" }), { target: { value: "feature" } });
    await fireEvent.input(screen.getByRole("textbox", { name: "version" }), { target: { value: "v2" } });
    const run = screen.getByRole("button", { name: "Run workflow" });
    await Promise.all([fireEvent.click(run), fireEvent.click(run)]);
    expect(onsubmit).toHaveBeenCalledTimes(1);
    await view.rerender({ ...props, state: { kind: "idle" } });
    await fireEvent.click(screen.getByRole("button", { name: "Running workflow…" }));
    expect(onsubmit).toHaveBeenCalledTimes(1);

    await view.rerender({ ...props, state: { kind: "pending" } });
    await view.rerender({ ...props, state: { kind: "succeeded" } });
    await view.rerender({ ...props, state: { kind: "idle" } });
    expect((screen.getByRole("textbox", { name: "Git ref" }) as HTMLInputElement).value).toBe("feature");
    expect((screen.getByRole("textbox", { name: "version" }) as HTMLInputElement).value).toBe("v2");
    await fireEvent.click(screen.getByRole("button", { name: "Run workflow" }));
    expect(onsubmit).toHaveBeenCalledTimes(2);

    await view.rerender({ ...props, initialRef: "release" });
    expect((screen.getByRole("textbox", { name: "Git ref" }) as HTMLInputElement).value).toBe("release");
    expect((screen.getByRole("textbox", { name: "version" }) as HTMLInputElement).value).toBe("v1");
  });

  it.each([
    [{ id: "release.yml" }, "identity"],
    [{ definition_sha: "definition-2" }, "definition"],
  ])("derives new inputs when only workflow %s changes at the same ref", async (replacement, _change) => {
    const original = workflow([{ name: "version", type: "string", required: false, has_default: true, default: "v1" }]);
    const view = render(WorkflowDispatchForm, {
      workflow: original,
      environments,
      initialRef: "main",
      operation: available,
      state: { kind: "idle" },
      onsubmit: vi.fn(),
    });
    await fireEvent.input(screen.getByRole("textbox", { name: "version" }), { target: { value: "edited" } });
    await view.rerender({
      workflow: {
        ...original,
        ...replacement,
        inputs: [
          {
            name: "channel",
            type: "choice",
            required: false,
            has_default: true,
            default: "beta",
            options: ["beta", "stable"],
          },
        ],
      },
      environments,
      initialRef: "main",
      operation: available,
      state: { kind: "idle" },
      onsubmit: vi.fn(),
    });
    expect(screen.queryByRole("textbox", { name: "version" })).toBeNull();
    expect(dropdown("channel").getAttribute("aria-label")).toBe("channel");
    expect(dropdown("channel").textContent).toContain("beta");
  });

  it("lets an optional choice or environment with a default be dropped, omitting it from the dispatch", async () => {
    const onsubmit = vi.fn();
    render(WorkflowDispatchForm, {
      workflow: workflow([
        { name: "region", type: "choice", required: false, has_default: true, default: "eu", options: ["eu", "us"] },
        { name: "target", type: "environment", required: false, has_default: true, default: "staging" },
      ]),
      environments,
      initialRef: "main",
      operation: available,
      state: { kind: "idle" },
      onsubmit,
    });

    expect(dropdown("region").textContent).toContain("eu");
    await chooseDropdownOption("region", "Use workflow default");
    await chooseDropdownOption("target", "production");
    await chooseDropdownOption("target", "Use workflow default");
    await fireEvent.click(screen.getByRole("button", { name: "Run workflow" }));

    expect(onsubmit).toHaveBeenCalledWith({ ref: "main", inputs: {} });
  });

  it("opens an optional choice that already declares a blank option", async () => {
    const onsubmit = vi.fn();
    render(WorkflowDispatchForm, {
      workflow: workflow([
        {
          name: "region",
          type: "choice",
          required: false,
          has_default: true,
          default: "eu",
          options: ["", "eu", "us"],
        },
      ]),
      environments,
      initialRef: "main",
      operation: available,
      state: { kind: "idle" },
      onsubmit,
    });

    await fireEvent.click(dropdown("region"));
    expect(within(screen.getByRole("listbox")).getAllByRole("option")).toHaveLength(3);
    await fireEvent.click(within(screen.getByRole("listbox")).getByRole("option", { name: "Use workflow default" }));
    await fireEvent.click(screen.getByRole("button", { name: "Run workflow" }));

    expect(onsubmit).toHaveBeenCalledWith({ ref: "main", inputs: {} });
  });

  it("labels the blank option of an optional input with no workflow default as a plain prompt", async () => {
    render(WorkflowDispatchForm, {
      workflow: workflow([
        { name: "channel", type: "choice", required: false, has_default: false, options: ["stable", "beta"] },
        { name: "target", type: "environment", required: false, has_default: false },
      ]),
      environments,
      initialRef: "main",
      operation: available,
      state: { kind: "idle" },
      onsubmit: vi.fn(),
    });

    expect(dropdown("channel").textContent).toContain("Select an option");
    expect(dropdown("target").textContent).toContain("Select an environment");
    await chooseDropdownOption("channel", "stable");
    await fireEvent.click(dropdown("channel"));
    expect(
      within(screen.getByRole("listbox"))
        .getAllByRole("option")
        .map((option) => option.textContent?.trim()),
    ).toEqual(["Select an option", "stable", "beta"]);
  });

  it("carries edited inputs across a reload", async () => {
    const props = {
      environments,
      initialRef: "main",
      operation: available,
      state: { kind: "idle" } as const,
      onsubmit: vi.fn(),
    };
    {
      const original = workflow([
        { name: "version", type: "string", required: false, has_default: true, default: "v1" },
        { name: "region", type: "choice", required: false, has_default: true, default: "eu", options: ["eu", "us"] },
      ]);
      const view = render(WorkflowDispatchForm, { ...props, workflow: original });
      await fireEvent.input(screen.getByRole("textbox", { name: "version" }), { target: { value: "v9" } });
      await chooseDropdownOption("region", "us");

      await view.rerender({
        ...props,
        workflow: {
          ...original,
          definition_sha: "definition-2",
          inputs: [
            original.inputs[0]!,
            { ...original.inputs[1]!, options: ["eu", "us", "ap"] },
            { name: "note", type: "string", required: false, has_default: true, default: "n" },
          ],
        },
      });
      expect((screen.getByRole("textbox", { name: "version" }) as HTMLInputElement).value).toBe("v9");
      expect(dropdown("region").textContent).toContain("us");
      expect((screen.getByRole("textbox", { name: "note" }) as HTMLInputElement).value).toBe("n");
      view.unmount();
    }
    {
      const original = workflow([
        {
          name: "target",
          type: "choice",
          required: false,
          has_default: true,
          default: "production",
          options: ["production", "staging"],
        },
      ]);
      const view = render(WorkflowDispatchForm, { ...props, workflow: original });
      await fireEvent.input(screen.getByRole("textbox", { name: "Git ref" }), { target: { value: "release/1" } });
      await view.rerender({
        ...props,
        workflow: {
          ...original,
          definition_sha: "definition-2",
          inputs: [{ ...original.inputs[0]!, default: "staging" }],
        },
      });
      expect((screen.getByRole("textbox", { name: "Git ref" }) as HTMLInputElement).value).toBe("release/1");
      expect(dropdown("target").textContent).toContain("staging");
      view.unmount();
    }
    {
      const original = workflow([
        {
          name: "target",
          type: "choice",
          required: false,
          has_default: true,
          default: "production",
          options: ["production", "staging"],
        },
      ]);
      const view = render(WorkflowDispatchForm, { ...props, workflow: original });
      await chooseDropdownOption("target", "staging");
      await chooseDropdownOption("target", "production");
      await view.rerender({
        ...props,
        workflow: {
          ...original,
          definition_sha: "definition-2",
          inputs: [{ ...original.inputs[0]!, default: "staging" }],
        },
      });
      expect(dropdown("target").textContent).toContain("production");
      view.unmount();
    }
    {
      const original = workflow([
        {
          name: "target",
          type: "choice",
          required: false,
          has_default: true,
          default: "staging",
          options: ["staging", "production"],
        },
      ]);
      const view = render(WorkflowDispatchForm, { ...props, workflow: original });
      await chooseDropdownOption("target", "production");
      await view.rerender({
        ...props,
        workflow: {
          ...original,
          definition_sha: "definition-2",
          inputs: [{ ...original.inputs[0]!, options: ["staging"] }],
        },
      });
      expect(dropdown("target").textContent).toContain("Select an option");
      await fireEvent.click(screen.getByRole("button", { name: "Run workflow" }));
      expect(screen.getByRole("alert").textContent).toBe(
        "Choose a value or leave it blank to use the workflow's default.",
      );
      expect(props.onsubmit).not.toHaveBeenCalled();
      // The dropped value stays unselected when its option returns on a later reload.
      await view.rerender({
        ...props,
        workflow: { ...original, definition_sha: "definition-3" },
      });
      expect(dropdown("target").textContent).toContain("Select an option");
      // Choosing the blank option is a deliberate choice; it survives a reload and submits without the input.
      await fireEvent.click(dropdown("target"));
      await fireEvent.click(within(screen.getByRole("listbox")).getByRole("option", { name: "Select an option" }));
      expect(dropdown("target").textContent).toContain("Use workflow default");
      await view.rerender({ ...props, workflow: { ...original, definition_sha: "definition-4" } });
      await fireEvent.click(screen.getByRole("button", { name: "Run workflow" }));
      expect(props.onsubmit).toHaveBeenCalledWith({ ref: "main", inputs: {} });
      props.onsubmit.mockClear();
      view.unmount();
    }
    {
      // A chosen environment is rechecked when only the environment list changes.
      const original = workflow([
        { name: "target", type: "environment", required: true, has_default: false },
        { name: "second", type: "environment", required: true, has_default: false },
      ]);
      const view = render(WorkflowDispatchForm, { ...props, workflow: original });
      await chooseDropdownOption("target", "staging");
      await chooseDropdownOption("second", "production");
      await view.rerender({ ...props, workflow: original, environments: [{ name: "production" }] });
      expect(screen.getByRole("combobox", { name: /^target/ }).textContent).toContain("Select an environment");
      expect(dropdown("second").textContent).toContain("production");
      await fireEvent.click(screen.getByRole("button", { name: /run workflow/i }));
      expect(props.onsubmit).not.toHaveBeenCalled();
      await fireEvent.click(screen.getByRole("combobox", { name: /^target/ }));
      await fireEvent.click(within(screen.getByRole("listbox")).getByRole("option", { name: "production" }));
      await fireEvent.click(screen.getByRole("button", { name: /run workflow/i }));
      expect(props.onsubmit).toHaveBeenCalledWith({
        ref: "main",
        inputs: { target: "production", second: "production" },
      });
      props.onsubmit.mockClear();
      view.unmount();
    }
    {
      // An untouched default environment that a reload removed is not submitted.
      const original = workflow([
        { name: "target", type: "environment", required: false, has_default: true, default: "staging" },
      ]);
      const view = render(WorkflowDispatchForm, { ...props, workflow: original });
      await view.rerender({ ...props, workflow: original, environments: [{ name: "production" }] });
      expect(dropdown("target").textContent).toContain("Select an environment");
      await fireEvent.click(screen.getByRole("button", { name: /run workflow/i }));
      expect(props.onsubmit).not.toHaveBeenCalled();
      await chooseDropdownOption("target", "production");
      await fireEvent.click(screen.getByRole("button", { name: /run workflow/i }));
      expect(props.onsubmit).toHaveBeenCalledWith({ ref: "main", inputs: { target: "production" } });
      props.onsubmit.mockClear();
      view.unmount();
    }
    {
      // An explicitly blank environment stays blank when the environment list changes.
      const original = workflow([
        { name: "target", type: "environment", required: false, has_default: true, default: "staging" },
      ]);
      const view = render(WorkflowDispatchForm, { ...props, workflow: original });
      await chooseDropdownOption("target", "Use workflow default");
      await view.rerender({ ...props, workflow: original, environments: [{ name: "production" }] });
      await fireEvent.click(screen.getByRole("button", { name: /run workflow/i }));
      expect(props.onsubmit).toHaveBeenCalledWith({ ref: "main", inputs: {} });
      props.onsubmit.mockClear();
      view.unmount();
    }
    {
      // An untouched choice default missing from the options is not submitted, on first render or after a reload.
      const original = workflow([
        { name: "region", type: "choice", required: false, has_default: true, default: "eu", options: ["eu", "us"] },
      ]);
      const view = render(WorkflowDispatchForm, {
        ...props,
        workflow: { ...original, inputs: [{ ...original.inputs![0]!, options: ["us"] }] },
      });
      expect(dropdown("region").textContent).toContain("Select an option");
      await fireEvent.click(screen.getByRole("button", { name: "Run workflow" }));
      expect(props.onsubmit).not.toHaveBeenCalled();
      await view.rerender({
        ...props,
        workflow: {
          ...original,
          definition_sha: "definition-2",
          inputs: [{ ...original.inputs![0]!, options: ["us", "ap"] }],
        },
      });
      expect(dropdown("region").textContent).toContain("Select an option");
      await fireEvent.click(screen.getByRole("button", { name: "Run workflow" }));
      expect(props.onsubmit).not.toHaveBeenCalled();
      view.unmount();
    }
  });

  it("uses collision-free declared-index IDs for labels and described errors", async () => {
    render(WorkflowDispatchForm, {
      workflow: workflow([
        { name: "release-name", type: "string", required: true, has_default: false },
        { name: "release_name", type: "string", required: true, has_default: false },
      ]),
      environments,
      initialRef: "main",
      operation: available,
      state: { kind: "idle" },
      onsubmit: vi.fn(),
    });
    await fireEvent.click(screen.getByRole("button", { name: "Run workflow" }));
    const first = screen.getByRole("textbox", { name: "release-name" });
    const second = screen.getByRole("textbox", { name: "release_name" });
    expect(first.id).not.toBe(second.id);
    expect(first.getAttribute("aria-describedby")).toBe(`${first.id}-error`);
    expect(second.getAttribute("aria-describedby")).toBe(`${second.id}-error`);
    expect(document.getElementById(`${first.id}-error`)?.textContent).toBe("release-name is required.");
    expect(document.getElementById(`${second.id}-error`)?.textContent).toBe("release_name is required.");
  });

  it("uses fallback messages for explicit unavailable booleans", async () => {
    const props = {
      workflow: workflow(),
      environments,
      initialRef: "main",
      state: { kind: "idle" } as const,
      onsubmit: vi.fn(),
    };
    const view = render(WorkflowDispatchForm, { ...props, operation: { available: false, unavailable_reason: "" } });
    expect(screen.getByRole("alert").textContent).toBe("Workflow dispatch is unavailable.");
    await view.rerender({
      ...props,
      workflow: { ...workflow(), available: false, unavailable_reason: "" },
      operation: available,
    });
    expect(screen.getByRole("alert").textContent).toBe("This workflow is unavailable.");
  });

  it("surfaces unavailable, pending, uncertain, and conflict states without duplicate dispatch", async () => {
    const onsubmit = vi.fn();
    const props = {
      workflow: workflow(),
      environments,
      initialRef: "main",
      onsubmit,
      operation: { available: false, unavailable_reason: "No write credential" } as OperationAvailability,
      state: { kind: "idle" } as const,
    };
    const view = render(WorkflowDispatchForm, props);
    expect(screen.getByText("No write credential")).toBeTruthy();
    expect((screen.getByRole("button", { name: "Run workflow" }) as HTMLButtonElement).disabled).toBe(true);

    await view.rerender({ ...props, operation: available, state: { kind: "pending" } });
    expect((screen.getByRole("textbox", { name: "Git ref" }) as HTMLInputElement).disabled).toBe(true);
    expect((screen.getByRole("button", { name: "Running workflow…" }) as HTMLButtonElement).disabled).toBe(true);
    await fireEvent.click(screen.getByRole("button", { name: "Running workflow…" }));
    expect(onsubmit).not.toHaveBeenCalled();

    await view.rerender({
      ...props,
      operation: available,
      state: {
        kind: "uncertain",
        message: "The provider may have accepted this run. Verify on the provider before trying again.",
      },
    });
    expect(screen.getByRole("alert").textContent).toContain("may have accepted");
    expect(screen.queryByRole("button", { name: "Run workflow" })).toBeNull();

    await view.rerender({ ...props, operation: available, state: { kind: "conflict" } });
    expect(screen.getByRole("alert").textContent).toContain(
      "Workflow definition changed. Reload workflows before running it.",
    );
    expect(screen.queryByRole("textbox", { name: "Git ref" })).toBeNull();
  });

  it("requires explicit confirmation and submits an empty input map", async () => {
    const onsubmit = vi.fn();
    render(WorkflowDispatchForm, {
      workflow: workflow(),
      environments,
      initialRef: "release",
      operation: available,
      state: { kind: "idle" },
      onsubmit,
    });
    expect(screen.getByRole("heading", { name: "Deploy" })).toBeTruthy();
    expect((screen.getByRole("textbox", { name: "Git ref" }) as HTMLInputElement).value).toBe("release");
    expect(onsubmit).not.toHaveBeenCalled();
    await fireEvent.click(screen.getByRole("button", { name: "Run workflow" }));
    expect(onsubmit).toHaveBeenCalledWith({ ref: "release", inputs: {} });
  });

  it("exposes native required semantics without treating a required false boolean as missing", async () => {
    const onsubmit = vi.fn();
    const props = {
      workflow: workflow([
        { name: "message", type: "string", required: true, has_default: false },
        { name: "retries", type: "number", required: true, has_default: false },
        { name: "approved", type: "boolean", required: true, has_default: false },
        { name: "channel", type: "choice", required: true, has_default: false, options: ["stable", "beta"] },
        { name: "target", type: "environment", required: true, has_default: false },
      ]),
      environments,
      initialRef: "trunk",
      operation: available,
      state: { kind: "idle" } as const,
      onsubmit,
    };
    const view = render(WorkflowDispatchForm, props);

    for (const control of [
      screen.getByRole("textbox", { name: "Git ref" }),
      screen.getByRole("textbox", { name: "message" }),
      screen.getByRole("spinbutton", { name: "retries" }),
    ]) {
      expect((control as HTMLInputElement).required).toBe(true);
      expect(control.getAttribute("aria-required")).toBe("true");
    }
    const channel = dropdown("channel");
    const target = dropdown("target");
    expect(channel.getAttribute("aria-required")).toBe("true");
    expect(target.getAttribute("aria-required")).toBe("true");
    expect(document.querySelector("select")).toBeNull();

    const approved = screen.getByRole("checkbox", { name: "approved" });
    expect((approved as HTMLInputElement).required).toBe(false);
    const requiredDescription = document.getElementById(approved.getAttribute("aria-describedby") ?? "");
    expect(requiredDescription?.textContent).toContain("Required input");

    await fireEvent.click(screen.getByRole("button", { name: "Run workflow" }));
    expect(channel.getAttribute("aria-describedby")).toBe("workflow-input-channel-3-error");
    expect(target.getAttribute("aria-describedby")).toBe("workflow-input-target-4-error");
    expect(channel.getAttribute("aria-invalid")).toBe("true");
    expect(target.getAttribute("aria-invalid")).toBe("true");

    await view.rerender({
      ...props,
      state: { kind: "pending" },
    });
    expect((dropdown("channel") as HTMLButtonElement).disabled).toBe(true);
    expect((dropdown("target") as HTMLButtonElement).disabled).toBe(true);
    await view.rerender({
      ...props,
      state: { kind: "idle" },
    });

    await fireEvent.input(screen.getByRole("textbox", { name: "message" }), { target: { value: "release" } });
    await fireEvent.input(screen.getByRole("spinbutton", { name: "retries" }), { target: { value: "2" } });
    await chooseDropdownOption("channel", "stable");
    await chooseDropdownOption("target", "production");
    await fireEvent.click(screen.getByRole("button", { name: "Run workflow" }));

    expect(onsubmit).toHaveBeenCalledWith({
      ref: "trunk",
      inputs: {
        message: "release",
        retries: 2,
        approved: false,
        channel: "stable",
        target: "production",
      },
    });
  });

  it("omits an optional blank number without treating it as non-finite", async () => {
    const onsubmit = vi.fn();
    render(WorkflowDispatchForm, {
      workflow: workflow([
        {
          name: "retries",
          type: "number",
          required: false,
          has_default: false,
        },
      ]),
      environments,
      initialRef: "trunk",
      operation: available,
      state: { kind: "idle" },
      onsubmit,
    });

    await fireEvent.click(screen.getByRole("button", { name: "Run workflow" }));
    expect(onsubmit).toHaveBeenCalledWith({ ref: "trunk", inputs: {} });
    expect(screen.queryByRole("alert")).toBeNull();
  });

  it.each([
    ["NaN", Number.NaN],
    ["1e999", Number("1e999")],
  ])("rejects non-finite number default %s before dispatch", async (_label, value) => {
    const onsubmit = vi.fn();
    render(WorkflowDispatchForm, {
      workflow: workflow([
        {
          name: "retries",
          type: "number",
          required: true,
          has_default: true,
          default: value,
        },
      ]),
      environments,
      initialRef: "trunk",
      operation: available,
      state: { kind: "idle" },
      onsubmit,
    });

    await fireEvent.click(screen.getByRole("button", { name: "Run workflow" }));
    expect(screen.getByRole("alert").textContent).toBe("retries must be a finite number.");
    expect(onsubmit).not.toHaveBeenCalled();
  });

  it.each([
    ["choice", [], "channel", "No choices are available for channel."],
    ["environment", [], "target", "No environments are available for target."],
  ] as const)(
    "disables dispatch when a %s input has zero provider options",
    (type, environmentOptions, name, message) => {
      const onsubmit = vi.fn();
      render(WorkflowDispatchForm, {
        workflow: workflow([
          {
            name,
            type,
            required: true,
            has_default: false,
            ...(type === "choice" && { options: [] }),
          },
        ]),
        environments: environmentOptions,
        initialRef: "trunk",
        operation: available,
        state: { kind: "idle" },
        onsubmit,
      });

      expect(screen.getByRole("alert").textContent).toContain(message);
      expect((screen.getByRole("button", { name: "Run workflow" }) as HTMLButtonElement).disabled).toBe(true);
      expect(screen.queryByText(`${name} is required.`)).toBeNull();
      expect(onsubmit).not.toHaveBeenCalled();
    },
  );

  it.each([
    ["choice", [], "channel"],
    ["environment", [], "target"],
  ] as const)("omits an optional %s input with zero provider options", async (type, environmentOptions, name) => {
    const onsubmit = vi.fn();
    render(WorkflowDispatchForm, {
      workflow: workflow([
        {
          name,
          type,
          required: false,
          has_default: false,
          ...(type === "choice" && { options: [] }),
        },
      ]),
      environments: environmentOptions,
      initialRef: "trunk",
      operation: available,
      state: { kind: "idle" },
      onsubmit,
    });

    expect(screen.queryByRole("alert")).toBeNull();
    const run = screen.getByRole("button", { name: "Run workflow" }) as HTMLButtonElement;
    expect(run.disabled).toBe(false);
    await fireEvent.click(run);
    expect(onsubmit).toHaveBeenCalledWith({ ref: "trunk", inputs: {} });
  });

  it("submits an optional environment with an empty default", async () => {
    const onsubmit = vi.fn();
    render(WorkflowDispatchForm, {
      workflow: workflow([{ name: "target", type: "environment", required: false, has_default: true, default: "" }]),
      environments,
      initialRef: "trunk",
      operation: available,
      state: { kind: "idle" },
      onsubmit,
    });

    await fireEvent.click(screen.getByRole("button", { name: "Run workflow" }));
    expect(onsubmit).toHaveBeenCalledWith({ ref: "trunk", inputs: {} });
  });

  it.each(["succeeded", "timed_out"] as const)("renders %s with the known run and provider link", async (kind) => {
    const props = {
      workflow: workflow(),
      environments,
      initialRef: "trunk",
      operation: available,
      onsubmit: vi.fn(),
    };
    const view = render(WorkflowDispatchForm, {
      ...props,
      state: { kind: "locating" } as const,
    });
    expect(screen.getByRole("status").textContent).toContain("Locating run…");
    expect(screen.queryByRole("button", { name: "Running workflow…" })).toBeNull();

    const acceptedRun = {
      actor: "maintainer",
      conclusion: "",
      event: "workflow_dispatch",
      head_sha: "0123456789abcdef",
      id: "run-42",
      name: "Deploy",
      ref: "trunk",
      run_number: 42,
      status: "queued",
      web_url: "https://github.com/acme/app/actions/runs/42",
      workflow_id: "deploy.yml",
    };
    await view.rerender({
      ...props,
      state:
        kind === "timed_out"
          ? { kind, message: "Forge stopped tracking this run after 30 minutes.", run: acceptedRun }
          : { kind, run: acceptedRun },
    });
    if (kind === "timed_out") {
      expect(screen.getByRole("alert").textContent).toContain("stopped tracking");
      expect(screen.getByText("queued")).toBeTruthy();
    }
    expect(screen.getByText("run-42")).toBeTruthy();
    expect(screen.getByText("0123456789abcdef")).toBeTruthy();
    expect(screen.getByRole("link", { name: "Open accepted run on provider" }).getAttribute("href")).toBe(
      "https://github.com/acme/app/actions/runs/42",
    );
    expect(screen.queryByRole("button", { name: "Running workflow…" })).toBeNull();
  });

  describe("reloading the workflow catalog", () => {
    const channel = (options: string[]) =>
      ({ name: "channel", type: "choice", required: true, has_default: false, options }) as const;
    const base = (overrides: Partial<Parameters<typeof render<typeof WorkflowDispatchForm>>[1]> = {}) => ({
      workflow: workflow([channel([])]),
      environments,
      initialRef: "main",
      operation: available,
      state: { kind: "idle" } as const,
      onsubmit: vi.fn(),
      ...overrides,
    });

    it("offers Reload workflows beside an empty required choice and says why a reload failed", async () => {
      const onreload = vi.fn();
      const view = render(WorkflowDispatchForm, base({ onreload }));

      await fireEvent.click(screen.getByRole("button", { name: "Reload workflows" }));
      expect(onreload).toHaveBeenCalledOnce();

      await view.rerender(
        base({ onreload, state: { kind: "idle", reloadError: "Catalog transport failed." } as const }),
      );
      expect(screen.getByRole("alert").textContent).toContain("Catalog transport failed.");
    });

    it("offers Reload workflows for a workflow GitHub rejected, which has a reason and no inputs", async () => {
      const onreload = vi.fn();
      render(
        WorkflowDispatchForm,
        base({
          workflow: { ...workflow(), available: false, unavailable_reason: "Invalid workflow file: line 3." },
          onreload,
        }),
      );
      expect(screen.getByRole("alert").textContent).toContain("Invalid workflow file");
      await fireEvent.click(screen.getByRole("button", { name: "Reload workflows" }));
      expect(onreload).toHaveBeenCalledOnce();
    });

    it("shows no Reload workflows when every choice has options", () => {
      render(WorkflowDispatchForm, base({ workflow: workflow([channel(["beta"])]), onreload: vi.fn() }));
      expect(screen.queryByRole("button", { name: "Reload workflows" })).toBeNull();
    });
  });
});
