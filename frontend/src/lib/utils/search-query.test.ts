import { describe, expect, it } from "vite-plus/test";
import {
  matchesSearchQuery,
  parseSearchQuery,
  searchQueryHighlights,
  searchTeamKey,
  type SearchTeamRoster,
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
      "@Acme !@alice @dependabot[bot] !@Renovate[bot]",
      {
        include: [],
        exclude: [],
        includeTeams: [
          { org: "acme", slug: "" },
          { org: "dependabot[bot]", slug: "" },
        ],
        excludeTeams: [
          { org: "alice", slug: "" },
          { org: "renovate[bot]", slug: "" },
        ],
      },
    ],
    [
      '"@acme/payments" "@acme" "@dependabot[bot]" @acme/ @acme/bot[bot]',
      {
        include: ["@acme/payments", "@acme", "@dependabot[bot]", "@acme/", "@acme/bot[bot]"],
        exclude: [],
        includeTeams: [],
        excludeTeams: [],
      },
    ],
    [
      "@Jane.Doe !@john.m.smith @jane.doe[bot] @. @.. @.alice @alice. @acme/.team @acme/team.",
      {
        include: ["@.", "@..", "@.alice", "@alice.", "@acme/.team", "@acme/team."],
        exclude: [],
        includeTeams: [
          { org: "jane.doe", slug: "" },
          { org: "jane.doe[bot]", slug: "" },
        ],
        excludeTeams: [{ org: "john.m.smith", slug: "" }],
      },
    ],
    [
      "ログイン\u3000修正 fix\u00a0bug",
      {
        include: ["ログイン", "修正", "fix", "bug"],
        exclude: [],
        includeTeams: [],
        excludeTeams: [],
      },
    ],
  ])("parses %s", (search, want) => {
    expect(parseSearchQuery(search)).toEqual(want);
  });
});

describe("matchesSearchQuery", () => {
  const fields = ["Fix login flow", "alice", "acme/widgets"];
  const rosters: Record<string, SearchTeamRoster> = {
    acme: {
      members: [
        { platform_host: "github.com", login: "Alice" },
        { platform_host: "github.com", login: "bob" },
      ],
    },
    "acme/payments": {
      members: [
        { platform_host: "github.com", login: "Alice" },
        { platform_host: "github.com", login: "bob" },
      ],
    },
    "acme/oncall": { members: [{ platform_host: "github.com", login: "bob" }] },
    "partial/payments": {
      members: [{ platform_host: "github.com", login: "alice" }],
      incomplete: true,
    },
    partialorg: { members: [], incomplete: true },
    bob: { members: [] },
    outsider: { members: [] },
    "jane.doe": { members: [] },
    "dependabot[bot]": { members: [] },
  };
  const teamMatch = (provider: string, author: string, platformHost = "github.com") => ({
    target: { provider, platformHost, author },
    membersFor: (team: { org: string; slug: string }) => rosters[searchTeamKey(team)],
  });

  it("matches accented and plain spellings in both directions", () => {
    expect(matchesSearchQuery(parseSearchQuery("muller"), ["Müller"])).toBe(true);
    expect(matchesSearchQuery(parseSearchQuery("Müller"), ["Muller"])).toBe(true);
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
    expect(matchesSearchQuery(parseSearchQuery("@jane.doe"), fields, teamMatch("gitlab", "jane.doe"))).toBe(true);
    expect(matchesSearchQuery(parseSearchQuery("!@jane.doe"), fields, teamMatch("gitlab", "jane.doe"))).toBe(false);
    expect(matchesSearchQuery(parseSearchQuery("!@jane.doe"), fields, teamMatch("gitlab", "alice"))).toBe(true);
    expect(
      matchesSearchQuery(parseSearchQuery("@dependabot[bot]"), fields, teamMatch("github", "dependabot[bot]")),
    ).toBe(true);
    expect(
      matchesSearchQuery(parseSearchQuery("!@dependabot[bot]"), fields, teamMatch("github", "dependabot[bot]")),
    ).toBe(false);
    // Unresolved (undefined) lookups must not fall back to literal login or leak negated rows.
    expect(matchesSearchQuery(parseSearchQuery("@loading"), fields, teamMatch("github", "loading"))).toBe(false);
    expect(matchesSearchQuery(parseSearchQuery("!@loading"), fields, teamMatch("github", "alice"))).toBe(false);
    // Incomplete multi-host rosters keep healthy-host inclusions, hold exclusions pending,
    // and never trigger bare username fallback on an incomplete empty org lookup.
    expect(matchesSearchQuery(parseSearchQuery("@partial/payments"), fields, teamMatch("github", "alice"))).toBe(true);
    expect(
      matchesSearchQuery(
        parseSearchQuery("!@partial/payments"),
        fields,
        teamMatch("github", "carol", "ghe.example.com"),
      ),
    ).toBe(false);
    expect(matchesSearchQuery(parseSearchQuery("@partialorg"), fields, teamMatch("github", "partialorg"))).toBe(false);
  });
});

describe("searchQueryHighlights", () => {
  const operatorText = (search: string) =>
    searchQueryHighlights(search)
      .filter((range) => range.kind === "operator")
      .map(({ start, end }) => search.slice(start, end));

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
    expect(searchQueryHighlights("🚀 NOT x")).toEqual([{ start: 3, end: 6, kind: "operator" }]);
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
