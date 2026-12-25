import { describe, expect, it } from "vite-plus/test";

import {
  collectLocalPaletteItems,
  groupResults,
  matchingRepoFilterValues,
  parseItemNumberQuery,
  parsePaletteQuery,
  rankMixedPaletteItems,
  rankPaletteItems,
  scorePaletteText,
  type PaletteRepoEntry,
  type PaletteWorkspaceEntry,
} from "./palette-search.svelte.js";
import type { Action } from "./types.js";
import type { ActivitySubject, Issue, PullRequest } from "../../api/types.js";
import { textMatchExamples } from "../../../test/textMatchExamples.js";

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

function repo(owner: string, name: string): PaletteRepoEntry {
  return {
    filterValue: `github|github.com/${owner}/${name}`,
    provider: "github",
    platformHost: "github.com",
    owner,
    name,
    repoPath: `${owner}/${name}`,
    label: `${owner}/${name}`,
  };
}

function workspace(id: string, title: string, extra: Partial<PaletteWorkspaceEntry> = {}): PaletteWorkspaceEntry {
  return {
    id,
    repoPath: "acme/widgets",
    title,
    status: "ready",
    ...extra,
  };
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

  it("recognizes # item prefix for numbers and text", () => {
    expect(parsePaletteQuery("#")).toEqual({ scope: "items", query: "" });
    expect(parsePaletteQuery("#1234")).toEqual({ scope: "items", query: "#1234" });
    expect(parsePaletteQuery("#auth fix")).toEqual({ scope: "items", query: "auth fix" });
  });

  it("recognizes pr: and issue: prefixes", () => {
    expect(parsePaletteQuery("pr:fix")).toEqual({
      scope: "pr",
      query: "fix",
    });
    expect(parsePaletteQuery("issue:bug")).toEqual({
      scope: "issue",
      query: "bug",
    });
  });

  it("recognizes @ and repo: repository prefixes and ws: workspace prefix", () => {
    expect(parsePaletteQuery("@widgets")).toEqual({ scope: "repo", query: "widgets" });
    expect(parsePaletteQuery("repo:acme/alpha")).toEqual({ scope: "repo", query: "acme/alpha" });
    expect(parsePaletteQuery("ws:auth")).toEqual({ scope: "workspace", query: "auth" });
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
});

describe("scorePaletteText", () => {
  it.each(textMatchExamples)("finds $query in $text without fuzzy matching: $match", ({ query, text, match }) => {
    expect(scorePaletteText(text, query, { allowFuzzy: false }) > 0).toBe(match);
  });

  it("ranks exact > prefix > word boundary > mid-word > fuzzy subsequence", () => {
    const exact = scorePaletteText("Settings", "settings");
    const prefix = scorePaletteText("Settings page", "settings");
    const boundary = scorePaletteText("Open settings", "settings");
    const mid = scorePaletteText("Presets", "set");
    const fuzzy = scorePaletteText("Split pane right", "spr");

    expect(exact).toBeGreaterThan(prefix);
    expect(prefix).toBeGreaterThan(boundary);
    expect(boundary).toBeGreaterThan(mid);
    expect(fuzzy).toBeGreaterThan(0);
    expect(scorePaletteText("Toggle theme", "xyz")).toBe(0);
  });

  it("supports Unicode case folding", () => {
    expect(scorePaletteText("Straße repair", "strasse")).toBeGreaterThan(0);
    expect(scorePaletteText("ΟΔΟΣΑ repair", "ΟΔΟΣ")).toBeGreaterThan(0);
  });
});

describe("groupResults", () => {
  const commands = [
    action("cmd.alpha", "Alpha command"),
    action("cmd.beta", "Beta"),
    action("pane.splitRight", "Split pane right"),
  ];
  const pulls = [pull(1, "Fix bug"), pull(2, "Add feature")];
  const issues = [issue(10, "Crash on launch"), issue(11, "Add feature request")];
  const repos = [repo("acme", "alpha"), repo("acme", "widgets")];
  const workspaces = [workspace("ws-1", "Fix login flow", { branch: "fix/login", itemNumber: 42 })];

  it("scope=command suppresses pulls, issues, repos, and workspaces", () => {
    const out = groupResults({
      commands,
      pulls,
      issues,
      repos,
      workspaces,
      parsed: { scope: "command", query: "alpha" },
    });
    expect(out.commands.map((c) => c.id)).toEqual(["cmd.alpha"]);
    expect(out.pulls).toEqual([]);
    expect(out.issues).toEqual([]);
    expect(out.repos).toEqual([]);
    expect(out.workspaces).toEqual([]);
  });

  it("fuzzy-matches commands by word initials", () => {
    const out = groupResults({
      commands,
      pulls: [],
      issues: [],
      parsed: { scope: "command", query: "spr" },
    });
    expect(out.commands.map((c) => c.id)).toEqual(["pane.splitRight"]);
  });

  it("scope=items filters both pulls and issues while hiding commands", () => {
    const out = groupResults({
      commands,
      pulls,
      issues,
      parsed: { scope: "items", query: "feature" },
    });
    expect(out.commands).toEqual([]);
    expect(out.pulls.map((p) => p.Number)).toEqual([2]);
    expect(out.issues.map((i) => i.Number)).toEqual([11]);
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

  it("scope=repo filters repositories only", () => {
    const out = groupResults({
      commands,
      pulls,
      issues,
      repos,
      workspaces,
      parsed: { scope: "repo", query: "wid" },
    });
    expect(out.repos.map((r) => r.repoPath)).toEqual(["acme/widgets"]);
    expect(out.commands).toEqual([]);
    expect(out.pulls).toEqual([]);
    expect(out.workspaces).toEqual([]);
  });

  it("scope=workspace filters workspaces by title, branch, or item number", () => {
    const out = groupResults({
      commands,
      pulls,
      issues,
      repos,
      workspaces,
      parsed: { scope: "workspace", query: "login" },
    });
    expect(out.workspaces.map((w) => w.id)).toEqual(["ws-1"]);
    expect(out.commands).toEqual([]);
    expect(out.pulls).toEqual([]);
  });

  it("scope=all with empty query hides repos/workspaces and returns commands/pulls/issues up to the cap", () => {
    const out = groupResults({
      commands,
      pulls,
      issues,
      repos,
      workspaces,
      parsed: { scope: "all", query: "" },
    });
    expect(out.commands).toHaveLength(commands.length);
    expect(out.pulls).toHaveLength(pulls.length);
    expect(out.issues).toHaveLength(issues.length);
    expect(out.repos).toEqual([]);
    expect(out.workspaces).toEqual([]);
  });

  it("scope=all with text filters across commands, pulls, issues, repos, and workspaces", () => {
    const out = groupResults({
      commands,
      pulls,
      issues,
      repos,
      workspaces,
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
      parsed: { scope: "items", query: "#1234" },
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

  it("reads full-width digits as normal ones", () => {
    expect(parseItemNumberQuery("widgets#１２")).toEqual({ number: 12, explicitHash: true, repoHint: "widgets" });
    expect(parsePaletteQuery("#１２")).toEqual({ scope: "items", query: "#12" });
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

  it("breaks ties between open exact-number hits using the active global repo filter", () => {
    const alpha = pull(99, "Alpha PR", {
      repo_name: "alpha",
      repo: {
        provider: "github",
        platform_host: "github.com",
        owner: "acme",
        name: "alpha",
        repo_path: "acme/alpha",
      } as PullRequest["repo"],
    });
    const beta = pull(99, "Beta PR", {
      repo_name: "beta",
      repo: {
        provider: "github",
        platform_host: "github.com",
        owner: "acme",
        name: "beta",
        repo_path: "acme/beta",
      } as PullRequest["repo"],
    });

    const ranked = rankPaletteItems([alpha, beta], "99", 10, "github|github.com/acme/beta");
    expect(ranked.map((p) => p.repo_name)).toEqual(["beta", "alpha"]);

    // Provider-qualified selections must not boost an identical owner/name on a different provider/host.
    const gitlabAlpha = pull(99, "GitLab Alpha PR", {
      repo_name: "alpha",
      repo: {
        provider: "gitlab",
        platform_host: "gitlab.example.com",
        owner: "acme",
        name: "alpha",
        repo_path: "acme/alpha",
      } as PullRequest["repo"],
    });
    const crossProvider = rankPaletteItems([alpha, gitlabAlpha], "99", 10, "gitlab|gitlab.example.com/acme/alpha");
    expect(crossProvider.map((p) => p.repo.provider)).toEqual(["gitlab", "github"]);
  });
});

describe("rankMixedPaletteItems & matchingRepoFilterValues", () => {
  it("lifts an open exact-number issue above a closed PR and a title-only PR match", () => {
    const titleOnlyPR = pull(425, "advance pin to a1234b56", { State: "open" });
    const mergedPR = pull(1234, "old merged PR", { State: "merged" });
    const openIssue = issue(1234, "active issue", { State: "open" });

    const mixed = rankMixedPaletteItems([titleOnlyPR, mergedPR], [openIssue], "1234");
    expect(mixed.map((m) => `${m.kind}#${m.item.Number}:${m.item.State}`)).toEqual([
      "issue#1234:open",
      "pull#1234:merged",
      "pull#425:open",
    ]);
  });

  it("resolves repo hints to canonical filter values, preferring exact paths/names over substring matches", () => {
    const entries = [repo("acme", "alpha"), repo("acme", "alpha-docs"), repo("acme", "beta")];
    expect(matchingRepoFilterValues(entries, "acme/alpha")).toBe("github|github.com/acme/alpha");
    expect(matchingRepoFilterValues(entries, "alpha")).toBe("github|github.com/acme/alpha");
    expect(matchingRepoFilterValues(entries, "alph")).toBe(
      "github|github.com/acme/alpha,github|github.com/acme/alpha-docs",
    );
    expect(matchingRepoFilterValues(entries, "acme")).toBe(
      "github|github.com/acme/alpha,github|github.com/acme/alpha-docs,github|github.com/acme/beta",
    );
    expect(matchingRepoFilterValues(entries, "missing")).toBeUndefined();
  });
});

describe("collectLocalPaletteItems", () => {
  it("surfaces Activity subjects immediately and deduplicates behind loaded pulls/issues", () => {
    const loaded = [pull(10, "Loaded PR title")];
    const subjects: ActivitySubject[] = [
      {
        activity_at: "2026-04-27T12:00:00Z",
        event_ledger_revision: "",
        item_author: "alice",
        item_number: 10,
        item_state: "open",
        item_title: "Duplicate Activity PR title",
        item_type: "pr",
        item_url: "https://github.com/acme/widgets/pull/10",
        platform_host: "github.com",
        repo_owner: "acme",
        repo_name: "widgets",
        repo: loaded[0]!.repo,
      },
      {
        activity_at: "2026-04-27T13:00:00Z",
        event_ledger_revision: "",
        item_author: "bob",
        item_number: 25,
        item_state: "open",
        item_title: "Activity-only issue",
        item_type: "issue",
        item_url: "https://github.com/acme/widgets/issues/25",
        platform_host: "github.com",
        repo_owner: "acme",
        repo_name: "widgets",
        repo: loaded[0]!.repo,
      },
    ];

    const out = collectLocalPaletteItems({
      loadedPulls: loaded,
      loadedIssues: [],
      itemActivity: subjects,
    });

    expect(out.pulls).toHaveLength(1);
    expect(out.pulls[0]!.Title).toBe("Loaded PR title");
    expect(out.issues).toHaveLength(1);
    expect(out.issues[0]!.Number).toBe(25);
    expect(out.issues[0]!.Title).toBe("Activity-only issue");
  });
});

describe("command matching safety, exact repo hints, and title-first text ranking", () => {
  it("disables scattered fuzzy command matching in all scope while keeping it behind >", () => {
    const mutatingCommands: Action[] = [
      action("pr.convert_to_draft", "Convert to draft"),
      action("pr.mark_ready", "Mark ready for review"),
      action("pr.approve_workflows", "Approve workflows"),
    ];
    for (const word of ["over", "dev", "free", "marker", "apps", "reflow"]) {
      const inAll = groupResults({
        commands: mutatingCommands,
        pulls: [pull(1, `Overflow ${word} fix`)],
        issues: [],
        parsed: { scope: "all", query: word },
      });
      expect(inAll.commands).toEqual([]);
      expect(inAll.pulls.map((p) => p.Number)).toEqual([1]);
    }

    const inCommandScope = groupResults({
      commands: mutatingCommands,
      pulls: [],
      issues: [],
      parsed: { scope: "command", query: "ctd" },
    });
    expect(inCommandScope.commands.map((c) => c.id)).toEqual(["pr.convert_to_draft"]);
  });

  it("ranks exact owner/repo#N and exact repo#N ahead of open substring repo matches", () => {
    const forgeMerged = pull(12, "Merged forge change", {
      State: "merged",
      repo_owner: "acme",
      repo_name: "forge",
      repo: {
        provider: "github",
        platform_host: "github.com",
        owner: "acme",
        name: "forge",
        repo_path: "acme/forge",
      } as PullRequest["repo"],
    });
    const forgeDocsOpen = pull(12, "Open docs change", {
      State: "open",
      repo_owner: "acme",
      repo_name: "forge-docs",
      repo: {
        provider: "github",
        platform_host: "github.com",
        owner: "acme",
        name: "forge-docs",
        repo_path: "acme/forge-docs",
      } as PullRequest["repo"],
    });

    const exactPath = rankMixedPaletteItems([forgeDocsOpen, forgeMerged], [], "acme/forge#12");
    expect(exactPath.map((m) => m.item.repo.repo_path)).toEqual(["acme/forge", "acme/forge-docs"]);

    const exactName = rankMixedPaletteItems([forgeDocsOpen, forgeMerged], [], "forge#12");
    expect(exactName.map((m) => m.item.repo.repo_path)).toEqual(["acme/forge", "acme/forge-docs"]);
  });

  it("ranks Unicode case-folded title hits ahead of metadata-only matches", () => {
    const repoOnly = pull(20, "Unrelated bump", {
      repo_owner: "acme",
      repo_name: "widgets",
    });
    const titleHit = pull(10, "Widgets rewrite", {
      repo_owner: "acme",
      repo_name: "other",
      repo: {
        provider: "github",
        platform_host: "github.com",
        owner: "acme",
        name: "other",
        repo_path: "acme/other",
      } as PullRequest["repo"],
    });
    const ranked = rankPaletteItems([repoOnly, titleHit], "widgets");
    expect(ranked.map((p) => p.Number)).toEqual([10, 20]);

    const unicodeHit = pull(30, "ÉQUIPE dashboard");
    const unicodeRanked = rankPaletteItems([repoOnly, unicodeHit], "équipe");
    expect(unicodeRanked.map((p) => p.Number)).toEqual([30, 20]);
  });
});
