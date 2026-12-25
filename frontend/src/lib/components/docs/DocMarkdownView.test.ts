import { cleanup, fireEvent, screen, waitFor } from "@testing-library/svelte";
import type { ComponentProps } from "svelte";
import { afterEach, describe, expect, test, vi } from "vite-plus/test";
import { renderWithAppRuntime } from "../../../test/renderWithAppRuntime.js";
import DocMarkdownView from "./DocMarkdownView.svelte";
import { buildFolderIndex } from "../../api/docs/folderLinks";
import type { DocsMarkdownOptions } from "../../api/docs/markdown";
import type { TreeNode } from "../../api/docs/types";

afterEach(() => {
  cleanup();
});

function options(): DocsMarkdownOptions {
  return {
    folderID: "notes",
    currentDocPath: "README.md",
    index: buildFolderIndex(null),
    buildDocURL: (_folderID, relPath) => `/docs?doc=${encodeURIComponent(relPath)}`,
    buildBlobURL: (_folderID, relPath) => `/api/v1/docs/folders/notes/blob?path=${encodeURIComponent(relPath)}`,
  };
}

const tree: TreeNode = {
  name: "Notes",
  rel_path: "",
  is_dir: true,
  children: [
    {
      name: "Projects",
      rel_path: "Projects",
      is_dir: true,
      children: [{ name: "alpha.md", rel_path: "Projects/alpha.md", is_dir: false, size: 1 }],
    },
    {
      name: "Daily",
      rel_path: "Daily",
      is_dir: true,
      children: [{ name: "alpha.md", rel_path: "Daily/alpha.md", is_dir: false, size: 1 }],
    },
  ],
};

function indexedOptions(): DocsMarkdownOptions {
  return {
    ...options(),
    index: buildFolderIndex(tree),
  };
}

function renderMarkdownView(props: ComponentProps<typeof DocMarkdownView>) {
  return renderWithAppRuntime(DocMarkdownView, props);
}

