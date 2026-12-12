import { Setting } from "@kenn-io/kit-ui";

export function storedText(key: string): Setting<string | null> {
  return new Setting<string | null>(key, null, { parse: (text) => text });
}
