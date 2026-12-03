import { readTriFilter, writeTriFilter, type TriFilter } from "../utils/tri-filter.js";

const STORAGE_KEY = "kenn-forge:filters:issues:workspace";

export function readIssueWorkspaceFilter(): TriFilter {
  return readTriFilter(STORAGE_KEY);
}

export function writeIssueWorkspaceFilter(value: TriFilter): void {
  writeTriFilter(STORAGE_KEY, value);
}
