import { describe, expect, it } from "vite-plus/test";

import { groupResults, parseItemNumberQuery, parsePaletteQuery, rankPaletteItems } from "./palette-search.svelte.js";
import type { Action } from "./types.js";
import type { Issue, PullRequest } from "../../api/types.js";

const noop = (): void => {};
const trueWhen = (): boolean => true;

function action(id: string, label = id): Action {
  return {
    id,
    label,
    scope: "global",
    binding: null,
    priority: 0,
    when: trueWhen,
    handler: noop,
  };
}

function pull(num: number, title: string, extra: Partial<PullRequest> = {}): PullRequest {
  return {
    Number: num,
    Title: title,
    State: "open",
    Author: "alice",
    repo_owner: "acme",
    repo_name: "widgets",
    repo: {
      provider: "github",
      platform_host: "github.com",
      owner: "acme",
      name: "widgets",
      repo_path: "acme/widgets",
    },
    ...extra,
  } as PullRequest;
}

function issue(num: number, title: string, extra: Partial<Issue> = {}): Issue {
  return {
    Number: num,
    Title: title,
    State: "open",
    Author: "bob",
    repo_owner: "acme",
    repo_name: "widgets",
    repo: {
      provider: "github",
      platform_host: "github.com",
      owner: "acme",
      name: "widgets",
      repo_path: "acme/widgets",
    },
    ...extra,
  } as Issue;
}

describe("parsePaletteQuery", () => {
  it("recognizes the > command prefix and trims the remainder", () => {
    expect(parsePaletteQuery(">refresh")).toEqual({
      scope: "command",
      query: "refresh",
    });
    expect(parsePaletteQuery("> refresh ")).toEqual({
      scope: "command",
      query: "refresh",
    });
  });

  it("recognizes pr: prefix", () => {
    expect(parsePaletteQuery("pr:fix")).toEqual({
      scope: "pr",
      query: "fix",
    });
  });

  it("recognizes issue: prefix", () => {
    expect(parsePaletteQuery("issue:bug")).toEqual({
      scope: "issue",
      query: "bug",
    });
  });

  it("falls back to all-scope for plain input", () => {
    expect(parsePaletteQuery("plain")).toEqual({
      scope: "all",
      query: "plain",
    });
    expect(parsePaletteQuery("  spaced  ")).toEqual({
      scope: "all",
      query: "spaced",
    });
    expect(parsePaletteQuery("")).toEqual({ scope: "all", query: "" });
  });

  it("returns the reserved marker for repo: and ws: with empty query", () => {
    const repo = parsePaletteQuery("repo:abc");
    const ws = parsePaletteQuery("ws:abc");
    expect(repo).toEqual({ scope: "reserved", query: "" });
    expect(ws).toEqual({ scope: "reserved", query: "" });
    // Type-level guard: query is the literal "" string.
    if (repo.scope === "reserved") {
      const empty: "" = repo.query;
      expect(empty).toBe("");
    }
  });
});