describe("DocMarkdownView", () => {
  test("decodes heading links within and across documents and preserves malformed escapes", async () => {
    const onSelectDoc = vi.fn();
    const hash = "#%E5%AE%89%E8%A3%85";
    renderMarkdownView({
      source: `## 安装\n[Here](${hash}) [There](guide.md${hash}) [Raw](guide.md#bad%2)`,
      options: {
        ...options(),
        buildDocURL: (_, path, anchor) => `/docs?doc=${path}#${encodeURIComponent(anchor ?? "")}`,
      } satisfies DocsMarkdownOptions,
      onSelectDoc,
    });
    await fireEvent.click(screen.getByText("Here"));
    expect(onSelectDoc).toHaveBeenCalledWith("README.md", "安装");
    const there = screen.getByText("There");
    expect(there.getAttribute("href")).toBe(`/docs?doc=guide.md${hash}`);
    await fireEvent.click(there);
    expect(onSelectDoc).toHaveBeenCalledWith("guide.md", "安装");
    await fireEvent.click(screen.getByText("Raw"));
    expect(onSelectDoc).toHaveBeenCalledWith("guide.md", "bad%2");
  });

  test("opens HTML links in place and scrolls to HTML headings and anchors", async () => {
    const scrolled: string[] = [];
    const scroll = vi.spyOn(Element.prototype, "scrollIntoView").mockImplementation(function (this: Element) {
      scrolled.push(this.id);
    });
    try {
      const onSelectDoc = vi.fn();
      const source =
        '<a href="docs/quickstart.md">Quick Start</a>\n\n<h2 align="center">Install</h2>\n\n<a name="setup-on-linux"></a>';
      renderMarkdownView({ source, options: options(), onSelectDoc });
      expect(await fireEvent.click(screen.getByText("Quick Start"))).toBe(false);
      expect(onSelectDoc).toHaveBeenCalledWith("docs/quickstart.md", undefined);

      renderMarkdownView({ source: `${source}\n\n[install](#install) [setup](#setup-on-linux)`, options: options() });
      await fireEvent.click(screen.getByText("install"));
      await fireEvent.click(screen.getByText("setup"));
      expect(scrolled).toEqual(["install", "setup-on-linux"]);
    } finally {
      scroll.mockRestore();
    }
  });

  test("lists HTML headings that carry other attributes in the outline", async () => {
    const onState = vi.fn();
    renderMarkdownView({
      source: '<h2 class="top" title="Start here">Install</h2>\n\n## Usage',
      options: options(),
      onState,
    });
    await waitFor(() =>
      expect(onState).toHaveBeenCalledWith({
        activeId: "install",
        headings: [
          { id: "install", level: 2, text: "Install" },
          { id: "usage", level: 2, text: "Usage" },
        ],
      }),
    );
  });

  test("renders safe links and neutralizes unsafe protocols", () => {
    const { container } = renderMarkdownView({
      source:
        "[Docs](https://example.com/docs) [Email](mailto:ops@example.com) [Bad](javascript:alert(1)) [FTP](ftp://example.com/file)",
      options: options(),
    });

    const docsLink = screen.getByRole("link", { name: "Docs" });
    expect(docsLink.getAttribute("href")).toBe("https://example.com/docs");
    expect(screen.getByRole("link", { name: "Email" }).getAttribute("href")).toBe("mailto:ops@example.com");

    expect(container.querySelector('a[href^="javascript:"]')).toBeNull();
    expect(container.querySelector('a[href^="ftp:"]')).toBeNull();
    expect(screen.getByText("Bad")).toBeTruthy();
    expect(screen.getByText("FTP")).toBeTruthy();
  });

  test("colors code after its language loads without redrawing the headings", async () => {
    const onState = vi.fn();
    const { container } = renderMarkdownView({
      source: "# Top\n\n```ruby\nputs 1\n```\n\n## Bottom",
      options: options(),
      onState,
      scrollToAnchor: "bottom",
    });
    const heading = container.querySelector("#bottom");
    const block = container.querySelector("pre");

    await vi.waitFor(() => expect(container.querySelector("pre.shiki span[style]")).not.toBeNull());
    expect(container.querySelector("pre")).toBe(block);
    expect(container.querySelector("#bottom")).toBe(heading);
    expect(onState).toHaveBeenLastCalledWith(expect.objectContaining({ activeId: "bottom" }));
  });

  test("recolors code when only its fence language changes", async () => {
    const source = (language: string) => `\`\`\`${language}\nx = 1 # note\n\`\`\``;
    const { container, rerender } = renderMarkdownView({ source: source("nolang"), options: options() });
    const colored = () => container.querySelector("pre.shiki > code")?.innerHTML;

    await rerender({ componentProps: { source: source("python"), options: options() } });
    await vi.waitFor(() => expect(colored()).toBeDefined());
    const python = colored();

    await rerender({ componentProps: { source: source("lua"), options: options() } });
    await vi.waitFor(() => expect(colored()).not.toBe(python));
  });

  test("strips dangerous raw HTML", () => {
    const { container } = renderMarkdownView({
      source: 'Before <img src=x onerror="alert(1)"><script>alert(1)</script> after',
      options: options(),
    });

    expect(container.querySelector("img")).toBeNull();
    expect(container.querySelector("script")).toBeNull();
    expect(container.innerHTML).not.toContain("onerror");
    expect(screen.getByText(/Before/)).toBeTruthy();
  });

  test("short-id links dispatch a Kata reference", async () => {
    const onSelectKataReference = vi.fn();
    renderMarkdownView({
      source: "See #budget",
      options: options(),
      onSelectKataReference,
    });

    await fireEvent.click(screen.getByRole("link", { name: "#budget" }));

    expect(onSelectKataReference).toHaveBeenCalledWith("budget", undefined, "reference");
  });

  test("ambiguous note picker keeps a visible close button", async () => {
    renderMarkdownView({
      source: "See [[alpha]].",
      options: indexedOptions(),
    });

    await fireEvent.click(screen.getByRole("link", { name: "alpha" }));

    const dialog = screen.getByRole("dialog", { name: "Pick a note" });
    expect(dialog).toBeTruthy();
    expect(screen.getByRole("button", { name: "Close" })).toBeTruthy();
  });
});
