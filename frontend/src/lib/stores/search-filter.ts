import { sharedStoredText } from "../utils/stored-text.js";

export type SearchFilterSurface = "pulls" | "issues" | "activity" | "worklists" | "workspaces" | "actions";

const STORAGE_KEYS: Record<SearchFilterSurface, string> = {
  pulls: "kenn-forge:filters:pulls:search",
  issues: "kenn-forge:filters:issues:search",
  activity: "kenn-forge:filters:activity:search",
  worklists: "kenn-forge:filters:worklists:search",
  workspaces: "kenn-forge:filters:workspaces:search",
  actions: "kenn-forge:filters:actions:search",
};

export function readSearchFilter(surface: SearchFilterSurface): string | undefined {
  const value = sharedStoredText(STORAGE_KEYS[surface]).read();
  return value && value.trim() !== "" ? value : undefined;
}

export function writeSearchFilter(surface: SearchFilterSurface, value: string | undefined): void {
  const next = value && value.trim() !== "" ? value : null;
  sharedStoredText(STORAGE_KEYS[surface]).write(next);
}

export function searchFilterStorageKey(surface: SearchFilterSurface): string {
  return STORAGE_KEYS[surface];
}
