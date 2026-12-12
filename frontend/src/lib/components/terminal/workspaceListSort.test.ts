import { afterEach, describe, expect, it } from "vitest";
import { loadWorkspaceListDisplayOptions } from "./workspaceListSort.js";

describe("workspace list display options", () => {
  afterEach(() => localStorage.clear());

  it.each([
    ['{"showOrgNames":false,"showDiffStats":"bad"}', { showOrgNames: true, showDiffStats: true }],
    ['{"showOrgNames":false,"showDiffStats":false}', { showOrgNames: false, showDiffStats: false }],
    ['{"showOrgNames":false}', { showOrgNames: false, showDiffStats: true }],
  ])("loads saved options %s", (raw, expected) => {
    localStorage.setItem("kenn-forge:workspaceListDisplayOptions", raw);
    expect(loadWorkspaceListDisplayOptions()).toEqual(expected);
  });
});
