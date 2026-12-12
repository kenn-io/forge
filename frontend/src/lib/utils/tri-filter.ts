import { sharedStoredText } from "./stored-text.js";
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

/** Reads a browser-local filter; "1" is the value older versions wrote for an enabled filter. */
export function readTriFilter(storageKey: string): TriFilter {
  const text = sharedStoredText(storageKey).read();
  return text === "1" ? "require" : text === "0" ? "exclude" : undefined;
}

export function writeTriFilter(storageKey: string, value: TriFilter): void {
  sharedStoredText(storageKey).write(value === undefined ? null : value === "require" ? "1" : "0");
}
