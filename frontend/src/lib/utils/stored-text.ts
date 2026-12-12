import { Setting } from "@kenn-io/kit-ui";
import { visitSetting } from "../stores/visit-setting.js";

export function storedText(key: string): Setting<string | null> {
  return new Setting<string | null>(key, null, { parse: (text) => text });
}

const visits = new Map<string, ReturnType<typeof visitSetting<string | null>>>();

export function sharedStoredText(key: string) {
  let visit = visits.get(key);
  if (!visit) {
    visit = visitSetting<string | null>(key, null, { parse: (text) => text });
    visits.set(key, visit);
  }
  return {
    read: () => visit.value,
    write: (value: string | null) => (value === null ? visit.remove() : visit.set(value)),
  };
}

export const visitStoredText = sharedStoredText;
