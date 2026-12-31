import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/svelte";
import { Effect } from "effect";
import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";
import { makeAppRuntime, type OwnedAppRuntime } from "../../app/runtime.js";
import * as flash from "../../stores/flash.svelte.js";

const mockGet = vi.fn();
const mockPost = vi.fn();
const mockNavigate = vi.fn();
const mockSetGlobalRepo = vi.fn();
const configuredRepos = vi.hoisted(() => ({ value: true }));
const runtimeCapture = vi.hoisted(() => ({ current: undefined as OwnedAppRuntime | undefined }));

vi.mock("../../app/runtime.js", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../app/runtime.js")>();
  const { makeGeneratedClientFromRouteMocks } = await import("../../testing/test/route-mock-client.js");
  const client = {
    GET: (...args: unknown[]) => mockGet(...args),
    POST: (...args: unknown[]) => mockPost(...args),
  };
  return {
    ...actual,
    makeAppRuntime: () => actual.makeAppRuntime(makeGeneratedClientFromRouteMocks(client)),
  };
});

vi.mock("../../app/runtime-context.js", () => ({
  getAppRuntime: () => {
    const runtime = runtimeCapture.current;
    if (runtime === undefined) throw new Error("repository summary test runtime is not initialized");
    return runtime;
  },
}));

vi.mock("../../stores/router.svelte.js", () => ({
  navigate: (path: string) => mockNavigate(path),
}));

vi.mock("../../stores/filter.svelte.js", () => ({
  setGlobalRepo: (repo: string | undefined) => mockSetGlobalRepo(repo),
}));

vi.mock("../../context.js", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../context.js")>();
  return {
    ...actual,
    getStores: () => ({
      sync: {
        subscribeSyncComplete: () => () => {},
      },
      settings: {
        isSettingsLoaded: () => true,
        hasConfiguredRepos: () => configuredRepos.value,
      },
    }),
  };
});

vi.mock("../detail/CommentEditor.svelte", async () => ({
  default: (await import("../../../test/MockCommentEditor.svelte")).default,
}));

import RepoSummaryPage from "./RepoSummaryPage.svelte";

function repoSummaryFixture({
  provider,
  platformHost,
  owner,
  name,
}: {
  provider: string;
  platformHost: string;
  owner: string;
  name: string;
}) {
  return {
    owner,
    name,
    platform_host: platformHost,
    repo: {
      provider,
      platform_host: platformHost,
      owner,
      name,
      repo_path: `${owner}/${name}`,
    },
    cached_pr_count: 0,
    open_pr_count: 0,
    draft_pr_count: 0,
    cached_issue_count: 0,
    open_issue_count: 0,
    active_authors: [],
    recent_issues: [],
  };
}

const localProject = {
  id: "p1",
  display_name: "website",
  local_path: "/home/user/code/website",
  is_stale: false,
  created_at: "",
  updated_at: "",
};

