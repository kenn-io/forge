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
    ["bitbucket.org", "https://bitbucket.org/EX/widgets/pull-requests/7/add-setup-guide"],
  ])("recognizes pasted pull request links on %s", (platformHost, url) => {
    expect(parseProviderItemURL(url, { provider: "bitbucket", platformHost })).toEqual({
      ...pull,
      platformHost,
      externalUrl: url,
    });
  });

  it.each([
    "https://bitbucket.org/EX/widgets/pull-requests/new/7",
    "https://bitbucket.org/EX/widgets/pull-requests/7/add-setup-guide/7",
  ])("leaves %s alone", (url) => {
    expect(parseProviderItemURL(url, { provider: "bitbucket" })).toBeNull();
  });

  it.each(["diff", "commits", "activity"])("previews the %s tab after a title but leaves its click alone", (tab) => {
    const url = `https://bitbucket.org/EX/widgets/pull-requests/7/add-setup-guide/${tab}`;
    expect(parseProviderItemURL(url, { provider: "bitbucket" })).toBeNull();
    expect(parseProviderItemURL(url, { provider: "bitbucket" }, { pullRequestTabs: true })).toMatchObject({
      number: 7,
      itemType: "pr",
    });
  });

  it("previews a tab after a title that has the name of a tab", () => {
    const url = "https://bitbucket.org/EX/widgets/pull-requests/7/activity/diff";
    expect(parseProviderItemURL(url, { provider: "bitbucket" }, { pullRequestTabs: true })).toMatchObject({
      number: 7,
    });
    expect(parseProviderItemURL(url, { provider: "bitbucket" })).toBeNull();
  });

  it("builds Cloud issue links", () => {
    expect(buildCanonicalProviderItemURL({ ...pull, itemType: "issue" })).toBe(
      "https://bitbucket.org/EX/widgets/issues/7",
    );
  });
});

describe("links to a tab of a pull request", () => {
  it.each([
    ["github", undefined, "https://github.com/acme/widgets/pull/42", ["files", "changes", "commits", "checks"]],
    [
      "gitlab",
      "gitlab.example.com",
      "https://gitlab.example.com/group/sub/widgets/-/merge_requests/42",
      ["diffs", "commits", "pipelines"],
    ],
    ["forgejo", "code.example.com", "https://code.example.com/acme/widgets/pulls/42", ["files", "commits"]],
    ["gitea", "git.example.com", "https://git.example.com/acme/widgets/pulls/42", ["files", "commits"]],
    ["bitbucket", undefined, "https://bitbucket.org/acme/widgets/pull-requests/42", ["diff", "commits", "activity"]],
    [
      "bitbucket",
      "bitbucket.example.com",
      "https://bitbucket.example.com/projects/EX/repos/widgets/pull-requests/42",
      ["diff", "commits", "builds"],
    ],
  ])("recognizes the %s tabs on %s only when asked", (provider, platformHost, pullURL, tabs) => {
    const contexts = [{ provider, platformHost }];
    const pullRef = parseKnownProviderItemURL(pullURL, contexts);
    expect(pullRef).toMatchObject({ provider, number: 42, itemType: "pr" });

    for (const tab of tabs) {
      const url = `${pullURL}/${tab}`;
      expect(parseKnownProviderItemURL(url, contexts, { pullRequestTabs: true }), url).toEqual({
        ...pullRef,
        externalUrl: url,
      });
      expect(parseKnownProviderItemURL(url, contexts), url).toBeNull();
    }
  });

  it.each([
    "https://github.com/acme/widgets/pull/42/unknown",
    "https://github.com/acme/widgets/pull/42/commits/abc123",
    "https://github.com/acme/widgets/issues/42/files",
    "https://github.com/acme/widgets/pull/files",
    "https://gitlab.com/acme/widgets/-/issues/42/diffs",
  ])("does not recognize %s", (url) => {
    expect(parseKnownProviderItemURL(url, [], { pullRequestTabs: true })).toBeNull();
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

  it("preserves GitHub comment and review anchors in parsed references and built hrefs", async () => {
    const { buildItemReferenceLink, itemReferenceAnchorAttributes, parseProviderItemURL } = await importAtBasePath("");

    for (const anchor of ["issuecomment-123", "discussion_r456", "pullrequestreview-789"]) {
      const url = `https://github.com/acme/widgets/pull/5#${anchor}`;
      const parsed = parseProviderItemURL(url, { provider: "github" });
      expect(parsed).toMatchObject({ number: 5, itemType: "pr", commentAnchor: anchor, externalUrl: url });
      expect(buildItemReferenceLink(parsed!).href).toBe(`/pulls/github/acme/widgets/5#${anchor}`);
      expect(itemReferenceAnchorAttributes(parsed!)).toContain(`data-comment-anchor="${anchor}"`);
    }

    const nonComment = parseProviderItemURL("https://github.com/acme/widgets/pull/5#top", { provider: "github" });
    expect(nonComment?.commentAnchor).toBeUndefined();
    expect(buildItemReferenceLink(nonComment!).href).toBe("/pulls/github/acme/widgets/5");
  });
});

describe("GitLab work item and legacy item URLs", () => {
  it.each([
    ["https://gitlab.com/group/project/-/work_items/42", "group", "project", "issue", 42],
    ["https://gitlab.com/group/sub/project/-/work_items/7", "group/sub", "project", "issue", 7],
    ["https://gitlab.com/group/project/issues/42", "group", "project", "issue", 42],
    ["https://gitlab.com/group/sub/project/merge_requests/9", "group/sub", "project", "pr", 9],
  ] as const)("recognizes %s", (url, owner, name, itemType, number) => {
    expect(parseProviderItemURL(url, { provider: "gitlab" })).toEqual({
      provider: "gitlab",
      platformHost: undefined,
      owner,
      name,
      repoPath: `${owner}/${name}`,
      number,
      itemType,
      externalUrl: url,
    });
  });

  it("uses stored repository webURL for plain-HTTP Gitea and Bitbucket Data Center canonical URLs", () => {
    expect(
      buildCanonicalProviderItemURL({
        provider: "gitea",
        platformHost: "gitea.example.test:3000",
        owner: "acme",
        name: "widgets",
        repoPath: "acme/widgets",
        webURL: "http://gitea.example.test:3000/acme/widgets",
        number: 12,
        itemType: "pr",
      }),
    ).toBe("http://gitea.example.test:3000/acme/widgets/pulls/12");

    expect(
      buildCanonicalProviderItemURL({
        provider: "bitbucket",
        platformHost: "bitbucket.example.com",
        owner: "ACME",
        name: "widgets",
        repoPath: "ACME/widgets",
        webURL: "http://bitbucket.example.com/projects/ACME/repos/widgets/browse",
        number: 3,
        itemType: "pr",
      }),
    ).toBe("http://bitbucket.example.com/projects/ACME/repos/widgets/pull-requests/3");
  });
});
