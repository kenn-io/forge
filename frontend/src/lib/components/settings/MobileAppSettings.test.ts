import { cleanup, fireEvent, render, screen } from "@testing-library/svelte";
import { encode } from "uqr";
import { afterEach, describe, expect, it } from "vite-plus/test";
import type { Settings } from "../../api/types.js";
import MobileAppSettings from "./MobileAppSettings.svelte";

type Mobile = Settings["mobile"];

function mobile(overrides: Partial<Mobile> = {}): Mobile {
  return {
    server_urls: ["https://forge.example.ts.net:8443", "http://forge.lan:8091"],
    require_auth: false,
    tailscale_serve: false,
    ...overrides,
  };
}

// Reads the dark modules back out of the rendered QR code.
function renderedModules(): boolean[][] {
  const svg = screen.getByRole("img", { name: "QR code for the Forge Android app" });
  const size = Number(svg.getAttribute("viewBox")!.split(" ")[2]);
  const modules = Array.from({ length: size }, () => Array<boolean>(size).fill(false));
  for (const [, x, y] of svg
    .querySelector("path")!
    .getAttribute("d")!
    .matchAll(/M(\d+) (\d+)/g)) {
    modules[Number(y)]![Number(x)] = true;
  }
  return modules;
}

function expectQRFor(link: string): void {
  expect(renderedModules()).toEqual(encode(link, { ecc: "M", border: 4 }).data);
}

describe("MobileAppSettings", () => {
  afterEach(cleanup);

  it("shows a QR code for the best server address without a token", () => {
    render(MobileAppSettings, { mobile: mobile() });

    expect((screen.getByLabelText("Server URL") as HTMLInputElement).value).toBe("https://forge.example.ts.net:8443");
    expect(screen.queryByRole("checkbox", { name: "Include an auth token" })).toBeNull();
    expectQRFor("kenn://kenn-forge/connect?server=https%3A%2F%2Fforge.example.ts.net%3A8443");
  });

  it("switches to another suggested address", async () => {
    render(MobileAppSettings, { mobile: mobile() });

    await fireEvent.click(screen.getByRole("button", { name: "http://forge.lan:8091" }));

    expect((screen.getByLabelText("Server URL") as HTMLInputElement).value).toBe("http://forge.lan:8091");
    expectQRFor("kenn://kenn-forge/connect?server=http%3A%2F%2Fforge.lan%3A8091");
  });

  it("adds a token only after the user opts in", async () => {
    render(MobileAppSettings, { mobile: mobile({ require_auth: true, tailscale_serve: true }) });

    const include = screen.getByRole("checkbox", { name: "Include an auth token" }) as HTMLInputElement;
    expect(include.checked).toBe(false);
    expect(
      screen.getByText("Not needed when Tailscale Serve signs in a user or device this Forge allows."),
    ).toBeTruthy();
    expectQRFor("kenn://kenn-forge/connect?server=https%3A%2F%2Fforge.example.ts.net%3A8443");

    await fireEvent.click(include);
    await fireEvent.input(screen.getByLabelText("Auth token"), { target: { value: "secret-token" } });
    expectQRFor("kenn://kenn-forge/connect?server=https%3A%2F%2Fforge.example.ts.net%3A8443&token=secret-token");

    await fireEvent.click(include);
    expectQRFor("kenn://kenn-forge/connect?server=https%3A%2F%2Fforge.example.ts.net%3A8443");
  });

  it("explains a link too long for a QR code and recovers once shortened", async () => {
    render(MobileAppSettings, { mobile: mobile({ require_auth: true }) });
    await fireEvent.click(screen.getByRole("checkbox", { name: "Include an auth token" }));
    const token = screen.getByLabelText("Auth token");

    await fireEvent.input(token, { target: { value: "x".repeat(4000) } });
    expect(screen.getByRole("alert").textContent).toBe(
      "This address and token are too long for a QR code. Shorten them.",
    );
    expect(screen.queryByRole("img")).toBeNull();

    await fireEvent.input(token, { target: { value: "short-token" } });
    expect(screen.queryByRole("alert")).toBeNull();
    expectQRFor("kenn://kenn-forge/connect?server=https%3A%2F%2Fforge.example.ts.net%3A8443&token=short-token");
  });

  it("explains an address the phone cannot use instead of showing a code", async () => {
    render(MobileAppSettings, { mobile: mobile({ server_urls: [] }) });
    expect((screen.getByLabelText("Server URL") as HTMLInputElement).value).toBe("");
    expect(screen.queryByRole("img")).toBeNull();

    await fireEvent.input(screen.getByLabelText("Server URL"), { target: { value: "http://localhost:8091" } });

    expect(screen.getByRole("alert").textContent).toBe("A phone cannot reach this computer's loopback address.");
    expect(screen.queryByRole("img")).toBeNull();
  });
});
