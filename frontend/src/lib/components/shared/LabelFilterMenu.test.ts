import { cleanup, fireEvent, render, screen } from "@testing-library/svelte";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import LabelFilterMenu from "./LabelFilterMenu.svelte";

afterEach(() => cleanup());

describe("LabelFilterMenu", () => {
  it("finds an accented label typed with plain letters", async () => {
    const choice = (name: string) => ({ key: name.toLowerCase(), name, color: "", count: 0, mode: undefined });
    render(LabelFilterMenu, {
      props: { choices: [choice("Müller"), choice("bug")], oncycle: vi.fn(), emptyText: "No labels" },
    });

    await fireEvent.input(screen.getByLabelText("Search labels"), { target: { value: "muller" } });

    expect(screen.getByRole("button", { name: /Müller/ })).toBeTruthy();
    expect(screen.queryByRole("button", { name: /bug/ })).toBeNull();
  });
});