describe("RepoSummaryPage", () => {
  beforeEach(() => {
    runtimeCapture.current = makeAppRuntime();
    configuredRepos.value = true;
    mockGet.mockReset();
    mockPost.mockReset();
    mockNavigate.mockReset();
    mockSetGlobalRepo.mockReset();
    localStorage.clear();
  });

  afterEach(async () => {
    cleanup();
    if (runtimeCapture.current) await Effect.runPromise(runtimeCapture.current.disposeEffect);
    runtimeCapture.current = undefined;
    for (const item of flash.getFlashes()) flash.dismissFlash(item.id);
  });

  it("flashes a rejected repository refresh", async () => {
    mockGet.mockResolvedValue({
      data: [
        repoSummaryFixture({
          provider: "github",
          platformHost: "github.com",
          owner: "acme",
          name: "widgets",
        }),
      ],
      error: undefined,
    });
    mockPost.mockRejectedValue(new Error("sync transport unavailable"));

    render(RepoSummaryPage);

    await screen.findByRole("button", { name: /acme\s*\/\s*widgets/ });
    await fireEvent.click(screen.getByRole("button", { name: "Refresh repositories" }));

    await waitFor(() => {
      expect(flash.getFlash()).toMatchObject({
        message: "sync transport unavailable",
        tone: "danger",
      });
    });
  });

  it.each([
    { pending: true, count: undefined },
    { pending: false, count: undefined },
    { pending: false, count: 0 },
  ])("hides Latest only before a deferred download ($pending, $count)", async ({ pending, count }) => {
    mockGet.mockResolvedValue({
      data: [
        {
          ...repoSummaryFixture({ provider: "github", platformHost: "github.com", owner: "acme", name: "widgets" }),
          latest_release: { tag_name: "v1.0.0", name: "", url: "", target_commitish: "main", prerelease: false },
          commits_since_release: count,
          download_pending: pending,
        },
      ],
      error: undefined,
    });
    render(RepoSummaryPage);
    await screen.findAllByText("v1.0.0");
    expect(screen.queryAllByText("Latest").length > 0).toBe(!pending);
  });

  it("renders repository summaries from the API", async () => {
    mockGet.mockResolvedValue({
      data: [
        {
          owner: "acme",
          name: "widgets",
          platform_host: "github.com",
          repo: {
            provider: "github",
            platform_host: "github.com",
            owner: "acme",
            name: "widgets",
            repo_path: "acme/widgets",
          },
          cached_pr_count: 6,
          open_pr_count: 3,
          draft_pr_count: 1,
          cached_issue_count: 4,
          open_issue_count: 2,
          most_recent_activity_at: "2026-04-17T15:04:05Z",
          last_sync_completed_at: "2026-04-17T15:00:00Z",
          last_sync_started_at: "2026-04-17T14:59:00Z",
          last_sync_error: "",
          latest_release: {
            tag_name: "v2.8.1",
            name: "Version 2.8.1",
            url: "https://github.com/acme/widgets/releases/tag/v2.8.1",
            target_commitish: "main",
            prerelease: false,
            published_at: "2026-04-15T12:00:00Z",
          },
          releases: [
            {
              tag_name: "v2.8.1",
              name: "Version 2.8.1",
              url: "https://github.com/acme/widgets/releases/tag/v2.8.1",
              target_commitish: "main",
              prerelease: false,
              published_at: "2026-04-15T12:00:00Z",
            },
            {
              tag_name: "v2.8.0",
              name: "Version 2.8.0",
              url: "https://github.com/acme/widgets/releases/tag/v2.8.0",
              target_commitish: "main",
              prerelease: false,
              published_at: "2026-04-10T12:00:00Z",
            },
            {
              tag_name: "v2.7.0",
              name: "Version 2.7.0",
              url: "https://github.com/acme/widgets/releases/tag/v2.7.0",
              target_commitish: "main",
              prerelease: false,
              published_at: "2026-04-05T12:00:00Z",
            },
          ],
          commits_since_release: 8,
          commit_timeline: [
            {
              sha: "abc123",
              message: "Ship repo overview timeline",
              committed_at: "2026-04-16T12:00:00Z",
            },
          ],
          active_authors: [
            { login: "alice", item_count: 3 },
            { login: "bob", item_count: 2 },
          ],
          recent_issues: [
            {
              number: 12,
              title: "Investigate repo summary card",
              author: "alice",
              state: "open",
              url: "https://github.com/acme/widgets/issues/12",
              last_activity_at: "2026-04-17T14:55:00Z",
            },
          ],
        },
      ],
      error: undefined,
    });

    render(RepoSummaryPage);

    expect(
      await screen.findByRole("button", {
        name: /acme\s*\/\s*widgets/,
      }),
    ).toBeTruthy();
    const repoLink = screen.getByRole("link", {
      name: "Open acme/widgets on github.com",
    });
    expect(repoLink.getAttribute("href")).toBe("https://github.com/acme/widgets");
    expect(repoLink.getAttribute("target")).toBe("_blank");
    expect(screen.getAllByText("Open PRs").length).toBeGreaterThan(1);
    expect(screen.getByText("v2.8.1")).toBeTruthy();
    expect(screen.getByText("8 commits")).toBeTruthy();
    expect(screen.getByText("Investigate repo summary card")).toBeTruthy();
    expect(screen.getByTitle("alice").querySelector("img")?.getAttribute("src")).toContain(
      "https://github.com/alice.png?size=40",
    );
    expect(screen.getByRole("button", { name: "Release v2.8.0" })).toBeTruthy();

    const commitDot = screen.getByRole("button", {
      name: "Commit abc123",
    });
    await fireEvent.mouseEnter(commitDot);
    expect(screen.getByText("Ship repo overview timeline")).toBeTruthy();
    await fireEvent.click(commitDot);
    await fireEvent.mouseLeave(commitDot);
    expect(screen.getByText("Ship repo overview timeline")).toBeTruthy();
    await fireEvent.click(document.body);
    expect(screen.queryByText("Ship repo overview timeline")).toBeNull();
  });

  it("hides the configured default platform host on repo cards", async () => {
    mockGet.mockResolvedValue({
      data: [
        {
          owner: "acme",
          name: "widgets",
          platform_host: "github.com",
          repo: {
            provider: "github",
            platform_host: "github.com",
            owner: "acme",
            name: "widgets",
            repo_path: "acme/widgets",
          },
          default_platform_host: "github.com",
          cached_pr_count: 0,
          open_pr_count: 0,
          draft_pr_count: 0,
          cached_issue_count: 0,
          open_issue_count: 0,
          active_authors: [],
          recent_issues: [],
        },
        {
          owner: "enterprise",
          name: "service",
          platform_host: "ghe.example.com",
          repo: {
            provider: "github",
            platform_host: "ghe.example.com",
            owner: "enterprise",
            name: "service",
            repo_path: "enterprise/service",
          },
          default_platform_host: "github.com",
          cached_pr_count: 0,
          open_pr_count: 0,
          draft_pr_count: 0,
          cached_issue_count: 0,
          open_issue_count: 0,
          active_authors: [],
          recent_issues: [],
        },
      ],
      error: undefined,
    });

    render(RepoSummaryPage);

    await screen.findByRole("button", { name: /acme\s*\/\s*widgets/ });
    expect(screen.queryByText("github.com")).toBeNull();
    expect(screen.getByText("ghe.example.com")).toBeTruthy();
  });

  it("shows provider brand icons on repo cards when multiple providers are present", async () => {
    mockGet.mockResolvedValue({
      data: [
        repoSummaryFixture({
          provider: "github",
          platformHost: "github.com",
          owner: "acme",
          name: "widgets",
        }),
        repoSummaryFixture({
          provider: "gitlab",
          platformHost: "gitlab.com",
          owner: "platform",
          name: "api",
        }),
      ],
      error: undefined,
    });

    render(RepoSummaryPage);

    await screen.findByRole("button", { name: /acme\s*\/\s*widgets/ });
    expect(screen.getByRole("img", { name: "GitHub" })).toBeTruthy();
    expect(screen.getByRole("img", { name: "GitLab" })).toBeTruthy();
  });

  it("hides provider brand icons on repo cards for a single provider", async () => {
    mockGet.mockResolvedValue({
      data: [
        repoSummaryFixture({
          provider: "github",
          platformHost: "github.com",
          owner: "acme",
          name: "widgets",
        }),
        repoSummaryFixture({
          provider: "github",
          platformHost: "ghe.example.com",
          owner: "enterprise",
          name: "service",
        }),
      ],
      error: undefined,
    });

    render(RepoSummaryPage);

    await screen.findByRole("button", { name: /acme\s*\/\s*widgets/ });
    expect(screen.queryByRole("img", { name: "GitHub" })).toBeNull();
  });

  it("shows the Roborev hook indicator only on the matching repository card", async () => {
    const widgets = repoSummaryFixture({
      provider: "github",
      platformHost: "github.com",
      owner: "Acme",
      name: "Widgets",
    });
    const tools = repoSummaryFixture({
      provider: "github",
      platformHost: "github.com",
      owner: "acme",
      name: "tools",
    });
    mockGet.mockImplementation((path: string) => {
      if (path === "/roborev/configured-repositories") {
        return Promise.resolve({
          data: {
            repositories: [
              {
                provider: "github",
                platform_host: "github.com",
                repo_path: "acme/widgets",
                owner: "acme",
                name: "widgets",
              },
            ],
          },
          error: undefined,
        });
      }
      return Promise.resolve({ data: [widgets, tools], error: undefined });
    });

    render(RepoSummaryPage);

    await screen.findByRole("button", { name: /Acme\s*\/\s*Widgets/ });
    const indicator = await screen.findByRole("img", { name: "Roborev hooks installed" });
    expect(indicator.getAttribute("title")).toBe("Roborev hooks installed");
    expect(indicator.closest(".repo-card")?.querySelector(".repo-card__identity")?.textContent).toMatch(
      /Acme\s*\/\s*Widgets/,
    );
    expect(screen.getAllByRole("img", { name: "Roborev hooks installed" })).toHaveLength(1);
  });

  it("keeps repository cards visible when the optional Roborev lookup fails", async () => {
    const widgets = repoSummaryFixture({
      provider: "github",
      platformHost: "github.com",
      owner: "acme",
      name: "widgets",
    });
    mockGet.mockImplementation((path: string) => {
      if (path === "/roborev/configured-repositories") {
        return Promise.resolve({ data: undefined, error: { detail: "unavailable" } });
      }
      return Promise.resolve({ data: [widgets], error: undefined });
    });

    render(RepoSummaryPage);

    expect(await screen.findByRole("button", { name: /acme\s*\/\s*widgets/ })).toBeTruthy();
    expect(screen.queryByRole("img", { name: "Roborev hooks installed" })).toBeNull();
    expect(screen.queryByText("Couldn’t load repositories")).toBeNull();
  });

  it("keeps cached output visible when a sync issue exists", async () => {
    mockGet.mockResolvedValue({
      data: [
        {
          owner: "acme",
          name: "widgets",
          platform_host: "github.com",
          repo: {
            provider: "github",
            platform_host: "github.com",
            owner: "acme",
            name: "widgets",
            repo_path: "acme/widgets",
          },
          cached_pr_count: 6,
          open_pr_count: 3,
          draft_pr_count: 1,
          cached_issue_count: 4,
          open_issue_count: 2,
          most_recent_activity_at: "2026-04-17T15:04:05Z",
          last_sync_completed_at: "2026-04-17T15:00:00Z",
          last_sync_started_at: "2026-04-17T14:59:00Z",
          last_sync_error: "rate limit exceeded",
          active_authors: [],
          recent_issues: [],
        },
      ],
      error: undefined,
    });

    render(RepoSummaryPage);

    await screen.findByRole("button", { name: /acme\s*\/\s*widgets/ });

    expect(screen.getByText("Cached PRs")).toBeTruthy();
    expect(screen.getByText("Cached issues")).toBeTruthy();
    expect(screen.getByText("Sync issue")).toBeTruthy();
    expect(screen.queryByText("rate limit exceeded")).toBeNull();
  });

  it("navigates from repo metric cells instead of separate view buttons", async () => {
    mockGet.mockResolvedValue({
      data: [
        {
          owner: "acme",
          name: "widgets",
          platform_host: "github.com",
          repo: {
            provider: "github",
            platform_host: "github.com",
            owner: "acme",
            name: "widgets",
            repo_path: "acme/widgets",
          },
          cached_pr_count: 6,
          open_pr_count: 3,
          draft_pr_count: 1,
          cached_issue_count: 4,
          open_issue_count: 2,
          most_recent_activity_at: "2026-04-17T15:04:05Z",
          last_sync_completed_at: "2026-04-17T15:00:00Z",
          last_sync_started_at: "2026-04-17T14:59:00Z",
          last_sync_error: "",
          active_authors: [],
          recent_issues: [],
        },
      ],
      error: undefined,
    });

    render(RepoSummaryPage);

    await screen.findByRole("button", { name: /acme\s*\/\s*widgets/ });

    expect(screen.queryByRole("button", { name: "View PRs" })).toBeNull();
    expect(screen.queryByRole("button", { name: "View issues" })).toBeNull();

    await fireEvent.click(screen.getByRole("button", { name: /3\s+Open PRs/ }));
    expect(mockSetGlobalRepo).toHaveBeenCalledWith("github|github.com/acme/widgets");
    expect(mockNavigate).toHaveBeenCalledWith("/pulls");

    await fireEvent.click(screen.getByRole("button", { name: /2\s+Open issues/ }));
    expect(mockSetGlobalRepo).toHaveBeenCalledWith("github|github.com/acme/widgets");
    expect(mockNavigate).toHaveBeenCalledWith("/issues");
  });

  it("opens the source browser from repository cards", async () => {
    mockGet.mockResolvedValue({
      data: [
        repoSummaryFixture({
          provider: "github",
          platformHost: "github.com",
          owner: "acme",
          name: "widgets",
        }),
      ],
      error: undefined,
    });

    render(RepoSummaryPage);

    await screen.findByRole("button", { name: /acme\s*\/\s*widgets/ });
    await fireEvent.click(
      screen.getByRole("button", {
        name: "View repository source for acme widgets on github.com",
      }),
    );

    expect(mockSetGlobalRepo).toHaveBeenCalledWith("github|github.com/acme/widgets");
    expect(mockNavigate).toHaveBeenCalledWith(
      "/repo/browser?provider=github&platform_host=github.com&repo_path=acme%2Fwidgets",
    );
  });

  it("filters repositories by search and stale release state", async () => {
    mockGet.mockResolvedValue({
      data: [
        {
          owner: "acme",
          name: "fresh",
          platform_host: "github.com",
          repo: {
            provider: "github",
            platform_host: "github.com",
            owner: "acme",
            name: "fresh",
            repo_path: "acme/fresh",
          },
          cached_pr_count: 2,
          open_pr_count: 1,
          draft_pr_count: 0,
          cached_issue_count: 1,
          open_issue_count: 0,
          most_recent_activity_at: "2026-04-17T15:04:05Z",
          last_sync_completed_at: "2026-04-17T15:00:00Z",
          last_sync_started_at: "2026-04-17T14:59:00Z",
          last_sync_error: "",
          active_authors: [],
          recent_issues: [],
          latest_release: {
            tag_name: "v1.0.0",
            name: "",
            url: "",
            target_commitish: "main",
            prerelease: false,
            published_at: "2026-04-16T12:00:00Z",
          },
          commits_since_release: 2,
          commit_timeline: [],
        },
        {
          owner: "acme",
          name: "stale",
          platform_host: "github.com",
          repo: {
            provider: "github",
            platform_host: "github.com",
            owner: "acme",
            name: "stale",
            repo_path: "acme/stale",
          },
          cached_pr_count: 4,
          open_pr_count: 0,
          draft_pr_count: 0,
          cached_issue_count: 3,
          open_issue_count: 1,
          most_recent_activity_at: "2026-04-17T15:04:05Z",
          last_sync_completed_at: "2026-04-17T15:00:00Z",
          last_sync_started_at: "2026-04-17T14:59:00Z",
          last_sync_error: "",
          active_authors: [],
          recent_issues: [],
          latest_release: {
            tag_name: "v0.9.0",
            name: "",
            url: "",
            target_commitish: "main",
            prerelease: false,
            published_at: "2026-03-01T12:00:00Z",
          },
          commits_since_release: 72,
          commit_timeline: [],
        },
      ],
      error: undefined,
    });

    render(RepoSummaryPage);

    expect(await screen.findByRole("button", { name: /acme\s*\/\s*fresh/ })).toBeTruthy();
    expect(screen.getByRole("button", { name: /acme\s*\/\s*stale/ })).toBeTruthy();
    expect(
      screen
        .getAllByTitle("72 commits since v0.9.0. Marked stale at 50 or more.")
        .map((chip) => chip.textContent?.trim()),
    ).toEqual(["Stale"]);

    await fireEvent.click(screen.getByRole("button", { name: "Stale" }));
    expect(screen.queryByRole("button", { name: /acme\s*\/\s*fresh/ })).toBeNull();
    expect(screen.getByRole("button", { name: /acme\s*\/\s*stale/ })).toBeTruthy();

    await fireEvent.input(screen.getByPlaceholderText("Filter repositories"), {
      target: { value: "fresh" },
    });
    expect(screen.getByText("No repositories match")).toBeTruthy();
  });

  it("remembers repository filters when the page remounts", async () => {
    mockGet.mockResolvedValue({
      data: [
        {
          owner: "acme",
          name: "fresh",
          platform_host: "github.com",
          repo: {
            provider: "github",
            platform_host: "github.com",
            owner: "acme",
            name: "fresh",
            repo_path: "acme/fresh",
          },
          cached_pr_count: 2,
          open_pr_count: 1,
          draft_pr_count: 0,
          cached_issue_count: 1,
          open_issue_count: 0,
          most_recent_activity_at: "2026-04-17T15:04:05Z",
          last_sync_completed_at: "2026-04-17T15:00:00Z",
          last_sync_started_at: "2026-04-17T14:59:00Z",
          last_sync_error: "",
          active_authors: [],
          recent_issues: [],
          latest_release: {
            tag_name: "v1.0.0",
            name: "",
            url: "",
            target_commitish: "main",
            prerelease: false,
            published_at: "2026-04-16T12:00:00Z",
          },
          commits_since_release: 2,
          commit_timeline: [],
        },
        {
          owner: "acme",
          name: "stale",
          platform_host: "github.com",
          repo: {
            provider: "github",
            platform_host: "github.com",
            owner: "acme",
            name: "stale",
            repo_path: "acme/stale",
          },
          cached_pr_count: 4,
          open_pr_count: 0,
          draft_pr_count: 0,
          cached_issue_count: 3,
          open_issue_count: 1,
          most_recent_activity_at: "2026-04-17T15:04:05Z",
          last_sync_completed_at: "2026-04-17T15:00:00Z",
          last_sync_started_at: "2026-04-17T14:59:00Z",
          last_sync_error: "",
          active_authors: [],
          recent_issues: [],
          latest_release: {
            tag_name: "v0.9.0",
            name: "",
            url: "",
            target_commitish: "main",
            prerelease: false,
            published_at: "2026-03-01T12:00:00Z",
          },
          commits_since_release: 72,
          commit_timeline: [],
        },
      ],
      error: undefined,
    });

    render(RepoSummaryPage);

    await screen.findByRole("button", { name: /acme\s*\/\s*fresh/ });
    await fireEvent.click(screen.getByRole("button", { name: "Stale" }));
    await fireEvent.input(screen.getByPlaceholderText("Filter repositories"), {
      target: { value: "stale" },
    });

    cleanup();
    render(RepoSummaryPage);

    await screen.findByRole("button", { name: /acme\s*\/\s*stale/ });
    expect(screen.queryByRole("button", { name: /acme\s*\/\s*fresh/ })).toBeNull();
    expect((screen.getByPlaceholderText("Filter repositories") as HTMLInputElement).value).toBe("stale");
    expect(screen.getByRole("button", { name: "Stale" }).className).toContain("repo-page__filter--active");
  });

  it("creates an issue from a repo card and navigates to it", async () => {
    mockGet.mockResolvedValue({
      data: [
        {
          owner: "acme",
          name: "widgets",
          platform_host: "github.com",
          repo: {
            provider: "github",
            platform_host: "github.com",
            owner: "acme",
            name: "widgets",
            repo_path: "acme/widgets",
          },
          cached_pr_count: 2,
          open_pr_count: 1,
          draft_pr_count: 0,
          cached_issue_count: 1,
          open_issue_count: 1,
          most_recent_activity_at: "2026-04-17T15:04:05Z",
          last_sync_completed_at: "2026-04-17T15:00:00Z",
          last_sync_started_at: "2026-04-17T14:59:00Z",
          last_sync_error: "",
          active_authors: [],
          recent_issues: [],
        },
      ],
      error: undefined,
    });
    mockPost.mockResolvedValue({
      data: {
        Number: 27,
        repo_owner: "acme",
        repo_name: "widgets",
        detail_loaded: false,
      },
      error: undefined,
    });

    render(RepoSummaryPage);

    await screen.findByRole("button", { name: /acme\s*\/\s*widgets/ });
    await fireEvent.click(screen.getByRole("button", { name: "New issue" }));

    expect(
      screen.getByRole("dialog", {
        name: "New issue in github.com/acme/widgets",
      }),
    ).toBeTruthy();
    const bodyEditor = screen.getByTestId("mock-comment-editor");
    expect(bodyEditor.getAttribute("data-owner")).toBe("acme");
    expect(bodyEditor.getAttribute("data-name")).toBe("widgets");
    expect(bodyEditor.getAttribute("data-platform-host")).toBe("github.com");

    await fireEvent.input(screen.getByPlaceholderText("Issue title"), {
      target: { value: "Ship repo summaries" },
    });
    await fireEvent.input(
      screen.getByRole("textbox", {
        name: "Describe the problem, context, or follow-up work",
      }),
      {
        target: { value: "Need a compact repo dashboard." },
      },
    );
    await fireEvent.submit(screen.getByRole("button", { name: "Create issue" }));

    await waitFor(() => {
      expect(mockPost).toHaveBeenCalledWith(
        "/issues/{provider}/{owner}/{name}",
        expect.objectContaining({
          params: {
            path: {
              provider: "github",
              owner: "acme",
              name: "widgets",
            },
          },
          body: {
            title: "Ship repo summaries",
            body: "Need a compact repo dashboard.",
          },
        }),
      );
      expect(mockSetGlobalRepo).toHaveBeenCalledWith("github|github.com/acme/widgets");
      expect(mockNavigate).toHaveBeenCalledWith("/issues/github/acme/widgets/27");
    });
  });

  it("does not send duplicate issue create requests while submitting", async () => {
    mockGet.mockResolvedValue({
      data: [
        {
          owner: "acme",
          name: "widgets",
          platform_host: "github.com",
          repo: {
            provider: "github",
            platform_host: "github.com",
            owner: "acme",
            name: "widgets",
            repo_path: "acme/widgets",
          },
          cached_pr_count: 2,
          open_pr_count: 1,
          draft_pr_count: 0,
          cached_issue_count: 1,
          open_issue_count: 1,
          most_recent_activity_at: "2026-04-17T15:04:05Z",
          last_sync_completed_at: "2026-04-17T15:00:00Z",
          last_sync_started_at: "2026-04-17T14:59:00Z",
          last_sync_error: "",
          active_authors: [],
          recent_issues: [],
        },
      ],
      error: undefined,
    });
    let resolvePost: ((value: { data: { Number: number }; error: undefined }) => void) | undefined;
    mockPost.mockImplementation(
      () =>
        new Promise((resolve) => {
          resolvePost = resolve;
        }),
    );

    render(RepoSummaryPage);

    await screen.findByRole("button", { name: /acme\s*\/\s*widgets/ });
    await fireEvent.click(screen.getByRole("button", { name: "New issue" }));
    await fireEvent.input(screen.getByPlaceholderText("Issue title"), {
      target: { value: "Ship repo summaries" },
    });

    const createButton = screen.getByRole("button", {
      name: "Create issue",
    });
    await fireEvent.submit(createButton);
    await fireEvent.submit(createButton);

    await waitFor(() => expect(mockPost).toHaveBeenCalledTimes(1));
    resolvePost?.({
      data: { Number: 27 },
      error: undefined,
    });
    await waitFor(() => {
      expect(mockNavigate).toHaveBeenCalledWith("/issues/github/acme/widgets/27");
    });
  });

  it("keeps an accepted issue creation alive until a replacement page presents its success", async () => {
    mockGet.mockResolvedValue({
      data: [
        repoSummaryFixture({
          provider: "github",
          platformHost: "github.com",
          owner: "acme",
          name: "widgets",
        }),
      ],
      error: undefined,
    });
    const request = Promise.withResolvers<{ data: { Number: number }; error: undefined }>();
    let requestSignal: AbortSignal | undefined;
    mockPost.mockImplementation((_path: string, options: { signal: AbortSignal }) => {
      requestSignal = options.signal;
      return request.promise;
    });

    const firstPage = render(RepoSummaryPage);
    await screen.findByRole("button", { name: /acme\s*\/\s*widgets/ });
    await fireEvent.click(screen.getByRole("button", { name: "New issue" }));
    await fireEvent.input(screen.getByPlaceholderText("Issue title"), {
      target: { value: "Survive repository navigation" },
    });
    await fireEvent.submit(screen.getByRole("button", { name: "Create issue" }));
    await waitFor(() => expect(mockPost).toHaveBeenCalledTimes(1));

    firstPage.unmount();
    expect(requestSignal?.aborted).toBe(false);
    request.resolve({ data: { Number: 27 }, error: undefined });
    await new Promise((resolve) => setTimeout(resolve, 20));
    expect(mockNavigate).not.toHaveBeenCalled();

    render(RepoSummaryPage);
    await waitFor(() => {
      expect(mockNavigate).toHaveBeenCalledTimes(1);
      expect(mockNavigate).toHaveBeenCalledWith("/issues/github/acme/widgets/27");
    });
  });

  it("adopts a pending issue creation when the repository page is replaced", async () => {
    mockGet.mockResolvedValue({
      data: [
        repoSummaryFixture({
          provider: "github",
          platformHost: "github.com",
          owner: "acme",
          name: "widgets",
        }),
      ],
      error: undefined,
    });
    const request = Promise.withResolvers<{ data: { Number: number }; error: undefined }>();
    mockPost.mockImplementation(() => request.promise);

    const firstPage = render(RepoSummaryPage);
    await screen.findByRole("button", { name: /acme\s*\/\s*widgets/ });
    await fireEvent.click(screen.getByRole("button", { name: "New issue" }));
    await fireEvent.input(screen.getByPlaceholderText("Issue title"), {
      target: { value: "Keep the accepted draft" },
    });
    await fireEvent.submit(screen.getByRole("button", { name: "Create issue" }));
    await waitFor(() => expect(mockPost).toHaveBeenCalledTimes(1));

    firstPage.unmount();
    render(RepoSummaryPage);

    expect(await screen.findByDisplayValue("Keep the accepted draft")).toBeTruthy();
    expect(screen.getByRole("button", { name: "Creating..." })).toHaveProperty("disabled", true);

    request.resolve({ data: { Number: 27 }, error: undefined });
    await waitFor(() => {
      expect(mockNavigate).toHaveBeenCalledTimes(1);
      expect(mockNavigate).toHaveBeenCalledWith("/issues/github/acme/widgets/27");
    });
  });

  it("retains an uncertain issue outcome until a replacement page acknowledges it", async () => {
    mockGet.mockResolvedValue({
      data: [
        repoSummaryFixture({
          provider: "github",
          platformHost: "github.com",
          owner: "acme",
          name: "widgets",
        }),
      ],
      error: undefined,
    });
    const request = Promise.withResolvers<never>();
    mockPost.mockImplementation(() => request.promise);

    const firstPage = render(RepoSummaryPage);
    await screen.findByRole("button", { name: /acme\s*\/\s*widgets/ });
    await fireEvent.click(screen.getByRole("button", { name: "New issue" }));
    await fireEvent.input(screen.getByPlaceholderText("Issue title"), {
      target: { value: "Fence an unknown outcome" },
    });
    await fireEvent.submit(screen.getByRole("button", { name: "Create issue" }));
    await waitFor(() => expect(mockPost).toHaveBeenCalledTimes(1));

    firstPage.unmount();
    request.reject(new Error("issue transport unavailable"));
    await new Promise((resolve) => setTimeout(resolve, 20));
    expect(flash.getFlash()).toBeNull();

    render(RepoSummaryPage);
    expect(await screen.findByDisplayValue("Fence an unknown outcome")).toBeTruthy();
    await waitFor(() => {
      expect(
        screen.getByText(/couldn't confirm whether it created the issue.*check the issue list before trying again/i),
      ).toBeTruthy();
      expect(flash.getFlash()).toBeNull();
      expect(screen.getByRole("button", { name: "Create issue" })).toHaveProperty("disabled", true);
    });

    await fireEvent.click(
      screen.getByRole("checkbox", { name: "I checked the provider's issue list and want to retry." }),
    );
    await waitFor(() => {
      expect(screen.getByRole("button", { name: "Create issue" })).toHaveProperty("disabled", false);
    });
  });

  it.each([
    ["github", "", undefined, "https://github.com/acme/widgets/issues"],
    ["gh", "GitHub.Com", "javascript:alert(1)//", "https://github.com/acme/widgets/issues"],
    ["gitlab", "gitlab.com", undefined, "https://gitlab.com/acme/widgets/-/issues"],
    ["forgejo", "", undefined, "https://codeberg.org/acme/widgets/issues"],
    ["bitbucket", "Bitbucket.Org", undefined, "https://bitbucket.org/acme/widgets/issues"],
    [
      "gitea",
      "git.example.test:3000",
      "http://git.example.test:3000/acme/widgets",
      "http://git.example.test:3000/acme/widgets/issues",
    ],
  ])("offers the %s issue list", async (provider, host, webURL, expected) => {
    const summary = {
      ...repoSummaryFixture({ provider, platformHost: host, owner: "acme", name: "widgets" }),
      web_url: webURL,
    };
    mockGet.mockResolvedValue({ data: [summary] });
    mockPost.mockRejectedValueOnce(new Error("connection lost"));

    render(RepoSummaryPage);
    await screen.findByRole("button", { name: /acme\s*\/\s*widgets/ });
    await fireEvent.click(screen.getByRole("button", { name: "New issue" }));
    await fireEvent.input(screen.getByPlaceholderText("Issue title"), { target: { value: "Keep this draft" } });
    await fireEvent.click(screen.getByRole("button", { name: "Create issue" }));
    const link = await screen.findByRole("link", { name: "Open issue list" });
    expect(link.getAttribute("href")).toBe(expected);
    expect(link.getAttribute("target")).toBe("_blank");
    expect(link.getAttribute("rel")).toBe("noopener noreferrer");
  });

  it.each([
    [undefined, "error"],
    [undefined, "unsafe"],
    ["javascript:alert(1)//", "unsafe"],
  ])("recovers a missing issue list address with cached address %s and first read %s", async (webURL, firstRead) => {
    const summary = repoSummaryFixture({
      provider: "gitea",
      platformHost: "git.example.test:3000",
      owner: "acme",
      name: "widgets",
    });
    let reads = 0;
    mockGet.mockImplementation((path: string) => {
      if (path.includes("web-url")) {
        reads++;
        if (reads === 1) {
          return Promise.resolve(
            firstRead === "error" ? { error: "provider unavailable" } : { data: { web_url: "javascript:alert(1)//" } },
          );
        }
        return Promise.resolve({ data: { web_url: "http://git.example.test:3000/prefix/acme/widgets" } });
      }
      return Promise.resolve({
        data: [{ ...summary, web_url: webURL, repo: { ...summary.repo, platform_repo_id: 42 } }],
      });
    });
    mockPost.mockRejectedValue(new Error("connection lost"));

    render(RepoSummaryPage);
    await screen.findByRole("button", { name: /acme\s*\/\s*widgets/ });
    await fireEvent.click(screen.getByRole("button", { name: "New issue" }));
    await fireEvent.input(screen.getByPlaceholderText("Issue title"), { target: { value: "Keep this draft" } });
    await fireEvent.click(screen.getByRole("button", { name: "Create issue" }));
    await screen.findByText("Could not load the issue list.", { exact: false });
    expect(screen.queryByRole("link", { name: "Open issue list" })).toBeNull();
    expect(mockGet).toHaveBeenCalledWith(
      "/host/{platform_host}/repo/{provider}/{owner}/{name}/web-url",
      expect.objectContaining({ params: expect.objectContaining({ query: { platform_repo_id: 42 } }) }),
    );
    await fireEvent.click(screen.getByRole("button", { name: "Retry" }));
    expect((await screen.findByRole("link", { name: "Open issue list" })).getAttribute("href")).toBe(
      "http://git.example.test:3000/prefix/acme/widgets/issues",
    );
    expect(screen.getByDisplayValue("Keep this draft")).toBeTruthy();
    expect(mockPost).toHaveBeenCalledTimes(1);
    expect(reads).toBe(2);
  });

  it("allows issue creation to retry after a rejected request", async () => {
    mockGet.mockResolvedValue({
      data: [
        repoSummaryFixture({
          provider: "github",
          platformHost: "github.com",
          owner: "acme",
          name: "widgets",
        }),
      ],
      error: undefined,
    });
    mockPost
      .mockRejectedValueOnce(new Error("issue transport unavailable"))
      .mockResolvedValueOnce({ data: { Number: 27 }, error: undefined });

    render(RepoSummaryPage);

    await screen.findByRole("button", { name: /acme\s*\/\s*widgets/ });
    await fireEvent.click(screen.getByRole("button", { name: "New issue" }));
    await fireEvent.input(screen.getByPlaceholderText("Issue title"), {
      target: { value: "Retry this issue" },
    });
    const createButton = screen.getByRole("button", { name: "Create issue" });
    await fireEvent.submit(createButton);

    await waitFor(() => {
      expect(
        screen.getByText(
          /couldn't confirm whether it created the issue.*check the issue list before trying again.*issue transport unavailable/i,
        ),
      ).toBeTruthy();
      expect(flash.getFlash()).toBeNull();
      expect((screen.getByRole("button", { name: "Create issue" }) as HTMLButtonElement).disabled).toBe(true);
    });

    await fireEvent.keyDown(
      screen.getByRole("textbox", {
        name: "Describe the problem, context, or follow-up work",
      }),
      { key: "Enter", ctrlKey: true },
    );
    expect(mockPost).toHaveBeenCalledTimes(1);

    await fireEvent.click(
      screen.getByRole("checkbox", { name: "I checked the provider's issue list and want to retry." }),
    );
    expect((screen.getByRole("button", { name: "Create issue" }) as HTMLButtonElement).disabled).toBe(false);
    await fireEvent.keyDown(
      screen.getByRole("textbox", {
        name: "Describe the problem, context, or follow-up work",
      }),
      { key: "Enter", ctrlKey: true },
    );
    await waitFor(() => {
      expect(mockPost).toHaveBeenCalledTimes(2);
      expect(mockNavigate).toHaveBeenCalledWith("/issues/github/acme/widgets/27");
    });
  });

  it("requires acknowledgement after an ambiguous issue creation response", async () => {
    mockGet.mockResolvedValue({
      data: [
        repoSummaryFixture({
          provider: "github",
          platformHost: "github.com",
          owner: "acme",
          name: "widgets",
        }),
      ],
      error: undefined,
    });
    mockPost
      .mockResolvedValueOnce({
        error: {
          code: "mutationOutcomeUnknown",
          detail: "provider response unavailable",
          status: 502,
          type: "about:blank",
        },
        response: new Response(null, { status: 502 }),
      })
      .mockResolvedValueOnce({ data: { Number: 27 }, error: undefined });

    render(RepoSummaryPage);

    await screen.findByRole("button", { name: /acme\s*\/\s*widgets/ });
    await fireEvent.click(screen.getByRole("button", { name: "New issue" }));
    await fireEvent.input(screen.getByPlaceholderText("Issue title"), {
      target: { value: "Retry this issue" },
    });
    await fireEvent.submit(screen.getByRole("button", { name: "Create issue" }));

    await waitFor(() => {
      expect(
        screen.getByText(
          /couldn't confirm whether it created the issue.*check the issue list before trying again. provider response unavailable/i,
        ),
      ).toBeTruthy();
      expect(flash.getFlash()).toBeNull();
      expect((screen.getByRole("button", { name: "Create issue" }) as HTMLButtonElement).disabled).toBe(true);
    });

    await fireEvent.keyDown(
      screen.getByRole("textbox", {
        name: "Describe the problem, context, or follow-up work",
      }),
      { key: "Enter", ctrlKey: true },
    );
    expect(mockPost).toHaveBeenCalledTimes(1);

    await fireEvent.click(
      screen.getByRole("checkbox", { name: "I checked the provider's issue list and want to retry." }),
    );
    await fireEvent.submit(screen.getByRole("button", { name: "Create issue" }));
    await waitFor(() => {
      expect(mockPost).toHaveBeenCalledTimes(2);
      expect(mockNavigate).toHaveBeenCalledWith("/issues/github/acme/widgets/27");
    });
  });

  it("does not replay retained issue presentation on an ordinary summary refresh", async () => {
    mockGet.mockResolvedValue({
      data: [
        repoSummaryFixture({
          provider: "github",
          platformHost: "github.com",
          owner: "acme",
          name: "widgets",
        }),
      ],
      error: undefined,
    });
    mockPost.mockImplementation((path: string) =>
      path === "/sync"
        ? Promise.resolve({ data: undefined, error: undefined })
        : Promise.resolve({
            error: {
              code: "mutationOutcomeUnknown",
              detail: "provider response unavailable",
              status: 502,
              type: "about:blank",
            },
            response: new Response(null, { status: 502 }),
          }),
    );

    render(RepoSummaryPage);
    await screen.findByRole("button", { name: /acme\s*\/\s*widgets/ });
    await fireEvent.click(screen.getByRole("button", { name: "New issue" }));
    await fireEvent.input(screen.getByPlaceholderText("Issue title"), {
      target: { value: "Retain without replay" },
    });
    await fireEvent.submit(screen.getByRole("button", { name: "Create issue" }));
    await screen.findByRole("checkbox", { name: "I checked the provider's issue list and want to retry." });
    const flashCount = flash.getFlashes().length;

    await fireEvent.click(screen.getByRole("button", { name: "Cancel" }));
    await fireEvent.click(screen.getByRole("button", { name: "Refresh repositories" }));
    await waitFor(() => expect(mockPost).toHaveBeenCalledWith("/sync", expect.anything()));

    expect(screen.queryByRole("dialog", { name: "New issue in github.com/acme/widgets" })).toBeNull();
    expect(flash.getFlashes()).toHaveLength(flashCount);
  });

  it("allows an immediate retry after a definite issue rejection", async () => {
    mockGet.mockResolvedValue({
      data: [
        repoSummaryFixture({
          provider: "github",
          platformHost: "github.com",
          owner: "acme",
          name: "widgets",
        }),
      ],
      error: undefined,
    });
    mockPost
      .mockResolvedValueOnce({
        error: {
          code: "upstreamError",
          detail: "provider rejected the issue",
          status: 502,
          type: "about:blank",
        },
        response: new Response(null, { status: 502 }),
      })
      .mockResolvedValueOnce({ data: { Number: 27 }, error: undefined });

    render(RepoSummaryPage);
    await screen.findByRole("button", { name: /acme\s*\/\s*widgets/ });
    await fireEvent.click(screen.getByRole("button", { name: "New issue" }));
    await fireEvent.input(screen.getByPlaceholderText("Issue title"), {
      target: { value: "Retry a definite rejection" },
    });
    await fireEvent.submit(screen.getByRole("button", { name: "Create issue" }));

    await waitFor(() => {
      expect(flash.getFlash()).toMatchObject({ message: "provider rejected the issue", tone: "danger" });
      expect(
        screen.queryByRole("checkbox", { name: "I checked the provider's issue list and want to retry." }),
      ).toBeNull();
      expect(screen.getByRole("button", { name: "Create issue" })).toHaveProperty("disabled", false);
    });

    await fireEvent.submit(screen.getByRole("button", { name: "Create issue" }));
    await waitFor(() => {
      expect(mockPost).toHaveBeenCalledTimes(2);
      expect(mockNavigate).toHaveBeenCalledWith("/issues/github/acme/widgets/27");
    });
  });

  it("keeps issue composer state separate for duplicate repos on different hosts", async () => {
    mockGet.mockResolvedValue({
      data: [
        {
          owner: "acme",
          name: "widgets",
          platform_host: "github.com",
          repo: {
            provider: "github",
            platform_host: "github.com",
            owner: "acme",
            name: "widgets",
            repo_path: "acme/widgets",
          },
          cached_pr_count: 2,
          open_pr_count: 1,
          draft_pr_count: 0,
          cached_issue_count: 1,
          open_issue_count: 1,
          most_recent_activity_at: "2026-04-17T15:04:05Z",
          last_sync_completed_at: "2026-04-17T15:00:00Z",
          last_sync_started_at: "2026-04-17T14:59:00Z",
          last_sync_error: "",
          active_authors: [],
          recent_issues: [],
        },
        {
          owner: "acme",
          name: "widgets",
          platform_host: "ghe.example.com",
          repo: {
            provider: "github",
            platform_host: "ghe.example.com",
            owner: "acme",
            name: "widgets",
            repo_path: "acme/widgets",
          },
          cached_pr_count: 1,
          open_pr_count: 0,
          draft_pr_count: 0,
          cached_issue_count: 1,
          open_issue_count: 1,
          most_recent_activity_at: "2026-04-17T15:04:05Z",
          last_sync_completed_at: "2026-04-17T15:00:00Z",
          last_sync_started_at: "2026-04-17T14:59:00Z",
          last_sync_error: "",
          active_authors: [],
          recent_issues: [],
        },
      ],
      error: undefined,
    });
    mockPost.mockResolvedValue({
      data: {
        Number: 42,
        repo_owner: "acme",
        repo_name: "widgets",
        detail_loaded: false,
      },
      error: undefined,
    });

    render(RepoSummaryPage);

    await screen.findAllByRole("button", {
      name: /acme\s*\/\s*widgets/,
    });
    const issueButtons = screen.getAllByRole("button", {
      name: "New issue",
    });
    const firstIssueButton = issueButtons[0];
    const secondIssueButton = issueButtons[1];
    if (!firstIssueButton || !secondIssueButton) {
      throw new Error("expected issue buttons for both repo hosts");
    }

    await fireEvent.click(firstIssueButton);
    await fireEvent.input(screen.getByPlaceholderText("Issue title"), {
      target: { value: "Enterprise draft" },
    });
    await fireEvent.click(screen.getByRole("button", { name: "Cancel" }));

    await fireEvent.click(secondIssueButton);
    expect((screen.getByPlaceholderText("Issue title") as HTMLInputElement).value).toBe("");
    await fireEvent.click(screen.getByRole("button", { name: "Cancel" }));

    await fireEvent.click(firstIssueButton);
    expect((screen.getByPlaceholderText("Issue title") as HTMLInputElement).value).toBe("Enterprise draft");
    await fireEvent.submit(screen.getByRole("button", { name: "Create issue" }));

    await waitFor(() => {
      expect(mockPost).toHaveBeenCalledWith(
        "/host/{platform_host}/issues/{provider}/{owner}/{name}",
        expect.objectContaining({
          params: {
            path: {
              provider: "github",
              platform_host: "ghe.example.com",
              owner: "acme",
              name: "widgets",
            },
          },
          body: expect.objectContaining({
            title: "Enterprise draft",
          }),
        }),
      );
      expect(mockSetGlobalRepo).toHaveBeenCalledWith("github|ghe.example.com/acme/widgets");
      expect(mockNavigate).toHaveBeenCalledWith("/host/ghe.example.com/issues/github/acme/widgets/42");
    });
  });

  describe("a half-written issue", () => {
    const issueBody = () =>
      screen.getByRole<HTMLTextAreaElement>("textbox", {
        name: "Describe the problem, context, or follow-up work",
      });
    const issueTitle = () => screen.getByPlaceholderText<HTMLInputElement>("Issue title");
    const createButton = () => screen.getByRole<HTMLButtonElement>("button", { name: "Create issue" });

    async function openNewIssue(platformRepoID: number) {
      const summary = repoSummaryFixture({
        provider: "github",
        platformHost: "github.com",
        owner: "acme",
        name: "widgets",
      });
      mockGet.mockResolvedValue({
        data: [{ ...summary, repo: { ...summary.repo, platform_repo_id: platformRepoID } }],
        error: undefined,
      });
      const page = render(RepoSummaryPage);
      await fireEvent.click(await screen.findByRole("button", { name: "New issue" }));
      return page;
    }

    async function writeIssue(): Promise<void> {
      await fireEvent.input(issueTitle(), { target: { value: "Half a title" } });
      await fireEvent.input(issueBody(), { target: { value: "Half a body" } });
    }

    it("comes back for its own repository after leaving the page", async () => {
      const page = await openNewIssue(42);
      await writeIssue();
      page.unmount();

      const replacement = await openNewIssue(43);
      expect([issueTitle().value, issueBody().value]).toEqual(["", ""]);
      replacement.unmount();

      await openNewIssue(42);
      expect([issueTitle().value, issueBody().value]).toEqual(["Half a title", "Half a body"]);
    });

    it("stays after a rejected request and is gone once created, even with the page closed", async () => {
      mockPost.mockResolvedValueOnce({
        error: { code: "upstreamError", detail: "provider rejected the issue", status: 502, type: "about:blank" },
        response: new Response(null, { status: 502 }),
      });
      const rejected = await openNewIssue(42);
      await writeIssue();
      await fireEvent.submit(createButton());
      await waitFor(() => expect(flash.getFlash()).toMatchObject({ message: "provider rejected the issue" }));
      rejected.unmount();

      const creation = Promise.withResolvers<{ data: { Number: number }; error: undefined }>();
      mockPost.mockReturnValueOnce(creation.promise);
      const accepted = await openNewIssue(42);
      expect([issueTitle().value, issueBody().value]).toEqual(["Half a title", "Half a body"]);
      await fireEvent.submit(createButton());
      await waitFor(() => expect(mockPost).toHaveBeenCalledTimes(2));
      accepted.unmount();
      creation.resolve({ data: { Number: 27 }, error: undefined });
      await waitFor(() => expect(Object.values(localStorage).join()).not.toContain("Half a title"));

      // A new runtime stands for a reload: only the saved text could survive it.
      await Effect.runPromise(runtimeCapture.current!.disposeEffect);
      runtimeCapture.current = makeAppRuntime();
      await openNewIssue(42);
      expect([issueTitle().value, issueBody().value]).toEqual(["", ""]);
    });

    function saveInAnotherTab(draft: { title: string; body: string } | null): void {
      const key = Object.keys(localStorage).find((name) => name.includes("forge-new-issue"))!;
      if (draft) localStorage.setItem(key, JSON.stringify(draft));
      else localStorage.removeItem(key);
      window.dispatchEvent(new StorageEvent("storage"));
    }

    it.each([
      { sent: "saved", storageFull: false },
      { sent: "only in memory", storageFull: true },
    ])("keeps a newer draft from another tab when the one sent was $sent", async ({ storageFull }) => {
      const creation = Promise.withResolvers<{ data: { Number: number }; error: undefined }>();
      mockPost.mockReturnValueOnce(creation.promise);
      const page = await openNewIssue(42);
      await fireEvent.input(issueTitle(), { target: { value: "Half a title" } });
      const setItem = vi.spyOn(Storage.prototype, "setItem");
      if (storageFull) {
        setItem.mockImplementation(() => {
          throw new DOMException("full", "QuotaExceededError");
        });
      }
      await fireEvent.input(issueBody(), { target: { value: "Half a body" } });
      expect(Object.values(localStorage).join().includes("Half a body")).toBe(!storageFull);
      setItem.mockRestore();
      await fireEvent.submit(createButton());
      await waitFor(() => expect(mockPost).toHaveBeenCalledTimes(1));
      saveInAnotherTab({ title: "Next issue", body: "Next body" });

      await fireEvent.click(screen.getByRole("button", { name: "Cancel" }));
      await fireEvent.click(screen.getByRole("button", { name: "New issue" }));
      expect(issueTitle().value).toBe("Half a title");
      expect(issueTitle().disabled).toBe(true);

      creation.resolve({ data: { Number: 27 }, error: undefined });
      await waitFor(() => expect(mockNavigate).toHaveBeenCalledWith("/issues/github/acme/widgets/27"));
      page.unmount();
      await openNewIssue(42);
      expect([issueTitle().value, issueBody().value]).toEqual(["Next issue", "Next body"]);
    });

    it("reopens with the saved text after another tab created the issue", async () => {
      await openNewIssue(42);
      await writeIssue();
      await fireEvent.click(screen.getByRole("button", { name: "Cancel" }));
      saveInAnotherTab(null);
      await fireEvent.click(screen.getByRole("button", { name: "New issue" }));
      expect([issueTitle().value, issueBody().value]).toEqual(["", ""]);
    });

    it("comes back as edited after an unconfirmed request, with the warning", async () => {
      mockPost.mockRejectedValueOnce(new Error("issue transport unavailable"));
      const page = await openNewIssue(42);
      await writeIssue();
      await fireEvent.submit(createButton());
      await screen.findByText(/couldn't confirm whether it created the issue/i);
      await fireEvent.input(issueTitle(), { target: { value: "Newer title" } });
      page.unmount();

      render(RepoSummaryPage);
      await screen.findByText(/couldn't confirm whether it created the issue/i);
      expect([issueTitle().value, issueBody().value]).toEqual(["Newer title", "Half a body"]);
      expect(createButton().disabled).toBe(true);
    });

    it("stays empty when cleared after an unconfirmed request", async () => {
      mockPost.mockRejectedValueOnce(new Error("issue transport unavailable"));
      const page = await openNewIssue(42);
      await writeIssue();
      await fireEvent.submit(createButton());
      await screen.findByText(/couldn't confirm whether it created the issue/i);
      await fireEvent.input(issueTitle(), { target: { value: "" } });
      await fireEvent.input(issueBody(), { target: { value: "" } });
      page.unmount();

      render(RepoSummaryPage);
      await screen.findByText(/couldn't confirm whether it created the issue/i);
      expect([issueTitle().value, issueBody().value]).toEqual(["", ""]);
    });
  });

  it("retains modal issue drafts when dismissed", async () => {
    mockGet.mockResolvedValue({
      data: [
        {
          owner: "acme",
          name: "widgets",
          platform_host: "github.com",
          repo: {
            provider: "github",
            platform_host: "github.com",
            owner: "acme",
            name: "widgets",
            repo_path: "acme/widgets",
          },
          cached_pr_count: 2,
          open_pr_count: 1,
          draft_pr_count: 0,
          cached_issue_count: 1,
          open_issue_count: 1,
          most_recent_activity_at: "2026-04-17T15:04:05Z",
          last_sync_completed_at: "2026-04-17T15:00:00Z",
          last_sync_started_at: "2026-04-17T14:59:00Z",
          last_sync_error: "",
          active_authors: [],
          recent_issues: [],
        },
      ],
      error: undefined,
    });

    render(RepoSummaryPage);

    await screen.findByRole("button", { name: /acme\s*\/\s*widgets/ });
    await fireEvent.click(screen.getByRole("button", { name: "New issue" }));
    await fireEvent.input(screen.getByPlaceholderText("Issue title"), {
      target: { value: "Draft issue title" },
    });
    await fireEvent.input(
      screen.getByRole("textbox", {
        name: "Describe the problem, context, or follow-up work",
      }),
      {
        target: { value: "Draft issue body with @alice" },
      },
    );
    await fireEvent.click(screen.getByRole("button", { name: "Cancel" }));

    expect(screen.queryByRole("dialog")).toBeNull();

    await fireEvent.click(screen.getByRole("button", { name: "New issue" }));

    expect((screen.getByPlaceholderText("Issue title") as HTMLInputElement).value).toBe("Draft issue title");
    expect(
      (
        screen.getByRole("textbox", {
          name: "Describe the problem, context, or follow-up work",
        }) as HTMLTextAreaElement
      ).value,
    ).toBe("Draft issue body with @alice");
  });

  it("shows the last successful sync when stale security data has no alerts", async () => {
    const security = {
      status: "stale",
      stale: true,
      open_count: 0,
      last_synced_at: "2026-05-01T12:00:00Z",
      scanners: [],
    };
    mockGet.mockImplementation(async (path: string) => {
      if (path === "/repos/summary") {
        const repo = repoSummaryFixture({
          provider: "github",
          platformHost: "github.com",
          owner: "acme",
          name: "alpha",
        });
        return { data: [{ ...repo, security }], error: undefined };
      }
      if (path === "/repo/{provider}/{owner}/{name}/security-alerts") {
        return { data: { summary: security, alerts: [] }, error: undefined };
      }
      return { data: { repositories: [], complete: true }, error: undefined };
    });

    render(RepoSummaryPage);
    await fireEvent.click(await screen.findByText(/Security: .* · stale/));
    expect(
      await screen.findByText("No open vulnerability alerts were reported by the last successful sync."),
    ).toBeTruthy();
  });

  it("surfaces vulnerability counters, security filters, severity sorting, and alert details", async () => {
    mockGet.mockImplementation(async (path: string) => {
      if (path === "/repos/summary") {
        return {
          data: [
            {
              ...repoSummaryFixture({
                provider: "github",
                platformHost: "github.com",
                owner: "acme",
                name: "alpha",
              }),
              default_platform_host: "github.com",
              open_pr_count: 0,
              security: {
                status: "available",
                stale: false,
                partial: false,
                open_count: 3,
                critical_count: 1,
                high_count: 2,
                medium_count: 0,
                low_count: 0,
                unknown_count: 0,
                highest_severity: "critical",
                distinct_cve_count: 2,
                fix_available_count: 1,
                last_synced_at: "2026-05-01T12:00:00Z",
                scanners: [
                  {
                    scanner_id: "github_dependabot",
                    scanner_name: "GitHub Dependabot",
                    kind: "dependency",
                    source: "provider",
                    status: "ok",
                    open_count: 3,
                    last_synced_at: "2026-05-01T12:00:00Z",
                  },
                ],
              },
            },
            {
              ...repoSummaryFixture({
                provider: "github",
                platformHost: "github.com",
                owner: "acme",
                name: "beta",
              }),
              open_pr_count: 2,
              security: {
                status: "available",
                stale: false,
                partial: false,
                open_count: 1,
                critical_count: 0,
                high_count: 0,
                medium_count: 1,
                low_count: 0,
                unknown_count: 0,
                highest_severity: "medium",
                distinct_cve_count: 0,
                fix_available_count: 0,
                last_synced_at: "2026-05-01T12:00:00Z",
                scanners: [],
              },
            },
            {
              ...repoSummaryFixture({
                provider: "gitlab",
                platformHost: "gitlab.com",
                owner: "group",
                name: "gamma",
              }),
              security: {
                status: "unsupported",
                stale: false,
                partial: false,
                open_count: 0,
                critical_count: 0,
                high_count: 0,
                medium_count: 0,
                low_count: 0,
                unknown_count: 0,
                distinct_cve_count: 0,
                fix_available_count: 0,
                scanners: [],
              },
            },
          ],
          error: undefined,
        };
      }
      if (path === "/repo/{provider}/{owner}/{name}/security-alerts") {
        return {
          data: {
            summary: {
              status: "available",
              stale: false,
              partial: false,
              open_count: 3,
              critical_count: 1,
              high_count: 2,
              medium_count: 0,
              low_count: 0,
              unknown_count: 0,
              highest_severity: "critical",
              distinct_cve_count: 2,
              fix_available_count: 1,
              last_synced_at: "2026-05-01T12:00:00Z",
              scanners: [
                {
                  scanner_id: "github_dependabot",
                  scanner_name: "GitHub Dependabot",
                  kind: "dependency",
                  source: "provider",
                  status: "ok",
                  open_count: 3,
                  last_synced_at: "2026-05-01T12:00:00Z",
                },
              ],
            },
            alerts: [
              {
                scanner_id: "github_dependabot",
                scanner_name: "GitHub Dependabot",
                kind: "dependency",
                external_id: "1",
                state: "open",
                severity: "critical",
                title: "HTTP/2 request smuggling",
                cve_id: "CVE-2026-1001",
                advisory_id: "GHSA-aaaa-bbbb-cccc",
                identifiers: [
                  { type: "CVE", value: "CVE-2026-1001" },
                  { type: "GHSA", value: "GHSA-aaaa-bbbb-cccc" },
                ],
                package_name: "golang.org/x/net",
                package_ecosystem: "go",
                manifest_path: "go.mod",
                patched_version: "0.25.0",
                fix_available: true,
                web_url: "https://github.com/acme/alpha/security/dependabot/1",
              },
              {
                scanner_id: "custom_local_scanner",
                scanner_name: "",
                kind: "dependency",
                external_id: "2",
                state: "open",
                severity: "high",
                title: "Outdated transitive dependency",
                fix_available: false,
              },
            ],
          },
          error: undefined,
        };
      }
      return { data: { repositories: [], complete: true }, error: undefined };
    });

    render(RepoSummaryPage);

    await screen.findByRole("button", { name: /acme\s*\/\s*alpha/ });
    const vulnCounter = screen.getByRole("button", { name: /4\s+Open vulnerabilities/ });
    expect(vulnCounter.textContent).toContain("partial");
    expect(screen.getByText("Security: Unsupported")).toBeTruthy();

    // Clicking the summary counter filters to affected repositories (excludes gamma).
    await fireEvent.click(vulnCounter);
    expect(screen.getByRole("button", { name: /acme\s*\/\s*alpha/ })).toBeTruthy();
    expect(screen.getByRole("button", { name: /acme\s*\/\s*beta/ })).toBeTruthy();
    expect(screen.queryByRole("button", { name: /group\s*\/\s*gamma/ })).toBeNull();

    // Combining with Has CVE narrows to alpha even though alpha has 0 PRs.
    await fireEvent.click(screen.getByRole("button", { name: /Security/ }));
    await fireEvent.click(screen.getByRole("button", { name: "Has CVE" }));
    expect(screen.getByRole("button", { name: /acme\s*\/\s*alpha/ })).toBeTruthy();
    expect(screen.queryByRole("button", { name: /acme\s*\/\s*beta/ })).toBeNull();

    // Clicking the repository security indicator opens the alert detail modal.
    await fireEvent.click(screen.getByRole("button", { name: /3 vulnerabilities · 1 critical · 2 high/ }));
    const dialog = await screen.findByRole("dialog", { name: /Security alerts for acme\/alpha/ });
    await waitFor(() => {
      expect(dialog.textContent).toContain("HTTP/2 request smuggling");
    });
    expect(dialog.textContent).toContain("CVE-2026-1001");
    expect(dialog.textContent).toContain("go/golang.org/x/net");
    expect(dialog.textContent).toContain("go.mod");
    expect(dialog.textContent).toContain("Fix: 0.25.0");
    const alertRows = dialog.querySelectorAll(".security-modal__alert-row");
    expect(alertRows).toHaveLength(2);
    expect(alertRows[0]?.textContent).toContain("GitHub Dependabot");
    expect(alertRows[1]?.textContent).toContain("custom_local_scanner");
  });

  function mockProjects(projects: unknown[] | "error") {
    mockGet.mockImplementation((path: string) => {
      if (path === "/projects") {
        return Promise.resolve(
          projects === "error"
            ? { data: undefined, error: { detail: "unavailable" } }
            : { data: { projects }, error: undefined },
        );
      }
      return Promise.resolve({ data: [], error: undefined });
    });
  }

  it("points a local-only user to Workspaces", async () => {
    configuredRepos.value = false;
    mockProjects([localProject]);

    render(RepoSummaryPage);

    expect(await screen.findByText("No code-host repositories tracked")).toBeTruthy();
    expect(screen.getByText(/Start a workspace from a local repository in Workspaces/)).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Open Settings" })).toBeNull();
    await fireEvent.click(screen.getByRole("button", { name: "Open Workspaces" }));
    expect(mockNavigate).toHaveBeenCalledWith("/workspaces");
  });

  it.each<[string, unknown[]]>([
    ["no projects", []],
    [
      "only a stale project",
      [{ id: "p1", display_name: "old", local_path: "/gone", is_stale: true, created_at: "", updated_at: "" }],
    ],
  ])("keeps the Settings prompt with %s", async (_name, projects) => {
    configuredRepos.value = false;
    mockProjects(projects);

    render(RepoSummaryPage);

    await fireEvent.click(await screen.findByRole("button", { name: "Open Settings" }));
    expect(screen.getByText("No repositories configured")).toBeTruthy();
    expect(mockNavigate).toHaveBeenCalledWith("/settings?section=settings-repositories");
  });

  it("shows an error card on a failed project read and recovers on Retry", async () => {
    configuredRepos.value = false;
    mockProjects("error");

    render(RepoSummaryPage);

    expect(await screen.findByText("Couldn’t load repositories")).toBeTruthy();
    mockProjects([localProject]);
    await fireEvent.click(screen.getByRole("button", { name: "Retry" }));
    expect(await screen.findByText("No code-host repositories tracked")).toBeTruthy();
  });

  it("skips the project read when repositories are tracked", async () => {
    const widgets = repoSummaryFixture({
      provider: "github",
      platformHost: "github.com",
      owner: "acme",
      name: "widgets",
    });
    mockGet.mockResolvedValue({ data: [widgets], error: undefined });

    render(RepoSummaryPage);

    await screen.findByRole("button", { name: /acme\s*\/\s*widgets/ });
    expect(mockGet.mock.calls.some(([path]) => path === "/projects")).toBe(false);
  });
});
