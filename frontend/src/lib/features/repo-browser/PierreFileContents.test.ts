import { render, screen } from "@testing-library/svelte";
import { beforeEach, describe, expect, it, vi } from "vite-plus/test";

const pierreMock = vi.hoisted(() => ({
  render: vi.fn(),
  setOptions: vi.fn(),
  setThemeType: vi.fn(),
  cleanUp: vi.fn(),
}));

vi.mock("@pierre/diffs", async (importOriginal) => ({
  ...(await importOriginal<typeof import("@pierre/diffs")>()),
  File: class {
    setOptions(...args: unknown[]) {
      return pierreMock.setOptions(...args);
    }

    render(...args: unknown[]) {
      return pierreMock.render(...args);
    }

    setThemeType(...args: unknown[]) {
      return pierreMock.setThemeType(...args);
    }

    cleanUp(...args: unknown[]) {
      return pierreMock.cleanUp(...args);
    }
  },
}));

import PierreFileContents from "./PierreFileContents.svelte";
import AppRuntimeHarness from "../../../test/AppRuntimeHarness.svelte";

describe("PierreFileContents", () => {
  beforeEach(() => {
    pierreMock.render.mockReset();
    pierreMock.setOptions.mockReset();
    pierreMock.setThemeType.mockReset();
    pierreMock.cleanUp.mockReset();
  });

  it("falls back to plaintext when Pierre rendering throws", async () => {
    pierreMock.render.mockImplementation(() => {
      throw new Error("render failed");
    });

    render(AppRuntimeHarness, {
      props: {
        component: PierreFileContents,
        path: "src/main.ts",
        contents: "export const value = 1;\n",
      },
    });

    const fallback = await screen.findByTestId("repo-browser-plaintext-file-contents");

    expect(fallback.textContent).toBe("export const value = 1;\n");
    expect(pierreMock.cleanUp).toHaveBeenCalled();
  });

  it("picks the .m grammar from the file text", async () => {
    render(AppRuntimeHarness, {
      props: {
        component: PierreFileContents,
        path: "area.m",
        contents: "% Compute the area\nfunction a = area(r)\n  a = pi * r^2;\nend\n",
      },
    });

    await vi.waitFor(() => expect(pierreMock.render).toHaveBeenCalled());
    expect(pierreMock.render.mock.lastCall?.[0]).toMatchObject({ file: { name: "area.m", lang: "matlab" } });
  });
});
