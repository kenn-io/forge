import { describe, expect, it } from "vite-plus/test";
import { mobileConnectLink, mobileServerSuggestions, mobileServerURLProblem } from "./mobileConnection.js";

describe("mobileServerSuggestions", () => {
  it("puts the address this browser used first, with the base path", () => {
    expect(
      mobileServerSuggestions(
        { origin: "https://forge.example.ts.net:8443", hostname: "forge.example.ts.net" },
        "/forge/",
        ["http://forge.lan:8091/forge", "https://forge.example.ts.net:8443/forge"],
      ),
    ).toEqual(["https://forge.example.ts.net:8443/forge", "http://forge.lan:8091/forge"]);
  });

  it.each(["localhost", "localhost.", "127.0.0.1", "[::1]", "[::ffff:7f00:1]"])(
    "skips a %s browser address the phone cannot reach",
    (hostname) => {
      expect(
        mobileServerSuggestions({ origin: `http://${hostname}:8091`, hostname }, "/", ["https://forge.example.ts.net"]),
      ).toEqual(["https://forge.example.ts.net"]);
    },
  );
});

describe("mobileServerURLProblem", () => {
  it("accepts an http or https server URL", () => {
    expect(mobileServerURLProblem(" https://forge.example.ts.net:8443/forge ")).toBeNull();
    expect(mobileServerURLProblem("http://192.0.2.10:8091")).toBeNull();
  });

  it.each([
    ["forge.example.ts.net", "Enter the full server URL, including http:// or https://."],
    ["ftp://forge.example.test", "Use an http:// or https:// server URL."],
    [
      "https://forge.example.test/?auth_token=secret",
      "Enter the server URL without credentials, query parameters, or a fragment.",
    ],
    [
      "https://user:pass@forge.example.test",
      "Enter the server URL without credentials, query parameters, or a fragment.",
    ],
    ["http://127.0.0.1:8091", "A phone cannot reach this computer's loopback address."],
    ["http://localhost.:8091", "A phone cannot reach this computer's loopback address."],
    ["http://[::ffff:127.0.0.1]:8091", "A phone cannot reach this computer's loopback address."],
  ])("rejects %s", (input, problem) => {
    expect(mobileServerURLProblem(input)).toBe(problem);
  });
});

describe("mobileConnectLink", () => {
  it("names the server and adds a token only when one is given", () => {
    const withoutToken = new URL(mobileConnectLink("https://forge.example.ts.net/forge/", " "));
    expect(`${withoutToken.protocol}//${withoutToken.host}${withoutToken.pathname}`).toBe("kenn://kenn-forge/connect");
    expect([...withoutToken.searchParams]).toEqual([["server", "https://forge.example.ts.net/forge"]]);

    const withToken = new URL(mobileConnectLink("https://forge.example.ts.net", "a&b=c"));
    expect(withToken.searchParams.get("server")).toBe("https://forge.example.ts.net");
    expect(withToken.searchParams.get("token")).toBe("a&b=c");
  });
});
