import { JSDOM } from "jsdom";
import { act } from "react";
import { Alert, Linking } from "react-native";
import { create, type ReactTestRenderer } from "react-test-renderer";
import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";
import * as SecureStore from "expo-secure-store";
import { WebView, type WebViewProps } from "react-native-webview";
import App from "./App";

const native = vi.hoisted(() => ({
  back: (): boolean | undefined => false,
  goBack: vi.fn(),
  injectJavaScript: vi.fn(),
  initialLink: null as string | null | Promise<string | null>,
  openLink: (_url: string) => {},
}));

vi.mock("react-native", () => ({
  ActivityIndicator: "ActivityIndicator",
  Alert: { alert: vi.fn() },
  BackHandler: {
    addEventListener: (_event: string, handler: typeof native.back) => {
      native.back = handler;
      return { remove() {} };
    },
  },
  KeyboardAvoidingView: "KeyboardAvoidingView",
  Linking: {
    openURL: vi.fn(async () => true),
    getInitialURL: async () => native.initialLink,
    addEventListener: (_event: string, handler: (event: { url: string }) => void) => {
      native.openLink = (url) => handler({ url });
      return { remove() {} };
    },
  },
  Platform: { OS: "android" },
  Pressable: "Pressable",
  ScrollView: "ScrollView",
  StyleSheet: { create: (styles: unknown) => styles, absoluteFill: {} },
  Switch: "Switch",
  Text: "Text",
  TextInput: "TextInput",
  useColorScheme: () => "light",
  useWindowDimensions: () => ({ width: 800, height: 1280 }),
  View: "View",
}));
vi.mock("expo-secure-store", () => ({
  getItemAsync: vi.fn(),
  setItemAsync: vi.fn(),
  deleteItemAsync: vi.fn(),
}));
vi.mock("expo-status-bar", () => ({ StatusBar: "StatusBar" }));
vi.mock("react-native-safe-area-context", () => ({
  SafeAreaProvider: "SafeAreaProvider",
  SafeAreaView: "SafeAreaView",
}));
vi.mock("react-native-webview", () => ({ WebView: "WebView" }));

let app: ReactTestRenderer;

async function mount() {
  await act(async () => {
    app = create(<App />, { createNodeMock: () => native });
  });
}

async function press(label: string) {
  const text = app.root.findAll(
    (node) => node.props.children === label && node.parent?.props.accessibilityRole === "button",
  )[0]!;
  await act(async () => text.parent!.props.onPress());
}

function webProps(): WebViewProps {
  return app.root.findByType(WebView).props;
}

async function followLink(url: string) {
  let allowed: boolean | undefined;
  await act(async () => {
    allowed = webProps().onShouldStartLoadWithRequest?.({
      url,
      isTopFrame: true,
      title: "Forge",
      loading: false,
      canGoBack: true,
      canGoForward: false,
      navigationType: "click",
      lockIdentifier: 0,
    });
  });
  return allowed;
}

beforeEach(() => {
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  vi.clearAllMocks();
  native.initialLink = null;
  vi.mocked(SecureStore.getItemAsync).mockResolvedValue(
    JSON.stringify({
      server: "https://forge.example.test/forge",
      token: "",
      desktop: false,
    }),
  );
});

afterEach(async () => {
  await act(async () => app?.unmount());
  vi.unstubAllGlobals();
});

