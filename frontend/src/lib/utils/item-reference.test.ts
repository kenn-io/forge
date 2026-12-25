import { afterEach, describe, expect, it, vi } from "vite-plus/test";
import {
  buildCanonicalProviderItemURL,
  buildProviderIssueListURL,
  parseKnownProviderItemURL,
  parseProviderItemURL,
} from "./item-reference.js";

describe("HTTP provider item links", () => {
  const repo = { provider: "gitea", platformHost: "gitea.example.test:3000" };

  it.each([
    ["http://gitea.example.test:3000/team/widgets/pulls/42", "pr"],
    ["http://gitea.example.test:3000/team/widgets/issues/42", "issue"],
  ])("recognizes %s", (url, itemType) => {
    expect(parseProviderItemURL(url, repo)).toMatchObject({
      ...repo,
      repoPath: "team/widgets",
      number: 42,
      itemType,
      externalUrl: url,
    });
  });

  it("preserves the configured host when HTTP uses its default port", () => {
    const defaultPortRepo = { ...repo, platformHost: "gitea.example.test:80" };
    expect(parseProviderItemURL("http://gitea.example.test:80/team/widgets/pulls/42", defaultPortRepo)).toMatchObject({
      ...defaultPortRepo,
      itemType: "pr",
      number: 42,
    });
  });

  it.each([
    "http://gitea.example.test:3001/team/widgets/pulls/42",
    "http://other.example.test:3000/team/widgets/pulls/42",
    "ftp://gitea.example.test:3000/team/widgets/pulls/42",
  ])("ignores %s", (url) => {
    expect(parseProviderItemURL(url, repo)).toBeNull();
  });
});

describe("provider issue lists", () => {
  it.each([
    ["github", undefined, "team/widgets", undefined, "https://github.com/team/widgets/issues"],
    [
      "gitlab",
      "gitlab.example.com",
      "team/sub-group/widgets",
      undefined,
      "https://gitlab.example.com/team/sub-group/widgets/-/issues",
    ],
    [
      "gitea",
      "git.example.test:3000",
      "team/widgets",
      "http://git.example.test:3000/prefix/team/widgets/",
      "http://git.example.test:3000/prefix/team/widgets/issues",
    ],
    [
      "gitlab",
      "git.example.test",
      "group/sub-group/widgets",
      "https://git.example.test/group/sub-group/widgets",
      "https://git.example.test/group/sub-group/widgets/-/issues",
    ],
  ])("builds the %s issue list", (provider, platformHost, repoPath, webURL, expected) => {
    expect(buildProviderIssueListURL({ provider, platformHost, repoPath, webURL })).toBe(expected);
  });

  it.each([
    ["gitea", "git.example.test", "javascript:alert(1)//"],
    ["gitea", "git.example.test", "https://user:password@git.example.test/team/widgets"],
    ["bitbucket", "bitbucket.example.com", undefined],
  ])("rejects an invalid issue list for %s at %s", (provider, platformHost, webURL) => {
    expect(buildProviderIssueListURL({ provider, platformHost, repoPath: "team/widgets", webURL })).toBeUndefined();
  });
});

const pull = {
  provider: "bitbucket",
  owner: "EX",
  name: "widgets",
  repoPath: "EX/widgets",
  number: 7,
  itemType: "pr" as const,
};

describe("Bitbucket item references", () => {
  it.each([
    [undefined, "https://bitbucket.org/EX/widgets/pull-requests/7"],
    ["bitbucket.org", "https://bitbucket.org/EX/widgets/pull-requests/7"],
    ["bitbucket.example.com", "https://bitbucket.example.com/projects/EX/repos/widgets/pull-requests/7"],
  ])("builds a pull request link for %s", (platformHost, expected) => {
    expect(buildCanonicalProviderItemURL({ ...pull, platformHost })).toBe(expected);
  });

  it.each([
    [undefined, "https://bitbucket.org/EX/widgets/pull-requests/7"],
    ["bitbucket.example.com", "https://bitbucket.example.com/projects/EX/repos/widgets/pull-requests/7"],
    ["bitbucket.example.com", "https://bitbucket.example.com/projects/EX/repos/widgets/pull-requests/7/overview"],
  ])("recognizes pasted pull request links on %s", (platformHost, url) => {
    expect(parseProviderItemURL(url, { provider: "bitbucket", platformHost })).toEqual({
      ...pull,
      platformHost,
      externalUrl: url,
    });
  });

  it("builds Cloud issue links", () => {
    expect(buildCanonicalProviderItemURL({ ...pull, itemType: "issue" })).toBe(
      "https://bitbucket.org/EX/widgets/issues/7",
    );
  });
});

describe("Tangled item links", () => {
  it.each([
    ["https://tangled.org/owner.example/widgets/pulls/7", "pr"],
    ["https://tangled.org/owner.example/widgets/pulls/7/latest", "pr"],
    ["https://tangled.org/owner.example/widgets/issues/7", "issue"],
  ])("recognizes %s without a configured repository", (url, itemType) => {
    expect(parseKnownProviderItemURL(url, [])).toMatchObject({
      provider: "tangled",
      owner: "owner.example",
      name: "widgets",
      number: 7,
      itemType,
    });
  });
});

describe("item reference hrefs", () => {
  const ref = {
    provider: "github",
    platformHost: "github.com",
    owner: "acme",
    name: "widgets",
    repoPath: "acme/widgets",
    number: 5,
    itemType: "pr" as const,
  };

  afterEach(() => {
    delete window.__BASE_PATH__;
    vi.resetModules();
  });

  async function importAtBasePath(basePath: string) {
    window.__BASE_PATH__ = basePath;
    vi.resetModules();
    return import("./item-reference.js");
  }

  it("prefixes links with the configured base path so new tabs and copied links reach Forge", async () => {
    const { buildItemReferenceLink, itemReferenceAnchorAttributes } = await importAtBasePath("/forge/");

    expect(buildItemReferenceLink(ref).href).toBe("/forge/pulls/github/acme/widgets/5");
    expect(itemReferenceAnchorAttributes(ref)).toContain('href="/forge/pulls/github/acme/widgets/5"');
  });
});