describe("groupResults", () => {
  const commands = [action("cmd.alpha", "Alpha command"), action("cmd.beta", "Beta")];
  const pulls = [pull(1, "Fix bug"), pull(2, "Add feature")];
  const issues = [issue(10, "Crash on launch"), issue(11, "Add feature request")];

  it("scope=command suppresses pulls and issues", () => {
    const out = groupResults({
      commands,
      pulls,
      issues,
      parsed: { scope: "command", query: "alpha" },
    });
    expect(out.commands.map((c) => c.id)).toEqual(["cmd.alpha"]);
    expect(out.pulls).toEqual([]);
    expect(out.issues).toEqual([]);
  });

  it("scope=pr suppresses commands and issues", () => {
    const out = groupResults({
      commands,
      pulls,
      issues,
      parsed: { scope: "pr", query: "fix" },
    });
    expect(out.commands).toEqual([]);
    expect(out.pulls.map((p) => p.Number)).toEqual([1]);
    expect(out.issues).toEqual([]);
  });

  it("scope=issue suppresses commands and pulls", () => {
    const out = groupResults({
      commands,
      pulls,
      issues,
      parsed: { scope: "issue", query: "crash" },
    });
    expect(out.commands).toEqual([]);
    expect(out.pulls).toEqual([]);
    expect(out.issues.map((i) => i.Number)).toEqual([10]);
  });

  it("scope=all with empty query returns all input items unfiltered up to the cap", () => {
    const out = groupResults({
      commands,
      pulls,
      issues,
      parsed: { scope: "all", query: "" },
    });
    expect(out.commands).toHaveLength(commands.length);
    expect(out.pulls).toHaveLength(pulls.length);
    expect(out.issues).toHaveLength(issues.length);
  });

  it("scope=all with text filters by substring across all three groups", () => {
    const out = groupResults({
      commands,
      pulls,
      issues,
      parsed: { scope: "all", query: "feature" },
    });
    expect(out.commands).toEqual([]);
    expect(out.pulls.map((p) => p.Number)).toEqual([2]);
    expect(out.issues.map((i) => i.Number)).toEqual([11]);
  });

  it("matches pull titles with Unicode case folding", () => {
    const input = {
      commands: [],
      pulls: [pull(1, "Straße repair"), pull(2, "ΟΔΟΣΑ repair")],
      issues: [],
    };
    const street = groupResults({ ...input, parsed: { scope: "all", query: "strasse" } });
    expect(street.pulls.map((p) => p.Number)).toEqual([1]);
    const greek = groupResults({ ...input, parsed: { scope: "pr", query: "ΟΔΟΣ" } });
    expect(greek.pulls.map((p) => p.Number)).toEqual([2]);
  });

  it("scope=reserved returns three empty arrays regardless of inputs", () => {
    const out = groupResults({
      commands,
      pulls,
      issues,
      parsed: { scope: "reserved", query: "" },
    });
    expect(out).toEqual({ commands: [], pulls: [], issues: [] });
  });

  it("caps each group at 10 entries after filtering", () => {
    const manyCommands = Array.from({ length: 15 }, (_, i) => action(`cmd.${i}`, `match-${i}`));
    const manyPulls = Array.from({ length: 15 }, (_, i) => pull(i, `match-${i}`));
    const manyIssues = Array.from({ length: 15 }, (_, i) => issue(i, `match-${i}`));
    const out = groupResults({
      commands: manyCommands,
      pulls: manyPulls,
      issues: manyIssues,
      parsed: { scope: "all", query: "match" },
    });
    expect(out.commands).toHaveLength(10);
    expect(out.pulls).toHaveLength(10);
    expect(out.issues).toHaveLength(10);
  });

  it("caps each group at 10 entries even when query is empty (unfiltered slice)", () => {
    const many = Array.from({ length: 15 }, (_, i) => pull(i, `t-${i}`));
    const out = groupResults({
      commands: [],
      pulls: many,
      issues: [],
      parsed: { scope: "pr", query: "" },
    });
    expect(out.pulls).toHaveLength(10);
  });

  it("matches pulls and issues by number, #number, repo#number, and multi-token repo + number", () => {
    const alphaPR = pull(1234, "fix(sync): restore deleted rows", {
      repo_owner: "acme",
      repo_name: "alpha",
      repo: {
        provider: "github",
        platform_host: "github.com",
        owner: "acme",
        name: "alpha",
        repo_path: "acme/alpha",
      } as PullRequest["repo"],
    });
    const otherPR = pull(425, "bump pin to a1234b56");
    const targetIssue = issue(1234, "parser line breaks");

    const bare = groupResults({
      commands: [],
      pulls: [otherPR, alphaPR],
      issues: [targetIssue],
      parsed: { scope: "all", query: "1234" },
    });
    expect(bare.pulls.map((p) => p.Number)).toEqual([1234, 425]);
    expect(bare.issues.map((i) => i.Number)).toEqual([1234]);

    const hashed = groupResults({
      commands: [],
      pulls: [otherPR, alphaPR],
      issues: [targetIssue],
      parsed: { scope: "all", query: "#1234" },
    });
    expect(hashed.pulls.map((p) => p.Number)).toEqual([1234]);
    expect(hashed.issues.map((i) => i.Number)).toEqual([1234]);

    const repoHashed = groupResults({
      commands: [],
      pulls: [otherPR, alphaPR],
      issues: [targetIssue],
      parsed: { scope: "all", query: "alpha#1234" },
    });
    expect(repoHashed.pulls.map((p) => p.Number)).toEqual([1234]);
    expect(repoHashed.issues).toEqual([]);

    const multiToken = groupResults({
      commands: [],
      pulls: [otherPR, alphaPR],
      issues: [targetIssue],
      parsed: { scope: "all", query: "alpha 1234" },
    });
    expect(multiToken.pulls.map((p) => p.Number)).toEqual([1234]);
    expect(multiToken.issues).toEqual([]);
  });
});

describe("parseItemNumberQuery", () => {
  it("parses bare numbers, #number, and repo#number", () => {
    expect(parseItemNumberQuery("1234")).toEqual({ number: 1234, explicitHash: false, repoHint: "" });
    expect(parseItemNumberQuery("#1234")).toEqual({ number: 1234, explicitHash: true, repoHint: "" });
    expect(parseItemNumberQuery("alpha#1234")).toEqual({ number: 1234, explicitHash: true, repoHint: "alpha" });
    expect(parseItemNumberQuery("Acme/Alpha#1234")).toEqual({
      number: 1234,
      explicitHash: true,
      repoHint: "acme/alpha",
    });
  });

  it("returns null for non-number or multi-word queries", () => {
    expect(parseItemNumberQuery("")).toBeNull();
    expect(parseItemNumberQuery("0")).toBeNull();
    expect(parseItemNumberQuery("#0")).toBeNull();
    expect(parseItemNumberQuery("fix #1234")).toBeNull();
    expect(parseItemNumberQuery("1234a")).toBeNull();
  });
});

describe("rankPaletteItems", () => {
  it("deduplicates items and lifts open exact-number hits above merged and substring hits", () => {
    const subMatch = pull(425, "bump pin to a1234b56", { State: "open" });
    const mergedExact = pull(1234, "old merged PR", {
      State: "merged",
      repo_name: "beta",
      repo: {
        provider: "github",
        platform_host: "github.com",
        owner: "acme",
        name: "beta",
        repo_path: "acme/beta",
      } as PullRequest["repo"],
    });
    const openExact = pull(1234, "active PR", {
      State: "open",
      repo_name: "alpha",
      repo: {
        provider: "github",
        platform_host: "github.com",
        owner: "acme",
        name: "alpha",
        repo_path: "acme/alpha",
      } as PullRequest["repo"],
    });

    const ranked = rankPaletteItems([subMatch, mergedExact, openExact, openExact], "1234");
    expect(ranked.map((p) => `${p.repo_name}#${p.Number}`)).toEqual(["alpha#1234", "beta#1234", "widgets#425"]);
  });
});
