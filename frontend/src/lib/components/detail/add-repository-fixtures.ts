export const ref = {
  provider: "github",
  platformHost: "github.com",
  owner: "other",
  name: "repo",
  repoPath: "other/repo",
  number: 77,
  itemType: "pr" as const,
};

export const addedRepos = [{ provider: "github", owner: "other", name: "repo" }];
export const bulkAdded = {
  repos: addedRepos,
  added: [{ provider: "github", platform_host: "github.com", owner: "other", name: "repo", repo_path: "other/repo" }],
};
