import { describe, expect, it } from "vite-plus/test";
import { page } from "vite-plus/test/browser";
import { render } from "vitest-browser-svelte";

import "../../../app.css";
import RepoPreviewTable from "./RepoPreviewTable.svelte";
import { applyRangeSelection, rowKey, type RepoImportRow, type SortState } from "./repoImportSelection.js";

const rows: RepoImportRow[] = ["api", "web", "worker"].map((name) => ({
  provider: "github",
  platform_host: "github.com",
  owner: "acme",
  name,
  repo_path: `acme/${name}`,
  description: `${name} repository`,
  private: false,
  fork: false,
  pushed_at: "2026-07-15T12:00:00Z",
  never_pushed: false,
  already_configured: false,
}));

const sort: SortState = { field: "name", direction: "asc" };

function tableProps(rows: RepoImportRow[]) {
  return {
    rows,
    selected: new Set<string>(),
    filterText: "",
    statusFilter: "all" as const,
    hideForks: false,
    hidePrivate: false,
    sort,
    onFilterText: () => {},
    onStatusFilter: () => {},
    onHideForks: () => {},
    onHidePrivate: () => {},
    onSort: () => {},
    onToggle: () => {},
    onSelectVisible: () => {},
    onDeselectVisible: () => {},
  };
}

describe("RepoPreviewTable (browser)", () => {
  it("forwards Shift-click so the caller can select the visible range", async () => {
    let selected = new Set<string>();
    let anchorKey: string | null = null;

    const props = () => ({
      ...tableProps(rows),
      selected,
      onToggle: (row: RepoImportRow, checked: boolean, shiftKey: boolean) => {
        const clickedKey = rowKey(row);
        if (shiftKey) {
          const result = applyRangeSelection({ selected, visibleRows: rows, anchorKey, clickedKey, checked });
          selected = result.selected;
          anchorKey = result.anchorKey;
          return;
        }
        selected = new Set(selected);
        if (checked) selected.add(clickedKey);
        else selected.delete(clickedKey);
        anchorKey = clickedKey;
      },
    });

    const { rerender } = await render(RepoPreviewTable, { props: props() });
    const first = page.getByRole("checkbox", { name: "Select acme/api" });
    const third = page.getByRole("checkbox", { name: "Select acme/worker" });

    await first.click();
    await rerender(props());
    await expect.element(first).toBeChecked();

    await third.click({ modifiers: ["Shift"] });
    await rerender(props());

    for (const row of rows) {
      await expect.element(page.getByRole("checkbox", { name: `Select ${row.repo_path}` })).toBeChecked();
    }
  });

  it("labels only private repositories", async () => {
    const previewRows: RepoImportRow[] = rows.slice(0, 2).map((row) => ({
      ...row,
      provider: "gitlab",
      platform_host: "gitlab.com",
      private: row.name === "web",
      pushed_at: null,
      never_pushed: row.name === "api",
    }));
    await render(RepoPreviewTable, { props: tableProps(previewRows) });

    await expect.element(page.getByRole("row", { name: /acme\/web/ }).getByText("Private")).toBeVisible();
    await expect
      .element(page.getByRole("row", { name: /acme\/api/ }).getByText(/Public|Private/))
      .not.toBeInTheDocument();
    await expect.element(page.getByRole("row", { name: /acme\/api/ }).getByText("Never pushed")).toBeVisible();
    await expect
      .element(page.getByRole("row", { name: /acme\/web/ }).getByText("Never pushed"))
      .not.toBeInTheDocument();
  });
});
