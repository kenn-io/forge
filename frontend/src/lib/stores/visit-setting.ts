import { Setting, type SettingCodec } from "@kenn-io/kit-ui";

const pending = new Map<string, Set<() => void>>();

if (typeof window !== "undefined") {
  window.addEventListener("storage", (event) => {
    try {
      if (event.storageArea && event.storageArea !== localStorage) return;
    } catch {
      // An external change still supersedes an unsaved value.
    }
    if (event.key === null) {
      for (const clearers of pending.values()) for (const clear of clearers) clear();
    } else {
      for (const clear of pending.get(event.key) ?? []) clear();
    }
  });
}

export function visitSetting<T>(key: string, fallback: T, codec: SettingCodec<T>) {
  let unsaved: T | undefined;
  const clear = () => {
    unsaved = undefined;
    pending.get(key)?.delete(clear);
    if (pending.get(key)?.size === 0) pending.delete(key);
  };
  const retain = (value: T) => {
    unsaved = value;
    if (!pending.has(key)) pending.set(key, new Set());
    pending.get(key)!.add(clear);
  };
  return {
    get value(): T {
      return unsaved === undefined ? new Setting(key, fallback, codec).value : unsaved;
    },
    set(value: T): void {
      if (new Setting(key, fallback, codec).set(value)) clear();
      else retain(value);
    },
    remove(): void {
      try {
        if (!globalThis.localStorage) throw new Error("Storage unavailable");
        globalThis.localStorage.removeItem(key);
        clear();
      } catch {
        retain(fallback);
      }
    },
  };
}