describe("native connection flow", () => {
  it.each(["invalid", "unreadable"])("allows connection entry when saved data is %s", async (failure) => {
    if (failure === "invalid") vi.mocked(SecureStore.getItemAsync).mockResolvedValue("invalid JSON");
    else vi.mocked(SecureStore.getItemAsync).mockRejectedValue(new Error("Store unavailable"));
    await mount();
    expect(app.root.findByProps({ accessibilityRole: "alert" }).props.children).toContain("Enter your server again");
    await act(async () =>
      app.root.findByProps({ accessibilityLabel: "Server URL" }).props.onChangeText("https://forge.example.test"),
    );
    await press("Connect");
    expect(app.root.findAllByType(WebView)).toHaveLength(1);
  });

  it("shows the form on first run and connects from it", async () => {
    vi.mocked(SecureStore.getItemAsync).mockResolvedValue(null);
    await mount();
    expect(app.root.findAllByType(WebView)).toHaveLength(0);
    expect(native.back()).toBe(false);
    await act(async () =>
      app.root.findByProps({ accessibilityLabel: "Server URL" }).props.onChangeText("https://forge.example.test"),
    );
    await press("Connect");
    expect((webProps().source as { baseUrl: string }).baseUrl).toBe("https://forge.example.test/m/workspaces");
    expect(SecureStore.setItemAsync).toHaveBeenCalledOnce();
  });

  it("opens the saved connection and uses hardware Back for history before returning to settings", async () => {
    await mount();
    expect((webProps().source as { baseUrl: string }).baseUrl).toBe("https://forge.example.test/forge/m/workspaces");
    await act(async () =>
      webProps().onNavigationStateChange?.({
        url: "https://forge.example.test/forge/m/workspaces/local/workspace-a",
        title: "Workspace",
        loading: false,
        canGoBack: true,
        canGoForward: false,
        navigationType: "other",
        lockIdentifier: 0,
      }),
    );
    await act(async () => expect(native.back()).toBe(true));
    expect(native.goBack).toHaveBeenCalledOnce();
    expect(app.root.findAllByType(WebView)).toHaveLength(1);
    await act(async () =>
      webProps().onNavigationStateChange?.({
        url: "https://forge.example.test/forge/m/workspaces",
        title: "Workspaces",
        loading: false,
        canGoBack: false,
        canGoForward: false,
        navigationType: "other",
        lockIdentifier: 0,
      }),
    );
    await act(async () => expect(native.back()).toBe(true));
    expect(app.root.findByProps({ accessibilityLabel: "Server URL" }).props.value).toBe(
      "https://forge.example.test/forge",
    );
  });

  it("keeps the WebView and its history for a same-server full-page link", async () => {
    await mount();
    const view = app.root.findByType(WebView);
    const source = webProps().source as { baseUrl: string };
    const destination = "https://forge.example.test/forge/m/pulls";
    expect(await followLink(destination)).toBe(false);
    expect(app.root.findByType(WebView) === view).toBe(true);
    expect(webProps().source).toBe(source);
    expect(native.injectJavaScript).toHaveBeenCalledOnce();

    // Run the injected navigation against a real DOM history at the bundled page's URL.
    const page = new JSDOM("<!doctype html>", { url: source.baseUrl, runScripts: "outside-only" });
    const { window } = page;
    const popstates: PopStateEvent[] = [];
    window.addEventListener("popstate", (event) => popstates.push(event));
    window.eval(vi.mocked(native.injectJavaScript).mock.calls[0]![0] as string);
    expect(window.location.href).toBe(destination);
    expect(popstates).toHaveLength(1);
    expect(window.history.state).toEqual({ __forgeURL: destination });
    expect(window.history.length).toBe(2);

    const back = new Promise((resolve) => window.addEventListener("popstate", resolve, { once: true }));
    window.history.back();
    await back;
    expect(window.location.href).toBe(source.baseUrl);
    expect(window.location.href).not.toBe(destination);
    window.close();
  });

  it("opens same-host pages outside the server's base path in the browser", async () => {
    await mount();
    expect(await followLink("https://forge.example.test/reports")).toBe(false);
    expect(Linking.openURL).toHaveBeenCalledWith("https://forge.example.test/reports");
    expect(native.injectJavaScript).not.toHaveBeenCalled();
    expect(app.root.findAllByType(WebView)).toHaveLength(1);
  });

  it("opens connection settings on a bridge message and ignores unknown messages", async () => {
    await mount();
    for (const data of ["invalid JSON", '{"type":"unrelated"}']) {
      await act(async () => app.root.findByType(WebView).props.onMessage({ nativeEvent: { data } }));
      expect(app.root.findAllByType(WebView)).toHaveLength(1);
    }
    await act(async () =>
      app.root.findByType(WebView).props.onMessage({ nativeEvent: { data: '{"type":"connection-settings"}' } }),
    );
    expect(app.root.findByProps({ accessibilityLabel: "Server URL" }).props.value).toBe(
      "https://forge.example.test/forge",
    );
  });

  it("shows a connection error, retries the bundle, and returns to settings on Back", async () => {
    await mount();
    await act(async () =>
      app.root.findByType(WebView).props.onMessage({
        nativeEvent: {
          data: JSON.stringify({ type: "connection-error", message: "Server refused connection" }),
        },
      }),
    );
    expect(app.root.findByProps({ accessibilityRole: "alert" }).props.children).toBe("Server refused connection");
    await press("Retry");
    expect(app.root.findAllByType(WebView)).toHaveLength(1);
    await act(async () => app.root.findByType(WebView).props.onError({}));
    expect(app.root.findByProps({ accessibilityRole: "alert" }).props.children).toContain("Check the server address");
    await act(async () => expect(native.back()).toBe(true));
    expect(app.root.findAllByType(WebView)).toHaveLength(0);
    expect(app.root.findByProps({ accessibilityLabel: "Server URL" }).props.value).toBe(
      "https://forge.example.test/forge",
    );
  });

  describe("kenn:// links", () => {
    const link = "kenn://kenn-forge/worklists/import#v1.abc";
    const target = "https://forge.example.test/forge/worklists/import#v1.abc";

    it.each(["link", "saved connection"])(
      "opens the link that started the app on the saved connection when the %s loads first",
      async (first) => {
        let resolveLink!: (value: string) => void;
        let resolveSaved!: (value: string) => void;
        native.initialLink = new Promise((resolve) => (resolveLink = resolve));
        vi.mocked(SecureStore.getItemAsync).mockReturnValue(new Promise((resolve) => (resolveSaved = resolve)));
        await mount();
        const saved = JSON.stringify({ server: "https://forge.example.test/forge", token: "", desktop: false });
        await act(async () => (first === "link" ? resolveLink(link) : resolveSaved(saved)));
        expect(app.root.findAllByType(WebView)).toHaveLength(0);
        await act(async () => (first === "link" ? resolveSaved(saved) : resolveLink(link)));
        expect((webProps().source as { baseUrl: string }).baseUrl).toBe(target);
      },
    );

    it("opens a link delivered while the saved connection loads instead of the start link", async () => {
      let resolveSaved!: (value: string) => void;
      native.initialLink = link;
      vi.mocked(SecureStore.getItemAsync).mockReturnValue(new Promise((resolve) => (resolveSaved = resolve)));
      await mount();
      await act(async () => native.openLink("kenn://kenn-forge/pulls/github/acme/api/42"));
      await act(async () =>
        resolveSaved(JSON.stringify({ server: "https://forge.example.test/forge", token: "", desktop: false })),
      );
      expect((webProps().source as { baseUrl: string }).baseUrl).toBe(
        "https://forge.example.test/forge/pulls/github/acme/api/42",
      );
    });

    it("opens the link that started the app once the maintainer connects on first run", async () => {
      native.initialLink = link;
      vi.mocked(SecureStore.getItemAsync).mockResolvedValue(null);
      await mount();
      expect(app.root.findAllByType(WebView)).toHaveLength(0);
      await act(async () =>
        app.root.findByProps({ accessibilityLabel: "Server URL" }).props.onChangeText("https://forge.example.test/forge"),
      );
      await press("Connect");
      expect((webProps().source as { baseUrl: string }).baseUrl).toBe(target);
    });

    it("opens links from other apps and from the page in the connected WebView", async () => {
      await mount();
      await act(async () => native.openLink(link));
      expect(await followLink(link)).toBe(false);
      expect(native.injectJavaScript).toHaveBeenCalledTimes(2);
      for (const [script] of vi.mocked(native.injectJavaScript).mock.calls) {
        const page = new JSDOM("<!doctype html>", {
          url: "https://forge.example.test/forge/m/workspaces",
          runScripts: "outside-only",
        });
        page.window.eval(script as string);
        expect(page.window.location.href).toBe(target);
        page.window.close();
      }
      expect(Linking.openURL).not.toHaveBeenCalled();
    });

    it("keeps the link when its first load fails, so Retry opens it again", async () => {
      native.initialLink = link;
      await mount();
      const failLoad = () =>
        act(async () =>
          webProps().onMessage?.({
            nativeEvent: { data: JSON.stringify({ type: "connection-error", message: "Server refused connection" }) },
          } as Parameters<NonNullable<WebViewProps["onMessage"]>>[0]),
        );
      await failLoad();
      await press("Retry");
      expect((webProps().source as { baseUrl: string }).baseUrl).toBe(target);
      await failLoad();
      await press("Retry");
      expect((webProps().source as { baseUrl: string }).baseUrl).toBe(target);
    });

    it("opens a pull request link in place", async () => {
      await mount();
      await act(async () => native.openLink("kenn://kenn-forge/pulls/github/acme/api/42"));
      expect(native.injectJavaScript).toHaveBeenCalledWith(
        expect.stringContaining('"https://forge.example.test/forge/pulls/github/acme/api/42"'),
      );
    });

    describe("connect links", () => {
      const connect = "kenn://kenn-forge/connect?server=https%3A%2F%2Fother.example.test&token=link-token";
      const field = (label: string) => app.root.findByProps({ accessibilityLabel: label }).props.value;

      it("leaves the connected page and fills the form without connecting", async () => {
        vi.mocked(SecureStore.getItemAsync).mockResolvedValue(
          JSON.stringify({ server: "https://forge.example.test/forge", token: "saved-token", desktop: true }),
        );
        await mount();
        expect(app.root.findAllByType(WebView)).toHaveLength(1);

        await act(async () => native.openLink(connect));

        expect(app.root.findAllByType(WebView)).toHaveLength(0);
        expect(field("Server URL")).toBe("https://other.example.test");
        expect(field("Auth token (optional)")).toBe("link-token");
        expect(app.root.findByProps({ accessibilityLabel: "Use desktop layout" }).props.value).toBe(true);
        expect(SecureStore.setItemAsync).not.toHaveBeenCalled();

        await press("Connect");
        expect((webProps().source as { baseUrl: string }).baseUrl).toBe("https://other.example.test/workspaces?desktop=1");
      });

      it("never carries a saved token to a server from a link", async () => {
        vi.mocked(SecureStore.getItemAsync).mockResolvedValue(
          JSON.stringify({ server: "https://forge.example.test/forge", token: "saved-token", desktop: false }),
        );
        await mount();
        await act(async () => native.openLink("kenn://kenn-forge/connect?server=https%3A%2F%2Fother.example.test"));
        expect(field("Server URL")).toBe("https://other.example.test");
        expect(field("Auth token (optional)")).toBe("");
      });

      it.each([
        ["started the app", true],
        ["arrived while the saved connection loaded", false],
      ])("does not auto-connect when a connect link %s", async (_, startLink) => {
        if (startLink) native.initialLink = connect;
        let restore!: (saved: string) => void;
        vi.mocked(SecureStore.getItemAsync).mockReturnValue(new Promise((resolve) => (restore = resolve)));
        await mount();
        if (!startLink) await act(async () => native.openLink(connect));
        await act(async () =>
          restore(JSON.stringify({ server: "https://forge.example.test/forge", token: "saved-token", desktop: true })),
        );
        expect(app.root.findAllByType(WebView)).toHaveLength(0);
        expect(field("Server URL")).toBe("https://other.example.test");
        expect(field("Auth token (optional)")).toBe("link-token");
        expect(app.root.findByProps({ accessibilityLabel: "Use desktop layout" }).props.value).toBe(true);
      });

      it.each([
        ["a connect link", connect],
        ["a page link", "kenn://kenn-forge/pulls"],
      ])("keeps a newer connect link over %s that started the app", async (_, launch) => {
        native.initialLink = launch;
        let restore!: (saved: string) => void;
        vi.mocked(SecureStore.getItemAsync).mockReturnValue(new Promise((resolve) => (restore = resolve)));
        await mount();
        await act(async () => native.openLink("kenn://kenn-forge/connect?server=https%3A%2F%2Fnewer.example.test"));
        await act(async () =>
          restore(JSON.stringify({ server: "https://forge.example.test/forge", token: "saved-token", desktop: false })),
        );
        expect(field("Server URL")).toBe("https://newer.example.test");
        expect(field("Auth token (optional)")).toBe("");

        await press("Connect");
        expect((webProps().source as { baseUrl: string }).baseUrl).toBe("https://newer.example.test/m/workspaces");
      });

      it.each(["Connect", "Forget connection"])("keeps a connect link that arrives while %s is saving", async (action) => {
        vi.mocked(SecureStore.getItemAsync).mockResolvedValue("invalid JSON");
        await mount();
        await act(async () =>
          app.root.findByProps({ accessibilityLabel: "Server URL" }).props.onChangeText("https://forge.example.test"),
        );
        let finish!: () => void;
        const pending = new Promise<void>((resolve) => (finish = resolve));
        vi.mocked(action === "Connect" ? SecureStore.setItemAsync : SecureStore.deleteItemAsync).mockReturnValue(pending);
        await press(action);
        await act(async () => native.openLink(connect));
        await act(async () => finish());

        expect(app.root.findAllByType(WebView)).toHaveLength(0);
        expect(field("Server URL")).toBe("https://other.example.test");
        expect(field("Auth token (optional)")).toBe("link-token");
      });

      it("refuses a malformed connect link and stays on the page", async () => {
        await mount();
        await act(async () => native.openLink("kenn://kenn-forge/connect?server=forge.example.test"));
        expect(app.root.findAllByType(WebView)).toHaveLength(1);
        expect(Alert.alert).toHaveBeenCalledWith(
          "Could not open link",
          "This connection link is not valid. Scan the code in Forge's Settings again.",
        );
      });
    });

    it("refuses a kenn:// page that acts on load", async () => {
      await mount();
      await act(async () => native.openLink("kenn://kenn-forge/settings"));
      expect(native.injectJavaScript).not.toHaveBeenCalled();
      expect(Alert.alert).toHaveBeenCalledWith(
        "Could not open link",
        "Forge cannot open this page from a link. Open it in Forge instead.",
      );
    });
  });
});
