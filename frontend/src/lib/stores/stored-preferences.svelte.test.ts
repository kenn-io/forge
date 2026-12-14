import { afterEach, expect, it, vi } from "vitest";
import { initSidebar, isSidebarCollapsed, toggleSidebar, getSidebarWidth, setSidebarWidth } from "./sidebar.svelte.js";
import { getLastUsedNewWorkspaceRepoKey, rememberNewWorkspaceRepoKey } from "./new-workspace.svelte.js";
import {
  loadWorkspaceListSort,
  saveWorkspaceListSort,
  loadWorkspaceListDisplayOptions,
  saveWorkspaceListDisplayOptions,
} from "../components/terminal/workspaceListSort.js";
import { setGlobalRepoPresetSelection, getGlobalRepo, getGlobalRepoPresetAffinity } from "./filter.svelte.js";

afterEach(() => {
  vi.restoreAllMocks();
  rememberNewWorkspaceRepoKey("");
  saveWorkspaceListSort("repo");
  saveWorkspaceListDisplayOptions({ showOrgNames: true, showDiffStats: true });
  setGlobalRepoPresetSelection(undefined, undefined);
  localStorage.clear();
});

it("keeps choices across reopening when storage refuses writes and removals", () => {
  localStorage.setItem("kenn-forge-sidebar", "collapsed");
  localStorage.setItem("kenn-forge-sidebar-width", "400");
  localStorage.setItem("kenn-forge:workspace:new_repo", "old");
  localStorage.setItem("kenn-forge:workspaceListSort", "created");
  localStorage.setItem(
    "kenn-forge:workspaceListDisplayOptions",
    JSON.stringify({ showOrgNames: true, showDiffStats: true }),
  );
  vi.spyOn(Storage.prototype, "setItem").mockImplementation(() => {
    throw new Error("blocked");
  });
  vi.spyOn(Storage.prototype, "removeItem").mockImplementation(() => {
    throw new Error("blocked");
  });
  initSidebar();
  toggleSidebar();
  setSidebarWidth(250);
  rememberNewWorkspaceRepoKey("new");
  saveWorkspaceListSort("activity");
  saveWorkspaceListDisplayOptions({ showOrgNames: false, showDiffStats: true });
  setGlobalRepoPresetSelection("preset", "org/repo");
  initSidebar();
  expect(isSidebarCollapsed()).toBe(false);
  expect(getSidebarWidth()).toBe(250);
  expect(getLastUsedNewWorkspaceRepoKey()).toBe("new");
  expect(loadWorkspaceListSort()).toBe("activity");
  expect(loadWorkspaceListDisplayOptions().showOrgNames).toBe(false);
  expect(getGlobalRepo()).toBe("org/repo");
  expect(getGlobalRepoPresetAffinity()).toBe("preset");
  rememberNewWorkspaceRepoKey("");
  expect(getLastUsedNewWorkspaceRepoKey()).toBe("");
  vi.restoreAllMocks();
  toggleSidebar();
  setSidebarWidth(340);
});
