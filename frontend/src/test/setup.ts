import "@testing-library/svelte/vitest";

function createMemoryStorage(): Storage {
  const data = new Map<string, string>();

  return {
    get length() {
      return data.size;
    },
    clear() {
      data.clear();
    },
    getItem(key: string) {
      return data.get(key) ?? null;
    },
    key(index: number) {
      return Array.from(data.keys())[index] ?? null;
    },
    removeItem(key: string) {
      data.delete(key);
    },
    setItem(key: string, value: string) {
      data.set(key, value);
    },
  };
}

const storage = createMemoryStorage();

if (typeof globalThis.localStorage === "undefined" || typeof globalThis.localStorage.getItem !== "function") {
  Object.defineProperty(globalThis, "localStorage", {
    configurable: true,
    writable: true,
    value: storage,
  });
}

if (typeof document !== "undefined" && typeof document.elementFromPoint !== "function") {
  Object.defineProperty(document, "elementFromPoint", {
    configurable: true,
    value: () => null,
  });
}

// jsdom has no layout, so Element.scrollIntoView does not exist. kit-ui's
// SelectDropdown scrolls the selected option into view when the menu opens;
// give it a no-op so dropdown tests can open menus.
if (typeof Element !== "undefined" && typeof Element.prototype.scrollIntoView !== "function") {
  Object.defineProperty(Element.prototype, "scrollIntoView", {
    configurable: true,
    writable: true,
    value: () => {},
  });
}

// jsdom has no animation engine. BottomDock checks for running animations
// before measuring its CSS height limits, so report an empty animation list.
if (typeof Element !== "undefined" && typeof Element.prototype.getAnimations !== "function") {
  Object.defineProperty(Element.prototype, "getAnimations", {
    configurable: true,
    writable: true,
    value: (): Animation[] => [],
  });
}

// jsdom also lacks ResizeObserver, which kit-ui's popover auto-reposition
// (SelectDropdown, Tooltip, FilterDropdown) instantiates when a panel opens.
if (typeof globalThis.ResizeObserver === "undefined") {
  class ResizeObserverStub {
    observe(): void {}
    unobserve(): void {}
    disconnect(): void {}
  }
  Object.defineProperty(globalThis, "ResizeObserver", {
    configurable: true,
    writable: true,
    value: ResizeObserverStub,
  });
}

// jsdom has no CSS Font Loading API. kit-ui's AdaptiveActionGrid remeasures
// on `document.fonts` load events, so the surface needs an inert event target.
if (typeof document !== "undefined" && document.fonts === undefined) {
  Object.defineProperty(document, "fonts", {
    configurable: true,
    value: new EventTarget(),
  });
}

// jsdom has no matchMedia. Importing kit-ui loads svelte/reactivity/window,
// whose devicePixelRatio tracker calls matchMedia as the module loads. Tests
// that depend on a media query still install their own stub over this one.
if (typeof window !== "undefined" && typeof window.matchMedia !== "function") {
  Object.defineProperty(window, "matchMedia", {
    configurable: true,
    writable: true,
    value: (query: string): MediaQueryList => {
      const list = new EventTarget() as MediaQueryList;
      Object.assign(list, {
        matches: false,
        media: query,
        onchange: null,
        addListener: () => {},
        removeListener: () => {},
      });
      return list;
    },
  });
}
