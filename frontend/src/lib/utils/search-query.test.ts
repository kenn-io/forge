import { describe, expect, it } from "vite-plus/test";
import {
  matchesSearchQuery,
  parseSearchQuery,
  searchQueryHighlights,
  searchQueryOperators,
  searchTeamKey,
  type SearchTeamMember,
} from "./search-query.js";

describe("parseSearchQuery", () => {
  it.each([
    ["fix bug", { include: ["fix", "bug"], exclude: [], includeTeams: [], excludeTeams: [] }],
    ["!alice", { include: [], exclude: ["alice"], includeTeams: [], excludeTeams: [] }],
    ["NOT alice", { include: [], exclude: ["alice"], includeTeams: [], excludeTeams: [] }],
    ["! alice", { include: [], exclude: ["alice"], includeTeams: [], excludeTeams: [] }],
    ['fix NOT "needs review"', { include: ["fix"], exclude: ["needs review"], includeTeams: [], excludeTeams: [] }],
    ['!"needs review"', { include: [], exclude: ["needs review"], includeTeams: [], excludeTeams: [] }],
    ["do not merge", { include: ["do", "not", "merge"], exclude: [], includeTeams: [], excludeTeams: [] }],
    ['"NOT" "!"', { include: ["not", "!"], exclude: [], includeTeams: [], excludeTeams: [] }],
    ["wow!", { include: ["wow!"], exclude: [], includeTeams: [], excludeTeams: [] }],
    ["fix NOT", { include: ["fix"], exclude: [], includeTeams: [], excludeTeams: [] }],
    ["fix !", { include: ["fix"], exclude: [], includeTeams: [], excludeTeams: [] }],
    ["can't", { include: ["can't"], exclude: [], includeTeams: [], excludeTeams: [] }],
    [
      "@Acme/Payments fix !@acme/oncall NOT @acme/bots",
      {
        include: ["fix"],
        exclude: [],
        includeTeams: [{ org: "acme", slug: "payments" }],
        excludeTeams: [
          { org: "acme", slug: "oncall" },
          { org: "acme", slug: "bots" },
        ],
      },
    ],
    [
      "@Acme !@alice",
      {
        include: [],
        exclude: [],
        includeTeams: [{ org: "acme", slug: "" }],
        excludeTeams: [{ org: "alice", slug: "" }],
      },
    ],
    [
      '"@acme/payments" "@acme" @acme/',
      { include: ["@acme/payments", "@acme", "@acme/"], exclude: [], includeTeams: [], excludeTeams: [] },
    ],
  ])("parses %s", (search, want) => {
    expect(parseSearchQuery(search)).toEqual(want);
  });
});

describe("matchesSearchQuery", () => {
  const fields = ["Fix login flow", "alice", "acme/widgets"];
  const members: Record<string, readonly SearchTeamMember[]> = {
    acme: [
      { platform_host: "github.com", login: "Alice" },
      { platform_host: "github.com", login: "bob" },
    ],
    "acme/payments": [
      { platform_host: "github.com", login: "Alice" },
      { platform_host: "github.com", login: "bob" },
    ],
    "acme/oncall": [{ platform_host: "github.com", login: "bob" }],
  };
  const teamMatch = (provider: string, author: string) => ({
    target: { provider, platformHost: "github.com", author },
    membersFor: (team: { org: string; slug: string }) => members[searchTeamKey(team)],
  });

  it("requires every included term in some field and rejects excluded terms", () => {
    expect(matchesSearchQuery(parseSearchQuery("fix acme"), fields)).toBe(true);
    expect(matchesSearchQuery(parseSearchQuery("fix NOT ALICE"), fields)).toBe(false);
    expect(matchesSearchQuery(parseSearchQuery("!bob"), fields)).toBe(true);
    expect(matchesSearchQuery(parseSearchQuery("fix missing"), fields)).toBe(false);
  });

  it("matches @org/team mentions against GitHub authors with AND and negation semantics", () => {
    expect(matchesSearchQuery(parseSearchQuery("@acme/payments fix"), fields, teamMatch("github", "alice"))).toBe(true);
    expect(matchesSearchQuery(parseSearchQuery("@acme/payments"), fields, teamMatch("gitlab", "alice"))).toBe(false);
    expect(
      matchesSearchQuery(parseSearchQuery("@acme/payments !@acme/oncall"), fields, teamMatch("github", "alice")),
    ).toBe(true);
    expect(
      matchesSearchQuery(parseSearchQuery("@acme/payments !@acme/oncall"), fields, teamMatch("github", "bob")),
    ).toBe(false);
    expect(
      matchesSearchQuery(parseSearchQuery("@acme/payments @acme/oncall"), fields, teamMatch("github", "alice")),
    ).toBe(false);
    expect(
      matchesSearchQuery(parseSearchQuery("@acme/payments @acme/oncall"), fields, teamMatch("github", "bob")),
    ).toBe(true);
    expect(matchesSearchQuery(parseSearchQuery("!@acme/payments"), fields, teamMatch("gitlab", "alice"))).toBe(true);
    expect(matchesSearchQuery(parseSearchQuery("@acme/unknown"), fields, teamMatch("github", "alice"))).toBe(false);
    expect(matchesSearchQuery(parseSearchQuery("@acme"), fields, teamMatch("github", "alice"))).toBe(true);
    expect(matchesSearchQuery(parseSearchQuery("@acme"), fields, teamMatch("gitlab", "alice"))).toBe(false);
    expect(matchesSearchQuery(parseSearchQuery("@acme !@bob"), fields, teamMatch("github", "alice"))).toBe(true);
    expect(matchesSearchQuery(parseSearchQuery("@acme !@bob"), fields, teamMatch("github", "bob"))).toBe(false);
    expect(matchesSearchQuery(parseSearchQuery("@outsider"), fields, teamMatch("github", "outsider"))).toBe(true);
  });
});

describe("searchQueryOperators", () => {
  const operatorText = (search: string) =>
    searchQueryOperators(search).map(({ start, end }) => search.slice(start, end));

  it.each([
    ["fix NOT alice !bob", ["NOT", "!"]],
    ["! alice", ["!"]],
    ['!"needs review"', ["!"]],
    ["fix NOT", ["NOT"]],
    ["do not merge", []],
    ['"NOT" "!" wow!', []],
    ["!NOT", ["!"]],
  ])("marks operators in %s", (search, want) => {
    expect(operatorText(search)).toEqual(want);
  });

  it("reports offsets past multi-unit characters", () => {
    expect(searchQueryOperators("🚀 NOT x")).toEqual([{ start: 3, end: 6 }]);
  });

  it("highlights operators and unquoted @org/team tokens separately", () => {
    const query = 'fix !@acme/payments NOT @acme/bots "@acme/literal"';
    expect(
      searchQueryHighlights(query).map(({ start, end, kind }) => ({ kind, text: query.slice(start, end) })),
    ).toEqual([
      { kind: "operator", text: "!" },
      { kind: "team", text: "@acme/payments" },
      { kind: "operator", text: "NOT" },
      { kind: "team", text: "@acme/bots" },
    ]);
  });
});
