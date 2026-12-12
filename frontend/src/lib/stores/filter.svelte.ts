import { sharedStoredText } from "../utils/stored-text.js";

const STORAGE_KEY = "kenn-forge-filter-repo";
const PRESET_STORAGE_KEY = "kenn-forge-filter-repo-preset";

export function parseRepoFilterValue(repo: string | undefined): string[] {
  return (repo ?? "")
    .split(",")
    .map((part) => part.trim())
    .filter((part) => part !== "");
}

export function serializeRepoFilterValue(repos: string[]): string | undefined {
  const unique = Array.from(new Set(repos.map((repo) => repo.trim()).filter((repo) => repo !== "")));
  return unique.length > 0 ? unique.join(",") : undefined;
}

function loadPersistedRepo(): string | undefined {
  return serializeRepoFilterValue(parseRepoFilterValue(sharedStoredText(STORAGE_KEY).read() || undefined));
}

let filterRepo = $state<string | undefined>(loadPersistedRepo());
let filterRepoPresetAffinity = $state<string | undefined>(loadPersistedPresetAffinity());

function loadPersistedPresetAffinity(): string | undefined {
  return sharedStoredText(PRESET_STORAGE_KEY).read()?.trim() || undefined;
}

function setPresetAffinity(name: string | undefined): void {
  const normalized = name?.trim() || undefined;
  filterRepoPresetAffinity = normalized;
  sharedStoredText(PRESET_STORAGE_KEY).write(normalized ?? null);
}

export function getGlobalRepo(): string | undefined {
  return filterRepo;
}

export function setGlobalRepo(repo: string | undefined): void {
  const normalized = serializeRepoFilterValue(parseRepoFilterValue(repo));
  filterRepo = normalized;
  sharedStoredText(STORAGE_KEY).write(normalized ?? null);
}

export function getGlobalRepoPresetAffinity(): string | undefined {
  return filterRepoPresetAffinity;
}

export function setGlobalRepoPresetSelection(name: string | undefined, repo: string | undefined): void {
  setPresetAffinity(name);
  setGlobalRepo(repo);
}

export function clearGlobalRepoPresetAffinity(name?: string): void {
  if (name !== undefined && filterRepoPresetAffinity?.toLowerCase() !== name.trim().toLowerCase()) return;
  setPresetAffinity(undefined);
}
