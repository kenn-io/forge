import { Setting } from "@kenn-io/kit-ui";
import type { LabelFilterMode } from "./label-filter.js";

/** A filter that requires its condition, excludes it, or is off (undefined). */
export type TriFilter = LabelFilterMode | undefined;

/** Off, then required, then excluded, then off again, as label filters cycle. */
export function cycleTriFilter(value: TriFilter): TriFilter {
  if (value === undefined) return "require";
  return value === "require" ? "exclude" : undefined;
}

/** The filter menu row state: a tick when required, a cross when excluded. */
export function triFilterRow(value: TriFilter): { active: boolean; excluded: boolean } {
  return { active: value === "require", excluded: value === "exclude" };
}

const settings = new Map<string, Setting<TriFilter>>();

function triFilterSetting(storageKey: string): Setting<TriFilter> {
  const existing = settings.get(storageKey);
  if (existing) return existing;
  const setting = new Setting<TriFilter>(storageKey, undefined, {
    parse: (text) => (text === "1" ? "require" : text === "0" ? "exclude" : undefined),
    format: (value) => (value === "require" ? "1" : "0"),
  });
  settings.set(storageKey, setting);
  return setting;
}

/** Reads a browser-local filter; "1" is the value older versions wrote for an enabled filter. */
export function readTriFilter(storageKey: string): TriFilter {
  return triFilterSetting(storageKey).value;
}

export function writeTriFilter(storageKey: string, value: TriFilter): void {
  const setting = triFilterSetting(storageKey);
  if (value === undefined) setting.reset();
  else setting.set(value);
}
