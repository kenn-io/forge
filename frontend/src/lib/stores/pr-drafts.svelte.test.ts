import { afterEach, describe, expect, it } from "vite-plus/test";
import { clearPRDraft, prDraftKey, readPRDraft, writePRDraft } from "./pr-drafts.svelte.js";

const ref = {
  provider: "gh",
  owner: "example",
  name: "project",
  repoPath: "example/project",
  repositoryKey: { kind: "id" as const, id: 123 },
};

describe("pull request drafts", () => {
  afterEach(() => localStorage.clear());

  it("keeps empty edits and separates repositories, hosts, PRs, and fields", () => {
    const key = prDraftKey(ref, 12, "body");
    writePRDraft(key, "");
    expect(readPRDraft(key)).toBe("");
    expect(readPRDraft(prDraftKey({ ...ref, provider: "github", platformHost: "github.com" }, 12, "body"))).toBe("");
    expect(readPRDraft(prDraftKey({ ...ref, platformHost: "other.example" }, 12, "body"))).toBeUndefined();
    expect(readPRDraft(prDraftKey({ ...ref, repositoryKey: { kind: "id", id: 124 } }, 12, "body"))).toBeUndefined();
    expect(readPRDraft(prDraftKey(ref, 13, "body"))).toBeUndefined();
    expect(readPRDraft(prDraftKey(ref, 12, "title"))).toBeUndefined();
    expect(prDraftKey({ ...ref, repositoryKey: undefined }, 12, "body")).toBeUndefined();
  });

  it("does not clear newer text when an earlier save completes", () => {
    const key = prDraftKey(ref, 12, "title");
    writePRDraft(key, "first");
    writePRDraft(key, "newer");
    clearPRDraft(key, "first");
    expect(readPRDraft(key)).toBe("newer");
    clearPRDraft(key, "newer");
    expect(readPRDraft(key)).toBeUndefined();
  });
});
