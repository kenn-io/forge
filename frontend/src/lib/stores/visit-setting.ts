import { Setting, type SettingCodec } from "@kenn-io/kit-ui";

export function visitSetting<T>(key: string, fallback: T, codec: SettingCodec<T>) {
  let unsaved: T | undefined;
  if (typeof window !== "undefined") {
    window.addEventListener("storage", (event) => {
      try {
        if (event.storageArea === localStorage && (event.key === key || event.key === null)) unsaved = undefined;
      } catch {
        // Storage is unavailable; keep the value for this visit.
      }
    });
  }
  return {
    get value(): T {
      return unsaved === undefined ? new Setting(key, fallback, codec).value : unsaved;
    },
    set(value: T): void {
      unsaved = new Setting(key, fallback, codec).set(value) ? undefined : value;
    },
  };
}
