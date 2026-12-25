import { fireEvent, render, screen, within } from "@testing-library/svelte";
import { expect, it, vi } from "vitest";
import { TransientTransportError } from "../../api/effect-errors.js";
import type { WorkflowRunJobResponse } from "../../api/generated/models/workflowRunJobResponse.js";
import type { WorkflowRunResponse } from "../../api/generated/models/workflowRunResponse.js";
import WorkflowRunList from "./WorkflowRunList.svelte";

type Run = WorkflowRunResponse;
type Job = WorkflowRunJobResponse;

const props = {
  jobs: {},
  jobErrors: {},
  loadingJobs: [],
  onexpand: vi.fn(),
  rows: { loading: false, problem: null, retry: (more: () => void) => more() },
  more: false,
  idle: true,
  onmore: vi.fn(),
  onsort: vi.fn(),
};

const runs: Run[] = [
  {
    actor: "octocat",
    conclusion: "success",
    created_at: "2026-08-27T12:30:00Z",
    event: "workflow_dispatch",
    head_sha: "0123456789abcdef",
    id: "run-2",
    name: "Deploy",
    ref: "main",
    run_number: 42,
    status: "completed",
    updated_at: "2026-08-27T12:32:00Z",
    web_url: "https://github.com/acme/app/actions/runs/2",
    workflow_id: "deploy.yml",
  },
];
const jobs: Record<string, readonly Job[]> = {
  "run-2": [
    { id: "job-9", name: "Verify", status: "completed", conclusion: "success", steps: [] },
    {
      id: "job-2",
      name: "Publish",
      status: "completed",
      conclusion: "success",
      steps: [
        { number: 2, name: "Upload", status: "completed", conclusion: "success" },
        { number: 1, name: "Build", status: "completed", conclusion: "success" },
      ],
    },
  ],
};

it("lays runs out as a table row per run with local time and secure provider links", () => {
  render(WorkflowRunList, { ...props, runs });
  const table = screen.getByRole("table", { name: "Workflow runs" });
  expect(
    within(table)
      .getAllByRole("columnheader")
      .map((header) => header.textContent?.trim()),
  ).toEqual(["Run", "Branch", "Actor", "Status", "Started", "Commit", "Provider link"]);
  const row = screen.getByRole("button", { name: /Run 42 Deploy/ }).closest("tr")!;
  expect(
    within(row)
      .getAllByRole("cell")
      .map((cell) => cell.textContent?.trim())
      .slice(0, 4),
  ).toEqual(["#42 Deploy", "main", "octocat", "success"]);
  expect(row.textContent).toContain("0123456");
  expect(within(row).getByText("success").closest("[title]")?.getAttribute("title")).toBe("completed · success");
  expect(row.querySelector("time")?.getAttribute("title")).toBe(new Date("2026-08-27T12:30:00Z").toLocaleString());
  expect(screen.getByRole("link", { name: "Open on GitHub" }).getAttribute("rel")).toBe("noopener");
  expect(screen.getByRole("link", { name: "Open on GitHub" }).getAttribute("target")).toBe("_blank");
});

it.each([
  ["https://gitlab.com/acme/app/-/pipelines/2", "GitLab"],
  ["https://forge.acme.test/acme/app/actions/runs/2", "forge.acme.test"],
])("labels provider links for %s", (webURL, providerLabel) => {
  render(WorkflowRunList, { ...props, runs: [{ ...runs[0]!, web_url: webURL }] });
  expect(screen.getByRole("link", { name: `Open on ${providerLabel}` })).toBeTruthy();
});

it("omits unsafe provider links", () => {
  render(WorkflowRunList, { ...props, runs: [{ ...runs[0]!, web_url: "javascript:alert(document.domain)" }] });
  expect(screen.queryByRole("link")).toBeNull();
});

