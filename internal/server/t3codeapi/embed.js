(() => {
  const PREFIX = document.currentScript.dataset.proxyBase;
  const ORIGIN = window.location.origin;
  const WS_ORIGIN = ORIGIN.replace(/^http/, "ws");
  const hasPrefix = (p) => p === PREFIX || p.startsWith(PREFIX + "/");
  const rewritePath = (p) =>
    typeof p === "string" && p.startsWith("/") && !p.startsWith("//") && !hasPrefix(p) ? PREFIX + p : p;
  const rewriteUrl = (raw) => {
    if (typeof raw !== "string" || raw.length === 0) return raw;
    if (raw.startsWith("/") && !raw.startsWith("//")) return rewritePath(raw);
    try {
      const u = new URL(raw, ORIGIN);
      if (u.origin === ORIGIN || u.origin === WS_ORIGIN) {
        const next = rewritePath(u.pathname);
        if (next !== u.pathname) {
          u.pathname = next;
          return u.toString();
        }
      }
    } catch {}
    return raw;
  };

  if (hasPrefix(window.location.pathname)) {
    const stripped = window.location.pathname.slice(PREFIX.length) || "/";
    const search = window.location.search === "?forge-embed" ? "" : window.location.search;
    try {
      window.history.replaceState(window.history.state, "", stripped + search + window.location.hash);
    } catch {}
  }

  // T3's browser router needs the unprefixed path above. A document load
  // at that path would fetch Forge itself, which refuses to be framed. Route
  // it before T3 boots: its chunk loader can reload before the first load event.
  window.navigation?.addEventListener("navigate", (event) => {
    if (!event.cancelable || !event.canIntercept || event.destination.sameDocument) return;
    if (event.formData || event.downloadRequest !== null) return;
    const target = new URL(event.destination.url);
    if (target.origin !== ORIGIN || hasPrefix(target.pathname)) return;

    event.preventDefault();
    target.pathname = PREFIX + target.pathname;
    if (!target.search) target.search = "?forge-embed";
    window.location.replace(target.href);
  });

  const origFetch = window.fetch.bind(window);
  window.fetch = (input, init) => {
    if (typeof input === "string") return origFetch(rewriteUrl(input), init);
    if (input instanceof URL) return origFetch(rewriteUrl(input.toString()), init);
    if (typeof Request !== "undefined" && input instanceof Request) {
      const nextUrl = rewriteUrl(input.url);
      if (nextUrl !== input.url) return origFetch(new Request(nextUrl, input), init);
    }
    return origFetch(input, init);
  };

  const OrigWebSocket = window.WebSocket;
  if (typeof OrigWebSocket === "function") {
    const PatchedWebSocket = function (url, protocols) {
      let next = url instanceof URL ? rewriteUrl(url.toString()) : rewriteUrl(url);
      // Kenn Desktop installs its socket transport in the parent only. The
      // bridge already includes Forge's base path when forwarding to Forge.
      const bridge = window.parent.__KENN_EMBEDDED_WEBSOCKET_BASE_URL__;
      if (bridge) {
        const target = new URL(next, ORIGIN);
        if ((target.origin === WS_ORIGIN || target.origin === ORIGIN) && hasPrefix(target.pathname)) {
          const routed = new URL(bridge);
          routed.pathname += target.pathname.slice((window.parent.__BASE_PATH__ || "/").length);
          routed.search = target.search;
          routed.hash = target.hash;
          next = routed.href;
        }
      }
      return protocols === undefined ? new OrigWebSocket(next) : new OrigWebSocket(next, protocols);
    };
    PatchedWebSocket.prototype = OrigWebSocket.prototype;
    Object.setPrototypeOf(PatchedWebSocket, OrigWebSocket);
    window.WebSocket = PatchedWebSocket;
  }

  const OrigEventSource = window.EventSource;
  if (typeof OrigEventSource === "function") {
    const PatchedEventSource = function (url, init) {
      const next = url instanceof URL ? rewriteUrl(url.toString()) : rewriteUrl(url);
      return init === undefined ? new OrigEventSource(next) : new OrigEventSource(next, init);
    };
    PatchedEventSource.prototype = OrigEventSource.prototype;
    Object.setPrototypeOf(PatchedEventSource, OrigEventSource);
    window.EventSource = PatchedEventSource;
  }

  const OrigWorker = window.Worker;
  if (typeof OrigWorker === "function") {
    const PatchedWorker = function (url, options) {
      const next = url instanceof URL ? rewriteUrl(url.toString()) : rewriteUrl(url);
      return options === undefined ? new OrigWorker(next) : new OrigWorker(next, options);
    };
    PatchedWorker.prototype = OrigWorker.prototype;
    Object.setPrototypeOf(PatchedWorker, OrigWorker);
    window.Worker = PatchedWorker;
  }

  // Attachment uploads use XMLHttpRequest.
  if (typeof XMLHttpRequest === "function") {
    const origOpen = XMLHttpRequest.prototype.open;
    XMLHttpRequest.prototype.open = function (method, url, ...rest) {
      return origOpen.call(this, method, rewriteUrl(String(url)), ...rest);
    };
  }

  // Microphone capture loads an audio worklet from a root-relative asset path.
  if (typeof Worklet === "function") {
    const origAddModule = Worklet.prototype.addModule;
    Worklet.prototype.addModule = function (url, options) {
      return origAddModule.call(this, rewriteUrl(String(url)), options);
    };
  }

  // Anchors are mostly router links that must keep T3 Code's own paths, so only
  // links to T3 Code's API, such as attachment downloads, are rewritten.
  const rewriteApiUrl = (raw) => {
    try {
      const u = new URL(String(raw), ORIGIN);
      if (u.origin === ORIGIN && u.pathname.startsWith("/api/")) return rewriteUrl(String(raw));
    } catch {}
    return raw;
  };

  const origSetAttr = Element.prototype.setAttribute;
  const urlTags = new Set(["LINK", "SCRIPT", "IMG", "SOURCE", "VIDEO", "AUDIO", "IFRAME", "EMBED"]);
  Element.prototype.setAttribute = function (name, value) {
    const lower = typeof name === "string" ? name.toLowerCase() : "";
    if ((lower === "href" || lower === "src") && urlTags.has(this.tagName)) {
      return origSetAttr.call(this, name, rewriteUrl(String(value)));
    }
    if (lower === "href" && this.tagName === "A") {
      return origSetAttr.call(this, name, rewriteApiUrl(value));
    }
    return origSetAttr.call(this, name, value);
  };

  const patchProp = (ctor, prop, rewrite = rewriteUrl) => {
    if (!ctor || !ctor.prototype) return;
    const desc = Object.getOwnPropertyDescriptor(ctor.prototype, prop);
    if (!desc || !desc.set) return;
    Object.defineProperty(ctor.prototype, prop, {
      configurable: true,
      enumerable: desc.enumerable,
      get: desc.get,
      set(val) {
        return desc.set.call(this, rewrite(String(val)));
      },
    });
  };
  patchProp(window.HTMLAnchorElement, "href", rewriteApiUrl);
  patchProp(window.HTMLLinkElement, "href");
  patchProp(window.HTMLScriptElement, "src");
  patchProp(window.HTMLImageElement, "src");
  patchProp(window.HTMLSourceElement, "src");
  patchProp(window.HTMLMediaElement, "src");
  patchProp(window.HTMLIFrameElement, "src");
  patchProp(window.HTMLEmbedElement, "src");

  try {
    window.localStorage.setItem("chat_thread_sidebar_open", "false");
  } catch {}

  const installEmbedStyle = () => {
    if (document.getElementById("forge-t3-embed-style")) return;
    const style = document.createElement("style");
    style.id = "forge-t3-embed-style";
    style.textContent = [
      '[data-slot="sidebar"],',
      '[data-slot="sidebar-rail"],',
      '[data-sidebar="trigger"],',
      "[data-sidebar-control] {",
      "  display: none !important;",
      "}",
    ].join("\n");
    (document.head || document.documentElement).appendChild(style);
  };
  installEmbedStyle();
  document.addEventListener("DOMContentLoaded", installEmbedStyle, { once: true });

  const applyTheme = (mode) => {
    if (mode !== "dark" && mode !== "light") return;
    try {
      window.localStorage.setItem("t3code:theme-appearance-mode", mode);
      window.localStorage.setItem("t3code:theme-follow-system", "false");
      window.localStorage.setItem("t3code:theme", mode);
      document.documentElement.classList.toggle("dark", mode === "dark");
      window.dispatchEvent(
        new StorageEvent("storage", {
          key: "t3code:theme-appearance-mode",
          newValue: mode,
        }),
      );
    } catch {}
  };

  // Switch threads inside the loaded app so opening another thread never
  // reloads T3 Code. T3 Code's router hears replaceState too; replacing keeps
  // the browser's Back button following Forge instead of the frame's threads.
  const navigateTo = (path) => {
    if (typeof path !== "string" || !path.startsWith("/") || path.startsWith("//")) return;
    if (window.location.pathname === path) return;
    const current = window.history.state && typeof window.history.state === "object" ? window.history.state : {};
    window.history.replaceState({ ...current }, "", path);
  };

  window.addEventListener("message", (event) => {
    if (event.origin !== ORIGIN || event.source !== window.parent) return;
    const data = event.data;
    if (!data || typeof data !== "object") return;
    if (data.type === "forge:t3-theme") applyTheme(data.mode);
    if (data.type === "forge:t3-navigate") navigateTo(data.path);
  });
})();
