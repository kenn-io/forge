import { describe, expect, it } from "vite-plus/test";

import { buildMobileActivityRepoOptions } from "./mobileActivityRepoOptions.js";

const baseRepo = {
  provider: "github",
  owner: "acme",
  name: "widgets",
  repo_path: "acme/widgets",
  is_glob: false,
  hidden_from_ui: false,
  issue_pr_references: false,
  matched_repo_count: 0,
};

describe("buildMobileActivityRepoOptions", () => {
  it("uses provider-qualified values when duplicate repo paths exist", () => {
    const options = buildMobileActivityRepoOptions([
      { ...baseRepo, platform_host: "github.com" },
      { ...baseRepo, platform_host: "ghe.example.com" },
    ]);

    expect(options).toEqual([
      {
        value: "github|ghe.example.com/acme/widgets",
        label: "github/ghe.example.com/acme/widgets",
        triggerLabel: "github/ghe.example.com/acme/widgets",
      },
      {
        value: "github|github.com/acme/widgets",
        label: "github/github.com/acme/widgets",
        triggerLabel: "github/github.com/acme/widgets",
      },
    ]);
  });

  it("uses provider-qualified values when the same host and repo path exist on different providers", () => {
    const options = buildMobileActivityRepoOptions([
      { ...baseRepo, provider: "github", platform_host: "github.com" },
      { ...baseRepo, provider: "gitea", platform_host: "github.com" },
    ]);

    expect(options).toEqual([
      {
        value: "gitea|github.com/acme/widgets",
        label: "gitea/github.com/acme/widgets",
        triggerLabel: "gitea/github.com/acme/widgets",
      },
      {
        value: "github|github.com/acme/widgets",
        label: "github/github.com/acme/widgets",
        triggerLabel: "github/github.com/acme/widgets",
      },
    ]);
  });

  it("shortens trigger labels when repo paths are unique", () => {
    const options = buildMobileActivityRepoOptions([
      {
        ...baseRepo,
        platform_host: "github.com",
        repo_path: "acme/widgets",
      },
      {
        ...baseRepo,
        platform_host: "ghe.example.com",
        repo_path: "acme/api",
      },
    ]);

    expect(options).toEqual([
      {
        value: "github|ghe.example.com/acme/api",
        label: "github/ghe.example.com/acme/api",
        triggerLabel: "acme/api",
      },
      {
        value: "github|github.com/acme/widgets",
        label: "github/github.com/acme/widgets",
        triggerLabel: "acme/widgets",
      },
    ]);
  });

  it("sorts concrete repo options by label", () => {
    const options = buildMobileActivityRepoOptions([
      {
        ...baseRepo,
        platform_host: "github.com",
        repo_path: "zeta/widgets",
      },
      {
        ...baseRepo,
        platform_host: "github.com",
        repo_path: "acme/widgets",
      },
      {
        ...baseRepo,
        platform_host: "ghe.example.com",
        repo_path: "acme/api",
      },
    ]);

    expect(options.map((option) => option.label)).toEqual([
      "github/ghe.example.com/acme/api",
      "github/github.com/acme/widgets",
      "github/github.com/zeta/widgets",
    ]);
  });

  it("omits glob configuration rows because they are patterns, not selectable concrete repos", () => {
    const options = buildMobileActivityRepoOptions([
      {
        ...baseRepo,
        platform_host: "github.com",
        is_glob: true,
        hidden_from_ui: false,
        issue_pr_references: false,
        repo_path: "acme/*",
      },
      {
        ...baseRepo,
        platform_host: "ghe.example.com",
        repo_path: "acme/widgets",
      },
    ]);

    expect(options).toEqual([
      {
        value: "github|ghe.example.com/acme/widgets",
        label: "github/ghe.example.com/acme/widgets",
        triggerLabel: "acme/widgets",
      },
    ]);
  });

  it("omits entries the server marked hidden from the interactive UI", () => {
    const options = buildMobileActivityRepoOptions([
      {
        ...baseRepo,
        platform_host: "github.com",
        hidden_from_ui: true,
      },
      {
        ...baseRepo,
        platform_host: "github.com",
        name: "api",
        repo_path: "acme/api",
        hidden_from_ui: false,
      },
    ]);

    expect(options).toEqual([
      {
        value: "github|github.com/acme/api",
        label: "github/github.com/acme/api",
        triggerLabel: "acme/api",
      },
    ]);
  });
});
