import { describe, expect, it } from "vite-plus/test";
import { providerDisplayLabel, singleProviderDisplayLabel } from "./provider-labels.js";

describe("providerDisplayLabel", () => {
  it("maps known provider keys to display labels", () => {
    expect(providerDisplayLabel("github")).toBe("GitHub");
    expect(providerDisplayLabel("gitlab")).toBe("GitLab");
    expect(providerDisplayLabel("forgejo")).toBe("Forgejo");
    expect(providerDisplayLabel("gitea")).toBe("Gitea");
  });

  it("canonicalizes shorthand and mixed-case keys", () => {
    expect(providerDisplayLabel("gh")).toBe("GitHub");
    expect(providerDisplayLabel("GL")).toBe("GitLab");
    expect(providerDisplayLabel("fj")).toBe("Forgejo");
  });

  it("falls back to the raw key for unknown providers", () => {
    expect(providerDisplayLabel("sourcehut")).toBe("sourcehut");
  });
});

describe("singleProviderDisplayLabel", () => {
  it("returns the label when all configured repositories share one provider", () => {
    expect(singleProviderDisplayLabel(["gitlab", "GL"])).toBe("GitLab");
    expect(singleProviderDisplayLabel(["github"])).toBe("GitHub");
  });

  it("returns null when multiple providers or none are configured", () => {
    expect(singleProviderDisplayLabel(["github", "gitlab"])).toBeNull();
    expect(singleProviderDisplayLabel([])).toBeNull();
  });
});
