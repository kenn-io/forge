import { cleanup, render, screen } from "@testing-library/svelte";
import { afterEach, describe, expect, it } from "vite-plus/test";

import ToolingStatusBlock from "./ToolingStatusBlock.svelte";

describe("ToolingStatusBlock", () => {
  afterEach(() => {
    cleanup();
  });

  it("renders both git and gh rows when tooling is fully available", () => {
    render(ToolingStatusBlock, {
      props: {
        tooling: {
          git: { available: true, version: "2.45.0" },
          gh: {
            available: true,
            authenticated: true,
            user: "wesm",
            host: "github.com",
          },
          glab: { available: false, authenticated: false },
        },
      },
    });

    expect(screen.getByText("git")).toBeTruthy();
    expect(screen.getByText("Available (2.45.0)")).toBeTruthy();
    expect(screen.getByText("gh")).toBeTruthy();
    expect(screen.getByText("Authenticated as wesm on github.com")).toBeTruthy();
    expect(screen.getByLabelText("git available").classList.contains("kit-status-dot--idle")).toBe(true);
    expect(screen.getByLabelText("gh authenticated").classList.contains("kit-status-dot--idle")).toBe(true);
  });

  it("renders the GitLab CLI row", () => {
    render(ToolingStatusBlock, {
      props: {
        tooling: {
          git: { available: true, version: "2.45.0" },
          gh: {
            available: true,
            authenticated: true,
            user: "wesm",
            host: "github.com",
          },
          glab: {
            available: true,
            authenticated: true,
            user: "wesm",
            host: "gitlab.com",
          },
        },
      },
    });

    expect(screen.getByText("git")).toBeTruthy();
    expect(screen.getByText("glab")).toBeTruthy();
    expect(screen.getByText("gh")).toBeTruthy();
    expect(screen.getByText("Authenticated as wesm on gitlab.com")).toBeTruthy();
  });

  it("links to GitLab CLI installation", () => {
    render(ToolingStatusBlock, {
      props: {
        tooling: {
          git: { available: true },
          glab: { available: false, authenticated: false },
          gh: { available: false, authenticated: false },
        },
      },
    });

    expect(screen.getByRole("link", { name: "Install glab" }).getAttribute("href")).toBe(
      "https://docs.gitlab.com/cli/",
    );
  });

  it("identifies the host needing GitLab authentication", () => {
    render(ToolingStatusBlock, {
      props: {
        tooling: {
          git: { available: true },
          gh: { available: true, authenticated: true },
          glab: { available: true, authenticated: false, host: "gitlab.example.com" },
        },
      },
    });
    expect(screen.getByText("Not authenticated on gitlab.example.com")).toBeTruthy();
    expect(screen.getByRole("button", { name: "Copy glab auth command: glab auth login" })).toBeTruthy();
  });

  it("surfaces a recovery command when gh is not authenticated", () => {
    render(ToolingStatusBlock, {
      props: {
        tooling: {
          git: { available: true },
          gh: { available: true, authenticated: false },
          glab: { available: false, authenticated: false },
        },
      },
    });

    expect(screen.getByText("Not authenticated")).toBeTruthy();
    expect(screen.getByRole("img", { name: "gh authentication required" })).toBeTruthy();
    const code = screen.getByRole("button", { name: "Copy gh auth command: gh auth login" });
    expect(code).toBeTruthy();
  });

  it("links to gh installation when gh is missing", () => {
    render(ToolingStatusBlock, {
      props: {
        tooling: {
          git: { available: true },
          gh: { available: false, authenticated: false },
          glab: { available: false, authenticated: false },
        },
      },
    });

    expect(screen.getAllByText("Not installed (optional)")).toHaveLength(2);
    expect(screen.getByLabelText("gh CLI missing").classList.contains("kit-status-dot--quiet")).toBe(true);
    expect(screen.getByRole("link", { name: "Install gh" }).getAttribute("href")).toBe(
      "https://github.com/cli/cli#installation",
    );
  });

  it("surfaces git recovery when git is missing", () => {
    render(ToolingStatusBlock, {
      props: {
        tooling: {
          git: { available: false },
          gh: { available: true, authenticated: true },
          glab: { available: false, authenticated: false },
        },
      },
    });

    expect(screen.getByText("Not found on PATH")).toBeTruthy();
    expect(screen.getByRole("link", { name: "Install git" }).getAttribute("href")).toBe("https://git-scm.com/install/");
  });

  it("renders nothing when tooling is undefined and hideWhenUnknown is set", () => {
    const { container } = render(ToolingStatusBlock, {
      props: { tooling: undefined, hideWhenUnknown: true },
    });
    expect(container.querySelector(".tooling-block")).toBeNull();
  });

  it("renders the block when tooling is undefined and hideWhenUnknown is false", () => {
    render(ToolingStatusBlock, {
      props: { tooling: undefined },
    });
    // Both rows show their unknown indicator without recovery copy.
    expect(screen.getByText("git")).toBeTruthy();
    expect(screen.getByText("gh")).toBeTruthy();
    expect(screen.getByLabelText("git status unavailable").classList.contains("kit-status-dot--stale")).toBe(true);
    expect(screen.queryByRole("button", { name: /^Copy / })).toBeNull();
  });
});
