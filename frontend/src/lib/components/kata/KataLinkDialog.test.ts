import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/svelte";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import type { GeneratedClient } from "../../api/generated-api.js";
import { makeGeneratedClient } from "../../testing/generated-client.js";
import type { KataLinksSubject } from "../../stores/kata-links.svelte.js";
import KataLinkDialog from "./KataLinkDialog.svelte";

const subject: KataLinksSubject = { kind: "workspace", workspaceID: "workspace-1" };

type KataService = GeneratedClient["KataService"];

function clientWith(
  listDaemons: KataService["listKataDaemons"],
  listReferences: KataService["listKataReferences"] = vi.fn<KataService["listKataReferences"]>(),
  createLink: KataService["createWorkspaceKataLink"] = vi.fn<KataService["createWorkspaceKataLink"]>(),
): GeneratedClient {
  return makeGeneratedClient({
    KataService: {
      listKataDaemons: listDaemons,
      listKataReferences: listReferences,
      createWorkspaceKataLink: createLink,
    },
  });
}

function renderDialog(client: GeneratedClient, onlinked = vi.fn(), onclose = vi.fn()) {
  return {
    ...render(KataLinkDialog, {
      props: { subject, onlinked, onclose, apiClient: client },
    }),
    onlinked,
    onclose,
  };
}

