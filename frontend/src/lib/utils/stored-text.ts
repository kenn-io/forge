import { Setting } from "@kenn-io/kit-ui";

export function storedText(key: string): Setting<string | null> {
  return new Setting<string | null>(key, null, { parse: (text) => text });
}

export function visitStoredText(key: string) {
  let pending: string | null | undefined;
  let base: string | null = null;
  return {
    read() {
      const stored = storedText(key).value;
      if (stored !== base) pending = undefined;
      return pending === undefined ? stored : pending;
    },
    write(value: string | null) {
      let saved = false;
      base = storedText(key).value;
      if (value === null) {
        try {
          if (globalThis.localStorage) {
            globalThis.localStorage.removeItem(key);
            saved = true;
          }
        } catch {
          // Keep the choice for this visit.
        }
      } else {
        saved = storedText(key).set(value);
      }
      pending = saved ? undefined : value;
    },
  };
}

const visits = new Map<string, ReturnType<typeof visitStoredText>>();

export function sharedStoredText(key: string) {
  let visit = visits.get(key);
  if (!visit) {
    visit = visitStoredText(key);
    visits.set(key, visit);
  }
  return visit;
}