it("requests jobs only when a run expands and preserves provider order", async () => {
  const onexpand = vi.fn();
  const view = render(WorkflowRunList, { ...props, runs, jobs, onexpand });
  const disclosure = screen.getByRole("button", { name: /Run 42 Deploy/ });
  expect(disclosure.getAttribute("aria-expanded")).toBe("false");

  await fireEvent.click(disclosure);
  expect(onexpand).toHaveBeenCalledTimes(1);
  expect(onexpand).toHaveBeenCalledWith("run-2");
  expect(disclosure.getAttribute("aria-expanded")).toBe("true");
  expect(screen.getAllByRole("button", { name: /Verify|Publish/ }).map((item) => item.textContent)).toEqual([
    expect.stringContaining("Verify"),
    expect.stringContaining("Publish"),
  ]);
  const job = screen.getByRole("button", { name: /Publish/ });
  expect(job.textContent).toContain("success");
  await fireEvent.click(job);
  const steps = screen.getByRole("list", { name: "Publish steps" });
  expect(
    within(steps)
      .getAllByRole("listitem")
      .map((item) => item.textContent),
  ).toEqual([expect.stringContaining("Upload"), expect.stringContaining("Build")]);

  await fireEvent.click(disclosure);
  expect(disclosure.getAttribute("aria-expanded")).toBe("false");
  expect(onexpand).toHaveBeenCalledTimes(1);
  await fireEvent.click(disclosure);
  expect(onexpand).toHaveBeenCalledTimes(2);

  await view.rerender({ runs, jobs, jobErrors: {}, loadingJobs: ["run-2"], onexpand });
  expect(screen.getByRole("button", { name: /Verify/ })).toBeTruthy();
  expect(screen.queryByText("Loading jobs…")).toBeNull();
  await view.rerender({ runs, jobs: {}, jobErrors: {}, loadingJobs: ["run-2"], onexpand });
  expect(screen.getByText("Loading jobs…").getAttribute("role")).toBe("status");
});

it("keeps saved jobs below the error when reading them again fails", async () => {
  const onexpand = vi.fn();
  const jobErrors = {
    "run-2": TransientTransportError.make({ operation: "GET workflow run jobs", cause: new Error("timed out") }),
  };
  const view = render(WorkflowRunList, { ...props, runs, jobs, jobErrors, onexpand });
  await fireEvent.click(screen.getByRole("button", { name: /Run 42 Deploy/ }));

  const alert = screen.getByRole("alert");
  const job = screen.getByRole("button", { name: /Verify/ });
  expect(alert.compareDocumentPosition(job) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
  await fireEvent.click(screen.getByRole("button", { name: "Retry jobs" }));
  expect(onexpand).toHaveBeenCalledTimes(2);

  await view.rerender({ runs, jobs: {}, jobErrors, loadingJobs: [], onexpand });
  expect(screen.queryByText("No jobs available.")).toBeNull();
});

it("sorts runs from the column headers and returns to provider order", async () => {
  const older: Run = { ...runs[0]!, id: "run-1", run_number: 41, name: "Build", actor: "zed", conclusion: "failure" };
  render(WorkflowRunList, { ...props, runs: [runs[0]!, older] });
  const order = () =>
    screen.getAllByRole("button", { name: /^Run \d+/ }).map((button) => button.getAttribute("aria-label"));
  expect(order()).toEqual(["Run 42 Deploy", "Run 41 Build"]);

  const status = screen.getByRole("button", { name: "Status" });
  await fireEvent.click(status);
  expect(order()).toEqual(["Run 41 Build", "Run 42 Deploy"]);
  expect(status.closest("th")?.getAttribute("aria-sort")).toBe("ascending");

  await fireEvent.click(status);
  await fireEvent.click(status);
  expect(order()).toEqual(["Run 42 Deploy", "Run 41 Build"]);
  expect(status.closest("th")?.hasAttribute("aria-sort")).toBe(false);
});

it("sorts runs by commit SHA", async () => {
  const older: Run = { ...runs[0]!, id: "run-1", run_number: 41, name: "Build", head_sha: "00aa000000000000" };
  render(WorkflowRunList, { ...props, runs: [runs[0]!, older] });
  const order = () =>
    screen.getAllByRole("button", { name: /^Run \d+/ }).map((button) => button.getAttribute("aria-label"));

  await fireEvent.click(screen.getByRole("button", { name: "Commit" }));
  expect(order()).toEqual(["Run 41 Build", "Run 42 Deploy"]);
});