describe("KataLinkDialog", () => {
  afterEach(() => {
    cleanup();
    vi.useRealTimers();
    vi.restoreAllMocks();
  });

  it("uses the configured default initially and disables unhealthy daemons", async () => {
    const get = vi.fn<KataService["listKataDaemons"]>().mockResolvedValue({
      daemons: [
        {
          id: "healthy",
          url: "http://healthy",
          health: "connected",
          auth: "none",
          default: true,
          api_schema_version: "0.13.0",
        },
        {
          id: "down",
          url: "http://down",
          health: "unreachable",
          auth: "none",
          default: false,
          api_schema_version: "0.13.0",
        },
      ],
    });
    renderDialog(clientWith(get));

    const trigger = await screen.findByRole("combobox", { name: /Kata daemon: healthy/ });
    await fireEvent.click(trigger);
    expect((screen.getByRole("option", { name: /down/ }) as HTMLButtonElement).disabled).toBe(true);
    expect((screen.getByRole("searchbox", { name: "Search Kata issues" }) as HTMLInputElement).disabled).toBe(false);
    expect(screen.queryByLabelText(/daemon URL/i)).toBeNull();
    expect(screen.queryByLabelText(/issue UID/i)).toBeNull();
  });

  it("rechecks a stopped daemon from its hint", async () => {
    const down = {
      id: "local",
      url: "http://local",
      auth: "none",
      default: true,
      api_schema_version: "0.13.0",
    } as const;
    const get = vi
      .fn<KataService["listKataDaemons"]>()
      .mockResolvedValueOnce({
        daemons: [{ ...down, health: "unreachable", hint: "local daemon not running; run `kata daemon start`" }],
      })
      .mockResolvedValueOnce({ daemons: [{ ...down, health: "connected" }] });
    renderDialog(clientWith(get));

    const alert = await screen.findByText(/local daemon not running/);
    await fireEvent.click(alert.querySelector("button")!);

    const search = screen.getByRole("searchbox", { name: "Search Kata issues" }) as HTMLInputElement;
    await waitFor(() => expect(search.disabled).toBe(false));
    expect(get).toHaveBeenCalledTimes(2);
    expect(screen.queryByText(/local daemon not running/)).toBeNull();
  });

  it("rechecks the daemon list after its first load fails", async () => {
    const get = vi
      .fn<KataService["listKataDaemons"]>()
      .mockRejectedValueOnce(new Error("Forge unreachable"))
      .mockResolvedValueOnce({
        daemons: [
          {
            id: "local",
            url: "http://local",
            health: "connected",
            auth: "none",
            default: true,
            api_schema_version: "0.13.0",
          },
        ],
      });
    renderDialog(clientWith(get));

    const alert = await screen.findByRole("alert");
    expect(alert.textContent).toContain("Forge unreachable");
    expect(screen.queryByText("No Kata daemons configured.")).toBeNull();
    await fireEvent.click(within(alert).getByRole("button", { name: "Check again" }));

    expect(await screen.findByRole("combobox", { name: /Kata daemon: local/ })).toBeTruthy();
    expect(screen.queryByText("Forge unreachable")).toBeNull();
    expect(get).toHaveBeenCalledTimes(2);
  });

  it("keeps the chosen daemon when a recheck fails", async () => {
    const daemon = { url: "http://kata", auth: "none", api_schema_version: "0.13.0" } as const;
    const get = vi
      .fn<KataService["listKataDaemons"]>()
      .mockResolvedValueOnce({
        daemons: [
          { ...daemon, id: "chosen", health: "unreachable", hint: "chosen daemon not running", default: true },
          { ...daemon, id: "other", health: "connected", default: false },
        ],
      })
      .mockRejectedValueOnce(new Error("Forge unreachable"))
      .mockResolvedValueOnce({
        daemons: [
          { ...daemon, id: "chosen", health: "connected", default: false },
          { ...daemon, id: "other", health: "connected", default: true },
        ],
      });
    renderDialog(clientWith(get));

    const alert = await screen.findByText(/chosen daemon not running/);
    await fireEvent.click(alert.querySelector("button")!);
    expect(await screen.findByText("Forge unreachable")).toBeTruthy();
    await fireEvent.click(screen.getByRole("button", { name: "Check again" }));

    await waitFor(() => expect(get).toHaveBeenCalledTimes(3));
    expect(await screen.findByRole("combobox", { name: /Kata daemon: chosen/ })).toBeTruthy();
  });

  it("debounces reference search and submits the selected canonical identity", async () => {
    const get = vi.fn<(operation: string) => void>();
    const listDaemons = vi.fn(() => {
      get("listKataDaemons");
      return Promise.resolve({
        daemons: [
          {
            id: "healthy",
            url: "http://healthy",
            health: "connected",
            auth: "none",
            default: true,
            api_schema_version: "0.10.0",
          },
        ],
      });
    });
    const listReferences = vi.fn(() => {
      get("listKataReferences");
      return Promise.resolve({
        issues: [
          {
            uid: "issue-1",
            project_uid: "project-1",
            project_name: "Kata",
            qualified_id: "KATA-1",
            short_id: "KT-1",
            status: "open",
            title: "Keep one UI",
          },
        ],
      });
    });
    const post = vi
      .fn<KataService["createWorkspaceKataLink"]>()
      .mockResolvedValue({ state: "complete", diagnostics: [], links: [] });
    const rendered = renderDialog(clientWith(listDaemons, listReferences, post));
    await screen.findByRole("combobox", { name: /Kata daemon: healthy/ });
    vi.useFakeTimers();

    await fireEvent.input(screen.getByRole("searchbox", { name: "Search Kata issues" }), {
      target: { value: "keep" },
    });
    await vi.advanceTimersByTimeAsync(249);
    expect(get).toHaveBeenCalledTimes(1);
    await vi.advanceTimersByTimeAsync(1);
    expect(get).toHaveBeenCalledTimes(2);

    await fireEvent.click(await screen.findByRole("button", { name: /KATA-1 Keep one UI/ }));
    await fireEvent.click(screen.getByRole("button", { name: "Link issue" }));

    await waitFor(() => expect(post).toHaveBeenCalledTimes(1));
    expect(post).toHaveBeenCalledWith(
      { id: "workspace-1" },
      { daemon_id: "healthy", issue_uid: "issue-1", project_uid: "project-1" },
    );
    expect(rendered.onlinked).toHaveBeenCalledTimes(1);
    expect(rendered.onclose).toHaveBeenCalledTimes(1);
  });
});
