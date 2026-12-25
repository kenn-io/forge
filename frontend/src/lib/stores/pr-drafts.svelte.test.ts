import { afterEach, describe, expect, it } from "vite-plus/test";
import { prDraftKey, readPRDraft, writePRDraft, takePRDraft, restorePRDraft, sendPRDraft } from "./pr-drafts.svelte.js";

const ref = {
  provider: "gh",
  owner: "example",
  name: "project",
  repoPath: "example/project",
  repositoryKey: { kind: "id" as const, id: 123 },
};

describe("pull request drafts", () => {
  afterEach(() => localStorage.clear());

  it("restores both description edits when another tab writes during a failed save", async () => {
    const key = prDraftKey(ref, 12, "body");
    writePRDraft(key, "first");
    await sendPRDraft(key, async () => {
      writePRDraft(key, "newer");
      throw new Error("Save failed");
    });
    expect(readPRDraft(key)).toBe("first\nnewer");
  });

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

  it("restores a taken draft ahead of text typed during a failed send", () => {
    const key = prDraftKey(ref, 12, "title");
    writePRDraft(key, "first");
    const sent = takePRDraft(key);
    expect(readPRDraft(key)).toBeUndefined();
    writePRDraft(key, "newer");
    restorePRDraft(key, sent);
    expect(readPRDraft(key)).toBe("first\nnewer");
  });
});
